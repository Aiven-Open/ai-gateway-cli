// Copyright (c) 2026 Aiven, Helsinki, Finland. https://aiven.io/

package hermes

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/aiven-open/ai-gateway-cli/internal/config"
	"github.com/aiven-open/ai-gateway-cli/internal/creds"
	"github.com/aiven-open/ai-gateway-cli/internal/fsutil"
	"github.com/aiven-open/ai-gateway-cli/internal/harness"
)

// Query runs hermes with args and returns what it prints. Hermes itself says where its config.yaml is and how it
// resolves it, which follows its profiles, managed settings and environment references. Tests replace Query, and
// get the home directory the real command reads from its environment.
var Query = QueryBinary

// QueryBinary is what Query runs: the hermes binary from PATH, without the gateway key in its environment. A test
// that replaces Query can restore it to exercise the real command.
func QueryBinary(_ string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), queryTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "hermes", args...)
	// Reading the configuration needs no key, so the one in this process's environment stays here.
	cmd.Env = slices.DeleteFunc(os.Environ(), func(kv string) bool {
		name, _, _ := strings.Cut(kv, "=")
		return config.SameVar(name, creds.EnvVar)
	})
	// A child Hermes leaves behind must not hold the answer past the deadline.
	cmd.WaitDelay = 10 * time.Second
	var stdout, stderr limitedBuffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	if err != nil && ctx.Err() != nil {
		return stdout.b, ctx.Err()
	}
	if stdout.overflow || stderr.overflow {
		return nil, fmt.Errorf(
			"hermes printed more than %d bytes; fix its configuration, then retry",
			maxQueryOutput,
		)
	}
	if key := requestedKey(args); key != "" && err != nil &&
		len(bytes.TrimSpace(stdout.b)) == 0 &&
		lastNonEmptyLine(stderr.String()) == "Config key not set: "+key {
		var exit *exec.ExitError
		if errors.As(err, &exit) && exit.ExitCode() == 1 {
			return nil, KeyNotSet{Key: key}
		}
	}
	return stdout.b, err
}

// lastNonEmptyLine returns the final line of s with non-whitespace content, with trailing \r stripped, or "".
func lastNonEmptyLine(s string) string {
	lines := strings.Split(s, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimRight(lines[i], "\r")
		if strings.TrimSpace(line) != "" {
			return line
		}
	}
	return ""
}

// requestedKey is the section named by a `config get <key> --json` query, else "".
func requestedKey(args []string) string {
	if len(args) == 4 && args[0] == "config" && args[1] == "get" && args[3] == "--json" {
		return args[2]
	}
	return ""
}

// KeyNotSet is Hermes's answer for a configuration key its resolved settings leave unset: exit 1, no stdout, and
// this line on stderr.
type KeyNotSet struct {
	Key string
}

func (e KeyNotSet) Error() string { return "Config key not set: " + e.Key }

// maxQueryOutput bounds one Hermes answer, so a runaway process cannot exhaust memory.
var maxQueryOutput = 4 << 20

// limitedBuffer keeps the first maxQueryOutput bytes and keeps draining, so the child never blocks on a full pipe.
type limitedBuffer struct {
	b        []byte
	overflow bool
}

func (l *limitedBuffer) Write(p []byte) (int, error) {
	room := maxQueryOutput - len(l.b)
	if room >= len(p) {
		l.b = append(l.b, p...)
		return len(p), nil
	}
	if room > 0 {
		l.b = append(l.b, p[:room]...)
	}
	l.overflow = true
	return len(p), nil
}

func (l *limitedBuffer) String() string { return string(l.b) }

// queryTimeout covers a Hermes that prepares its runtime on first use in a data directory.
var queryTimeout = 2 * time.Minute

// native is Hermes's own view of its configuration.
type native struct {
	// path, data and existed are the config.yaml setup edits; raw is its content as written.
	path    string
	data    []byte
	existed bool
	raw     map[string]any
	// providers, model and modelAliases are those sections as Hermes resolves them.
	providers, model, modelAliases map[string]any
	// customProviders is the legacy custom_providers list as Hermes resolves it.
	customProviders []any
}

func (n native) entry() map[string]any {
	p, _ := n.providers["aiven"].(map[string]any)
	return p
}

func (n native) rawEntry() map[string]any {
	providers, _ := n.raw["providers"].(map[string]any)
	p, _ := providers["aiven"].(map[string]any)
	return p
}

// minVersion is the earliest Hermes Agent release supported by this integration (verified for key_cmd,
// providers.aiven, config path and config get --json; pre-1.0 releases such as 0.20.0 lack key_cmd).
const minVersion = "1.0.0"

// versionBanner matches Hermes Agent's --version banner line (e.g. "Hermes Agent v1.0.7 (2026.9.24) · stable").
var versionBanner = regexp.MustCompile(
	`^Hermes Agent v(0|[1-9]\d*)\.(0|[1-9]\d*)\.(0|[1-9]\d*)(-[0-9A-Za-z.-]+)?(?:$|[\s(+·])`,
)

// checkVersion runs `hermes --version` and refuses releases older than minVersion or unreadable output.
func checkVersion(home string) error {
	out, err := Query(home, "--version")
	if err != nil {
		return fmt.Errorf("hermes --version failed: %w", err)
	}
	for line := range strings.SplitSeq(string(out), "\n") {
		line = strings.TrimSpace(strings.TrimRight(line, "\r"))
		m := versionBanner.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		major, err1 := strconv.Atoi(m[1])
		minor, err2 := strconv.Atoi(m[2])
		patch, err3 := strconv.Atoi(m[3])
		if err1 != nil || err2 != nil || err3 != nil {
			break
		}
		pre := m[4]
		if major > 1 || (major == 1 && (minor > 0 || patch > 0 || pre == "")) {
			return nil
		}
		return fmt.Errorf(
			"hermes %s.%s.%s%s is not supported; install Hermes Agent %s or newer, then retry",
			m[1],
			m[2],
			m[3],
			pre,
			minVersion,
		)
	}
	return fmt.Errorf(
		"hermes --version did not report a supported Hermes Agent version; "+
			"install Hermes Agent %s or newer, then retry",
		minVersion,
	)
}

// Inspection is one read of Hermes's version and effective configuration with the home it came from. Callers inspect
// once per run and pass the view to Setup, Ready, Recheck, Confirm and Unselected.
type Inspection struct {
	home string
	n    native
}

// Inspect asks Hermes for its config path, checks that it meets minVersion, and reads its effective configuration.
// Running config path before --version lets Hermes prepare its isolated runtime on a brand-new data root.
func Inspect(home string) (Inspection, error) {
	if home == "" {
		return Inspection{}, config.ErrNoHome
	}
	n, err := load(home)
	if err != nil {
		return Inspection{}, err
	}
	return Inspection{home: home, n: n}, nil
}

// Source returns the exact config.yaml path, raw bytes and existence read during inspection so setup binds its write
// baseline to the bytes used to plan the edit.
func (i Inspection) Source() (path string, data []byte, existed bool) {
	return i.n.path, i.n.data, i.n.existed
}

// Setup plans the providers.aiven configuration against the inspected view without querying Hermes again.
func (i Inspection) Setup(in harness.Input) (harness.Plan, error) {
	return setupFrom(i.n, i.home, in)
}

// Ready applies Ready's checks to the inspected configuration.
func (i Inspection) Ready(baseURL string) error { return ready(i.n, i.home, baseURL) }

// Recheck verifies at setup's Apply boundary that Hermes's active profile, config.yaml bytes and local/inherited
// credential stores still match the inspected view (1 config path query + local file reads).
func (i Inspection) Recheck() error { return i.checkBoundary("written") }

// Confirm verifies at launch's exec boundary that Hermes's active profile, config.yaml bytes and local/inherited
// credential stores still match the inspected view, then builds the launch plan bound to that profile.
func (i Inspection) Confirm(in harness.Input) (harness.Plan, error) {
	if err := i.checkBoundary("started"); err != nil {
		return harness.Plan{}, err
	}
	plan, err := launchPlan(i.n, in)
	if err != nil {
		return harness.Plan{}, err
	}
	// Pin HERMES_HOME for a named profile under <root>/profiles/<name> so a concurrent active_profile change cannot
	// redirect the started process; Hermes honours a non-root HERMES_HOME without changing argv.
	if root, err := hermesRoot(i.home); err == nil {
		dir := filepath.Dir(i.n.path)
		if filepath.Base(filepath.Dir(dir)) == "profiles" &&
			samePath(filepath.Dir(filepath.Dir(dir)), root) {
			plan.Env = append(plan.Env, "HERMES_HOME="+dir)
		}
	}
	return plan, nil
}

// ReplacesRoute reports whether the inspected providers.aiven entry already names a different endpoint than baseURL,
// so setup is switching gateways and must confirm the write took effect before saving state.
func (i Inspection) ReplacesRoute(baseURL string) bool {
	entry := i.n.entry()
	if len(entry) == 0 {
		return false
	}
	_, ok := agrees(entry, baseURL+"/v1", false, "api", "url", "base_url")
	return !ok
}

// VerifySwitched asks Hermes once for its resolved providers section after writing config.yaml and refuses if
// providers.aiven still resolves to another endpoint (for example because a managed layer pinned the previous URL).
func (i Inspection) VerifySwitched(baseURL string) error {
	providers, err := section(i.home, "providers")
	if err != nil {
		return fmt.Errorf("%s: %w", i.n.path, err)
	}
	entry, _ := providers["aiven"].(map[string]any)
	field, ok := agrees(entry, baseURL+"/v1", true, "api", "url", "base_url")
	if !ok {
		if field == "" {
			field = "api"
		}
		return fmt.Errorf(
			"%s: providers.aiven.%s still resolves to another endpoint after writing "+
				"(pinned by managed settings); correct the managed endpoint, then retry",
			i.n.path,
			field,
		)
	}
	return nil
}

func (i Inspection) checkBoundary(verb string) error {
	suffix := "; nothing was " + verb
	if verb == "written" {
		suffix += "; run setup again, then retry"
	}
	again, err := configPath(i.home)
	if err != nil {
		return fmt.Errorf("%w%s", err, suffix)
	}
	if again != i.n.path {
		return fmt.Errorf("%s: Hermes changed its active profile%s", again, suffix)
	}
	cur, err := fsutil.ReadFile(i.n.path)
	existed := !errors.Is(err, os.ErrNotExist)
	if err != nil && existed {
		return fmt.Errorf("%w%s", err, suffix)
	}
	if existed != i.n.existed || !bytes.Equal(cur, i.n.data) {
		return fmt.Errorf("%s: Hermes config changed since inspection%s", i.n.path, suffix)
	}
	name, _ := i.n.entry()["name"].(string)
	if err := pooled(filepath.Join(filepath.Dir(i.n.path), "auth.json"), name); err != nil {
		return err
	}
	return inheritedPool(i.n, i.home, name)
}

// Unselected reports whether the inspected settings select no provider in their model section. Hermes's classic CLI
// refuses to chat without a usable provider whatever --provider says; a key in its environment also counts, which the
// settings cannot show.
func (i Inspection) Unselected() bool {
	provider, _ := i.n.model["provider"].(string)
	return strings.TrimSpace(provider) == ""
}

// load asks Hermes where its config is, checks its version, and reads its resolved sections.
func load(home string) (native, error) {
	var n native
	path, err := configPath(home)
	if err != nil {
		return native{}, err
	}
	if err := checkVersion(home); err != nil {
		return native{}, err
	}
	n.path = path
	beforeData, _, err := harness.ReadYAML(n.path)
	if err != nil {
		return native{}, err
	}
	beforeExisted := beforeData != nil
	if n.providers, err = section(home, "providers"); err != nil {
		return native{}, fmt.Errorf("%s: %w", n.path, err)
	}
	if n.model, err = section(home, "model"); err != nil {
		return native{}, fmt.Errorf("%s: %w", n.path, err)
	}
	if aliases, present := n.model["aliases"]; present && aliases != nil {
		if _, ok := aliases.(map[string]any); !ok {
			return native{}, fmt.Errorf(
				"%s: model.aliases is not a table of model names; fix or remove it, then retry",
				n.path,
			)
		}
	}
	if n.modelAliases, err = section(home, "model_aliases"); err != nil {
		return native{}, fmt.Errorf("%s: %w", n.path, err)
	}
	if n.customProviders, err = legacySection(home); err != nil {
		return native{}, fmt.Errorf("%s: %w", n.path, err)
	}
	// Read config.yaml after the config get queries so a default file Hermes scaffolded on first use is adopted as the
	// baseline, while any concurrent modification to an already-existing file is refused.
	data, raw, err := harness.ReadYAML(n.path)
	if err != nil {
		return native{}, err
	}
	existed := data != nil
	if beforeExisted && (!existed || !bytes.Equal(beforeData, data)) {
		return native{}, fmt.Errorf(
			"%s changed while Hermes was inspected; run setup again, then retry",
			n.path,
		)
	}
	n.data, n.existed, n.raw = data, existed, raw
	return n, nil
}

// configPath is where Hermes says its effective config.yaml is.
func configPath(home string) (string, error) {
	out, err := Query(home, "config", "path")
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	path := strings.TrimSpace(lines[len(lines)-1])
	// Hermes prints progress lines before the path the first time it runs for a data directory.
	if err != nil || !filepath.IsAbs(path) {
		return "", fmt.Errorf(
			"hermes config path did not name its config file: %w",
			cmp.Or(err, errors.New("no absolute path in its output")),
		)
	}
	return path, nil
}

// section is one mapping of the configuration as Hermes resolves it. Hermes answers a model written as a plain name
// with a string, and a blank model or model_aliases with null; only model_aliases may be reported unset.
func section(home, key string) (map[string]any, error) {
	out, err := Query(home, "config", "get", key, "--json")
	var absent KeyNotSet
	if err != nil {
		if errors.As(err, &absent) && absent.Key == key && key == "model_aliases" {
			return map[string]any{}, nil
		}
		return nil, fmt.Errorf("hermes config get %s: %w", key, err)
	}
	value, ok := jsonValue(out)
	if !ok {
		return nil, fmt.Errorf("hermes config get %s did not print a JSON value", key)
	}
	switch value := value.(type) {
	case map[string]any:
		return value, nil
	case nil:
		if key == "model" || key == "model_aliases" {
			return map[string]any{}, nil
		}
	case string:
		if key == "model" {
			return map[string]any{}, nil
		}
	}
	return nil, fmt.Errorf("hermes config get %s printed an unsupported JSON %s", key, jsonKind(value))
}

// legacySection is the custom_providers list as Hermes resolves it. Only Hermes's exact not-set answer and a
// list are read; anything else, a blank section included, is a shape this reader refuses rather than guesses at.
func legacySection(home string) ([]any, error) {
	out, err := Query(home, "config", "get", "custom_providers", "--json")
	var absent KeyNotSet
	if err != nil {
		if errors.As(err, &absent) && absent.Key == "custom_providers" {
			return nil, nil
		}
		return nil, fmt.Errorf("hermes config get custom_providers: %w", err)
	}
	value, ok := jsonValue(out)
	if !ok {
		return nil, fmt.Errorf("hermes config get custom_providers did not print a JSON value")
	}
	if list, ok := value.([]any); ok {
		return list, nil
	}
	return nil, fmt.Errorf(
		"hermes config get custom_providers printed an unsupported JSON %s",
		jsonKind(value),
	)
}

// jsonValue is the value Hermes printed after any progress lines; output with no JSON value has none.
func jsonValue(out []byte) (any, bool) {
	for rest := out; len(rest) > 0; {
		var value any
		if json.Valid(rest) && json.Unmarshal(rest, &value) == nil {
			return value, true
		}
		_, after, found := bytes.Cut(rest, []byte("\n"))
		if !found {
			break
		}
		rest = after
	}
	return nil, false
}

// jsonKind names the JSON type of v, so an error never echoes what Hermes printed.
func jsonKind(v any) string {
	switch v.(type) {
	case nil:
		return "null"
	case map[string]any:
		return "object"
	case []any:
		return "array"
	case string:
		return "string"
	case bool:
		return "boolean"
	case float64:
		return "number"
	}
	return "value"
}
