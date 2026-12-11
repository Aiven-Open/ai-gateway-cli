// Copyright (c) 2026 Aiven, Helsinki, Finland. https://aiven.io/

package copilot_test

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/aiven-open/ai-gateway-cli/internal/config"
	"github.com/aiven-open/ai-gateway-cli/internal/creds"
	"github.com/aiven-open/ai-gateway-cli/internal/fsutil"
	"github.com/aiven-open/ai-gateway-cli/internal/harness"
	"github.com/aiven-open/ai-gateway-cli/internal/harness/copilot"
	"github.com/aiven-open/ai-gateway-cli/internal/models"
)

const (
	baseURL = "https://gateway.example"
	key     = "sk-test-valid"
)

func ptr[T any](v T) *T { return &v }

func granted() []models.Model {
	return []models.Model{
		{Alias: "glm"},
		{Alias: "gpt-sol", Name: "GPT Sol", Context: ptr(400_000)},
		{Alias: "claude-sonnet", Name: "Claude Sonnet", Context: ptr(1_000_000), MaxOutput: ptr(64_000)},
	}
}

func input(t *testing.T) harness.Input {
	t.Helper()
	return harness.Input{Table: granted(), BaseURL: baseURL, UserHome: t.TempDir()}
}

func providersFile(in harness.Input) string {
	return filepath.Join(in.UserHome, ".copilot", "providers.json")
}

func settingsFile(in harness.Input) string {
	return filepath.Join(in.UserHome, ".copilot", "settings.json")
}

func write(t *testing.T, path, data string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
}

func setUp(t *testing.T, in harness.Input) harness.Plan {
	t.Helper()
	plan, err := copilot.Setup(in)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range plan.Files {
		write(t, f.Path, string(f.Data))
	}
	return plan
}

func decode(t *testing.T, path string) map[string]any {
	t.Helper()
	obj, err := harness.ReadObject(path)
	if err != nil {
		t.Fatal(err)
	}
	var v map[string]any
	if err := json.Unmarshal(harness.JSON(obj), &v); err != nil {
		t.Fatal(err)
	}
	return v
}

func TestSetupAddsProviderAndModelsAndLeavesDefaultAlone(t *testing.T) {
	in := input(t)
	plan := setUp(t, in)
	if len(plan.Files) != 1 || plan.Files[0].Path != providersFile(in) || !plan.Files[0].Backup ||
		!plan.Files[0].Models || plan.Files[0].Reference == nil || plan.Argv != nil || plan.Env != nil {
		t.Fatalf("plan = %+v", plan)
	}
	if strings.Contains(string(plan.Files[0].Data), key) {
		t.Fatal("providers.json holds the key")
	}
	want := map[string]any{
		"providers": []any{map[string]any{
			"name": "aiven", "type": "openai", "baseUrl": baseURL + "/v1",
			"apiKeyCommand": copilot.APIKey(baseURL),
		}},
		"models": []any{
			map[string]any{"id": "claude-sonnet", "provider": "aiven", "name": "Claude Sonnet",
				"maxPromptTokens": 1e6, "maxOutputTokens": 64000.0},
			map[string]any{"id": "glm", "provider": "aiven", "name": "glm"},
			map[string]any{"id": "gpt-sol", "provider": "aiven", "name": "GPT Sol",
				"maxPromptTokens": 400000.0},
		},
	}
	if got := decode(t, providersFile(in)); !reflect.DeepEqual(got, want) {
		t.Errorf("providers.json = %v\nwant %v", got, want)
	}
}

func TestSetupKeepsOtherProvidersModelsAndDefaultUnlessAsked(t *testing.T) {
	in := input(t)
	write(t, providersFile(in), `{
  // the user's own
  "providers": [{"name": "local", "type": "openai", "baseUrl": "http://localhost/v1"},
                {"name": "aiven", "type": "azure", "baseUrl": "https://old", "apiKey": "secret"}],
  "models": [{"id": "local/model", "provider": "local"}, {"id": "old", "provider": "aiven"}],
  "other": true
}`)
	write(t, settingsFile(in), `{"model": "local/model", "theme": "dark"}`)
	setUp(t, in)
	got := decode(t, providersFile(in))
	providers := got["providers"].([]any)
	list := got["models"].([]any)
	aiven := providers[1].(map[string]any)
	if got["other"] != true || len(providers) != 2 || len(list) != 4 ||
		aiven["type"] != "openai" || aiven["apiKey"] != nil ||
		!reflect.DeepEqual(providers[0], map[string]any{
			"name": "local", "type": "openai", "baseUrl": "http://localhost/v1",
		}) ||
		list[0].(map[string]any)["id"] != "local/model" ||
		list[1].(map[string]any)["id"] != "claude-sonnet" {
		t.Errorf("providers.json = %v", got)
	}
	if data, err := os.ReadFile(providersFile(in)); err != nil || !json.Valid(data) {
		t.Errorf("providers.json is not valid JSON: %v\n%s", err, data)
	}
	if _, err := os.Stat(settingsFile(in)); err != nil {
		t.Errorf("default model changed without asking: %v", err)
	}
	in.Default = true
	plan := setUp(t, in)
	if len(plan.Files) != 2 || plan.Files[1].Path != settingsFile(in) || !plan.Files[1].Backup {
		t.Fatalf("plan = %+v", plan)
	}
	want := map[string]any{"model": "aiven/claude-sonnet", "theme": "dark"}
	if got := decode(t, settingsFile(in)); !reflect.DeepEqual(got, want) {
		t.Errorf("settings.json = %v, want %v", got, want)
	}
}

func TestSetupRefusesFilesItCannotMerge(t *testing.T) {
	for _, tc := range []struct{ name, data string }{
		{"malformed", `{"providers":`},
		{"providers not an array", `{"providers":{}}`},
		{"models not an array", `{"models":{}}`},
		{"provider not an object", `{"providers":[1]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := input(t)
			write(t, providersFile(in), tc.data)
			if _, err := copilot.Setup(in); err == nil {
				t.Fatal("Setup accepted an unreadable file")
			}
		})
	}
}

func TestSetupReadsSettingsOnlyForTheNativeDefault(t *testing.T) {
	in := input(t)
	write(t, settingsFile(in), `{"model":`)
	if _, err := copilot.Setup(in); err != nil {
		t.Fatalf("launch-only setup read settings.json: %v", err)
	}
	in.Default = true
	if _, err := copilot.Setup(in); err == nil {
		t.Fatal("default setup accepted malformed settings.json")
	}
}

func TestLaunchSelectsTheConfiguredModel(t *testing.T) {
	in := input(t)
	setUp(t, in)
	for _, tc := range []struct {
		name string
		args []string
		want []string
	}{
		{"default", nil, []string{"copilot", "--model", "aiven/claude-sonnet"}},
		{"native args", []string{"-p", "hi"}, []string{"copilot", "--model", "aiven/claude-sonnet", "-p", "hi"}},
		{"explicit model", []string{"--model", "openai/gpt"}, []string{"copilot", "--model", "openai/gpt"}},
		{"management", []string{"mcp", "list"}, []string{"copilot", "mcp", "list"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in.Args = tc.args
			plan, err := copilot.Launch(in)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(plan.Argv, tc.want) {
				t.Errorf("argv = %q, want %q", plan.Argv, tc.want)
			}
		})
	}
	stale := in
	stale.Args = nil
	stale.Table = []models.Model{{Alias: "other"}}
	if _, err := copilot.Launch(stale); err == nil || !strings.Contains(err.Error(), "absent") {
		t.Errorf("Launch with ungranted model: %v", err)
	}
}

func TestReadyChecksTheWiring(t *testing.T) {
	in := input(t)
	if ready, err := copilot.Ready(in.UserHome, baseURL); err == nil || ready {
		t.Fatalf("Ready before setup = %v, %v", ready, err)
	}
	setUp(t, in)
	if ready, err := copilot.Ready(in.UserHome, baseURL); err != nil || ready {
		t.Fatalf("Ready after setup = %v, %v", ready, err)
	}
	write(
		t,
		providersFile(in),
		`{"providers":[{"name":"aiven","type":"openai","baseUrl":"https://other/v1"}],"models":[]}`,
	)
	if _, err := copilot.Ready(in.UserHome, baseURL); err == nil {
		t.Fatal("Ready accepted another gateway")
	}
}

func TestAPIKeyRunsTheKeyHelper(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the helper is a POSIX shell command")
	}
	in := input(t)
	if _, err := creds.Write(
		in.UserHome,
		config.DefaultBaseURL,
		"sk-test-other",
		fsutil.WriteAtomic,
	); err != nil {
		t.Fatal(err)
	}
	if _, err := creds.Write(in.UserHome, baseURL, key, fsutil.WriteAtomic); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("/bin/sh", "-c", copilot.APIKey(baseURL))
	cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + in.UserHome, creds.EnvVar + "=sk-test-env"}
	if out, err := cmd.Output(); err != nil || string(out) != key+"\n" {
		t.Errorf("helper printed %q (%v)", out, err)
	}
}
