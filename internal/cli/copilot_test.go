// Copyright (c) 2026 Aiven, Helsinki, Finland. https://aiven.io/

package cli_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/aiven-open/ai-gateway-cli/internal/config"
	"github.com/aiven-open/ai-gateway-cli/internal/harness/copilot"
)

func copilotFile(t *testing.T, s *session, name string, v any) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(s.fakeHome, ".copilot", name))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, v); err != nil {
		t.Fatal(err)
	}
}

func TestCopilotSetupAndLaunch(t *testing.T) {
	s := newSession(t, newGatewayDouble(t)).loggedIn(keyValid)
	r := s.setupAndLaunch("copilot", "--model", "aiven/gpt-sol")
	if r.code != 0 {
		t.Fatal(r.stderr)
	}
	c := s.launched()
	if c.name != "copilot" || !slices.Equal(
		c.argv,
		[]string{"copilot", "--model", "aiven/gpt-sol"},
	) {
		t.Errorf("launch = %+v", c)
	}
	var cfg map[string]any
	copilotFile(t, s, "providers.json", &cfg)
	providers := cfg["providers"].([]any)
	provider := providers[0].(map[string]any)
	if len(providers) != 1 || provider["name"] != "aiven" || provider["type"] != "openai" ||
		provider["baseUrl"] != s.env.BaseURL+"/v1" ||
		provider["apiKeyCommand"] != copilot.APIKey(s.env.BaseURL) {
		t.Errorf("providers = %v", providers)
	}
	models := cfg["models"].([]any)
	if len(models) != 5 {
		t.Errorf("models = %v", models)
	}
	for _, entry := range models {
		if m := entry.(map[string]any); m["provider"] != "aiven" || m["id"] == "" {
			t.Errorf("model = %v", m)
		}
	}
	if _, err := os.Stat(filepath.Join(s.fakeHome, ".copilot", "settings.json")); !os.IsNotExist(err) {
		t.Error("launch-only setup wrote a native default")
	}
}

func TestCopilotSetupDefaultAndPersistedPreference(t *testing.T) {
	s := newSession(t, newGatewayDouble(t)).stdin(keyValid)
	s.deps.Prompter = &scriptedPrompter{answers: []string{"1", "", "yes"}}
	if r := s.run("setup", "copilot", "--key-stdin"); r.code != 0 {
		t.Fatal(r.stderr)
	}
	var settings map[string]any
	copilotFile(t, s, "settings.json", &settings)
	if settings["model"] != "aiven/claude-sonnet" {
		t.Errorf("settings = %v", settings)
	}
	if got, err := config.LoadModelPref(
		s.fakeHome,
		s.env.BaseURL,
		"copilot",
	); err != nil ||
		got != "claude-sonnet" {
		t.Errorf("pref = %q, %v", got, err)
	}
	if r := s.run("launch", "copilot"); r.code != 0 {
		t.Fatal(r.stderr)
	}
	if got := s.launched().argv; !slices.Equal(
		got,
		[]string{"copilot", "--model", "aiven/claude-sonnet"},
	) {
		t.Errorf("argv = %q", got)
	}
}

func TestCopilotLaunchRefusesMissingOrMovedSetup(t *testing.T) {
	s := newSession(t, newGatewayDouble(t)).loggedIn(keyValid)
	if r := s.run("launch", "copilot"); r.code != 1 ||
		!strings.Contains(r.stderr, "copilot setup is missing") {
		t.Fatalf("exit %d, stderr %q", r.code, r.stderr)
	}
	s = newSession(t, newGatewayDouble(t)).loggedIn(keyValid).configured("copilot")
	s.env.Environ = append(s.env.Environ, "COPILOT_HOME="+filepath.Join(s.fakeHome, "elsewhere"))
	if r := s.run("launch", "copilot"); r.code != 1 ||
		!strings.Contains(r.stderr, "COPILOT_HOME is set") {
		t.Fatalf("exit %d, stderr %q", r.code, r.stderr)
	}
}

func TestCopilotReadyAcceptsOnlyTheLauncherProvider(t *testing.T) {
	s := newSession(t, newGatewayDouble(t)).loggedIn(keyValid).configured("copilot")
	path := filepath.Join(s.fakeHome, ".copilot", "providers.json")
	var cfg map[string]any
	copilotFile(t, s, "providers.json", &cfg)
	provider := cfg["providers"].([]any)[0].(map[string]any)
	provider["baseUrl"] = "https://other.example/v1"
	data, _ := json.Marshal(cfg)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if r := s.run("launch", "copilot"); r.code != 1 ||
		!strings.Contains(r.stderr, "copilot setup is missing") {
		t.Fatalf("exit %d, stderr %q", r.code, r.stderr)
	}
}

func TestCopilotSetupKeepsUserProvidersAndModels(t *testing.T) {
	s := newSession(t, newGatewayDouble(t)).loggedIn(keyValid)
	path := filepath.Join(s.fakeHome, ".copilot", "providers.json")
	writeFile(t, path, `{
  "providers": [{"name": "local", "type": "openai", "baseUrl": "http://localhost/v1"}],
  "models": [{"id": "local/model", "provider": "local"}, {"id": "old", "provider": "aiven"}],
  "theme": "dark"
}`)
	if r := s.run("setup", "copilot", "--yes"); r.code != 0 {
		t.Fatal(r.stderr)
	}
	var cfg map[string]any
	copilotFile(t, s, "providers.json", &cfg)
	providers := cfg["providers"].([]any)
	models := cfg["models"].([]any)
	if len(providers) != 2 || len(models) != 6 || cfg["theme"] != "dark" ||
		!reflect.DeepEqual(providers[0], map[string]any{
			"name": "local", "type": "openai", "baseUrl": "http://localhost/v1",
		}) || models[0].(map[string]any)["id"] != "local/model" {
		t.Errorf("providers.json = %v", cfg)
	}
}
