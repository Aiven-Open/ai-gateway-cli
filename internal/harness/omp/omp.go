// Copyright (c) 2026 Aiven, Helsinki, Finland. https://aiven.io/

// Package omp prepares the ordinary OMP coding harness against the gateway.
package omp

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"

	"github.com/aiven-open/ai-gateway-cli/internal/config"
	"github.com/aiven-open/ai-gateway-cli/internal/creds"
	"github.com/aiven-open/ai-gateway-cli/internal/gateway"
	"github.com/aiven-open/ai-gateway-cli/internal/harness"
	"github.com/aiven-open/ai-gateway-cli/internal/models"
)

// APIKey makes OMP run the key helper of the gateway at baseURL: OMP runs a value starting with ! through /bin/sh,
// or on Windows its embedded bash-like shell, and caches its output until a 401.
func APIKey(baseURL string) string { return "!" + creds.CommandLine(baseURL, runtime.GOOS) }

// apiKey is the provider's apiKey for the gateway at baseURL: with signIn, its token command, which OMP runs the same
// way as the key helper and runs again after a 401, and without one APIKey.
func apiKey(baseURL string, signIn *harness.IdP) (string, error) {
	if signIn == nil {
		return APIKey(baseURL), nil
	}
	line, err := signIn.CommandLine(runtime.GOOS)
	return "!" + line, err
}

// ModelFor returns the --model value for sel against table, falling back to SonnetOrFirst.
func ModelFor(table []models.Model, sel harness.ModelSelection) string {
	return "aiven/" + harness.AliasFor(table, sel)
}

// Setup updates the YAML OMP reads; only an explicit default choice changes modelRoles.
func Setup(in harness.Input) (harness.Plan, error) {
	if in.UserHome == "" {
		return harness.Plan{}, config.ErrNoHome
	}
	dir := filepath.Join(in.UserHome, ".omp", "agent")
	modelPath, err := nativePath(dir, "models")
	if err != nil {
		return harness.Plan{}, err
	}
	configPath, err := nativePath(dir, "config")
	if err != nil {
		return harness.Plan{}, err
	}
	for _, legacy := range []struct{ path, native string }{
		{filepath.Join(dir, "models.json"), modelPath},
		{filepath.Join(dir, "settings.json"), configPath},
	} {
		if _, err := os.Stat(legacy.native); errors.Is(err, os.ErrNotExist) {
			if _, err := os.Lstat(legacy.path); err == nil {
				return harness.Plan{}, fmt.Errorf("%s awaits native OMP migration; run omp once, then "+
					"rerun setup. If migration fails, fix the legacy file first", legacy.path)
			} else if !errors.Is(err, os.ErrNotExist) {
				return harness.Plan{}, fmt.Errorf("inspect %s: %w", legacy.path, err)
			}
		}
	}
	if _, _, err := harness.ReadYAML(configPath); err != nil {
		return harness.Plan{}, err
	}
	var list []map[string]any
	for _, m := range models.Sorted(in.Table) {
		protocol := models.ModelProtocol(m.Alias)
		entry := map[string]any{
			"id": m.Alias, "name": m.DisplayName(), "api": string(protocol),
			"baseUrl": protocol.BaseURL(in.BaseURL),
		}
		if m.Context != nil {
			entry["contextWindow"] = *m.Context
		}
		if m.MaxOutput != nil {
			entry["maxTokens"] = *m.MaxOutput
		}
		if m.Priced() {
			entry["cost"] = map[string]any{
				"input": *m.InUSD1M, "output": *m.OutUSD1M,
				"cacheRead": deref(m.CacheReadUSD1M), "cacheWrite": deref(m.CacheWriteUSD1M),
			}
		}
		list = append(list, entry)
	}
	src, _, err := harness.ReadYAML(modelPath)
	if err != nil {
		return harness.Plan{}, err
	}
	key, err := apiKey(in.BaseURL, in.IdP)
	if err != nil {
		return harness.Plan{}, err
	}
	// The provider is replaced whole, so a selector from an earlier setup goes with it.
	provider := map[string]any{
		"baseUrl": in.BaseURL + "/v1",
		"apiKey":  key,
		"auth":    "apiKey",
		"models":  list,
	}
	if in.IdP != nil && in.IdP.ProjectID != "" {
		provider["headers"] = map[string]any{gateway.ProjectHeader: in.IdP.ProjectID}
	}
	data, err := harness.MergeYAML(modelPath, src, "providers", "aiven", provider)
	if err != nil {
		return harness.Plan{}, err
	}
	if _, err := in.Selection.ResolveMain(in.Table); err != nil {
		return harness.Plan{}, err
	}
	files := []harness.File{{Path: modelPath, Data: data, Backup: true, Models: true}}
	if in.IdP != nil {
		files[0].Reference = harness.CommandReference(key)
	}
	if in.Default {
		src, _, err := harness.ReadYAML(configPath)
		if err != nil {
			return harness.Plan{}, err
		}
		data, err = harness.MergeYAML(
			configPath,
			src,
			"modelRoles",
			"default",
			ModelFor(in.Table, in.Selection),
		)
		if err != nil {
			return harness.Plan{}, err
		}
		files = append(files, harness.File{Path: configPath, Data: data, Backup: true})
	}
	return harness.Plan{Files: files, UsesIdP: in.IdP != nil}, nil
}

func deref(f *float64) float64 {
	if f == nil {
		return 0
	}
	return *f
}

// Launch selects the configured (or persisted setup) default model when there are no native args, and passes native
// args unchanged.
func Launch(in harness.Input) (harness.Plan, error) {
	alias := harness.AliasFor(in.Table, in.Selection)
	args := harness.ModelArgs(in.Args, "aiven/"+alias, "--model")
	if len(args) != len(in.Args) {
		if in.UserHome == "" {
			return harness.Plan{}, config.ErrNoHome
		}
		p, err := provider(in.UserHome)
		if err != nil {
			return harness.Plan{}, err
		}
		list, _ := p["models"].([]any)
		found := false
		for _, entry := range list {
			m, _ := entry.(map[string]any)
			found = found || m["id"] == alias
		}
		if !found {
			return harness.Plan{}, errors.New(
				"selected default is absent from the configured catalogue; refresh with setup",
			)
		}
	}
	return harness.Plan{Argv: append([]string{"omp"}, args...), UsesIdP: in.IdP != nil}, nil
}

func provider(home string) (map[string]any, error) {
	path, err := nativePath(filepath.Join(home, ".omp", "agent"), "models")
	if err != nil {
		return nil, err
	}
	_, cfg, err := harness.ReadYAML(path)
	if err != nil {
		return nil, err
	}
	providers, _ := cfg["providers"].(map[string]any)
	p, _ := providers["aiven"].(map[string]any)
	return p, nil
}

// Ready validates native-consumed wiring without interpreting project or scope overrides. With signIn the provider
// must run its token command and select its project, since OMP reads both from the file.
func Ready(home, baseURL string, signIn *harness.IdP) (bool, error) {
	// An empty home would make the paths relative, naming files in the working directory.
	if home == "" {
		return false, config.ErrNoHome
	}
	configPath, err := nativePath(filepath.Join(home, ".omp", "agent"), "config")
	if err != nil {
		return false, err
	}
	if _, _, err := harness.ReadYAML(configPath); err != nil {
		return false, err
	}
	p, err := provider(home)
	if err != nil {
		return false, err
	}
	list, _ := p["models"].([]any)
	key, err := apiKey(baseURL, signIn)
	if err != nil {
		return false, err
	}
	envKey := signIn == nil && p["apiKey"] == creds.EnvVar
	if p["apiKey"] != key && !envKey || p["auth"] != "apiKey" || len(list) == 0 {
		return false, errors.New("normal OMP models YAML has no compatible Aiven provider")
	}
	for _, entry := range list {
		m, _ := entry.(map[string]any)
		id, _ := m["id"].(string)
		protocol := models.ModelProtocol(id)
		if id == "" || m["api"] != string(protocol) || m["baseUrl"] != protocol.BaseURL(baseURL) {
			return false, errors.New("normal OMP models YAML has incompatible Aiven model wiring")
		}
	}
	if signIn != nil {
		if got := harness.HeaderValue(p["headers"], gateway.ProjectHeader); got != signIn.ProjectID {
			return false, fmt.Errorf(
				"normal OMP models YAML selects project %q, not %q",
				got,
				signIn.ProjectID,
			)
		}
	}
	return envKey, nil
}
