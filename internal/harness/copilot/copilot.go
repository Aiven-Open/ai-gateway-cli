// Copyright (c) 2026 Aiven, Helsinki, Finland. https://aiven.io/

// Package copilot prepares a GitHub Copilot CLI launch against the gateway.
package copilot

import (
	"errors"
	"fmt"
	"path/filepath"
	"runtime"

	"github.com/aiven-open/ai-gateway-cli/internal/config"
	"github.com/aiven-open/ai-gateway-cli/internal/creds"
	"github.com/aiven-open/ai-gateway-cli/internal/harness"
	"github.com/aiven-open/ai-gateway-cli/internal/models"
)

const providerName = "aiven"

// APIKey is the apiKeyCommand Copilot runs before each request to read the gateway's key file.
func APIKey(baseURL string) string { return creds.CommandLine(baseURL, runtime.GOOS) }

// ModelFor returns the --model value for sel against table, falling back to SonnetOrFirst.
func ModelFor(table []models.Model, sel harness.ModelSelection) string {
	return providerName + "/" + harness.AliasFor(table, sel)
}

func providersPath(home string) string { return filepath.Join(home, ".copilot", "providers.json") }
func settingsPath(home string) string  { return filepath.Join(home, ".copilot", "settings.json") }

// Setup merges the aiven provider and the granted model catalogue into ~/.copilot/providers.json.
// It leaves the native default model alone unless in.Default asks to replace it.
func Setup(in harness.Input) (harness.Plan, error) {
	if in.UserHome == "" {
		return harness.Plan{}, config.ErrNoHome
	}
	path := providersPath(in.UserHome)
	src, cfg, err := harness.ReadJSON(path)
	if err != nil {
		return harness.Plan{}, err
	}
	if _, err := in.Selection.ResolveMain(in.Table); err != nil {
		return harness.Plan{}, err
	}
	if err := wireProvider(cfg, path, in.BaseURL); err != nil {
		return harness.Plan{}, err
	}
	if err := wireModels(cfg, path, in.Table); err != nil {
		return harness.Plan{}, err
	}
	providersData, err := harness.Edit(path, harness.Strip(src, harness.Strict), cfg)
	if err != nil {
		return harness.Plan{}, err
	}
	// Copilot reads providers.json as plain JSON; its model list is the generated catalogue.
	files := []harness.File{{
		Path: path, Data: providersData, Backup: true, Models: true,
		Reference: func(_, value string) bool { return value == APIKey(in.BaseURL) },
	}}
	if in.Default {
		nativePath := settingsPath(in.UserHome)
		settingsSrc, settings, err := harness.ReadJSON(nativePath)
		if err != nil {
			return harness.Plan{}, err
		}
		settings["model"] = ModelFor(in.Table, in.Selection)
		data, err := harness.Edit(nativePath, harness.Strip(settingsSrc, harness.Strict), settings)
		if err != nil {
			return harness.Plan{}, err
		}
		files = append(files, harness.File{Path: nativePath, Data: data, Backup: true})
	}
	return harness.Plan{Files: files}, nil
}

// wireProvider puts the launcher's provider into providers, keeping the user's other providers.
func wireProvider(cfg map[string]any, path, baseURL string) error {
	list, err := objectList(cfg, "providers", path)
	if err != nil {
		return err
	}
	provider := map[string]any{
		"name":          providerName,
		"type":          "openai",
		"baseUrl":       baseURL + "/v1",
		"apiKeyCommand": APIKey(baseURL),
	}
	for i, entry := range list {
		m, ok := entry.(map[string]any)
		if !ok {
			return fmt.Errorf("%s: %q entry %d is not a JSON object; fix or move it, then retry",
				path, "providers", i)
		}
		if m["name"] == providerName {
			list[i] = provider
			cfg["providers"] = list
			return nil
		}
	}
	cfg["providers"] = append(list, provider)
	return nil
}

// wireModels replaces the aiven catalogue, keeping the user's other provider models and their order.
func wireModels(cfg map[string]any, path string, table []models.Model) error {
	list, err := objectList(cfg, "models", path)
	if err != nil {
		return err
	}
	kept := make([]any, 0, len(list)+len(table))
	for i, entry := range list {
		m, ok := entry.(map[string]any)
		if !ok {
			return fmt.Errorf("%s: %q entry %d is not a JSON object; fix or move it, then retry",
				path, "models", i)
		}
		if m["provider"] != providerName {
			kept = append(kept, entry)
		}
	}
	for _, m := range models.Sorted(table) {
		entry := map[string]any{
			"id":       m.Alias,
			"provider": providerName,
			"name":     m.DisplayName(),
		}
		if m.Context != nil {
			entry["maxPromptTokens"] = *m.Context
		}
		if m.MaxOutput != nil {
			entry["maxOutputTokens"] = *m.MaxOutput
		}
		kept = append(kept, entry)
	}
	cfg["models"] = kept
	return nil
}

func objectList(cfg map[string]any, key, path string) ([]any, error) {
	value, exists := cfg[key]
	if !exists || value == nil {
		return []any{}, nil
	}
	list, ok := value.([]any)
	if !ok {
		return nil, fmt.Errorf("%s: %q is not a JSON array; fix or move it, then retry", path, key)
	}
	return list, nil
}

var managementCommands = []string{
	"app", "login", "help", "init", "config", "update", "version", "workflow",
	"sessions", "memories", "plugin", "mcp", "skill", "instruction", "lsp", "sandbox",
	"completion",
}

// ModelArgs prepends --model unless args already choose one or start a management command, which would not accept it.
func ModelArgs(args []string, model string) []string {
	return harness.ModelArgsExcept(args, model, "--model", managementCommands)
}

// Launch selects the configured (or persisted setup) default model when there are no native args, and passes native
// args unchanged.
func Launch(in harness.Input) (harness.Plan, error) {
	alias := harness.AliasFor(in.Table, in.Selection)
	args := ModelArgs(in.Args, ModelFor(in.Table, in.Selection))
	if len(args) != len(in.Args) {
		if in.UserHome == "" {
			return harness.Plan{}, config.ErrNoHome
		}
		cfg, err := harness.ReadObject(providersPath(in.UserHome))
		if err != nil {
			return harness.Plan{}, err
		}
		list, _ := cfg["models"].([]any)
		found := false
		for _, entry := range list {
			m, _ := entry.(map[string]any)
			found = found || m["provider"] == providerName && m["id"] == alias
		}
		if !found {
			return harness.Plan{}, errors.New(
				"selected default is absent from the configured catalogue; refresh with setup",
			)
		}
	}
	return harness.Plan{Argv: append([]string{"copilot"}, args...)}, nil
}

// Ready checks the provider and model wiring setup writes. The key stays in its file and is read by apiKeyCommand.
func Ready(home, baseURL string) (bool, error) {
	if home == "" {
		return false, config.ErrNoHome
	}
	path := providersPath(home)
	cfg, err := harness.ReadObject(path)
	if err != nil {
		return false, err
	}
	providers, _ := cfg["providers"].([]any)
	var provider map[string]any
	for _, entry := range providers {
		m, _ := entry.(map[string]any)
		if m["name"] == providerName {
			provider = m
			break
		}
	}
	kind, hasKind := provider["type"]
	if provider == nil || hasKind && kind != "openai" ||
		provider["baseUrl"] != baseURL+"/v1" ||
		provider["apiKeyCommand"] != APIKey(baseURL) {
		return false, fmt.Errorf("%s has no compatible Aiven provider", path)
	}
	list, _ := cfg["models"].([]any)
	count := 0
	for _, entry := range list {
		m, _ := entry.(map[string]any)
		if m["provider"] != providerName {
			continue
		}
		if id, _ := m["id"].(string); id == "" {
			return false, fmt.Errorf("%s has incompatible Aiven model wiring", path)
		}
		count++
	}
	if count == 0 {
		return false, fmt.Errorf("%s has no compatible Aiven models", path)
	}
	return false, nil
}
