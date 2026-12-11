// Copyright (c) 2026 Aiven, Helsinki, Finland. https://aiven.io/

// Package hermes prepares a Hermes Agent launch against the gateway.
package hermes

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/goccy/go-yaml"

	"github.com/aiven-open/ai-gateway-cli/internal/config"
	"github.com/aiven-open/ai-gateway-cli/internal/creds"
	"github.com/aiven-open/ai-gateway-cli/internal/harness"
	"github.com/aiven-open/ai-gateway-cli/internal/models"
)

// Provider is how Hermes names the providers.aiven entry in --provider and model.provider.
const Provider = "custom:aiven"

// transport is the one wire a Hermes provider entry speaks; the gateway serves every model over Chat Completions.
const transport = "chat_completions"

// APIKey makes Hermes run the key helper of the gateway at baseURL: it runs key_cmd through the shell and sends what
// the command prints.
func APIKey(baseURL string) string { return creds.CommandLine(baseURL, runtime.GOOS) }

// ModelFor returns the -m value for sel against table, falling back to SonnetOrFirst.
func ModelFor(table []models.Model, sel harness.ModelSelection) string {
	return harness.AliasFor(table, sel)
}

// configPath is the config.yaml Hermes reads without HERMES_HOME.
// ponytail: on Windows this assumes LOCALAPPDATA is the profile's AppData\Local; pass the variable in harness.Input if
// relocated profiles turn up.
func configPath(home string) string {
	if runtime.GOOS == "windows" {
		return filepath.Join(home, "AppData", "Local", "hermes", "config.yaml")
	}
	return filepath.Join(home, ".hermes", "config.yaml")
}

// managedConfig is the system configuration Hermes merges over the user's; a test points it elsewhere.
var managedConfig = "/etc/hermes/config.yaml"

// names reports whether Hermes would resolve --provider custom:aiven to an entry with this key or display name.
func names(value any) bool {
	s, _ := value.(string)
	s = strings.ReplaceAll(strings.ToLower(strings.TrimSpace(s)), " ", "-")
	return s == "aiven" || s == Provider
}

// conflict names what would make Hermes use something other than providers.aiven of the config.yaml at path with
// the key helper. Setup and launch both refuse it: neither can tell which endpoint or key Hermes would then use.
func conflict(path string, cfg map[string]any) error {
	dir := filepath.Dir(path)
	if name, err := os.ReadFile(filepath.Join(dir, "active_profile")); err == nil {
		if profile := strings.TrimSpace(
			strings.TrimPrefix(string(name), "\ufeff"),
		); profile != "" &&
			profile != "default" {
			return fmt.Errorf(
				"the Hermes profile %s is active, so hermes would not read %s; "+
					"run hermes profile use default, or configure that profile by hand",
				profile,
				path,
			)
		}
	}
	if _, err := os.Stat(managedConfig); runtime.GOOS != "windows" && err == nil {
		return fmt.Errorf("%s overrides %s; configure Hermes by hand", managedConfig, path)
	}
	providers, _ := cfg["providers"].(map[string]any)
	for key, entry := range providers {
		e, _ := entry.(map[string]any)
		// Hermes skips a disabled entry before it compares names, and expands environment references in them.
		name, _ := e["name"].(string)
		if key != "aiven" && !disabled(e) &&
			(names(key) || names(name) || strings.Contains(key+name, "$")) {
			return fmt.Errorf(
				"%s: providers.%s also answers to %s; rename or remove it, then retry",
				path,
				key,
				Provider,
			)
		}
	}
	legacy, _ := cfg["custom_providers"].([]any)
	for _, entry := range legacy {
		if e, _ := entry.(map[string]any); names(e["name"]) {
			return fmt.Errorf(
				"%s: a custom_providers entry also answers to %s; rename or remove it, then retry",
				path,
				Provider,
			)
		}
	}
	model, _ := cfg["model"].(map[string]any)
	// Hermes expands environment references before it reads the value, so one could name the Codex runtime too.
	if mode, _ := model["openai_runtime"].(string); strings.EqualFold(
		strings.TrimSpace(mode),
		"codex_app_server",
	) ||
		strings.Contains(mode, "$") {
		return fmt.Errorf(
			"%s: model.openai_runtime sends custom providers through Codex; remove it, then retry",
			path,
		)
	}
	for _, at := range []struct {
		name    string
		headers any
	}{
		{"model.default_headers", model["default_headers"]},
		{"model.extra_headers", model["extra_headers"]},
		{"providers.aiven.extra_headers", entry(cfg)["extra_headers"]},
	} {
		headers, _ := at.headers.(map[string]any)
		for header := range headers {
			if h := strings.ToLower(
				strings.TrimSpace(header),
			); h == "authorization" ||
				strings.HasSuffix(h, "api-key") {
				return fmt.Errorf(
					"%s: %s sends its own %s header in place of the gateway key; remove it, then retry",
					path,
					at.name,
					header,
				)
			}
		}
	}
	name, _ := entry(cfg)["name"].(string)
	return pooled(filepath.Join(dir, "auth.json"), name)
}

// disabled is Hermes's reading of enabled: false, as a boolean or as quoted text.
func disabled(entry map[string]any) bool {
	return strings.EqualFold(strings.TrimSpace(fmt.Sprint(entry["enabled"])), "false")
}

// pooled refuses a credential stored with hermes auth add for the aiven provider, under its key or the display name
// it has or setup gives it: Hermes sends it before key_cmd.
func pooled(path, name string) error {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	var store struct {
		Pool map[string][]any `json:"credential_pool"`
	}
	if err != nil || json.Unmarshal(data, &store) != nil {
		return fmt.Errorf(
			"%s cannot be read, so the key Hermes would send is unknown; fix or move it, then retry",
			path,
		)
	}
	for key, rows := range store.Pool {
		key = strings.ToLower(strings.TrimSpace(key))
		if len(rows) > 0 &&
			slices.Contains(
				[]string{"aiven", Provider, "custom:" + slug(displayName), "custom:" + slug(name)},
				key,
			) {
			return fmt.Errorf(
				"%s holds a stored credential for %s, which Hermes would send in place of "+
					"the gateway key; remove it with hermes auth remove, then retry",
				path,
				key,
			)
		}
	}
	return nil
}

// displayName is the name setup gives the provider entry.
const displayName = "Aiven AI Gateway"

func slug(name string) string {
	return strings.ReplaceAll(strings.ToLower(strings.TrimSpace(name)), " ", "-")
}

// aliased reports whether the config resolves -m model to another model through a model alias.
func aliased(cfg map[string]any, model string) bool {
	model = strings.ToLower(model)
	tables := []any{cfg["model_aliases"]}
	if section, ok := cfg["model"].(map[string]any); ok {
		tables = append(tables, section["aliases"])
	}
	for _, table := range tables {
		entries, _ := table.(map[string]any)
		for name := range entries {
			if strings.ToLower(strings.TrimSpace(name)) == model {
				return true
			}
		}
	}
	return false
}

// Setup merges the aiven provider into the user's config.yaml, leaving the user's model alone unless in.Default asks
// to replace it. The provider reads the gateway's key file.
func Setup(in harness.Input) (harness.Plan, error) {
	if in.UserHome == "" {
		return harness.Plan{}, config.ErrNoHome
	}
	path := configPath(in.UserHome)
	data, cfg, err := harness.ReadYAML(path)
	if err != nil {
		return harness.Plan{}, err
	}
	if err := conflict(path, cfg); err != nil {
		return harness.Plan{}, err
	}
	if _, err := in.Selection.ResolveMain(in.Table); err != nil {
		return harness.Plan{}, err
	}
	chosen := ModelFor(in.Table, in.Selection)
	list := map[string]any{}
	for _, m := range in.Table {
		// The provider entry has one transport, Chat Completions, which these models are not served on.
		if m.IsNonChat() {
			continue
		}
		entry := map[string]any{}
		if m.Context != nil {
			entry["context_length"] = *m.Context
		}
		list[m.Alias] = entry
	}
	type edit struct {
		parent, key string
		value       any
	}
	edits := []edit{
		{
			"providers",
			"aiven",
			map[string]any{
				"name":      displayName,
				"api":       in.BaseURL + "/v1",
				"transport": transport,
				"key_cmd":   APIKey(in.BaseURL),
				"models":    list,
			},
		},
	}
	// The launcher passes the chosen model to -m even when the native default stays as it was.
	if aliased(cfg, chosen) {
		return harness.Plan{}, fmt.Errorf(
			"%s: a model alias named %s would replace the gateway model; rename it, then retry",
			path,
			chosen,
		)
	}
	if in.Default {
		edits = append(edits, edit{"model", "provider", Provider}, edit{"model", "default", chosen})
		// Hermes prefers model.context_length to the provider's own, so the previous model's limit must not stay.
		if model, _ := cfg["model"].(map[string]any); model["context_length"] != nil {
			known, _ := list[chosen].(map[string]any)
			limit := known["context_length"]
			// The first plan is made before the key has listed any model; the limit is settled once the table is known.
			if limit == nil && len(in.Table) > 0 {
				return harness.Plan{}, fmt.Errorf(
					"%s: model.context_length is the previous model's limit; remove it, then retry",
					path,
				)
			}
			if limit != nil {
				edits = append(edits, edit{"model", "context_length", limit})
			}
		}
	}
	for _, e := range edits {
		if data, err = harness.MergeYAML(path, data, e.parent, e.key, e.value); err != nil {
			return harness.Plan{}, err
		}
	}
	return harness.Plan{
		Files: []harness.File{{Path: path, Data: data, Backup: true, Models: true}},
	}, nil
}

// Unselected reports whether the config.yaml under home selects no provider in its model section. Hermes's classic
// CLI refuses to chat without a usable provider whatever --provider says; a key in its environment also counts,
// which the file cannot show.
func Unselected(home string) bool {
	_, cfg, err := harness.ReadYAML(configPath(home))
	if err != nil {
		return false
	}
	model, _ := cfg["model"].(map[string]any)
	provider, _ := model["provider"].(string)
	return strings.TrimSpace(provider) == ""
}

// Retained is the model a config that already starts on the aiven provider keeps as its default, or "".
func Retained(data []byte) string {
	var cfg struct {
		Model struct {
			Provider any `yaml:"provider"`
			Default  any `yaml:"default"`
		} `yaml:"model"`
	}
	if yaml.Unmarshal(data, &cfg) != nil || !names(cfg.Model.Provider) {
		return ""
	}
	model, _ := cfg.Model.Default.(string)
	return model
}

// Launch selects the aiven provider and the gateway default model when there are no native args, and passes native
// args unchanged.
func Launch(in harness.Input) (harness.Plan, error) {
	args := in.Args
	if len(args) == 0 {
		if in.UserHome == "" {
			return harness.Plan{}, config.ErrNoHome
		}
		path := configPath(in.UserHome)
		_, cfg, err := harness.ReadYAML(path)
		if err != nil {
			return harness.Plan{}, err
		}
		model := ModelFor(in.Table, in.Selection)
		if list, _ := entry(cfg)["models"].(map[string]any); list[model] == nil {
			return harness.Plan{}, errors.New(
				"selected default is absent from the configured catalogue; refresh with setup",
			)
		}
		if aliased(cfg, model) {
			return harness.Plan{}, fmt.Errorf(
				"%s: a model alias named %s would replace the gateway model; "+
					"rename it, or pass hermes arguments yourself",
				path,
				model,
			)
		}
		args = []string{"--provider", Provider, "-m", model}
	}
	return harness.Plan{Argv: append([]string{"hermes"}, args...)}, nil
}

func entry(cfg map[string]any) map[string]any {
	providers, _ := cfg["providers"].(map[string]any)
	p, _ := providers["aiven"].(map[string]any)
	return p
}

// Ready checks existing wiring. It never asks for the key in the environment: Hermes's own .env overrides it.
func Ready(home, baseURL string) (bool, error) {
	// An empty home would make the path relative, naming a file in the working directory.
	if home == "" {
		return false, config.ErrNoHome
	}
	path := configPath(home)
	_, cfg, err := harness.ReadYAML(path)
	if err != nil {
		return false, err
	}
	p := entry(cfg)
	// Hermes picks among api, url and base_url, and among api_mode and transport, in its own order, so every one
	// that is set has to agree.
	agree := func(want string, required bool, fields ...string) bool {
		set := false
		for _, name := range fields {
			if p[name] != nil {
				if p[name] != want {
					return false
				}
				set = true
			}
		}
		return set || !required
	}
	if !agree(baseURL+"/v1", true, "api", "url", "base_url") ||
		!agree(transport, false, "transport", "api_mode") ||
		p["key_cmd"] != APIKey(baseURL) || disabled(p) ||
		// Hermes stores an inline or environment key in its credential pool, which it reads before key_cmd.
		p["api_key"] != nil || p["key_env"] != nil || p["api_key_env"] != nil ||
		len(listed(p)) == 0 {
		return false, fmt.Errorf("%s has no compatible Aiven provider", path)
	}
	return false, conflict(path, cfg)
}

func listed(p map[string]any) map[string]any {
	list, _ := p["models"].(map[string]any)
	return list
}
