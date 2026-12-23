// Copyright (c) 2026 Aiven, Helsinki, Finland. https://aiven.io/

// Package opencode prepares an OpenCode launch against the gateway.
package opencode

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/aiven-open/ai-gateway-cli/internal/config"
	"github.com/aiven-open/ai-gateway-cli/internal/creds"
	"github.com/aiven-open/ai-gateway-cli/internal/harness"
	"github.com/aiven-open/ai-gateway-cli/internal/models"
	"github.com/aiven-open/ai-gateway-cli/internal/redact"
)

type model struct {
	Name     string         `json:"name"`
	Limit    *limit         `json:"limit,omitempty"`
	Provider *modelProvider `json:"provider,omitempty"`
}

// modelProvider overrides the provider's package for one model; the model keeps the provider's
// options, so it reaches the same gateway with the same key.
type modelProvider struct {
	NPM string `json:"npm"`
}

// messagesPackage serves a model over Anthropic Messages: it posts to baseURL + "/messages", and
// OpenCode places prompt-cache breakpoints only on the protocols that lower them, which the
// openai-compatible package does not.
const messagesPackage = "@ai-sdk/anthropic"

// modelPackage is the package OpenCode must use for alias, or "" for the provider's own.
func modelPackage(alias string) string {
	if models.ModelProtocol(alias) == models.Messages {
		return messagesPackage
	}
	return ""
}

type limit struct {
	Context int `json:"context"`
	Output  int `json:"output"`
}

// fallbackOutput is the output budget OpenCode itself requests when a model's output limit is
// unknown (OUTPUT_TOKEN_FALLBACK in its session/model-request.ts).
const fallbackOutput = 32_000

// outputLimit is m's output limit, else fallbackOutput within a quarter of its window. OpenCode
// requires both limits together: without them v2 compacts against a 200k-token window and v1 not
// at all. v1 keeps the output limit free in the window and compacts once a step fills the rest,
// so a fallback near a short window would compact after every turn. It reads 0 as unset.
func outputLimit(m models.Model) int {
	if m.MaxOutput != nil {
		return *m.MaxOutput
	}
	return min(fallbackOutput, max(1, *m.Context/4))
}

// dropAiven removes the aiven provider under key, and key itself once empty.
func dropAiven(cfg map[string]any, key string) bool {
	providers, _ := cfg[key].(map[string]any)
	if _, ok := providers["aiven"]; !ok {
		return false
	}
	if delete(providers, "aiven"); len(providers) == 0 {
		delete(cfg, key)
	}
	return true
}

// aivenEntry is the aiven provider under `provider`, the key every release reads; it is nil when
// there is none. OpenCode v2 lets `providers.aiven` hide it, so a file declaring that is refused.
func aivenEntry(cfg map[string]any) (map[string]any, error) {
	v2, _ := cfg["providers"].(map[string]any)
	if _, ok := v2["aiven"]; ok {
		return nil, errors.New(
			"has an Aiven provider under providers, which OpenCode v2 uses instead of provider; rerun setup",
		)
	}
	providers, _ := cfg["provider"].(map[string]any)
	p, _ := providers["aiven"].(map[string]any)
	return p, nil
}

// APIKey makes OpenCode read the key file of the gateway at baseURL when it loads its config. Unlike the other
// harnesses' helper it has no fallback to the environment.
func APIKey(baseURL string) string { return "{file:~/" + creds.Rel(baseURL) + "}" }

// Setup merges the aiven provider into the user's global config (configPath),
// leaving the user's default model alone unless in.Default asks to replace it.
func Setup(in harness.Input) (harness.Plan, error) {
	if in.UserHome == "" {
		return harness.Plan{}, config.ErrNoHome
	}
	path, other, err := configPath(in.UserHome, in.ConfigHome)
	if err != nil {
		return harness.Plan{}, err
	}
	src, cfg, err := harness.ReadJSON(path)
	if err != nil {
		return harness.Plan{}, err
	}
	stale, err := dropProvider(other)
	if err != nil {
		return harness.Plan{}, err
	}
	providers, err := harness.Object(cfg, "provider", path)
	if err != nil {
		return harness.Plan{}, err
	}
	list := map[string]model{}
	for _, m := range in.Table {
		e := model{Name: m.DisplayName()}
		if m.Context != nil {
			e.Limit = &limit{Context: *m.Context, Output: outputLimit(m)}
		}
		if npm := modelPackage(m.Alias); npm != "" {
			e.Provider = &modelProvider{NPM: npm}
		}
		list[m.Alias] = e
	}
	providers["aiven"] = map[string]any{
		"npm": "@ai-sdk/openai-compatible", "name": "Aiven AI Gateway",
		"options": map[string]string{"baseURL": in.BaseURL + "/v1", "apiKey": APIKey(in.BaseURL)},
		"models":  list,
	}
	dropAiven(cfg, "providers")
	if _, ok := cfg["$schema"]; !ok {
		cfg["$schema"] = "https://opencode.ai/config.json"
	}
	if _, err := in.Selection.ResolveMain(in.Table); err != nil {
		return harness.Plan{}, err
	}
	if in.Default {
		cfg["model"] = ModelFor(in.Table, in.Selection)
	}
	data, err := harness.Edit(path, src, cfg)
	if err != nil {
		return harness.Plan{}, err
	}
	files := []harness.File{{Path: path, Data: data, Backup: true, Models: true, Reference: Reference}}
	if stale != nil {
		files = append(files, *stale)
	}
	return harness.Plan{Files: files}, nil
}

// dropProvider removes the aiven provider, under either key, from other, the global file OpenCode reads first, if it declares one. OpenCode
// reads both files, so an old provider there would outlive setup's changes to the one it edits.
func dropProvider(other string) (*harness.File, error) {
	if other == "" {
		return nil, nil
	}
	src, cfg, err := harness.ReadJSON(other)
	if err != nil {
		return nil, err
	}
	v1, v2 := dropAiven(cfg, "provider"), dropAiven(cfg, "providers")
	if !v1 && !v2 {
		return nil, nil
	}
	data, err := harness.Edit(other, src, cfg)
	if err != nil {
		return nil, err
	}
	return &harness.File{Path: other, Data: data, Backup: true, Reference: Reference}, nil
}

// reference is OpenCode's {env:NAME} and {file:PATH} substitution, which it expands in any string of its config.
var (
	reference = regexp.MustCompile(`^\{(?:env:[A-Za-z_][A-Za-z0-9_]*|file:[^{}\s]+)\}$`)
	keyShaped = regexp.MustCompile(redact.Token)
)

// Reference reports whether value is an OpenCode substitution, which names the variable or file holding a key.
func Reference(_, value string) bool { return reference.MatchString(value) }

// ModelFor returns the provider/model selector for sel against table, falling back to SonnetOrFirst.
func ModelFor(table []models.Model, sel harness.ModelSelection) string {
	return "aiven/" + harness.AliasFor(table, sel)
}

// AivenModelAlias parses an OpenCode "aiven/<alias>[#<variant>]" selector, returning the bare
// gateway model alias (with any "#variant" suffix removed) and ok=true when s selects the aiven
// provider.
func AivenModelAlias(s string) (alias string, ok bool) {
	rest, ok := strings.CutPrefix(s, "aiven/")
	if !ok {
		return "", false
	}
	alias, _, _ = strings.Cut(rest, "#")
	return alias, true
}

// takesValue reports OpenCode CLI flags whose next argument is a value rather than a subcommand.
func takesValue(flag string) bool {
	switch flag {
	case "-p", "--prompt", "--log-level", "--port", "--hostname", "--session", "-s",
		"--agent", "--title", "--format", "--file", "-f", "--attach", "--variant", "--dir",
		"--server", "--replay-limit":
		return true
	}
	return false
}

func isMetaFlag(arg string) bool {
	return harness.IsModelOrMetaFlag(arg) || arg == "--wizard" ||
		arg == "--completions" || strings.HasPrefix(arg, "--completions=")
}

func isPathArg(arg string) bool {
	return arg == "." || arg == ".." ||
		strings.HasPrefix(arg, "./") || strings.HasPrefix(arg, "../") ||
		strings.HasPrefix(arg, `.\`) || strings.HasPrefix(arg, `..\`) ||
		strings.HasPrefix(arg, "~/") || strings.HasPrefix(arg, `~\`) ||
		strings.ContainsAny(arg, `/\`)
}

// analyzeArgs injects -m model immediately after `run` or `mini` (where OpenCode v2 accepts
// `-m`/`--model`), unless an explicit model, provider, help, version or built-in meta flag is
// given before `--`. When `-m` is not injected, rootLaunch reports whether OpenCode will start an
// interactive root session (bare, flag-only, or directory argument) using its global config model
// rather than a meta flag or management subcommand.
func analyzeArgs(args []string, model string) (out []string, injected bool, rootLaunch bool) {
	insertAt := 0
	foundSubcommand := false
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			if !foundSubcommand {
				return args, false, false
			}
			break
		}
		if isMetaFlag(a) {
			return args, false, false
		}
		if strings.HasPrefix(a, "-") {
			if takesValue(a) && i+1 < len(args) {
				i++
			}
			continue
		}
		if !foundSubcommand {
			if a == "run" || a == "mini" {
				foundSubcommand = true
				insertAt = i + 1
				continue
			}
			if isPathArg(a) {
				continue
			}
			return args, false, false
		}
	}
	if !foundSubcommand {
		return args, false, true
	}
	out = make([]string, 0, len(args)+2)
	out = append(out, args[:insertAt]...)
	out = append(out, "-m", model)
	return append(out, args[insertAt:]...), true, false
}

// ModelArgs injects -m model immediately after `run` or `mini`, unless a model, provider, help,
// version or built-in meta flag is already given. Root interactive `opencode` accepts no model flag
// in OpenCode v2 and is returned unchanged.
func ModelArgs(args []string, model string) []string {
	out, _, _ := analyzeArgs(args, model)
	return out
}

// NativeModel returns the top-level "model" string from an opencode.json(c) document, or "".
func NativeModel(data []byte) string {
	var cfg map[string]any
	if err := json.Unmarshal(harness.Strip(data, harness.Strict), &cfg); err != nil {
		return ""
	}
	m, _ := cfg["model"].(string)
	return m
}

// Launch injects -m on `run` and `mini` when no explicit override is present, verifying that the
// configured catalogue contains the selected default alias. On interactive root launches where `-m`
// is not injected, Launch validates any configured `aiven/<alias>` native default against the
// configured catalogue or emits a stderr warning when OpenCode will use a non-Aiven or unset
// native model.
func Launch(in harness.Input) (harness.Plan, error) {
	alias := harness.AliasFor(in.Table, in.Selection)
	args, injected, rootLaunch := analyzeArgs(in.Args, "aiven/"+alias)
	if !injected && !rootLaunch {
		return harness.Plan{Argv: append([]string{"opencode"}, args...)}, nil
	}
	if in.UserHome == "" {
		return harness.Plan{}, config.ErrNoHome
	}
	path, other, err := configPath(in.UserHome, in.ConfigHome)
	if err != nil {
		return harness.Plan{}, err
	}
	cfg, err := harness.ReadObject(path)
	if err != nil {
		return harness.Plan{}, err
	}
	p, err := aivenEntry(cfg)
	if err != nil {
		return harness.Plan{}, fmt.Errorf("%s %w", path, err)
	}
	list, _ := p["models"].(map[string]any)
	if injected {
		if list[alias] == nil {
			return harness.Plan{}, errors.New(
				"selected default is absent from the configured catalogue; refresh with setup",
			)
		}
		return harness.Plan{Argv: append([]string{"opencode"}, args...)}, nil
	}
	native, _ := cfg["model"].(string)
	nativeFile := filepath.Base(path)
	if native == "" && other != "" {
		otherCfg, err := harness.ReadObject(other)
		if err != nil {
			return harness.Plan{}, err
		}
		if m, _ := otherCfg["model"].(string); m != "" {
			native, nativeFile = m, filepath.Base(other)
		}
	}
	var warnings []string
	if nativeAlias, ok := AivenModelAlias(native); ok {
		if nativeAlias == "" || list[nativeAlias] == nil {
			return harness.Plan{}, errors.New(
				"selected default is absent from the configured catalogue; refresh with setup",
			)
		}
	} else {
		cmd := cmp.Or(in.Command, "aiven-ai-gateway")
		if native != "" {
			shown := keyShaped.ReplaceAllString(native, "<redacted>")
			warnings = append(warnings, fmt.Sprintf(
				"note: interactive opencode uses your global %s model (%s); "+
					"run '%s opencode run <message>' or set Aiven as default in setup to use aiven/%s",
				nativeFile, shown, cmd, alias,
			))
		} else {
			warnings = append(warnings, fmt.Sprintf(
				"note: interactive opencode uses its own configured model rather than -m aiven/%s; "+
					"run '%s opencode run <message>' or set Aiven as default in setup",
				alias, cmd,
			))
		}
	}
	return harness.Plan{
		Argv:     append([]string{"opencode"}, args...),
		Warnings: warnings,
	}, nil
}

// Ready checks the file reference and protocol of the existing provider and of each model in it. It never needs the key in the environment,
// since it accepts only the {file:} reference.
func Ready(home, configHome, baseURL string) (bool, error) {
	// An empty home would make the path relative, naming a file in the working directory.
	if home == "" {
		return false, config.ErrNoHome
	}
	path, other, err := configPath(home, configHome)
	if err != nil {
		return false, err
	}
	// OpenCode reads both files, so providers.aiven in the other one hides the entry checked below.
	if other != "" {
		otherCfg, err := harness.ReadObject(other)
		if err != nil {
			return false, err
		}
		if _, err := aivenEntry(otherCfg); err != nil {
			return false, fmt.Errorf("%s %w", other, err)
		}
	}
	cfg, err := harness.ReadObject(path)
	if err != nil {
		return false, err
	}
	p, err := aivenEntry(cfg)
	if err != nil {
		return false, fmt.Errorf("%s %w", path, err)
	}
	options, _ := p["options"].(map[string]any)
	list, _ := p["models"].(map[string]any)
	if p["npm"] != "@ai-sdk/openai-compatible" || options["baseURL"] != baseURL+"/v1" ||
		options["apiKey"] != APIKey(baseURL) || len(list) == 0 {
		return false, fmt.Errorf("%s has no compatible Aiven provider", path)
	}
	for alias, entry := range list {
		m, _ := entry.(map[string]any)
		override, _ := m["provider"].(map[string]any)
		npm, _ := override["npm"].(string)
		if npm != modelPackage(alias) {
			return false, fmt.Errorf("%s has incompatible Aiven model wiring", path)
		}
	}
	return false, nil
}

// configPath is the global config file OpenCode gives the last word, under XDG_CONFIG_HOME as OpenCode roots it: it
// reads opencode.json, then opencode.jsonc over it, and edits the last of the two that is a file. The second result
// is opencode.json when both are. Like OpenCode, it skips a directory or other special file; unlike it, it keeps a symlink
// for every configuration read to refuse.
func configPath(home, configHome string) (string, string, error) {
	root := filepath.Join(home, ".config")
	if configHome != "" {
		// OpenCode would resolve a relative one against the directory each session starts in.
		if !filepath.IsAbs(configHome) {
			return "", "", errors.New(
				"XDG_CONFIG_HOME is not an absolute path, so OpenCode reads its config relative " +
					"to where it starts; set it to an absolute path or unset it, then retry",
			)
		}
		root = configHome
	}
	dir := filepath.Join(root, "opencode")
	var files []string
	for _, name := range []string{"opencode.json", "opencode.jsonc"} {
		file := filepath.Join(dir, name)
		if info, err := os.Lstat(file); err == nil {
			if info.Mode()&os.ModeSymlink != 0 || info.Mode().IsRegular() {
				files = append(files, file)
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return "", "", fmt.Errorf("inspect %s: %w", file, err)
		}
	}
	switch len(files) {
	case 0:
		return filepath.Join(dir, "opencode.json"), "", nil
	case 1:
		return files[0], "", nil
	}
	return files[1], files[0], nil
}
