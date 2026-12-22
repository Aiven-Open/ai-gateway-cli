// Copyright (c) 2026 Aiven, Helsinki, Finland. https://aiven.io/

package omp_test

import (
	"errors"
	"fmt"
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
	"github.com/aiven-open/ai-gateway-cli/internal/harness/omp"
	"github.com/aiven-open/ai-gateway-cli/internal/models"
)

const (
	baseURL = "https://gateway.example"
	key     = "sk-test-valid"
)

// granted holds one model per protocol, out of order.
func granted() []models.Model {
	return []models.Model{
		{Alias: "glm"},
		{Alias: "gpt-sol", Name: "GPT Sol"},
		{Alias: "claude-sonnet", Name: "Claude Sonnet"},
	}
}

func input(t *testing.T) harness.Input {
	t.Helper()
	return harness.Input{Table: granted(), BaseURL: baseURL, UserHome: t.TempDir()}
}

func agentPath(home, name string) string { return filepath.Join(home, ".omp", "agent", name) }

func write(t *testing.T, path, data string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
}

func decode(t *testing.T, f harness.File) map[string]any {
	t.Helper()
	var v map[string]any
	if err := yaml.Unmarshal(f.Data, &v); err != nil {
		t.Fatalf("%s: %v", f.Path, err)
	}
	if strings.Contains(string(f.Data), key) {
		t.Errorf("%s holds the key:\n%s", f.Path, f.Data)
	}
	return v
}

// setUp runs Setup and writes its files, as setup does after its preview.
func setUp(t *testing.T, in harness.Input) harness.Plan {
	t.Helper()
	plan, err := omp.Setup(in)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range plan.Files {
		write(t, f.Path, string(f.Data))
	}
	return plan
}

func aivenOf(t *testing.T, f harness.File) map[string]any {
	t.Helper()
	providers, _ := decode(t, f)["providers"].(map[string]any)
	aiven, _ := providers["aiven"].(map[string]any)
	return aiven
}

func TestSetupAddsTheProviderWithEachModelOnItsProtocol(t *testing.T) {
	in := input(t)
	plan := setUp(t, in)
	if len(plan.Files) != 1 || plan.Files[0].Path != agentPath(in.UserHome, "models.yml") ||
		!plan.Files[0].Backup ||
		!plan.Files[0].Models ||
		plan.Argv != nil ||
		plan.Env != nil {
		t.Fatalf("plan = %+v", plan)
	}
	aiven := aivenOf(t, plan.Files[0])
	entry := func(id, name, api, url string) any {
		return map[string]any{"id": id, "name": name, "api": api, "baseUrl": url}
	}
	want := []any{
		entry("claude-sonnet", "Claude Sonnet", "anthropic-messages", baseURL),
		entry("glm", "glm", "openai-completions", baseURL+"/v1"),
		entry("gpt-sol", "GPT Sol", "openai-responses", baseURL+"/v1"),
	}
	if aiven["baseUrl"] != baseURL+"/v1" || aiven["auth"] != "apiKey" ||
		!strings.HasPrefix(aiven["apiKey"].(string), "!") ||
		!reflect.DeepEqual(aiven["models"], want) {
		t.Errorf("aiven = %v", aiven)
	}
}

// OMP runs an apiKey starting with ! as a command; the helper reads its own gateway's key file and nothing else.
func TestAPIKeyRunsTheKeyHelper(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the helper is a POSIX shell command")
	}
	in := input(t)
	helper := strings.TrimPrefix(aivenOf(t, setUp(t, in).Files[0])["apiKey"].(string), "!")
	// Only another gateway's key file first: the helper must not read it.
	if _, err := creds.Write(
		in.UserHome,
		config.DefaultBaseURL,
		"sk-test-other",
		fsutil.WriteAtomic,
	); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, want string
		ok         bool
	}{{"environment", "", false}, {"key file", key + "\n", true}} {
		if tc.name == "key file" {
			if _, err := creds.Write(in.UserHome, baseURL, key, fsutil.WriteAtomic); err != nil {
				t.Fatal(err)
			}
		}
		cmd := exec.Command("/bin/sh", "-c", helper)
		cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + in.UserHome, creds.EnvVar + "=sk-test-env"}
		if out, err := cmd.Output(); (err == nil) != tc.ok || string(out) != tc.want {
			t.Errorf("%s: helper printed %q (%v), want %q", tc.name, out, err, tc.want)
		}
	}
}

func TestSetupKeepsTheUsersYAMLAndTheDefaultUnlessAsked(t *testing.T) {
	in := input(t)
	write(t, agentPath(in.UserHome, "models.yaml"), `# my providers
providers:
  local: # on this machine
    baseUrl: http://localhost
  aiven:
    models: [{id: old}]
    x: 1
other: true
`)
	write(
		t,
		agentPath(in.UserHome, "config.yaml"),
		"enabledModels: [local/*]\nmodelRoles:\n  default: local/qwen\n  smol: local/tiny\n",
	)
	plan := setUp(t, in)
	if len(plan.Files) != 1 || plan.Files[0].Path != agentPath(in.UserHome, "models.yaml") {
		t.Fatalf("plan = %+v", plan)
	}
	got := decode(t, plan.Files[0])
	if got["other"] != true ||
		!reflect.DeepEqual(
			got["providers"].(map[string]any)["local"],
			map[string]any{"baseUrl": "http://localhost"},
		) {
		t.Errorf("models.yaml = %v", got)
	}
	if aiven := aivenOf(t, plan.Files[0]); aiven["x"] != nil || len(aiven["models"].([]any)) != 3 {
		t.Errorf("aiven = %v", aiven)
	}
	for _, c := range []string{"# my providers", "# on this machine"} {
		if !strings.Contains(string(plan.Files[0].Data), c) {
			t.Errorf("comment %q lost:\n%s", c, plan.Files[0].Data)
		}
	}
	in.Default = true
	plan = setUp(t, in)
	if len(plan.Files) != 2 || plan.Files[1].Path != agentPath(in.UserHome, "config.yaml") ||
		!plan.Files[1].Backup {
		t.Fatalf("plan = %+v", plan)
	}
	want := map[string]any{
		"enabledModels": []any{"local/*"},
		"modelRoles":    map[string]any{"default": "aiven/claude-sonnet", "smol": "local/tiny"},
	}
	if got := decode(t, plan.Files[1]); !reflect.DeepEqual(got, want) {
		t.Errorf("config.yaml = %v, want %v", got, want)
	}
}

func TestSetupStartsFromAnEmptyOrCommentOnlyFile(t *testing.T) {
	for name, data := range map[string]string{"empty": "", "comments only": "# nothing yet\n", "null": "~\n"} {
		t.Run(name, func(t *testing.T) {
			in := input(t)
			write(t, agentPath(in.UserHome, "models.yml"), data)
			plan := setUp(t, in)
			if aiven := aivenOf(t, plan.Files[0]); len(aiven["models"].([]any)) != 3 {
				t.Errorf("models.yml = %s", plan.Files[0].Data)
			}
			if name == "comments only" && !strings.Contains(string(plan.Files[0].Data), "# nothing yet") {
				t.Errorf("comment lost:\n%s", plan.Files[0].Data)
			}
		})
	}
}

func TestSetupRefusesFilesItCannotMerge(t *testing.T) {
	for _, tc := range []struct{ name, file, data, want string }{
		{"legacy models", "models.json", `{}`, "awaits native OMP migration"},
		{"legacy settings", "settings.json", `{}`, "awaits native OMP migration"},
		{"models malformed", "models.yml", "providers: [", "not a YAML object"},
		{"models a list", "models.yml", "- a\n", "not a YAML object"},
		{"providers not a mapping", "models.yml", "providers: [a]\n", "must be a direct YAML mapping"},
		{"two documents", "models.yml", "a: 1\n---\nb: 2\n", "one YAML mapping"},
		{"alias into the provider", "models.yml", "providers:\n  aiven: &p {x: 1}\n  copy: *p\n", "cannot preserve YAML"},
		{"config malformed", "config.yml", "modelRoles: [", "not a YAML object"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := input(t)
			write(t, agentPath(in.UserHome, tc.file), tc.data)
			if _, err := omp.Setup(in); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
		})
	}
	in := input(t)
	in.UserHome = ""
	if _, err := omp.Setup(in); err == nil || !errors.Is(err, config.ErrNoHome) {
		t.Errorf("Setup without a home: %v", err)
	}
}

// A legacy file is OMP's to migrate; once the native file exists, it is ignored.
func TestSetupIgnoresALegacyFileBesideTheNativeOne(t *testing.T) {
	in := input(t)
	write(t, agentPath(in.UserHome, "models.json"), `{}`)
	write(t, agentPath(in.UserHome, "models.yml"), "{}\n")
	if _, err := omp.Setup(in); err != nil {
		t.Error(err)
	}
}

func TestLaunchAddsTheDefaultModelOnlyWithoutNativeArgs(t *testing.T) {
	in := input(t)
	if _, err := omp.Launch(in); err == nil {
		t.Error("Launch added a model setup did not configure")
	}
	setUp(t, in)
	for _, tc := range []struct{ args, want []string }{
		{nil, []string{"omp", "--model", "aiven/claude-sonnet"}},
		{[]string{"-p", "hi"}, []string{"omp", "--model", "aiven/claude-sonnet", "-p", "hi"}},
		{[]string{"commit"}, []string{"omp", "commit"}},
		{[]string{"-m", "aiven/glm"}, []string{"omp", "-m", "aiven/glm"}},
		{[]string{"plugin", "list"}, []string{"omp", "plugin", "list"}},
	} {
		in.Args = tc.args
		plan, err := omp.Launch(in)
		if err != nil || plan.Files != nil || plan.Env != nil || !slices.Equal(plan.Argv, tc.want) {
			t.Errorf("Launch(%q) = %+v, %v; want argv %q", tc.args, plan, err, tc.want)
		}
	}
	in.Args = nil
	in.Table = []models.Model{{Alias: "claude-sonnet-5-5"}}
	if _, err := omp.Launch(in); err == nil || !strings.Contains(err.Error(), "refresh with setup") {
		t.Errorf("Launch with a default missing from the catalogue: %v", err)
	}
	write(t, agentPath(in.UserHome, "models.yml"), "providers: [")
	if _, err := omp.Launch(in); err == nil || strings.Contains(err.Error(), "refresh with setup") {
		t.Errorf("Launch with an unreadable models.yml: %v", err)
	}
}

func TestReadyChecksEachModelsProtocolAndTheKeySource(t *testing.T) {
	in := input(t)
	if _, err := omp.Ready(in.UserHome, baseURL, nil); err == nil {
		t.Error("Ready before setup")
	}
	setUp(t, in)
	if needsEnv, err := omp.Ready(in.UserHome, baseURL, nil); err != nil || needsEnv {
		t.Errorf("Ready after setup = %v, %v", needsEnv, err)
	}
	if _, err := omp.Ready(in.UserHome, "https://other.example", nil); err == nil {
		t.Error("Ready for another gateway")
	}
	wired := agentPath(in.UserHome, "models.yml")
	data, err := os.ReadFile(wired)
	if err != nil {
		t.Fatal(err)
	}
	write(
		t,
		wired,
		strings.ReplaceAll(string(data), creds.Rel(baseURL), creds.Rel(config.DefaultBaseURL)),
	)
	if _, err := omp.Ready(in.UserHome, baseURL, nil); err == nil {
		t.Error("Ready with another gateway's key helper")
	}
	write(t, wired, string(data))
	path := agentPath(in.UserHome, "models.yml")
	manual := "providers:\n  aiven:\n    apiKey: " + creds.EnvVar + "\n    auth: apiKey\n    models:\n" +
		"      - {id: glm, api: openai-completions, baseUrl: " + baseURL + "/v1}\n" +
		"      - {id: claude-sonnet, api: anthropic-messages, baseUrl: " + baseURL + "}\n"
	write(t, path, manual)
	if needsEnv, err := omp.Ready(in.UserHome, baseURL, nil); err != nil || !needsEnv {
		t.Errorf("Ready with an environment key = %v, %v", needsEnv, err)
	}
	for name, data := range map[string]string{
		"model on the wrong protocol": strings.Replace(manual, "api: anthropic-messages", "api: openai-completions", 1),
		"model at another base":       strings.Replace(manual, "baseUrl: "+baseURL+"}", "baseUrl: "+baseURL+"/v1}", 1),
		"model without an id":         strings.Replace(manual, "{id: glm, ", "{", 1),
		"another key source":          strings.Replace(manual, creds.EnvVar, "sk-literal", 1),
		"another auth":                strings.Replace(manual, "auth: apiKey", "auth: oauth", 1),
		"no models":                   "providers:\n  aiven: {apiKey: " + creds.EnvVar + ", auth: apiKey, models: []}\n",
	} {
		write(t, path, data)
		if _, err := omp.Ready(in.UserHome, baseURL, nil); err == nil {
			t.Errorf("Ready with %s", name)
		}
	}
	write(t, path, manual)
	write(t, agentPath(in.UserHome, "config.yml"), "modelRoles: [")
	if _, err := omp.Ready(in.UserHome, baseURL, nil); err == nil {
		t.Error("Ready with an unreadable config.yml")
	}
}

// Without a home, the relative paths would name files in the working directory.
func TestReadyAndLaunchRefuseAMissingHome(t *testing.T) {
	in := input(t)
	setUp(t, in)
	t.Chdir(in.UserHome)
	if _, err := omp.Ready("", baseURL, nil); err == nil || !errors.Is(err, config.ErrNoHome) {
		t.Errorf("Ready without a home: %v", err)
	}
	in.UserHome = ""
	if _, err := omp.Launch(in); err == nil || !errors.Is(err, config.ErrNoHome) {
		t.Errorf("Launch without a home: %v", err)
	}
}

const project = "0f8fad5b-d9cb-469f-a165-70867728950e"

// signIn is a sign-in profile as setup --idp hands it on; the launcher path has a space, which the line quotes.
func signIn(projectID string) *harness.IdP {
	return &harness.IdP{
		Profile: "work", ProjectID: projectID, Gateway: baseURL,
		Command: filepath.Join(string(filepath.Separator), "opt", "my tools", "aiven-ai-gateway"),
	}
}

// With a sign-in profile the provider runs the token command for the profile and sends the pinned project; a single
// project profile sends no selector, and a key setup afterwards drops the selector with the rest of the provider.
func TestSetupWithASignInProfileRunsTheTokenCommand(t *testing.T) {
	t.Parallel()
	for name, projectID := range map[string]string{"project pinned": project, "single project": ""} {
		in := input(t)
		in.IdP = signIn(projectID)
		line, err := in.IdP.CommandLine(runtime.GOOS)
		if err != nil {
			t.Fatal(err)
		}
		plan := setUp(t, in)
		if !plan.UsesIdP {
			t.Errorf("%s: plan does not claim the sign-in", name)
		}
		aiven := aivenOf(t, plan.Files[0])
		headers, _ := aiven["headers"].(map[string]any)
		if aiven["apiKey"] != "!"+line || aiven["auth"] != "apiKey" ||
			projectID != "" && !reflect.DeepEqual(headers, map[string]any{"X-Aiven-Project": projectID}) ||
			projectID == "" && aiven["headers"] != nil {
			t.Errorf("%s: aiven = %v", name, aiven)
		}
		f := plan.Files[0]
		if !f.Reference("apikey", "!"+line) || !f.Reference("x-aiven-project", project) ||
			f.Reference("apikey", omp.APIKey(baseURL)) {
			t.Errorf("%s: the preview reference does not match the sign-in wiring", name)
		}
		if needsEnv, err := omp.Ready(in.UserHome, baseURL, in.IdP); err != nil || needsEnv {
			t.Errorf("%s: Ready = %v, %v", name, needsEnv, err)
		}
		if _, err := omp.Ready(in.UserHome, baseURL, nil); err == nil {
			t.Errorf("%s: a key launch accepted the token command", name)
		}
		other := *in.IdP
		other.ProjectID = "1f8fad5b-d9cb-469f-a165-70867728950e"
		if _, err := omp.Ready(
			in.UserHome,
			baseURL,
			&other,
		); err == nil ||
			!strings.Contains(err.Error(), "selects project") {
			t.Errorf("%s: Ready for another project: %v", name, err)
		}
		if launch, err := omp.Launch(in); err != nil || !launch.UsesIdP || launch.Env != nil {
			t.Errorf("%s: launch %+v, %v", name, launch, err)
		}
		in.IdP = nil
		if aiven := aivenOf(
			t,
			setUp(t, in).Files[0],
		); aiven["headers"] != nil ||
			aiven["apiKey"] != omp.APIKey(baseURL) {
			t.Errorf("%s: key setup after sign-in: %v", name, aiven)
		}
	}
}

// OMP keeps API keys saved with /login in agent.db and may retry a refused request with one, so a key saved for the
// aiven provider is reported, from the main file or its write-ahead log; a disabled key, a key for another provider
// holding the same text and another kind of aiven credential are not. The fixtures are SQLite files with OMP's
// auth_credentials schema, written by sqlite3.
func TestStoredKeyFindsAnActiveAivenAPIKeyInAgentDB(t *testing.T) {
	t.Parallel()
	for fixture, want := range map[string]bool{
		"active.db": true, "identity.db": true, "disabled.db": false, "others.db": false,
	} {
		data, err := os.ReadFile(filepath.Join("testdata", fixture))
		if err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{omp.AgentDB, omp.AgentDB + "-wal"} {
			home := t.TempDir()
			write(t, filepath.Join(home, filepath.FromSlash(name)), string(data))
			if got, err := omp.StoredKey(home); err != nil || got != want {
				t.Errorf("%s as %s: StoredKey = %v, %v; want %v", fixture, name, got, err, want)
			}
		}
	}
	if got, err := omp.StoredKey(t.TempDir()); err != nil || got {
		t.Errorf("no agent.db: StoredKey = %v, %v", got, err)
	}
}

func TestSetupAndModelForUseExplicitSelection(t *testing.T) {
	t.Parallel()
	in := input(t)
	in.Table = append(in.Table, models.Model{Alias: "glm-5"})
	sel := harness.ModelSelection{Preset: models.PresetOpenWeight}
	if got := omp.ModelFor(in.Table, sel); got != "aiven/glm-5" {
		t.Fatalf("ModelFor(preset) = %q, want aiven/glm-5", got)
	}
	in.Default = true
	in.Selection = harness.ModelSelection{Model: "gpt-sol"}
	if got := omp.ModelFor(in.Table, in.Selection); got != "aiven/gpt-sol" {
		t.Fatalf("ModelFor(custom) = %q, want aiven/gpt-sol", got)
	}
	plan := setUp(t, in)
	if got := decode(
		t,
		plan.Files[1],
	); got["modelRoles"].(map[string]any)["default"] != "aiven/gpt-sol" {
		t.Fatalf("config.yml = %v", got)
	}
	lp, err := omp.Launch(in)
	if err != nil || !slices.Equal(lp.Argv, []string{"omp", "--model", "aiven/gpt-sol"}) {
		t.Fatalf("Launch(selected) = %v, %v", lp.Argv, err)
	}
	in.Selection = harness.ModelSelection{Model: "retired-model"}
	lp, err = omp.Launch(in)
	if err != nil || !slices.Equal(lp.Argv, []string{"omp", "--model", "aiven/claude-sonnet"}) {
		t.Fatalf("Launch(ungranted fallback) = %v, %v", lp.Argv, err)
	}
	in.Selection = harness.ModelSelection{Model: "gpt-sol"}
	in.Args = []string{"--model", "aiven/glm"}
	lp, err = omp.Launch(in)
	if err != nil || !slices.Equal(lp.Argv, []string{"omp", "--model", "aiven/glm"}) {
		t.Fatalf("Launch(native args) = %v, %v", lp.Argv, err)
	}
}

func TestSetupWritesLimitsAndPricesWhenTheGatewayListsThem(t *testing.T) {
	in := input(t)
	f := func(v float64) *float64 { return &v }
	n := func(v int) *int { return &v }
	in.Table = []models.Model{
		{
			Alias: "claude-sonnet", Name: "Claude Sonnet", Context: n(1_000_000), MaxOutput: n(64_000),
			InUSD1M: f(3), OutUSD1M: f(15), CacheReadUSD1M: f(0.3), CacheWriteUSD1M: f(3.75),
		},
		{Alias: "glm", Context: n(200_000)},
	}
	list := aivenOf(t, setUp(t, in).Files[0])["models"].([]any)
	sonnet := map[string]any{
		"id": "claude-sonnet", "name": "Claude Sonnet", "api": "anthropic-messages",
		"baseUrl": baseURL, "contextWindow": 1_000_000, "maxTokens": 64_000,
		"cost": map[string]any{"input": 3, "output": 15, "cacheRead": 0.3, "cacheWrite": 3.75},
	}
	glm := map[string]any{
		"id": "glm", "name": "glm", "api": "openai-completions", "baseUrl": baseURL + "/v1",
		"contextWindow": 200_000,
	}
	if fmt.Sprint(list) != fmt.Sprint([]any{sonnet, glm}) {
		t.Errorf("models = %#v\nwant %#v", list, []any{sonnet, glm})
	}
}

// A rate the gateway lists as zero is a price, so a model free on one rate keeps the others. A
// model with every rate at zero, or with a base rate missing, has no price to write.
func TestSetupPricesAModelThatIsFreeOnOneRate(t *testing.T) {
	in := input(t)
	f := func(v float64) *float64 { return &v }
	in.Table = []models.Model{
		{
			Alias:           "free-input",
			InUSD1M:         f(0),
			OutUSD1M:        f(2.5),
			CacheReadUSD1M:  f(0.13),
			CacheWriteUSD1M: f(0.26),
		},
		{Alias: "free", InUSD1M: f(0), OutUSD1M: f(0), CacheReadUSD1M: f(0)},
		{Alias: "no-input-price", OutUSD1M: f(2.5), CacheReadUSD1M: f(0.13)},
	}
	costs := map[string]any{}
	for _, m := range aivenOf(t, setUp(t, in).Files[0])["models"].([]any) {
		e := m.(map[string]any)
		if c, ok := e["cost"]; ok {
			costs[e["id"].(string)] = c
		}
	}
	want := map[string]any{
		"free-input": map[string]any{"input": 0, "output": 2.5, "cacheRead": 0.13, "cacheWrite": 0.26},
	}
	if fmt.Sprint(costs) != fmt.Sprint(want) {
		t.Errorf("costs = %v\nwant %v", costs, want)
	}
}
