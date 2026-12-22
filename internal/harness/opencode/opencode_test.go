// Copyright (c) 2026 Aiven, Helsinki, Finland. https://aiven.io/

package opencode_test

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/aiven-open/ai-gateway-cli/internal/config"
	"github.com/aiven-open/ai-gateway-cli/internal/creds"
	"github.com/aiven-open/ai-gateway-cli/internal/harness"
	"github.com/aiven-open/ai-gateway-cli/internal/harness/opencode"
	"github.com/aiven-open/ai-gateway-cli/internal/models"
)

const (
	baseURL = "https://gateway.example"
	key     = "sk-test-valid"
)

func ptr[T any](v T) *T { return &v }

// granted holds a model with both limits, one with only a window, one with only an output limit, and one with neither.
// OpenCode needs both limits or neither, so a window alone gets a bounded output limit.
func granted() []models.Model {
	return []models.Model{
		{Alias: "glm"},
		{Alias: "gpt-sol", Name: "GPT Sol", Context: ptr(400_000)},
		{Alias: "kimi", Name: "Kimi", MaxOutput: ptr(32_000)},
		{Alias: "claude-sonnet", Name: "Claude Sonnet", Context: ptr(1_000_000), MaxOutput: ptr(64_000)},
	}
}

func input(t *testing.T) harness.Input {
	t.Helper()
	return harness.Input{Table: granted(), BaseURL: baseURL, UserHome: t.TempDir()}
}

func configPath(in harness.Input) string {
	if in.ConfigHome != "" {
		return filepath.Join(in.ConfigHome, "opencode", "opencode.json")
	}
	return filepath.Join(in.UserHome, ".config", "opencode", "opencode.json")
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

// decode reads f once written; the user's comments stay in it, so it is JSONC.
func decode(t *testing.T, f harness.File) map[string]any {
	t.Helper()
	obj, err := harness.ReadObject(f.Path)
	if err != nil {
		t.Fatalf("%s: %v", f.Path, err)
	}
	var v map[string]any
	if err := json.Unmarshal(harness.JSON(obj), &v); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(f.Data), key) {
		t.Errorf("%s holds the key:\n%s", f.Path, f.Data)
	}
	return v
}

// setUp runs Setup and writes its file, as setup does after its preview.
func setUp(t *testing.T, in harness.Input) map[string]any {
	t.Helper()
	plan, err := opencode.Setup(in)
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Files) != 1 || plan.Files[0].Path != configPath(in) || !plan.Files[0].Backup ||
		!plan.Files[0].Models ||
		plan.Files[0].Reference == nil ||
		plan.Argv != nil ||
		plan.Env != nil {
		t.Fatalf("plan = %+v", plan)
	}
	write(t, plan.Files[0].Path, string(plan.Files[0].Data))
	return decode(t, plan.Files[0])
}

func TestSetupAddsTheProviderAndLeavesTheDefaultAlone(t *testing.T) {
	want := map[string]any{
		"$schema": "https://opencode.ai/config.json",
		"provider": map[string]any{"aiven": map[string]any{
			"npm": "@ai-sdk/openai-compatible", "name": "Aiven AI Gateway",
			"options": map[string]any{"baseURL": baseURL + "/v1", "apiKey": opencode.APIKey(baseURL)},
			"models": map[string]any{
				"glm": map[string]any{"name": "glm"},
				"gpt-sol": map[string]any{
					"name":  "GPT Sol",
					"limit": map[string]any{"context": 400000.0, "output": 32000.0},
				},
				"kimi": map[string]any{"name": "Kimi"},
				"claude-sonnet": map[string]any{
					"name":     "Claude Sonnet",
					"limit":    map[string]any{"context": 1e6, "output": 64000.0},
					"provider": map[string]any{"npm": "@ai-sdk/anthropic"},
				},
			},
		}},
	}
	if got := setUp(t, input(t)); !reflect.DeepEqual(got, want) {
		t.Errorf("opencode.json = %v\nwant %v", got, want)
	}
}

func TestSetupKeepsTheUsersConfigUnlessAskedForTheDefault(t *testing.T) {
	in := input(t)
	write(t, configPath(in), `{
  // the user's own
  "$schema": "https://example.test/schema.json",
  "model": "local/qwen",
  "provider": {"local": {"npm": "x"}, "aiven": {"models": {"old": {}}, "x": 1}},
  "theme": "dark",
}`)
	got := setUp(t, in)
	providers := got["provider"].(map[string]any)
	aiven := providers["aiven"].(map[string]any)
	if got["$schema"] != "https://example.test/schema.json" || got["model"] != "local/qwen" ||
		got["theme"] != "dark" ||
		!reflect.DeepEqual(providers["local"], map[string]any{"npm": "x"}) ||
		aiven["x"] != nil ||
		len(aiven["models"].(map[string]any)) != 4 {
		t.Errorf("opencode.json = %v", got)
	}
	if data, err := os.ReadFile(
		configPath(in),
	); err != nil ||
		!strings.Contains(string(data), "  // the user's own\n") ||
		!strings.Contains(string(data), `"local": {"npm": "x"}`) {
		t.Errorf("opencode.json lost the user's layout: %v\n%s", err, data)
	}
	in.Default = true
	if got := setUp(t, in); got["model"] != "aiven/claude-sonnet" {
		t.Errorf("default not wired: %v", got["model"])
	}
}

func TestSetupRefusesConfigItCannotMerge(t *testing.T) {
	for _, tc := range []struct{ name, data string }{
		{"malformed", `{"provider":`},
		{"provider not an object", `{"provider":[]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := input(t)
			write(t, configPath(in), tc.data)
			if _, err := opencode.Setup(in); err == nil {
				t.Fatal("Setup accepted an unreadable file")
			}
		})
	}
	in := input(t)
	in.UserHome = ""
	if _, err := opencode.Setup(in); err == nil || !errors.Is(err, config.ErrNoHome) {
		t.Errorf("Setup without a home: %v", err)
	}
}

// The preview shows a reference in place and redacts anything else in a credential field.
func TestReferenceAcceptsOnlyASubstitution(t *testing.T) {
	for value, want := range map[string]bool{
		opencode.APIKey(baseURL):     true,
		"{env:AIVEN_AI_GATEWAY_KEY}": true,
		"{file:/etc/key}":            true,
		key:                          false,
		"{env:}":                     false,
		"{file:a b}":                 false,
		"x{env:KEY}":                 false,
		"{env:KEY}x":                 false,
	} {
		if got := opencode.Reference("apikey", value); got != want {
			t.Errorf("Reference(%q) = %v, want %v", value, got, want)
		}
	}
}

func TestLaunchAddsTheDefaultModelUnlessTheArgsChooseOne(t *testing.T) {
	in := input(t)
	for _, args := range [][]string{{"run", "hi"}, {"mini"}} {
		in.Args = args
		if _, err := opencode.Launch(in); err == nil {
			t.Errorf("Launch(%q) added a model setup did not configure", args)
		}
	}
	for _, args := range [][]string{
		nil,
		{"."},
		{"--model=aiven/glm"},
		{"auth", "login"},
		{"--wizard"},
		{"--completions", "bash"},
	} {
		in.Args = args
		if _, err := opencode.Launch(in); err != nil {
			t.Errorf("Launch(%q) without a config, adding no model: %v", args, err)
		}
	}
	in.Args = nil
	setUp(t, in)
	for _, tc := range []struct{ args, want []string }{
		{nil, []string{"opencode"}},
		{[]string{"."}, []string{"opencode", "."}},
		{[]string{"--continue"}, []string{"opencode", "--continue"}},
		{[]string{"/tmp/project"}, []string{"opencode", "/tmp/project"}},
		{[]string{"/tmp/project", "-m", "other/x"}, []string{"opencode", "/tmp/project", "-m", "other/x"}},
		{[]string{"--prompt", "models"}, []string{"opencode", "--prompt", "models"}},
		{[]string{"--prompt", "run"}, []string{"opencode", "--prompt", "run"}},
		{[]string{"-p", "run"}, []string{"opencode", "-p", "run"}},
		{[]string{"-p", "mini"}, []string{"opencode", "-p", "mini"}},
		{[]string{"--standalone"}, []string{"opencode", "--standalone"}},
		{[]string{"--server", "http://127.0.0.1:4096"}, []string{"opencode", "--server", "http://127.0.0.1:4096"}},
		{[]string{"run"}, []string{"opencode", "run", "-m", "aiven/claude-sonnet"}},
		{[]string{"run", "hi"}, []string{"opencode", "run", "-m", "aiven/claude-sonnet", "hi"}},
		{[]string{"run", "--pure", "hi"}, []string{"opencode", "run", "-m", "aiven/claude-sonnet", "--pure", "hi"}},
		{[]string{"--server", "http://127.0.0.1:4096", "run", "hi"}, []string{"opencode", "--server", "http://127.0.0.1:4096", "run", "-m", "aiven/claude-sonnet", "hi"}},
		{[]string{"--log-level", "INFO", "run", "hi"}, []string{"opencode", "--log-level", "INFO", "run", "-m", "aiven/claude-sonnet", "hi"}},
		{[]string{"run", "-m", "other/x", "hi"}, []string{"opencode", "run", "-m", "other/x", "hi"}},
		{[]string{"run", "--model=other/x", "hi"}, []string{"opencode", "run", "--model=other/x", "hi"}},
		{[]string{"run", "--help"}, []string{"opencode", "run", "--help"}},
		{[]string{"run", "hi", "--", "-m", "other/x"}, []string{"opencode", "run", "-m", "aiven/claude-sonnet", "hi", "--", "-m", "other/x"}},
		{[]string{"mini"}, []string{"opencode", "mini", "-m", "aiven/claude-sonnet"}},
		{[]string{"mini", "--continue"}, []string{"opencode", "mini", "-m", "aiven/claude-sonnet", "--continue"}},
		{[]string{"mini", "--prompt", "hi"}, []string{"opencode", "mini", "-m", "aiven/claude-sonnet", "--prompt", "hi"}},
		{[]string{"mini", "-m", "other/x"}, []string{"opencode", "mini", "-m", "other/x"}},
		{[]string{"mini", "--help"}, []string{"opencode", "mini", "--help"}},
		{[]string{"--log-level", "INFO", "models", "aiven"}, []string{"opencode", "--log-level", "INFO", "models", "aiven"}},
		{[]string{"models"}, []string{"opencode", "models"}},
		{[]string{"--model=aiven/glm"}, []string{"opencode", "--model=aiven/glm"}},
		{[]string{"auth", "login"}, []string{"opencode", "auth", "login"}},
		{[]string{"service", "status"}, []string{"opencode", "service", "status"}},
		{[]string{"--help"}, []string{"opencode", "--help"}},
		{[]string{"--wizard"}, []string{"opencode", "--wizard"}},
		{[]string{"--completions", "zsh"}, []string{"opencode", "--completions", "zsh"}},
		{[]string{"--", "--model"}, []string{"opencode", "--", "--model"}},
		{[]string{"--", "run", "-m", "other/x"}, []string{"opencode", "--", "run", "-m", "other/x"}},
	} {
		in.Args = tc.args
		plan, err := opencode.Launch(in)
		if err != nil || plan.Files != nil || plan.Env != nil || !slices.Equal(plan.Argv, tc.want) {
			t.Errorf("Launch(%q) = %+v, %v; want argv %q", tc.args, plan, err, tc.want)
		}
	}
	// Stale local catalogue: root/non-injecting launches still exec cleanly, while injected run/mini fail.
	in.Table = []models.Model{{Alias: "claude-sonnet-5-5"}}
	for _, tc := range []struct{ args, want []string }{
		{nil, []string{"opencode"}},
		{[]string{"."}, []string{"opencode", "."}},
		{[]string{"--continue"}, []string{"opencode", "--continue"}},
		{[]string{"run", "-m", "aiven/glm", "hi"}, []string{"opencode", "run", "-m", "aiven/glm", "hi"}},
	} {
		in.Args = tc.args
		plan, err := opencode.Launch(in)
		if err != nil || !slices.Equal(plan.Argv, tc.want) {
			t.Errorf("Launch(%q) with stale catalogue = %+v, %v; want %q", tc.args, plan, err, tc.want)
		}
	}
	for _, args := range [][]string{{"run", "hi"}, {"mini"}} {
		in.Args = args
		if _, err := opencode.Launch(
			in,
		); err == nil ||
			!strings.Contains(err.Error(), "refresh with setup") {
			t.Errorf("Launch(%q) with a default missing from the catalogue: %v", args, err)
		}
	}
	write(t, configPath(in), `{`)
	in.Args = []string{"run", "hi"}
	if _, err := opencode.Launch(
		in,
	); err == nil ||
		strings.Contains(err.Error(), "refresh with setup") {
		t.Errorf("Launch with an unreadable opencode.json: %v", err)
	}
}

func TestReadyChecksTheProvider(t *testing.T) {
	in := input(t)
	if _, err := opencode.Ready(in.UserHome, "", baseURL); err == nil {
		t.Error("Ready before setup")
	}
	setUp(t, in)
	if needsEnv, err := opencode.Ready(in.UserHome, "", baseURL); err != nil || needsEnv {
		t.Errorf("Ready after setup = %v, %v", needsEnv, err)
	}
	if _, err := opencode.Ready(in.UserHome, "", "https://other.example"); err == nil {
		t.Error("Ready for another gateway")
	}
	wired := configPath(in)
	data, err := os.ReadFile(wired)
	if err != nil {
		t.Fatal(err)
	}
	write(
		t,
		wired,
		strings.ReplaceAll(string(data), creds.Rel(baseURL), creds.Rel(config.DefaultBaseURL)),
	)
	if _, err := opencode.Ready(in.UserHome, "", baseURL); err == nil {
		t.Error("Ready with another gateway's key helper")
	}
	write(t, wired, string(data))
	provider := func(npm, apiKey, models string) string {
		return `{"provider":{"aiven":{"npm":"` + npm + `","options":{"baseURL":"` + baseURL + `/v1","apiKey":"` + apiKey +
			`"},"models":` + models + `}}}`
	}
	for name, data := range map[string]string{
		"another package":    provider("@ai-sdk/anthropic", opencode.APIKey(baseURL), `{"glm":{}}`),
		"another key source": provider("@ai-sdk/openai-compatible", "{env:AIVEN_AI_GATEWAY_KEY}", `{"glm":{}}`),
		"no models":          provider("@ai-sdk/openai-compatible", opencode.APIKey(baseURL), `{}`),
		"Claude over Chat Completions": provider(
			"@ai-sdk/openai-compatible", opencode.APIKey(baseURL), `{"glm":{},"claude-sonnet":{}}`,
		),
		"another model over Messages": provider(
			"@ai-sdk/openai-compatible", opencode.APIKey(baseURL),
			`{"glm":{"provider":{"npm":"@ai-sdk/anthropic"}}}`,
		),
		"unreadable": `{`,
	} {
		write(t, configPath(in), data)
		if _, err := opencode.Ready(in.UserHome, "", baseURL); err == nil {
			t.Errorf("Ready with %s", name)
		}
	}
}

// OpenCode reads opencode.jsonc over opencode.json, so the provider goes where it has the last word.
func TestSetupWritesTheJSONCFileWhenOneExists(t *testing.T) {
	in := input(t)
	jsonc := filepath.Join(in.UserHome, ".config", "opencode", "opencode.jsonc")
	for _, both := range []bool{false, true} {
		if both {
			write(t, configPath(in), `{"model": "openai/gpt"}`)
		}
		write(t, jsonc, "{\n  // mine\n  \"theme\": \"dark\"\n}\n")
		plan, err := opencode.Setup(in)
		if err != nil || len(plan.Files) != 1 || plan.Files[0].Path != jsonc {
			t.Fatalf("both=%v: plan = %+v, %v", both, plan, err)
		}
		write(t, jsonc, string(plan.Files[0].Data))
		if cfg := decode(t, plan.Files[0]); cfg["theme"] != "dark" || cfg["provider"] == nil {
			t.Errorf("both=%v: opencode.jsonc = %v", both, cfg)
		}
		if _, err := opencode.Ready(in.UserHome, "", baseURL); err != nil {
			t.Errorf("both=%v: Ready = %v", both, err)
		}
		if _, err := opencode.Launch(in); err != nil {
			t.Errorf("both=%v: Launch = %v", both, err)
		}
	}
}

// OpenCode reads only a file named opencode.jsonc, so a directory of that name leaves opencode.json in charge.
func TestSetupSkipsAJSONCDirectory(t *testing.T) {
	in := input(t)
	write(t, configPath(in), `{"model": "openai/gpt"}`)
	if err := os.Mkdir(
		filepath.Join(in.UserHome, ".config", "opencode", "opencode.jsonc"),
		0o700,
	); err != nil {
		t.Fatal(err)
	}
	plan, err := opencode.Setup(in)
	if err != nil || len(plan.Files) != 1 || plan.Files[0].Path != configPath(in) {
		t.Fatalf("plan = %+v, %v", plan, err)
	}
}

// OpenCode roots its configuration at XDG_CONFIG_HOME when that is set, so setup, launch and Ready do too.
func TestSetupLaunchAndReadyFollowXDGConfigHome(t *testing.T) {
	in := input(t)
	in.ConfigHome = filepath.Join(in.UserHome, "xdg")
	setUp(t, in)
	if _, err := os.Stat(filepath.Join(in.UserHome, ".config")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("setup wrote under ~/.config: %v", err)
	}
	if _, err := opencode.Ready(in.UserHome, in.ConfigHome, baseURL); err != nil {
		t.Errorf("Ready = %v", err)
	}
	if _, err := opencode.Ready(in.UserHome, "", baseURL); err == nil {
		t.Error("Ready read the XDG root without XDG_CONFIG_HOME")
	}
	if _, err := opencode.Launch(in); err != nil {
		t.Errorf("Launch = %v", err)
	}
	in.ConfigHome = "xdg"
	t.Chdir(in.UserHome)
	if _, err := opencode.Setup(
		in,
	); err == nil ||
		!strings.Contains(err.Error(), "XDG_CONFIG_HOME is not an absolute path") {
		t.Errorf("Setup with a relative XDG_CONFIG_HOME: %v", err)
	}
	in.Args = []string{"run", "hi"}
	if _, err := opencode.Launch(in); err == nil || !strings.Contains(err.Error(), "XDG_CONFIG_HOME") {
		t.Errorf("Launch with a relative XDG_CONFIG_HOME: %v", err)
	}
	if _, err := opencode.Ready(
		in.UserHome,
		in.ConfigHome,
		baseURL,
	); err == nil ||
		!strings.Contains(err.Error(), "XDG_CONFIG_HOME") {
		t.Errorf("Ready with a relative XDG_CONFIG_HOME: %v", err)
	}
}

// OpenCode reads opencode.json too, and adds models from every file, so a provider setup once wrote there goes.
func TestSetupRemovesTheProviderFromTheFileOpenCodeReadsFirst(t *testing.T) {
	in := input(t)
	jsonc := filepath.Join(in.UserHome, ".config", "opencode", "opencode.jsonc")
	for _, tc := range []struct{ before, after string }{
		{`{"theme":"dark","provider":{"aiven":{"models":{"old":{}}},"other":{"name":"Other"}}}`, `{"provider":{"other":{"name":"Other"}},"theme":"dark"}`},
		{`{"theme":"dark","provider":{"aiven":{"models":{"old":{}}}}}`, `{"theme":"dark"}`},
		{`{"theme":"dark","providers":{"aiven":{},"other":{"name":"Other"}}}`, `{"providers":{"other":{"name":"Other"}},"theme":"dark"}`},
		{`{"provider":{"aiven":{}},"providers":{"aiven":{}}}`, `{}`},
	} {
		write(t, configPath(in), tc.before)
		write(t, jsonc, "{}\n")
		plan, err := opencode.Setup(in)
		if err != nil || len(plan.Files) != 2 || plan.Files[0].Path != jsonc ||
			plan.Files[1].Path != configPath(in) ||
			!plan.Files[1].Backup ||
			plan.Files[1].Reference == nil {
			t.Fatalf("plan = %+v, %v", plan, err)
		}
		write(t, configPath(in), string(plan.Files[1].Data))
		if got := decode(t, plan.Files[1]); !reflect.DeepEqual(got, decodeString(t, tc.after)) {
			t.Errorf("opencode.json = %v, want %s", got, tc.after)
		}
	}
}

func decodeString(t *testing.T, data string) map[string]any {
	t.Helper()
	var v map[string]any
	if err := json.Unmarshal([]byte(data), &v); err != nil {
		t.Fatal(err)
	}
	return v
}

// Without a home, the relative path would name a file in the working directory.
func TestReadyAndLaunchRefuseAMissingHome(t *testing.T) {
	in := input(t)
	setUp(t, in)
	t.Chdir(in.UserHome)
	if _, err := opencode.Ready("", "", baseURL); err == nil || !errors.Is(err, config.ErrNoHome) {
		t.Errorf("Ready without a home: %v", err)
	}
	in.UserHome = ""
	in.Args = []string{"run", "hi"}
	if _, err := opencode.Launch(in); err == nil || !errors.Is(err, config.ErrNoHome) {
		t.Errorf("Launch without a home: %v", err)
	}
}

func TestSetupAndModelForUseExplicitSelection(t *testing.T) {
	t.Parallel()
	in := input(t)
	in.Table = append(in.Table, models.Model{Alias: "glm-5"})
	sel := harness.ModelSelection{Preset: models.PresetOpenWeight}
	if got := opencode.ModelFor(in.Table, sel); got != "aiven/glm-5" {
		t.Fatalf("ModelFor(preset) = %q, want aiven/glm-5", got)
	}
	in.Default = true
	in.Selection = harness.ModelSelection{Model: "gpt-sol"}
	if got := opencode.ModelFor(in.Table, in.Selection); got != "aiven/gpt-sol" {
		t.Fatalf("ModelFor(custom) = %q, want aiven/gpt-sol", got)
	}
	if got := setUp(t, in); got["model"] != "aiven/gpt-sol" {
		t.Fatalf("opencode.json model = %v", got["model"])
	}
	lp, err := opencode.Launch(in)
	if err != nil || !slices.Equal(lp.Argv, []string{"opencode"}) {
		t.Fatalf("Launch(root) = %v, %v", lp.Argv, err)
	}
	in.Args = []string{"run", "hi"}
	lp, err = opencode.Launch(in)
	if err != nil || !slices.Equal(lp.Argv, []string{"opencode", "run", "-m", "aiven/gpt-sol", "hi"}) {
		t.Fatalf("Launch(selected run) = %v, %v", lp.Argv, err)
	}
	in.Selection = harness.ModelSelection{Model: "retired-model"}
	lp, err = opencode.Launch(in)
	if err != nil ||
		!slices.Equal(lp.Argv, []string{"opencode", "run", "-m", "aiven/claude-sonnet", "hi"}) {
		t.Fatalf("Launch(ungranted fallback) = %v, %v", lp.Argv, err)
	}
	in.Selection = harness.ModelSelection{Model: "gpt-sol"}
	in.Args = []string{"-m", "aiven/glm"}
	lp, err = opencode.Launch(in)
	if err != nil || !slices.Equal(lp.Argv, []string{"opencode", "-m", "aiven/glm"}) {
		t.Fatalf("Launch(native args) = %v, %v", lp.Argv, err)
	}
}

func TestModelArgsInjectsRunAndMiniOnly(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ args, want []string }{
		{nil, nil},
		{[]string{"run", "hi"}, []string{"run", "-m", "m", "hi"}},
		{[]string{"mini", "--continue"}, []string{"mini", "-m", "m", "--continue"}},
		{[]string{"run", "-m", "other/x", "hi"}, []string{"run", "-m", "other/x", "hi"}},
		{[]string{"-p", "run"}, []string{"-p", "run"}},
		{[]string{"-p", "mini"}, []string{"-p", "mini"}},
		{[]string{"-p", "hi", "run", "do"}, []string{"-p", "hi", "run", "-m", "m", "do"}},
	} {
		if got := opencode.ModelArgs(tc.args, "m"); !slices.Equal(got, tc.want) {
			t.Errorf("ModelArgs(%q) = %q, want %q", tc.args, got, tc.want)
		}
	}
}

func TestAivenModelAlias(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		in    string
		alias string
		ok    bool
	}{
		{"aiven/claude-sonnet", "claude-sonnet", true},
		{"aiven/claude-sonnet#high", "claude-sonnet", true},
		{"aiven/gpt-5.4#reasoning#x", "gpt-5.4", true},
		{"aiven/", "", true},
		{"aiven/#high", "", true},
		{"anthropic/claude-sonnet", "", false},
		{"", "", false},
	} {
		alias, ok := opencode.AivenModelAlias(tc.in)
		if alias != tc.alias || ok != tc.ok {
			t.Errorf("AivenModelAlias(%q) = (%q, %v), want (%q, %v)", tc.in, alias, ok, tc.alias, tc.ok)
		}
	}
}

func TestLaunchRootNativeModelWarningsAndCatalogueChecks(t *testing.T) {
	t.Parallel()

	t.Run(
		"unset native model warns on interactive root forms and stays silent on run/mini/meta/subcommands",
		func(t *testing.T) {
			t.Parallel()
			in := input(t)
			setUp(t, in)
			for _, args := range [][]string{
				nil,
				{"."},
				{"/tmp/project"},
				{"--continue"},
				{"-p", "run"},
				{"-p", "mini"},
			} {
				in.Args = args
				plan, err := opencode.Launch(in)
				if err != nil {
					t.Fatalf("Launch(%q): %v", args, err)
				}
				if len(plan.Warnings) != 1 ||
					!strings.Contains(plan.Warnings[0], "interactive opencode uses its own configured model") ||
					!strings.Contains(plan.Warnings[0], "aiven-ai-gateway opencode run <message>") {
					t.Errorf("Launch(%q) warnings = %q", args, plan.Warnings)
				}
			}
			for _, args := range [][]string{
				{"run", "hi"},
				{"mini"},
				{"--help"},
				{"--version"},
				{"--wizard"},
				{"--completions", "bash"},
				{"-m", "other/x"},
				{"/tmp/project", "-m", "other/x"},
				{"models"},
				{"auth", "login"},
				{"service", "status"},
			} {
				in.Args = args
				plan, err := opencode.Launch(in)
				if err != nil || len(plan.Warnings) != 0 {
					t.Errorf("Launch(%q) = warnings %q, err %v; want silent success", args, plan.Warnings, err)
				}
			}
		},
	)

	t.Run(
		"non-Aiven native model warns with global filename and ignores stale Aiven preference",
		func(t *testing.T) {
			t.Parallel()
			in := input(t)
			setUp(t, in)
			write(
				t,
				configPath(in),
				`{"model":"anthropic/native-default","provider":{"aiven":{"models":{"claude-sonnet":{}}}}}`,
			)
			in.Selection = harness.ModelSelection{Model: "gpt-sol"} // absent from configured provider list
			in.Command = "avn-aig"
			plan, err := opencode.Launch(in)
			if err != nil {
				t.Fatalf("Launch(root): %v", err)
			}
			if len(plan.Warnings) != 1 ||
				!strings.Contains(plan.Warnings[0], "global opencode.json model (anthropic/native-default)") ||
				!strings.Contains(plan.Warnings[0], "'avn-aig opencode run <message>'") {
				t.Errorf("warnings = %q", plan.Warnings)
			}
			// JSONC override reports global opencode.jsonc.
			jsonc := filepath.Join(in.UserHome, ".config", "opencode", "opencode.jsonc")
			write(t, jsonc, `{"model":"openai/native","provider":{"aiven":{"models":{"claude-sonnet":{}}}}}`)
			plan, err = opencode.Launch(in)
			if err != nil || len(plan.Warnings) != 1 ||
				!strings.Contains(plan.Warnings[0], "global opencode.jsonc model (openai/native)") {
				t.Errorf("jsonc Launch = warnings %q, err %v", plan.Warnings, err)
			}
		},
	)

	t.Run("valid Aiven native model and #variant stay silent", func(t *testing.T) {
		t.Parallel()
		for _, model := range []string{"aiven/claude-sonnet", "aiven/claude-sonnet#high"} {
			in := input(t)
			setUp(t, in)
			write(
				t,
				configPath(in),
				`{"model":"`+model+`","provider":{"aiven":{"models":{"claude-sonnet":{}}}}}`,
			)
			for _, args := range [][]string{nil, {"."}, {"--continue"}, {"-p", "run"}} {
				in.Args = args
				plan, err := opencode.Launch(in)
				if err != nil || len(plan.Warnings) != 0 {
					t.Errorf(
						"%s Launch(%q) = warnings %q, err %v; want silent success",
						model,
						args,
						plan.Warnings,
						err,
					)
				}
			}
		}
	})

	t.Run(
		"stale Aiven native default fails root launch before exec while meta/subcommands succeed",
		func(t *testing.T) {
			t.Parallel()
			for _, model := range []string{"aiven/retired", "aiven/retired#high", "aiven/"} {
				in := input(t)
				setUp(t, in)
				write(
					t,
					configPath(in),
					`{"model":"`+model+`","provider":{"aiven":{"models":{"claude-sonnet":{}}}}}`,
				)
				for _, args := range [][]string{nil, {"."}, {"--continue"}, {"-p", "mini"}} {
					in.Args = args
					if _, err := opencode.Launch(in); err == nil ||
						!strings.Contains(err.Error(), "selected default is absent from the configured catalogue") {
						t.Errorf("%s Launch(%q) err = %v, want absent-catalogue error", model, args, err)
					}
				}
				for _, args := range [][]string{{"--help"}, {"auth", "login"}, {"models"}} {
					in.Args = args
					if plan, err := opencode.Launch(in); err != nil || len(plan.Warnings) != 0 {
						t.Errorf(
							"%s Launch(%q) = warnings %q, err %v; want silent success",
							model,
							args,
							plan.Warnings,
							err,
						)
					}
				}
			}
		},
	)
}

// OpenCode v2 compacts a model without a limit against its own 200k-token default, so a long
// window must reach it even when the gateway lists no output limit. OpenCode v1 keeps the output
// limit free in the window and compacts once a step's tokens reach the rest, so the fallback must
// leave a short window room for the prompt.
func TestSetupBoundsTheOutputLimitOfAWindowWithoutOne(t *testing.T) {
	// step is a small first exchange, which must not trigger compaction on a window of 8,000 or more.
	const step = 1_000
	windows := []struct {
		alias           string
		context, output int
	}{
		{"long", 1_000_000, 32_000},
		{"sol", 400_000, 32_000},
		{"medium", 32_000, 8_000},
		{"short", 8_000, 2_000},
		{"tiny", 3, 1},
	}
	in := input(t)
	in.Table = nil
	for _, w := range windows {
		in.Table = append(in.Table, models.Model{Alias: w.alias, Context: ptr(w.context)})
	}
	providers := setUp(t, in)["provider"].(map[string]any)
	list := providers["aiven"].(map[string]any)["models"].(map[string]any)
	for _, w := range windows {
		got, _ := list[w.alias].(map[string]any)["limit"].(map[string]any)
		want := map[string]any{"context": float64(w.context), "output": float64(w.output)}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s limit = %v, want %v", w.alias, got, want)
		}
		context, _ := got["context"].(float64)
		output, _ := got["output"].(float64)
		room := openCodeV1Usable(int(context), int(output))
		if room <= 0 || w.context >= 8_000 && step >= room {
			t.Errorf("%s: OpenCode v1 compacts at %d tokens", w.alias, room)
		}
	}
}

// openCodeV1Usable is the step size at which OpenCode v1 compacts a model with these limits and
// no input limit or reserve set (usable in session/overflow.ts, maxOutputTokens in
// provider/transform.ts, both v1.17.12): the window less the output limit, capped at 32,000,
// where an output limit of 0 counts as that cap.
func openCodeV1Usable(context, output int) int {
	const outputTokenMax = 32_000
	reserved := min(output, outputTokenMax)
	if reserved == 0 {
		reserved = outputTokenMax
	}
	return max(0, context-reserved)
}

// A config written before Claude models moved to Messages keeps its aiven/<alias> default: rerunning
// setup rewrites only the aiven provider, and the selector still names a model in it.
func TestSetupMovesAnExistingClaudeDefaultToMessages(t *testing.T) {
	in := input(t)
	in.Table = []models.Model{{Alias: "claude-sonnet-5-5"}, {Alias: "glm"}}
	write(t, configPath(in), `{
  "model": "aiven/claude-sonnet-5-5",
  "provider": {
    "aiven": {
      "npm": "@ai-sdk/openai-compatible",
      "options": {"baseURL": "`+baseURL+`/v1", "apiKey": "`+opencode.APIKey(baseURL)+`"},
      "models": {"claude-sonnet-5-5": {"name": "claude-sonnet-5-5"}, "glm": {"name": "glm"}}
    }
  }
}`)
	if _, err := opencode.Ready(in.UserHome, "", baseURL); err == nil {
		t.Error("Ready with Claude over Chat Completions; setup would not be offered")
	}
	got := setUp(t, in)
	providers := got["provider"].(map[string]any)
	list := providers["aiven"].(map[string]any)["models"].(map[string]any)
	claude, _ := list["claude-sonnet-5-5"].(map[string]any)
	if got["model"] != "aiven/claude-sonnet-5-5" || len(providers) != 1 ||
		!reflect.DeepEqual(claude["provider"], map[string]any{"npm": "@ai-sdk/anthropic"}) ||
		list["glm"].(map[string]any)["provider"] != nil {
		t.Errorf("opencode.json = %v", got)
	}
	if _, err := opencode.Ready(in.UserHome, "", baseURL); err != nil {
		t.Errorf("Ready after setup: %v", err)
	}
	alias, ok := opencode.AivenModelAlias(got["model"].(string))
	if !ok || list[alias] == nil {
		t.Errorf("default %v names no configured model", got["model"])
	}
	in.Args = []string{"run", "hi"}
	in.Selection = harness.ModelSelection{Model: "claude-sonnet-5-5"}
	plan, err := opencode.Launch(in)
	if err != nil || !slices.Contains(plan.Argv, "aiven/claude-sonnet-5-5") {
		t.Errorf("Launch = %v, %v", plan.Argv, err)
	}
}

// OpenCode v2 lets providers.aiven hide provider.aiven, so setup removes it and keeps the user's own.
func TestSetupRemovesTheAivenProviderThatWouldHideItsOwn(t *testing.T) {
	in := input(t)
	write(t, configPath(in), `{"providers":{"aiven":{},"other":{"name":"Other"}}}`)
	got := setUp(t, in)
	want := map[string]any{"other": map[string]any{"name": "Other"}}
	if !reflect.DeepEqual(got["providers"], want) || got["provider"] == nil {
		t.Errorf("opencode.json = %v", got)
	}
}

func TestLaunchAndReadyRefuseAnAivenEntryUnderProviders(t *testing.T) {
	in := input(t)
	setUp(t, in)
	data, err := os.ReadFile(configPath(in))
	if err != nil {
		t.Fatal(err)
	}
	write(t, configPath(in), strings.Replace(string(data), `{`, `{"providers":{"aiven":{}},`, 1))
	in.Args = []string{"run", "hi"}
	if _, err := opencode.Launch(in); err == nil || !strings.Contains(err.Error(), "rerun setup") {
		t.Errorf("Launch error = %v", err)
	}
	if _, err := opencode.Ready(
		in.UserHome,
		"",
		baseURL,
	); err == nil ||
		!strings.Contains(err.Error(), "rerun setup") {
		t.Errorf("Ready error = %v", err)
	}
}

func TestReadyRefusesAnAivenEntryUnderProvidersInTheOtherFile(t *testing.T) {
	in := input(t)
	setUp(t, in)
	data, err := os.ReadFile(configPath(in))
	if err != nil {
		t.Fatal(err)
	}
	write(t, configPath(in)+"c", string(data))
	write(t, configPath(in), `{"providers":{"aiven":{}}}`)
	_, err = opencode.Ready(in.UserHome, "", baseURL)
	if err == nil || !strings.Contains(err.Error(), configPath(in)+" has") {
		t.Errorf("Ready error = %v", err)
	}
}

func TestLaunchAndReadyAcceptOtherEntriesUnderProviders(t *testing.T) {
	in := input(t)
	setUp(t, in)
	data, err := os.ReadFile(configPath(in))
	if err != nil {
		t.Fatal(err)
	}
	write(t, configPath(in), strings.Replace(string(data), `{`, `{"providers":{"other":{}},`, 1))
	in.Args = []string{"run", "hi"}
	if _, err := opencode.Launch(in); err != nil {
		t.Errorf("Launch error = %v", err)
	}
	if _, err := opencode.Ready(in.UserHome, "", baseURL); err != nil {
		t.Errorf("Ready error = %v", err)
	}
}
