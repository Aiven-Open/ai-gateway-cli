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
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/aiven-open/ai-gateway-cli/internal/config"
	"github.com/aiven-open/ai-gateway-cli/internal/creds"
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
		strings.TrimRight(stderr.String(), "\r\n") == "Config key not set: "+key {
		var exit *exec.ExitError
		if errors.As(err, &exit) && exit.ExitCode() == 1 {
			return nil, KeyNotSet{Key: key}
		}
	}
	return stdout.b, err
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
	// path and data are the config.yaml setup edits; raw is its content as written.
	path string
	data []byte
	raw  map[string]any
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

// Inspection is one fresh read of Hermes's effective configuration with the home it came from. A decision keeps the
// view it reviewed and inspects again at its boundary; nothing is shared between decisions.
type Inspection struct {
	home string
	n    native
}

// Inspect asks Hermes for its current effective configuration.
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

// Ready applies Ready's checks to the inspected configuration.
func (i Inspection) Ready(baseURL string) error { return ready(i.n, i.home, baseURL) }

// Recheck inspects home again at setup's write boundary. The fresh view must match the reviewed one in path, file
// bytes and resolved sections, and must still pass conflict; otherwise the approved plan names another target.
func (i Inspection) Recheck(baseURL string) error {
	fresh, err := confirm(i.home)
	if err != nil {
		return fmt.Errorf("%w; nothing was written; run setup again, then retry", err)
	}
	if !reflect.DeepEqual(fresh.n, i.n) {
		return fmt.Errorf(
			"%s: Hermes changed its active profile, file or resolved settings while setup was "+
				"reviewing them; nothing was written; run setup again, then retry",
			fresh.n.path,
		)
	}
	return conflict(fresh.n, i.home, baseURL)
}

// Confirm inspects home again at launch's exec boundary: the fresh view must still be the one Ready checked and must
// still be ready, and the launch plan is prepared from it, so exec runs exactly what was checked.
func (i Inspection) Confirm(baseURL string, in harness.Input) (harness.Plan, error) {
	fresh, err := confirm(i.home)
	if err != nil {
		return harness.Plan{}, fmt.Errorf("%w; nothing was started; run setup again, then retry", err)
	}
	if !reflect.DeepEqual(fresh.n, i.n) {
		return harness.Plan{}, fmt.Errorf(
			"%s: Hermes changed its active profile, file or resolved settings while launch was "+
				"preparing; nothing was started; run setup again, then retry",
			fresh.n.path,
		)
	}
	if err := ready(fresh.n, i.home, baseURL); err != nil {
		return harness.Plan{}, err
	}
	return launchPlan(fresh.n, in)
}

// confirm reads the effective configuration once and confirms the path again after its section reads, so a profile
// switched while Hermes answers cannot mix two configurations.
func confirm(home string) (Inspection, error) {
	inspected, err := Inspect(home)
	if err != nil {
		return Inspection{}, err
	}
	again, err := configPath(home)
	if err != nil {
		return Inspection{}, err
	}
	if again != inspected.n.path {
		return Inspection{}, fmt.Errorf(
			"%s: Hermes changed its active profile while its settings were read; "+
				"run setup again, then retry",
			inspected.n.path,
		)
	}
	return inspected, nil
}

// load asks Hermes where its config is and what it resolves there. Every call is a fresh inspection: a caller that
// needs the same view twice inspects again at its boundary instead of reusing an earlier answer.
func load(home string) (native, error) {
	var n native
	path, err := configPath(home)
	if err != nil {
		return native{}, err
	}
	n.path = path
	data, raw, err := harness.ReadYAML(n.path)
	if err != nil {
		return native{}, err
	}
	n.data, n.raw = data, raw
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
