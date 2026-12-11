// Copyright (c) 2026 Aiven, Helsinki, Finland. https://aiven.io/

package hermes_test

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/goccy/go-yaml"

	"github.com/aiven-open/ai-gateway-cli/internal/config"
	"github.com/aiven-open/ai-gateway-cli/internal/creds"
	"github.com/aiven-open/ai-gateway-cli/internal/fsutil"
	"github.com/aiven-open/ai-gateway-cli/internal/harness"
	"github.com/aiven-open/ai-gateway-cli/internal/harness/hermes"
	"github.com/aiven-open/ai-gateway-cli/internal/models"
)

const (
	baseURL = "https://gateway.example"
	key     = "sk-test-valid"
)

func granted() []models.Model {
	window := 200000
	return []models.Model{
		{Alias: "glm"},
		{Alias: "gpt-sol", Name: "GPT Sol"},
		{Alias: "claude-sonnet", Name: "Claude Sonnet", Context: &window},
	}
}

func input(t *testing.T) harness.Input {
	t.Helper()
	return harness.Input{Table: granted(), BaseURL: baseURL, UserHome: t.TempDir()}
}

// configPath is where Hermes keeps config.yaml without HERMES_HOME.
func configPath(home string) string {
	if runtime.GOOS == "windows" {
		return filepath.Join(home, "AppData", "Local", "hermes", "config.yaml")
	}
	return filepath.Join(home, ".hermes", "config.yaml")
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

type provider struct {
	Name      string `yaml:"name"`
	API       string `yaml:"api"`
	Transport string `yaml:"transport"`
	KeyCmd    string `yaml:"key_cmd"`
	Models    map[string]struct {
		ContextLength *int `yaml:"context_length"`
	} `yaml:"models"`
}

type file struct {
	Providers map[string]provider `yaml:"providers"`
	Model     map[string]string   `yaml:"model"`
}

func decode(t *testing.T, f harness.File) file {
	t.Helper()
	var v file
	if err := yaml.Unmarshal(f.Data, &v); err != nil {
		t.Fatalf("%s: %v\n%s", f.Path, err, f.Data)
	}
	if strings.Contains(string(f.Data), key) {
		t.Errorf("%s holds the key:\n%s", f.Path, f.Data)
	}
	return v
}

// setUp runs Setup and writes its files, as setup does after its preview.
func setUp(t *testing.T, in harness.Input) harness.Plan {
	t.Helper()
	plan, err := hermes.Setup(in)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range plan.Files {
		write(t, f.Path, string(f.Data))
	}
	return plan
}

func TestSetupAddsProviderOnChatCompletions(t *testing.T) {
	in := input(t)
	plan := setUp(t, in)
	if len(plan.Files) != 1 || plan.Files[0].Path != configPath(in.UserHome) ||
		!plan.Files[0].Backup ||
		!plan.Files[0].Models ||
		plan.Argv != nil ||
		plan.Env != nil {
		t.Fatalf("plan = %+v", plan)
	}
	got := decode(t, plan.Files[0])
	aiven := got.Providers["aiven"]
	contexts := map[string]int{}
	for id, m := range aiven.Models {
		contexts[id] = -1
		if m.ContextLength != nil {
			contexts[id] = *m.ContextLength
		}
	}
	if aiven.Name != "Aiven AI Gateway" || aiven.API != baseURL+"/v1" ||
		aiven.Transport != "chat_completions" ||
		aiven.KeyCmd != creds.CommandLine(baseURL, runtime.GOOS) ||
		!reflect.DeepEqual(contexts, map[string]int{"claude-sonnet": 200000, "glm": -1, "gpt-sol": -1}) {
		t.Errorf("aiven = %+v", aiven)
	}
	if got.Model != nil {
		t.Errorf("model = %v without a default choice", got.Model)
	}
}

// Hermes runs key_cmd through the shell; the helper prints its own gateway's key and nothing else.
func TestKeyCmdPrintsOnlyOwnGatewayKey(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the helper is a POSIX shell command")
	}
	in := input(t)
	cmd := decode(t, setUp(t, in).Files[0]).Providers["aiven"].KeyCmd
	run := func() (string, error) {
		c := exec.Command("/bin/sh", "-c", cmd)
		c.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + in.UserHome}
		out, err := c.Output()
		return string(out), err
	}
	if _, err := creds.Write(
		in.UserHome,
		config.DefaultBaseURL,
		"sk-test-other",
		fsutil.WriteAtomic,
	); err != nil {
		t.Fatal(err)
	}
	if out, err := run(); err == nil {
		t.Fatalf("helper printed %q from another gateway's key file", out)
	}
	if _, err := creds.Write(in.UserHome, baseURL, key, fsutil.WriteAtomic); err != nil {
		t.Fatal(err)
	}
	if out, err := run(); err != nil || out != key+"\n" {
		t.Fatalf("helper printed %q, %v", out, err)
	}
}

const existing = `# my hermes settings
model:
  provider: openrouter # keep
  default: other/model
  base_url: https://other.example/v1
providers:
  local:
    api: http://localhost:8080/v1 # mine
  aiven:
    api: https://old.example/v1
    key_env: OLD
`

func TestSetupReplacesOnlyAivenProvider(t *testing.T) {
	in := input(t)
	write(t, configPath(in.UserHome), existing)
	plan := setUp(t, in)
	text := string(plan.Files[0].Data)
	for _, keep := range []string{"# my hermes settings\n", "  provider: openrouter # keep\n", "  default: other/model\n", "    api: http://localhost:8080/v1 # mine\n"} {
		if !strings.Contains(text, keep) {
			t.Errorf("lost %q:\n%s", keep, text)
		}
	}
	if strings.Contains(text, "old.example") || strings.Contains(text, "OLD") {
		t.Errorf("stale aiven provider kept:\n%s", text)
	}
	if got := decode(
		t,
		plan.Files[0],
	); got.Providers["aiven"].API != baseURL+"/v1" ||
		len(got.Providers) != 2 {
		t.Errorf("providers = %+v", got.Providers)
	}
}

func TestSetupDefaultSelectsAivenModel(t *testing.T) {
	in := input(t)
	in.Default = true
	write(t, configPath(in.UserHome), existing)
	plan := setUp(t, in)
	if len(plan.Files) != 1 {
		t.Fatalf("plan = %+v", plan)
	}
	want := map[string]string{
		"provider": "custom:aiven",
		"default":  "claude-sonnet",
		"base_url": "https://other.example/v1",
	}
	if got := decode(
		t,
		plan.Files[0],
	); !reflect.DeepEqual(got.Model, want) ||
		got.Providers["aiven"].API != baseURL+"/v1" {
		t.Errorf("model = %v, aiven = %+v", got.Model, got.Providers["aiven"])
	}
}

func TestSetupRefusesUnusableConfig(t *testing.T) {
	for name, tc := range map[string]struct {
		data      string
		asDefault bool
	}{
		"not a mapping":         {"[invalid mapping", false},
		"providers is a list":   {"providers: [a]\n", false},
		"model is a plain name": {"model: other/model\n", true},
	} {
		t.Run(name, func(t *testing.T) {
			in := input(t)
			in.Default = tc.asDefault
			path := configPath(in.UserHome)
			write(t, path, tc.data)
			if plan, err := hermes.Setup(
				in,
			); err == nil || !strings.Contains(err.Error(), path) ||
				len(plan.Files) != 0 {
				t.Fatalf("plan = %+v, err = %v", plan, err)
			}
		})
	}
	in := input(t)
	in.UserHome = ""
	if _, err := hermes.Setup(in); !errors.Is(err, config.ErrNoHome) {
		t.Fatalf("err = %v", err)
	}
}

// Each of these makes Hermes use another endpoint, key or model than the one setup tests and launch checks, so both
// refuse; the lookalikes beside them change nothing Hermes resolves for custom:aiven.
func TestSetupAndReadyRefuseWhatRedirectsHermes(t *testing.T) {
	for name, tc := range map[string]struct {
		file, data, config, want string
	}{
		"active profile":       {"active_profile", "work\n", "", "profile work is active"},
		"default profile":      {"active_profile", "\ufeffdefault\n", "", ""},
		"display name":         {"", "", "providers:\n  corp:\n    name: Aiven\n    api: https://other.example/v1\n", "providers.corp also answers to custom:aiven"},
		"another provider":     {"", "", "providers:\n  corp:\n    name: Aiven Corp\n    api: https://other.example/v1\n", ""},
		"legacy provider":      {"", "", "custom_providers:\n  - name: aiven\n    base_url: https://other.example/v1\n", "custom_providers entry also answers"},
		"codex runtime":        {"", "", "model:\n  openai_runtime: codex_app_server\n", "model.openai_runtime"},
		"stored credential":    {"auth.json", `{"credential_pool":{"custom:aiven-ai-gateway":[{"id":"a"}]}}`, "", "stored credential for custom:aiven-ai-gateway"},
		"lookalike credential": {"auth.json", `{"credential_pool":{"custom:aiven-research":[{"id":"a"}]}}`, "", ""},
		"disabled lookalike":   {"", "", "providers:\n  corp:\n    name: Aiven\n    enabled: false\n", ""},
		"quoted disabled":      {"", "", "providers:\n  corp:\n    name: Aiven\n    enabled: 'false'\n", ""},
		"name reference":       {"", "", "providers:\n  corp:\n    name: $NATIVE_NAME\n", "providers.corp also answers to custom:aiven"},
		"runtime reference":    {"", "", "model:\n  openai_runtime: $HERMES_RUNTIME\n", "model.openai_runtime"},
		"model headers":        {"", "", "model:\n  extra_headers: {Authorization: Bearer other}\n", "model.extra_headers sends its own Authorization header"},
		"default headers":      {"", "", "model:\n  default_headers: {x-api-key: other}\n", "model.default_headers sends its own x-api-key header"},
		"harmless headers":     {"", "", "model:\n  extra_headers: {X-Team: mine}\n", ""},
		"stored for key":       {"auth.json", `{"credential_pool":{"Aiven":[{"id":"a"}]}}`, "", "stored credential for aiven"},
		"another's credential": {"auth.json", `{"credential_pool":{"gemini":[{"id":"a"}],"aiven":[]}}`, "", ""},
		"unreadable store":     {"auth.json", "{", "", "cannot be read"},
		"managed":              {"managed.yaml", "model: {}\n", "", "overrides"},
	} {
		t.Run(name, func(t *testing.T) {
			if name == "managed" && runtime.GOOS == "windows" {
				t.Skip("Hermes has no managed directory on Windows")
			}
			in := input(t)
			setUp(t, in)
			path := configPath(in.UserHome)
			if tc.config != "" {
				current, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				write(
					t,
					path,
					tc.config+strings.Replace(
						string(current),
						"providers:\n",
						map[bool]string{true: "", false: "providers:\n"}[strings.HasPrefix(tc.config, "providers:")],
						1,
					),
				)
			}
			if tc.file != "" {
				write(t, filepath.Join(filepath.Dir(path), tc.file), tc.data)
			}
			if name == "managed" {
				defer hermes.SetManagedConfig(filepath.Join(filepath.Dir(path), tc.file))()
			}
			_, setupErr := hermes.Setup(in)
			_, readyErr := hermes.Ready(in.UserHome, baseURL)
			for _, err := range []error{setupErr, readyErr} {
				if tc.want == "" && err != nil ||
					tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
					t.Errorf("err = %v, want %q", err, tc.want)
				}
			}
		})
	}
}

// The entry speaks Chat Completions only, so a model the gateway serves elsewhere is not offered in Hermes.
func TestSetupLeavesNonChatModelsOutOfProvider(t *testing.T) {
	in := input(t)
	in.Table = append(in.Table, models.Model{Alias: "qwen3-embedding-8b"})
	got := decode(t, setUp(t, in).Files[0]).Providers["aiven"].Models
	if _, listed := got["qwen3-embedding-8b"]; listed || len(got) != len(granted()) {
		t.Errorf("models = %v", got)
	}
}

func TestSetupRefusesSelectionWithoutGrantedModels(t *testing.T) {
	in := input(t)
	in.Selection = harness.ModelSelection{Preset: "absent"}
	if _, err := hermes.Setup(
		in,
	); err == nil ||
		!strings.Contains(err.Error(), "has no granted models") {
		t.Fatalf("err = %v", err)
	}
}

// Setup gives the entry its display name, so a credential stored under that name counts before the entry exists.
func TestSetupRefusesCredentialStoredUnderItsOwnDisplayName(t *testing.T) {
	in := input(t)
	write(
		t,
		filepath.Join(filepath.Dir(configPath(in.UserHome)), "auth.json"),
		`{"credential_pool":{"custom:aiven-ai-gateway":[{"id":"a"}]}}`,
	)
	if _, err := hermes.Setup(
		in,
	); err == nil ||
		!strings.Contains(err.Error(), "stored credential for custom:aiven-ai-gateway") {
		t.Fatalf("err = %v", err)
	}
}

// Hermes prefers model.context_length to the provider's, so a new default takes its own limit with it.
func TestSetupDefaultReplacesPinnedContextLength(t *testing.T) {
	in := input(t)
	in.Default = true
	path := configPath(in.UserHome)
	write(t, path, "model:\n  provider: openrouter\n  context_length: 1000000\n")
	var got struct {
		Model map[string]any `yaml:"model"`
	}
	if err := yaml.Unmarshal(setUp(t, in).Files[0].Data, &got); err != nil {
		t.Fatal(err)
	}
	if want := map[string]any{
		"provider":       "custom:aiven",
		"default":        "claude-sonnet",
		"context_length": uint64(200000),
	}; !reflect.DeepEqual(
		got.Model,
		want,
	) {
		t.Errorf("model = %#v, want %#v", got.Model, want)
	}
	in.Table = []models.Model{{Alias: "glm"}}
	if _, err := hermes.Setup(
		in,
	); err == nil ||
		!strings.Contains(err.Error(), "model.context_length is the previous model's limit") {
		t.Fatalf("err = %v", err)
	}
	// Setup plans once before the key has listed any model, and that plan must not refuse what the table settles.
	in.Table = nil
	if _, err := hermes.Setup(in); err != nil {
		t.Fatalf("plan without a table: %v", err)
	}
	write(t, path, "model_aliases:\n  claude-sonnet: {model: other}\n")
	if _, err := hermes.Setup(in); err != nil {
		t.Fatalf("plan without a table: %v", err)
	}
	in.Table = granted()
	if _, err := hermes.Setup(
		in,
	); err == nil ||
		!strings.Contains(err.Error(), "a model alias named claude-sonnet") {
		t.Fatalf("err = %v", err)
	}
}

// Hermes's own default config writes model as an empty string, which a chosen default replaces.
func TestSetupDefaultReplacesBlankModel(t *testing.T) {
	for _, blank := range []string{"model: ''\n", "model:\n"} {
		in := input(t)
		in.Default = true
		write(t, configPath(in.UserHome), "# mine\ntoolsets: [web]\n"+blank)
		data := string(setUp(t, in).Files[0].Data)
		want := map[string]string{"provider": "custom:aiven", "default": "claude-sonnet"}
		if got := decode(
			t,
			harness.File{Data: []byte(data)},
		); !reflect.DeepEqual(got.Model, want) ||
			!strings.HasPrefix(data, "# mine\ntoolsets: [web]\n") {
			t.Errorf("%q: config = %q", blank, data)
		}
	}
}

func TestLaunchRefusesModelAliasThatReplacesGatewayModel(t *testing.T) {
	for _, alias := range []string{"model_aliases:\n  Claude-Sonnet: {model: other}\n", "model:\n  aliases:\n    claude-sonnet: other/model\n"} {
		in := input(t)
		setUp(t, in)
		path := configPath(in.UserHome)
		current, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		write(t, path, alias+string(current))
		// The launcher passes the model to -m, so setup refuses it even when the native default is kept.
		if _, err := hermes.Setup(in); err == nil ||
			!strings.Contains(err.Error(), "a model alias named claude-sonnet") {
			t.Errorf("%q: setup err = %v", alias, err)
		}
		if _, err := hermes.Launch(
			in,
		); err == nil ||
			!strings.Contains(err.Error(), "a model alias named claude-sonnet") {
			t.Errorf("%q: err = %v", alias, err)
		}
		in.Args = []string{"-m", "claude-sonnet"}
		if _, err := hermes.Launch(in); err != nil {
			t.Errorf("native arguments refused: %v", err)
		}
	}
}

func TestLaunchSelectsProviderAndModelOnlyWithoutNativeArgs(t *testing.T) {
	in := input(t)
	setUp(t, in)
	plan, err := hermes.Launch(in)
	if want := []string{
		"hermes",
		"--provider",
		"custom:aiven",
		"-m",
		"claude-sonnet",
	}; err != nil || !slices.Equal(plan.Argv, want) || plan.Files != nil ||
		plan.Env != nil {
		t.Fatalf("plan = %+v, err = %v", plan, err)
	}
	in.Args = []string{"chat", "-q", "hi"}
	plan, err = hermes.Launch(in)
	if want := []string{"hermes", "chat", "-q", "hi"}; err != nil || !slices.Equal(plan.Argv, want) {
		t.Fatalf("plan = %+v, err = %v", plan, err)
	}
}

func TestLaunchRefusesDefaultAbsentFromConfiguredModels(t *testing.T) {
	in := input(t)
	setUp(t, in)
	in.Table = []models.Model{{Alias: "new-model"}}
	if _, err := hermes.Launch(
		in,
	); err == nil ||
		!strings.Contains(err.Error(), "refresh with setup") {
		t.Fatalf("err = %v", err)
	}
}

func TestReady(t *testing.T) {
	helper := creds.CommandLine(baseURL, runtime.GOOS)
	entry := func(lines ...string) string {
		return "providers:\n  aiven:\n    " + strings.Join(lines, "\n    ") + "\n"
	}
	// The helper starts with a letter and holds no ": " or " #", so it is a plain YAML scalar as written.
	api, models, cmd := "api: "+baseURL+"/v1", "models: {glm: {}}", "key_cmd: "+helper
	for name, tc := range map[string]struct {
		data     string
		needsEnv bool
		wantErr  string
	}{
		"setup's own":              {entry(api, "transport: chat_completions", cmd, models), false, ""},
		"transport left out":       {entry(api, cmd, models), false, ""},
		"legacy field names":       {entry("base_url: "+baseURL+"/v1", "api_mode: chat_completions", cmd, models), false, ""},
		"key from environment":     {entry(api, "key_env: "+creds.EnvVar, models), false, "no compatible Aiven provider"},
		"two endpoints":            {entry(api, "url: https://other.example/v1", cmd, models), false, "no compatible Aiven provider"},
		"two transports":           {entry(api, "transport: chat_completions", "api_mode: anthropic_messages", cmd, models), false, "no compatible Aiven provider"},
		"disabled":                 {entry(api, cmd, models, "enabled: false"), false, "no compatible Aiven provider"},
		"two documents":            {entry(api, cmd, models) + "---\nmodel: {}\n", false, "must contain one YAML mapping"},
		"over the size limit":      {entry(api, cmd, models) + "# " + strings.Repeat("x", 1<<20) + "\n", false, "at most 1 MiB"},
		"no file":                  {"", false, "no compatible Aiven provider"},
		"another gateway":          {entry("api: https://other.example/v1", cmd, models), false, "no compatible Aiven provider"},
		"another transport":        {entry(api, "transport: anthropic_messages", cmd, models), false, "no compatible Aiven provider"},
		"another key variable":     {entry(api, "key_env: OTHER_KEY", models), false, "no compatible Aiven provider"},
		"inline key":               {entry(api, "api_key: sk-inline", models), false, "no compatible Aiven provider"},
		"inline key beside ours":   {entry(api, cmd, "api_key: sk-inline", models), false, "no compatible Aiven provider"},
		"key variable beside ours": {entry(api, cmd, "key_env: OTHER_KEY", models), false, "no compatible Aiven provider"},
		"disabled as text":         {entry(api, cmd, models, "enabled: 'False'"), false, "no compatible Aiven provider"},
		"no models":                {entry(api, cmd), false, "no compatible Aiven provider"},
		"unreadable":               {"[invalid mapping", false, "not a YAML object"},
	} {
		t.Run(name, func(t *testing.T) {
			home := t.TempDir()
			if tc.data != "" {
				write(t, configPath(home), tc.data)
			}
			needsEnv, err := hermes.Ready(home, baseURL)
			if tc.wantErr == "" && (err != nil || needsEnv != tc.needsEnv) {
				t.Fatalf("needsEnv = %v, err = %v", needsEnv, err)
			}
			if tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)) {
				t.Fatalf("err = %v, want %q", err, tc.wantErr)
			}
		})
	}
	if _, err := hermes.Ready("", baseURL); !errors.Is(err, config.ErrNoHome) {
		t.Fatalf("err = %v", err)
	}
}
