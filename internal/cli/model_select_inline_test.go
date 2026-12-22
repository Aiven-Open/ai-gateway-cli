// Copyright (c) 2026 Aiven, Helsinki, Finland. https://aiven.io/

package cli

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pelletier/go-toml/v2"

	"github.com/aiven-open/ai-gateway-cli/internal/config"
	"github.com/aiven-open/ai-gateway-cli/internal/creds"
	"github.com/aiven-open/ai-gateway-cli/internal/fsutil"
	"github.com/aiven-open/ai-gateway-cli/internal/gateway"
	"github.com/aiven-open/ai-gateway-cli/internal/harness"
	"github.com/aiven-open/ai-gateway-cli/internal/harness/claude"
	"github.com/aiven-open/ai-gateway-cli/internal/models"
)

func inlineSetupEnv(t *testing.T, url string) (config.Env, string) {
	t.Helper()
	home := filepath.Join(t.TempDir(), "home")
	work := filepath.Join(t.TempDir(), "work")
	for _, dir := range []string{home, work} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	return config.Env{
		BaseURL:  url,
		UserHome: home,
		WorkDir:  work,
		Environ:  []string{"PATH=/usr/bin:/bin", config.HomeVar + "=" + home},
	}, home
}

func inlineGateway(t *testing.T, catalogue string) (*httptest.Server, func() map[string][]string) {
	t.Helper()
	var mu sync.Mutex
	probes := map[string][]string{}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/v1/models" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"object":"list","data":` + catalogue + `}`))
			return
		}
		if r.Method == http.MethodPost {
			var body struct {
				Model string `json:"model"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			probes[r.URL.Path] = append(probes[r.URL.Path], body.Model)
			mu.Unlock()
			_, _ = w.Write([]byte(`{"id":"synthetic","choices":[],"content":[],"output":[]}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(srv.Close)
	return srv, func() map[string][]string {
		mu.Lock()
		defer mu.Unlock()
		out := make(map[string][]string, len(probes))
		for k, v := range probes {
			out[k] = append([]string(nil), v...)
		}
		return out
	}
}

type inlineSetupPrompter struct {
	scriptedSelector
	secret string
}

func (p *inlineSetupPrompter) ReadSecret(string) (string, error) {
	if p.secret == "" {
		return "", io.EOF
	}
	return p.secret, nil
}

// Pattern Y inline test:
// - Claude has an ungranted Bedrock ID in ~/.claude/settings.json (NOT aiven.settings.json!).
// - Beat 1 pre-selects all installed tools and badges Claude with `! ungranted: eu.anthropic.claude-sonnet-5.5` (never `new`).
// - Beat 2 resolves Claude's conflict inline without forcing [1/5]..[5/5] prompts across healthy tools!
// - Beat 3 toggles direct invocation ON for Claude (updating ~/.claude/settings.json) WITHOUT "setup write set changed during inspection"!
// - Zero raw ReadLine calls on TTY (sel.lines == 0).
// - Rail closes with └ before Review table & launch commands.
func TestInlinePatternYBadgesUserClaudeLayerResolvesInlineAndTogglesDirect(t *testing.T) {
	t.Parallel()
	srv, probes := inlineGateway(
		t,
		`[{"id":"claude-sonnet-5-5","owned_by":"Anthropic","context_window_tokens":1000000},{"id":"glm-5","owned_by":"Z.ai"},{"id":"gpt-6.1-sol","owned_by":"OpenAI"}]`,
	)
	env, home := inlineSetupEnv(t, srv.URL)
	userSettings := filepath.Join(home, ".claude", "settings.json")
	if err := os.MkdirAll(filepath.Dir(userSettings), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(
		userSettings,
		[]byte(`{"model":"eu.anthropic.claude-sonnet-5.5"}`),
		0o600,
	); err != nil {
		t.Fatal(err)
	}

	p := &inlineSetupPrompter{
		secret: "sk-test-inline-valid",
		scriptedSelector: scriptedSelector{
			answers: []selectAnswer{
				// Beat 1 (Harnesses): accept pre-selected pi(0), claude(3)
				{picked: []int{0, 3}},
				// Beat 2 (Models inline conflict fix): 0 = Switch Claude Code -> claude-sonnet-5-5 & use Recommended defaults
				{picked: []int{0}},
				// Beat 3 (Direct invocation): 0 = Yes — all 2 tools directly (default, toggles asDefault ON!)
				{picked: []int{0}},
				// Review table: 0 = Apply all
				{picked: []int{0}},
			},
		},
	}
	var stderr strings.Builder
	deps := inlineDeps(p, &stderr)
	deps.HTTP = srv.Client()

	code := Run(t.Context(), []string{"setup"}, env, deps)
	if code != 0 {
		t.Fatalf("exit %d, stderr:\n%s", code, stderr.String())
	}
	if p.lines != 0 {
		t.Errorf("inline TTY invoked raw ReadLine %d times, want 0", p.lines)
	}
	// Verify Beat 1 pre-selected all tools and accurately badged Claude's ~/.claude/settings.json conflict.
	if len(p.asked) < 4 {
		t.Fatalf("asked %d menus, want 4", len(p.asked))
	}
	beat1 := p.asked[0]
	for _, opt := range beat1.options {
		if !opt.picked {
			t.Errorf("Beat 1 option %q not pre-selected", opt.label)
		}
		if opt.label == "Claude Code" &&
			!strings.Contains(opt.detail, "! ungranted: eu.anthropic.claude-sonnet-5.5") {
			t.Errorf("Beat 1 Claude badge = %q, want ungranted badge", opt.detail)
		}
	}
	// Verify Beat 2 resolved conflict in ONE menu (no [1/2]..[2/2] penalty).
	beat2 := p.asked[1]
	if !strings.Contains(beat2.options[0].label, "Switch Claude Code -> claude-sonnet-5-5") {
		t.Errorf("Beat 2 option 0 = %q", beat2.options[0].label)
	}
	// Verify ~/.claude/settings.json was cleanly updated without "setup write set changed during inspection".
	data, err := os.ReadFile(userSettings)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"claude-sonnet-5-5[1m]"`) {
		t.Errorf("~/.claude/settings.json not updated: %s", data)
	}
	// Verify rail opened and closed BEFORE Review table and Start a session.
	out := stderr.String()
	if !strings.Contains(out, "┌") || !strings.Contains(out, "└") {
		t.Errorf("missing rail start/end glyphs:\n%s", out)
	}
	endIdx := strings.Index(out, "└")
	tableIdx := strings.Index(out, "Default provider  ")
	launchIdx := strings.Index(out, "aiven-ai-gateway claude")
	if endIdx < 0 || tableIdx < endIdx || launchIdx < endIdx {
		t.Errorf("rail did not close before Review table & launch commands:\n%s", out)
	}
	// Verify probes hit claude-sonnet-5-5.
	gotProbes := probes()
	if !slices.Contains(gotProbes["/v1/messages"], "claude-sonnet-5-5") {
		t.Errorf("probes = %v", gotProbes)
	}
}

// Verify Back navigation (Review -> Beat 3 -> Beat 2 -> Beat 1 -> Forward) sends ZERO duplicate probes
// for already-verified (protocol, model) pairs and writes nothing until final Apply.
func TestInlineBackNavigationMemoizesProbesAndUsesInlineEnvKeyMenu(t *testing.T) {
	t.Parallel()
	srv, probes := inlineGateway(
		t,
		`[{"id":"claude-sonnet-5-5","owned_by":"Anthropic"},{"id":"glm-5","owned_by":"Z.ai"}]`,
	)
	env, home := inlineSetupEnv(t, srv.URL)
	env.Environ = append(env.Environ, creds.EnvVar+"=sk-test-env-key-1234567890")

	p := &inlineSetupPrompter{
		scriptedSelector: scriptedSelector{
			answers: []selectAnswer{
				// Env-key inline menu (zero raw [y/N]!): 0 = Use AIVEN_AI_GATEWAY_KEY
				{picked: []int{0}},
				// Beat 1: select opencode (index 1)
				{picked: []int{1}},
				// Beat 2 (Models): 1 = Open-weight (glm-5)
				{picked: []int{1}},
				// Beat 3 (Direct): 1 = No
				{picked: []int{1}},
				// Review: errBack -> returns to Beat 3!
				{err: errBack},
				// Beat 3 again: 0 = Yes (direct opencode!)
				{picked: []int{0}},
				// Review again: 0 = Apply
				{picked: []int{0}},
			},
		},
	}
	var stderr strings.Builder
	deps := inlineDeps(p, &stderr)
	deps.HTTP = srv.Client()

	code := Run(t.Context(), []string{"setup"}, env, deps)
	if code != 0 {
		t.Fatalf("exit %d, stderr:\n%s", code, stderr.String())
	}
	if p.lines != 0 {
		t.Errorf("inline TTY used ReadLine %d times (expected inline env-key menu)", p.lines)
	}
	// Memoized probe: /v1/chat/completions with glm-5 must have been probed ONCE, not twice!
	gotProbes := probes()
	if got := gotProbes["/v1/chat/completions"]; len(got) != 1 || got[0] != "glm-5" {
		t.Errorf("chat completions probes = %v, want exactly [glm-5] (memoized across Back)", got)
	}
	// Both opencode.json default model AND ai-gateway-models.json should be written cleanly.
	pref, err := config.LoadModelPref(home, srv.URL, "opencode")
	if err != nil || pref != "glm-5" {
		t.Errorf("persisted opencode pref = %q, %v; want glm-5", pref, err)
	}
	ocData, err := os.ReadFile(filepath.Join(home, ".config", "opencode", "opencode.json"))
	if err != nil || !strings.Contains(string(ocData), `"aiven/glm-5"`) {
		t.Errorf("opencode.json after toggling direct ON = %s (%v)", ocData, err)
	}
}

// Verify project .claude/settings.local.json ungranted model is badged in Beat 1.
func TestInlineBeat1BadgesProjectLocalClaudeLayer(t *testing.T) {
	t.Parallel()
	srv, _ := inlineGateway(t, `[{"id":"glm-5","owned_by":"Z.ai"}]`)
	env, _ := inlineSetupEnv(t, srv.URL)
	projLocal := filepath.Join(env.WorkDir, ".claude", "settings.local.json")
	if err := os.MkdirAll(filepath.Dir(projLocal), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(
		projLocal,
		[]byte(`{"env":{"ANTHROPIC_MODEL":"claude-retired"}}`),
		0o600,
	); err != nil {
		t.Fatal(err)
	}

	p := &inlineSetupPrompter{
		secret: "sk-test-inline-valid",
		scriptedSelector: scriptedSelector{
			answers: []selectAnswer{
				{err: errCancelled},
			},
		},
	}
	var stderr strings.Builder
	deps := inlineDeps(p, &stderr)
	deps.HTTP = srv.Client()

	code := Run(t.Context(), []string{"setup"}, env, deps)
	if code != 1 {
		t.Fatalf("exit %d, want 1 on cancel", code)
	}
	if len(p.asked) != 1 {
		t.Fatalf("asked %d menus, want 1", len(p.asked))
	}
	foundBadge := false
	for _, opt := range p.asked[0].options {
		if opt.label == "Claude Code" && strings.Contains(opt.detail, "! ungranted: claude-retired") {
			foundBadge = true
		}
	}
	if !foundBadge {
		t.Errorf(
			"Beat 1 did not badge project .claude/settings.local.json conflict: %+v",
			p.asked[0].options,
		)
	}
}

// Verify Customize per tool… opens a per-tool hub so the user can customize one harness (preserving
// Claude tier slots on custom picks) and select Done — continue without walking every tool, or enter
// Customize one by one… and step back to the hub.
func TestCustomizePerToolHubPicksOneToolThenDoneAndSupportsSequential(t *testing.T) {
	t.Parallel()
	srv, _ := inlineGateway(t, `[
		{"id":"claude-opus-5-5","owned_by":"Anthropic","context_length":1000000},
		{"id":"claude-sonnet-5-5","owned_by":"Anthropic","context_length":1000000},
		{"id":"claude-haiku-5-5","owned_by":"Anthropic","context_length":200000},
		{"id":"deepseek-v4.1-flash","owned_by":"DeepSeek","context_length":128000},
		{"id":"gpt-6.1-sol","owned_by":"OpenAI","context_length":1000000}
	]`)
	env, home := inlineSetupEnv(t, srv.URL)
	// Seed a stale ANTHROPIC_CUSTOM_MODEL_OPTION to verify custom pick overwrites it cleanly.
	aivenPath := filepath.Join(home, ".claude", "aiven.settings.json")
	if err := os.MkdirAll(filepath.Dir(aivenPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(
		aivenPath,
		[]byte(`{"env":{"ANTHROPIC_CUSTOM_MODEL_OPTION":"old-stale-model"}}`),
		0o600,
	); err != nil {
		t.Fatal(err)
	}

	p := &inlineSetupPrompter{
		secret: "sk-test-inline-valid",
		scriptedSelector: scriptedSelector{
			answers: []selectAnswer{
				// 0: Beat 1 (Harnesses): accept all 5 pre-selected (pi, opencode, codex, claude, omp)
				{picked: []int{0, 1, 2, 3, 4}},
				// 1: Beat 2 (Default model): 0=Recommended, 1=Anthropic, 2=OpenAI, 3=Open-weight, 4=Customize per tool…
				{picked: []int{4}},
				// 2: Customize hub: pick 5 = Customize one by one…
				{picked: []int{5}},
				// 3: Sequential [1/5] Pi: Esc back to Customize hub!
				{err: errBack},
				// 4: Customize hub: pick 3 = Claude Code directly!
				{picked: []int{3}},
				// 5: Claude Code menu: 0=Recommended defaults, 1=Choose models
				{picked: []int{1}},
				// 6: Choose models: Anthropic 0..2, DeepSeek 3, OpenAI 4; deepseek-v4.1-flash alone
				{picked: []int{3}},
				// 7: Customize hub (cursor now on 6 = Done — continue): press Enter on 6!
				{picked: []int{6}},
				// 8: Beat 3 (Default provider): 1 = No — only via launch
				{picked: []int{1}},
				// 9: Review: 0 = Apply all
				{picked: []int{0}},
			},
		},
	}
	var stderr strings.Builder
	deps := inlineDeps(p, &stderr)
	deps.HTTP = srv.Client()

	code := Run(t.Context(), []string{"setup"}, env, deps)
	if code != 0 {
		t.Fatalf("exit %d, stderr:\n%s", code, stderr.String())
	}
	if p.asked[1].title != "Default model" {
		t.Errorf("Beat 2 title = %q, want %q", p.asked[1].title, "Default model")
	}
	if !strings.Contains(p.asked[3].subtitle, "sets default for the launcher CLI") {
		t.Errorf("Pi subtitle = %q, want launcher CLI wording", p.asked[3].subtitle)
	}
	if p.asked[2].title != "Customize default model per tool" || p.asked[2].cursor != 0 {
		t.Errorf("initial hub = (%q, cursor=%d)", p.asked[2].title, p.asked[2].cursor)
	}
	if p.asked[7].cursor != 6 || p.asked[7].options[6].label != "Done — continue" {
		t.Errorf(
			"post-customize hub cursor = %d, opt[6] = %+v",
			p.asked[7].cursor,
			p.asked[7].options[6],
		)
	}
	if p.asked[7].options[3].detail != "deepseek-v4.1-flash" {
		t.Errorf("hub Claude detail = %q, want deepseek-v4.1-flash", p.asked[7].options[3].detail)
	}
	raw, err := os.ReadFile(aivenPath)
	if err != nil {
		t.Fatal(err)
	}
	var cfg map[string]any
	if err := json.Unmarshal(raw, &cfg); err != nil {
		t.Fatal(err)
	}
	envMap, _ := cfg["env"].(map[string]any)
	if cfg["model"] != "deepseek-v4.1-flash" ||
		envMap["ANTHROPIC_CUSTOM_MODEL_OPTION"] != "deepseek-v4.1-flash" ||
		envMap["ANTHROPIC_DEFAULT_SONNET_MODEL"] != "claude-sonnet-5-5" ||
		envMap["ANTHROPIC_DEFAULT_HAIKU_MODEL"] != "claude-haiku-5-5" ||
		envMap["ANTHROPIC_DEFAULT_OPUS_MODEL"] != "claude-opus-5-5" {
		t.Fatalf("unexpected Claude settings after custom hub pick: %v", cfg)
	}
}

const multiModelTestCatalogue = `[
	{"id":"claude-sonnet-5-5","owned_by":"Anthropic"},
	{"id":"glm-5","owned_by":"Z.ai"},
	{"id":"gpt-6.1-sol","owned_by":"OpenAI"}
]`

func readJSONKey(t *testing.T, path, key string) any {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var settings map[string]any
	if err := json.Unmarshal(raw, &settings); err != nil {
		t.Fatal(err)
	}
	return settings[key]
}

// Running setup from $HOME (WorkDir == UserHome) must treat ~/.claude/settings.json as the
// repairable user layer rather than a read-only project file.
func TestSetupClaudeUserConflictRepairFromHomeDirectory(t *testing.T) {
	t.Parallel()
	srv, _ := inlineGateway(t, multiModelTestCatalogue)
	env, home := inlineSetupEnv(t, srv.URL)
	env.WorkDir = home
	path := filepath.Join(home, ".claude", "settings.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"model":"retired-model"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	p := &inlineSetupPrompter{
		secret: "synthetic-key",
		scriptedSelector: scriptedSelector{answers: []selectAnswer{
			{picked: []int{1}}, // Recommended defaults, after Keep unchanged
			{picked: []int{0}}, // Write native default and repair user file
			{picked: []int{0}}, // Apply
		}},
	}
	var stderr strings.Builder
	deps := inlineDeps(p, &stderr)
	deps.HTTP = srv.Client()
	if code := Run(t.Context(), []string{"setup", "claude"}, env, deps); code != 0 {
		t.Fatalf("home-directory setup exit=%d, stderr:\n%s", code, stderr.String())
	}
	if model := readJSONKey(t, path, "model"); model != "claude-sonnet-5-5" {
		t.Errorf("user settings model = %v, want claude-sonnet-5-5", model)
	}
}

// Explicit launcher-only Claude setup choice must override a granted ~/.claude/settings.json model
// in both protocol probes and subsequent `claude.Launch`.
func TestSetupClaudeLauncherUsesExplicitSetupChoice(t *testing.T) {
	t.Parallel()
	srv, probes := inlineGateway(t, multiModelTestCatalogue)
	env, home := inlineSetupEnv(t, srv.URL)
	for _, setting := range []struct{ name, model string }{
		{"aiven.settings.json", "claude-sonnet-5-5"},
		{"settings.json", "glm-5"},
	} {
		path := filepath.Join(home, ".claude", setting.name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(`{"model":"`+setting.model+`"}`), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	var stderr strings.Builder
	p := &inlineSetupPrompter{
		secret: "synthetic-key",
		scriptedSelector: scriptedSelector{answers: []selectAnswer{
			{picked: []int{2}}, // Choose models, after Keep current and Recommended defaults
			{picked: []int{1}}, // gpt-6.1-sol: Anthropic 0, OpenAI 1, Z.ai 2
			{picked: []int{1}}, // Launch only
			{picked: []int{0}}, // Apply
		}},
	}
	deps := inlineDeps(p, &stderr)
	deps.HTTP = srv.Client()
	if code := Run(t.Context(), []string{"setup", "claude"}, env, deps); code != 0 {
		t.Fatalf("setup exit %d: %s", code, stderr.String())
	}
	if model := readJSONKey(
		t,
		filepath.Join(home, ".claude", "aiven.settings.json"),
		"model",
	); model != "gpt-6.1-sol" {
		t.Fatalf("dedicated model = %v, want gpt-6.1-sol", model)
	}
	launch, err := claude.Launch(claude.Input{
		BaseURL:  srv.URL,
		UserHome: home,
		WorkDir:  env.WorkDir,
		Table: []models.Model{
			{Alias: "claude-sonnet-5-5"},
			{Alias: "glm-5"},
			{Alias: "gpt-6.1-sol"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(launch.Env, "ANTHROPIC_MODEL=gpt-6.1-sol") ||
		!slices.Contains(probes()["/v1/messages"], "gpt-6.1-sol") {
		t.Errorf("launch env = %v, probes = %v; want gpt-6.1-sol", launch.Env, probes())
	}
}

// Unattended `--yes` setup carries on past an ungranted project .claude/settings.json model even when
// dedicated aiven.settings.json has a granted env.ANTHROPIC_MODEL that would otherwise mask it, probing the granted one.
func TestUnattendedSetupContinuesPastProjectClaudeConflictMaskedByDedicatedEnv(t *testing.T) {
	t.Parallel()
	srv, probes := inlineGateway(t, multiModelTestCatalogue)
	env, home := inlineSetupEnv(t, srv.URL)
	for path, body := range map[string]string{
		filepath.Join(home, ".claude", "aiven.settings.json"):  `{"env":{"ANTHROPIC_MODEL":"claude-sonnet-5-5"}}`,
		filepath.Join(env.WorkDir, ".claude", "settings.json"): `{"model":"retired-model"}`,
	} {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	var stderr strings.Builder
	deps := inlineDeps(&inlineSetupPrompter{secret: "synthetic-key"}, &stderr)
	deps.HTTP = srv.Client()
	code := Run(t.Context(), []string{"setup", "claude", "--yes"}, env, deps)
	_, keyErr := os.Stat(creds.Path(home, srv.URL))
	if got := probes()["/v1/messages"]; code != 0 || keyErr != nil ||
		!slices.Equal(got, []string{"claude-sonnet-5-5"}) {
		t.Errorf("unattended setup exit=%d, keyErr=%v, probes=%v; want 0, key saved, [claude-sonnet-5-5]",
			code, keyErr, probes())
	}
}

// Backing out of Customize one by one… must discard abandoned choices without leaking them into
// the hub draft or Apply, while backing out from Beat 3 must preserve committed hub choices.
func TestSequentialBackDiscardsAbandonedChoiceAndRetainsHubDraftAcrossBeat3Back(t *testing.T) {
	t.Parallel()
	srv, _ := inlineGateway(t, multiModelTestCatalogue)
	env, home := inlineSetupEnv(t, srv.URL)
	p := &inlineSetupPrompter{
		secret: "synthetic-key",
		scriptedSelector: scriptedSelector{answers: []selectAnswer{
			{picked: []int{0, 1}}, // Beat 1: Pi and OpenCode
			{picked: []int{4}},    // Beat 2: Customize per tool…
			{picked: []int{2}},    // Hub: Customize one by one…
			{picked: []int{1}},    // Sequential Pi: OpenAI (will be abandoned)
			{err: errBack},        // Sequential OpenCode -> Pi
			{err: errBack},        // Sequential Pi -> Hub (Pi choice discarded)
			{picked: []int{1}},    // Hub: OpenCode directly
			{picked: []int{2}},    // OpenCode: Open-weight (glm-5)
			{picked: []int{3}},    // Hub: Done — continue
			{err: errBack},        // Beat 3 -> Beat 2
			{picked: []int{4}},    // Beat 2 -> Customize per tool… (OpenCode still Open-weight!)
			{picked: []int{3}},    // Hub: Done — continue
			{picked: []int{0}},    // Beat 3: Yes — all 2 tools
			{picked: []int{0}},    // Review: Apply all
		}},
	}
	var stderr strings.Builder
	deps := inlineDeps(p, &stderr)
	deps.HTTP = srv.Client()
	if code := Run(t.Context(), []string{"setup"}, env, deps); code != 0 {
		t.Fatalf("setup exit %d: %s", code, stderr.String())
	}
	if p.asked[6].options[0].detail != "claude-sonnet-5-5 (default)" {
		t.Errorf("hub Pi detail after sequential Back = %q", p.asked[6].options[0].detail)
	}
	if p.asked[11].options[1].detail != "Open-weight" {
		t.Errorf("reopened hub OpenCode detail after Beat 3 Back = %q", p.asked[11].options[1].detail)
	}
	if got := readJSONKey(
		t,
		filepath.Join(home, ".pi", "agent", "settings.json"),
		"defaultModel",
	); got != "claude-sonnet-5-5" {
		t.Errorf("Pi native default = %v, want claude-sonnet-5-5", got)
	}
	if got := readJSONKey(
		t,
		filepath.Join(home, ".config", "opencode", "opencode.json"),
		"model",
	); got != "aiven/glm-5" {
		t.Errorf("OpenCode native default = %v, want aiven/glm-5", got)
	}
}

// Repeat setup must persist an explicit launcher preference even when it equals today's fallback.
func TestRepeatSetupPersistsExplicitCurrentDefaultPreference(t *testing.T) {
	t.Parallel()
	srv, _ := inlineGateway(t, multiModelTestCatalogue)
	env, home := inlineSetupEnv(t, srv.URL)
	var stderr strings.Builder
	seed := inlineDeps(&inlineSetupPrompter{secret: "synthetic-key"}, &stderr)
	seed.HTTP = srv.Client()
	if code := Run(t.Context(), []string{"setup", "opencode", "--yes"}, env, seed); code != 0 {
		t.Fatalf("initial unattended setup exit %d: %s", code, stderr.String())
	}
	stderr.Reset()
	p := &inlineSetupPrompter{
		secret: "synthetic-key",
		scriptedSelector: scriptedSelector{answers: []selectAnswer{
			{picked: []int{0}}, // Anthropic preset explicitly chosen
			{picked: []int{1}}, // Launch only
			{picked: []int{0}}, // Apply
		}},
	}
	deps := inlineDeps(p, &stderr)
	deps.HTTP = srv.Client()
	if code := Run(t.Context(), []string{"setup", "opencode"}, env, deps); code != 0 {
		t.Fatalf("setup exit %d: %s", code, stderr.String())
	}
	alias, err := config.LoadModelPref(home, srv.URL, "opencode")
	if err != nil || alias != "claude-sonnet-5-5" {
		t.Errorf("launcher preference = %q, %v; want claude-sonnet-5-5", alias, err)
	}
}

// Retaining defaults when a valid launcher preference exists must write that same model to the
// native default config and probe it consistently.
func TestSetupAlignsNativeDefaultAndProbeWithPersistedLauncherPreference(t *testing.T) {
	t.Parallel()
	srv, probes := inlineGateway(t, multiModelTestCatalogue)
	env, home := inlineSetupEnv(t, srv.URL)
	if err := config.SaveModelPrefs(
		home,
		srv.URL,
		map[string]string{"opencode": "glm-5"},
		nil,
	); err != nil {
		t.Fatal(err)
	}
	p := &inlineSetupPrompter{
		secret: "synthetic-key",
		scriptedSelector: scriptedSelector{answers: []selectAnswer{
			{picked: []int{0, 1}}, // Pi and OpenCode
			{picked: []int{0}},    // Recommended defaults
			{picked: []int{0}},    // Yes — all 2 tools
			{picked: []int{0}},    // Apply all
		}},
	}
	var stderr strings.Builder
	deps := inlineDeps(p, &stderr)
	deps.HTTP = srv.Client()
	if code := Run(t.Context(), []string{"setup"}, env, deps); code != 0 {
		t.Fatalf("setup exit %d: %s", code, stderr.String())
	}
	if model := readJSONKey(
		t,
		filepath.Join(home, ".config", "opencode", "opencode.json"),
		"model",
	); model != "aiven/glm-5" {
		t.Errorf("OpenCode native default = %v, want aiven/glm-5", model)
	}
	if !slices.Contains(probes()["/v1/chat/completions"], "glm-5") {
		t.Errorf("probes = %v, want glm-5 over Chat Completions", probes())
	}
}

// Choosing models takes the tiers from the catalogue, never from a pin the settings already hold.
func TestSetupClaudeChoosingModelsTakesTiersFromCatalogue(t *testing.T) {
	t.Parallel()
	srv, _ := inlineGateway(t, `[
		{"id":"claude-sonnet-4-5","owned_by":"Anthropic"},
		{"id":"claude-sonnet-5-5","owned_by":"Anthropic"},
		{"id":"glm-5","owned_by":"Z.ai"}
	]`)
	env, home := inlineSetupEnv(t, srv.URL)
	path := filepath.Join(home, ".claude", "aiven.settings.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(
		path,
		[]byte(`{"env":{"ANTHROPIC_DEFAULT_SONNET_MODEL":"claude-sonnet-4-5"}}`),
		0o600,
	); err != nil {
		t.Fatal(err)
	}
	p := &inlineSetupPrompter{
		secret: "synthetic-key",
		scriptedSelector: scriptedSelector{answers: []selectAnswer{
			{picked: []int{1}}, // Choose models, after Recommended defaults
			{picked: []int{2}}, // glm-5: Anthropic 0..1, Z.ai 2
			{picked: []int{1}}, // Launch only
			{picked: []int{0}}, // Apply
		}},
	}
	var stderr strings.Builder
	deps := inlineDeps(p, &stderr)
	deps.HTTP = srv.Client()
	if code := Run(t.Context(), []string{"setup", "claude"}, env, deps); code != 0 {
		t.Fatalf("setup exit %d: %s", code, stderr.String())
	}
	wired := readJSONKey(t, path, "env").(map[string]any)
	if got := wired["ANTHROPIC_DEFAULT_SONNET_MODEL"]; got != "claude-sonnet-5-5" {
		t.Errorf("Sonnet tier after choosing models = %q, want the catalogue's claude-sonnet-5-5", got)
	}
}

// Malformed ai-gateway-models.json must fail before probes or approval without saving a key or files.
func TestSetupMalformedModelPrefsRefusedBeforeApproval(t *testing.T) {
	t.Parallel()
	srv, probes := inlineGateway(t, multiModelTestCatalogue)
	env, home := inlineSetupEnv(t, srv.URL)
	prefsPath := config.ModelPrefsPath(home)
	if err := os.MkdirAll(filepath.Dir(prefsPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(prefsPath, []byte("{bad-json"), 0o600); err != nil {
		t.Fatal(err)
	}
	p := &inlineSetupPrompter{
		secret: "synthetic-key",
		scriptedSelector: scriptedSelector{answers: []selectAnswer{
			{picked: []int{2}}, // Open-weight (glm-5)
			{picked: []int{1}}, // Launch only
		}},
	}
	var stderr strings.Builder
	deps := inlineDeps(p, &stderr)
	deps.HTTP = srv.Client()
	code := Run(t.Context(), []string{"setup", "opencode"}, env, deps)
	if code == 0 || !strings.Contains(stderr.String(), "is not a valid model preference file") {
		t.Fatalf("exit=%d, stderr:\n%s", code, stderr.String())
	}
	if len(probes()) != 0 {
		t.Errorf("sent probes despite malformed prefs: %v", probes())
	}
	if _, err := os.Stat(creds.Path(home, srv.URL)); !os.IsNotExist(err) {
		t.Errorf("key saved despite malformed prefs: %v", err)
	}
}

// A post-approval SaveModelPrefs failure must still emit the finish summary naming completed files and backups.
func TestSetupModelPrefsWriteFailureReportsCompletedWrites(t *testing.T) {
	t.Parallel()
	srv, _ := inlineGateway(t, multiModelTestCatalogue)
	env, home := inlineSetupEnv(t, srv.URL)
	ocPath := filepath.Join(home, ".config", "opencode", "opencode.json")
	if err := os.MkdirAll(filepath.Dir(ocPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ocPath, []byte(`{"existing":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	p := &inlineSetupPrompter{
		secret: "synthetic-key",
		scriptedSelector: scriptedSelector{answers: []selectAnswer{
			{picked: []int{2}}, // Open-weight (glm-5)
			{picked: []int{1}}, // Launch only
			{picked: []int{0}}, // Apply
		}},
	}
	var stderr strings.Builder
	deps := inlineDeps(p, &stderr)
	deps.HTTP = srv.Client()
	prefsPath := config.ModelPrefsPath(home)
	deps.WriteFile = func(path string, data []byte, perm os.FileMode) error {
		if path == prefsPath {
			return errors.New("simulated prefs disk error")
		}
		return fsutil.WriteAtomic(path, data, perm)
	}
	code := Run(t.Context(), []string{"setup", "opencode"}, env, deps)
	out := stderr.String()
	if code == 0 ||
		!strings.Contains(out, "Setup finished with errors") ||
		!strings.Contains(out, "partially configured") ||
		!strings.Contains(out, "written: "+ocPath) ||
		!strings.Contains(out, ".bak") {
		t.Fatalf("exit=%d, stderr:\n%s", code, out)
	}
}

// Plain-mode per-tool direct-provider menu must reject tool names outside the offered subset,
// and plain-mode customize hub Enter default must match the inline cursor (Done — continue after edit).
func TestPlainCustomizeHubDefaultCursorAndDirectSubsetValidation(t *testing.T) {
	t.Parallel()
	srv, _ := inlineGateway(t, multiModelTestCatalogue)
	env, home := inlineSetupEnv(t, srv.URL)
	prompts := &plainSetupPrompter{
		secret: "synthetic-key",
		answers: []string{
			"pi,opencode", // Beat 1: select pi and opencode only
			"5",           // Beat 2: Customize per tool…
			"1",           // Hub: Pi
			"2",           // Pi: OpenAI (gpt-6.1-sol)
			"",            // Hub: Enter now defaults to 4 (Done — continue), matching inline cursor!
			"3",           // Beat 3: Choose per tool…
			"claude",      // Unoffered tool name -> must be rejected and re-prompted!
			"pi",          // Offered tool name -> accepted
			"1",           // Review: Apply all
		},
	}
	var stderr strings.Builder
	deps := Deps{
		Stderr:   &stderr,
		Stdout:   io.Discard,
		HTTP:     srv.Client(),
		Prompter: prompts,
		Runner:   allInstalled{},
	}
	code := Run(t.Context(), []string{"setup", "--plain"}, env, deps)
	out := stderr.String()
	if code != 0 {
		t.Fatalf("exit=%d, stderr:\n%s", code, out)
	}
	if !strings.Contains(out, "Choose from the list, for example 1,2 or pi,codex.") {
		t.Errorf("unoffered tool name was not rejected:\n%s", out)
	}
	if !slices.Contains(prompts.asked, `Choose model option (Enter for 4, or "back"): `) {
		t.Errorf("hub plain prompt did not default Enter to Done (4): %q", prompts.asked)
	}
	if got := readJSONKey(
		t,
		filepath.Join(home, ".pi", "agent", "settings.json"),
		"defaultModel",
	); got != "gpt-6.1-sol" {
		t.Errorf("Pi native default = %v, want gpt-6.1-sol", got)
	}
}

func TestUnattendedSetupPreservesAndValidatesCanonicalUserEnvModel(t *testing.T) {
	t.Parallel()
	const cat = `[
		{"id":"claude-sonnet-5-5","owned_by":"Anthropic"},
		{"id":"glm-5","owned_by":"Z.ai"}
	]`
	t.Run("keeps granted user ANTHROPIC_MODEL over dedicated ANTHROPIC_MODEL", func(t *testing.T) {
		t.Parallel()
		srv, probes := inlineGateway(t, cat)
		env, home := inlineSetupEnv(t, srv.URL)
		claudeDir := filepath.Join(home, ".claude")
		if err := os.MkdirAll(claudeDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(
			filepath.Join(claudeDir, "aiven.settings.json"),
			[]byte(`{"env":{"ANTHROPIC_MODEL":"claude-sonnet-5-5"}}`),
			0o600,
		); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(
			filepath.Join(claudeDir, "settings.json"),
			[]byte(`{"env":{"ANTHROPIC_MODEL":"glm-5"}}`),
			0o600,
		); err != nil {
			t.Fatal(err)
		}
		var stderr strings.Builder
		deps := inlineDeps(nil, &stderr)
		deps.Stdin = strings.NewReader("sk-test-inline-valid\n")
		deps.HTTP = srv.Client()
		code := Run(
			t.Context(),
			[]string{"setup", "claude", "--yes", "--key-stdin"},
			env,
			deps,
		)
		if code != 0 {
			t.Fatalf("exit %d, stderr:\n%s", code, stderr.String())
		}
		// The kept dedicated model is checked too, since it runs outside the user's own selection.
		got := slices.Sorted(slices.Values(probes()["/v1/messages"]))
		if !slices.Equal(got, []string{"claude-sonnet-5-5", "glm-5"}) {
			t.Errorf("Messages probes = %v, want [claude-sonnet-5-5 glm-5]", got)
		}
	})
	t.Run("refuses ungranted user ANTHROPIC_MODEL over dedicated ANTHROPIC_MODEL", func(t *testing.T) {
		t.Parallel()
		srv, probes := inlineGateway(t, cat)
		env, home := inlineSetupEnv(t, srv.URL)
		claudeDir := filepath.Join(home, ".claude")
		if err := os.MkdirAll(claudeDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(
			filepath.Join(claudeDir, "aiven.settings.json"),
			[]byte(`{"env":{"ANTHROPIC_MODEL":"claude-sonnet-5-5"}}`),
			0o600,
		); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(
			filepath.Join(claudeDir, "settings.json"),
			[]byte(`{"env":{"ANTHROPIC_MODEL":"retired-model"}}`),
			0o600,
		); err != nil {
			t.Fatal(err)
		}
		var stderr strings.Builder
		deps := inlineDeps(nil, &stderr)
		deps.Stdin = strings.NewReader("sk-test-inline-valid\n")
		deps.HTTP = srv.Client()
		code := Run(
			t.Context(),
			[]string{"setup", "claude", "--yes", "--key-stdin"},
			env,
			deps,
		)
		if code != 1 {
			t.Fatalf("exit %d, want 1; stderr:\n%s", code, stderr.String())
		}
		if got := probes()["/v1/messages"]; len(got) != 0 {
			t.Errorf("Messages probes = %v, want none", got)
		}
		if _, err := os.Stat(creds.Path(home, srv.URL)); !os.IsNotExist(err) {
			t.Errorf("key file should not be created on ungranted user refusal, stat err = %v", err)
		}
	})
}

func TestLauncherOnlyChoosingModelsTakesTiersFromCatalogue(t *testing.T) {
	t.Parallel()
	srv, probes := inlineGateway(t, `[
		{"id":"claude-opus-5-5","owned_by":"Anthropic"},
		{"id":"claude-sonnet-5-5","owned_by":"Anthropic"},
		{"id":"claude-sonnet-4-5","owned_by":"Anthropic"},
		{"id":"claude-haiku-5-5","owned_by":"Anthropic"},
		{"id":"glm-5","owned_by":"Z.ai"}
	]`)
	env, home := inlineSetupEnv(t, srv.URL)
	userSettings := filepath.Join(home, ".claude", "settings.json")
	if err := os.MkdirAll(filepath.Dir(userSettings), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(
		userSettings,
		[]byte(
			`{"model":"claude-sonnet-5-5","env":{"ANTHROPIC_DEFAULT_SONNET_MODEL":"claude-sonnet-4-5"}}`,
		),
		0o600,
	); err != nil {
		t.Fatal(err)
	}

	p := &inlineSetupPrompter{
		secret: "sk-test-inline-valid",
		scriptedSelector: scriptedSelector{
			answers: []selectAnswer{
				// Claude menu: 0=Keep current, 1=Recommended defaults, 2=Choose models
				{picked: []int{2}},
				// Choose models: Anthropic 0..3, Z.ai 4 = glm-5
				{picked: []int{4}},
				// Beat 3: 1 = No — only via launch
				{picked: []int{1}},
				// Review: 0 = Apply
				{picked: []int{0}},
			},
		},
	}
	var stderr strings.Builder
	deps := inlineDeps(p, &stderr)
	deps.HTTP = srv.Client()

	code := Run(t.Context(), []string{"setup", "claude"}, env, deps)
	if code != 0 {
		t.Fatalf("exit %d, stderr:\n%s", code, stderr.String())
	}
	if got := optionLabels(p.asked[0]); !slices.Equal(
		got, []string{"Keep current", "Recommended defaults", "Choose models"}) {
		t.Errorf("menu = %q", got)
	}
	if got := probes()["/v1/messages"]; !slices.Equal(got, []string{"glm-5"}) {
		t.Errorf("Messages probes = %v, want [glm-5]", got)
	}
	raw, err := os.ReadFile(filepath.Join(home, ".claude", "aiven.settings.json"))
	if err != nil {
		t.Fatal(err)
	}
	var cfg map[string]any
	if err := json.Unmarshal(raw, &cfg); err != nil {
		t.Fatal(err)
	}
	envMap, _ := cfg["env"].(map[string]any)
	if cfg["model"] != "glm-5" ||
		envMap["ANTHROPIC_CUSTOM_MODEL_OPTION"] != "glm-5" ||
		envMap["ANTHROPIC_DEFAULT_SONNET_MODEL"] != "claude-sonnet-5-5" {
		t.Fatalf("expected the catalogue's Sonnet tier with glm-5 custom pick, got %v", cfg)
	}
}

func TestBeat2RecommendedDefaultsShowsPersistedLauncherPreference(t *testing.T) {
	t.Parallel()
	srv, _ := inlineGateway(t, `[
		{"id":"claude-sonnet-5-5","owned_by":"Anthropic"},
		{"id":"glm-5","owned_by":"Z.ai"},
		{"id":"gpt-6.1-sol","owned_by":"OpenAI"}
	]`)
	env, home := inlineSetupEnv(t, srv.URL)
	if err := config.SaveModelPrefs(
		home,
		srv.URL,
		map[string]string{"opencode": "glm-5"},
		nil,
	); err != nil {
		t.Fatal(err)
	}
	p := &inlineSetupPrompter{
		secret: "sk-test-inline-valid",
		scriptedSelector: scriptedSelector{
			answers: []selectAnswer{
				// Beat 1: pi(0), opencode(1)
				{picked: []int{0, 1}},
				// Beat 2: cancel after inspecting Recommended defaults detail
				{err: errCancelled},
			},
		},
	}
	var stderr strings.Builder
	deps := inlineDeps(p, &stderr)
	deps.HTTP = srv.Client()

	code := Run(t.Context(), []string{"setup"}, env, deps)
	if code != 1 {
		t.Fatalf("exit %d, want 1", code)
	}
	if len(p.asked) < 2 || len(p.asked[1].options) == 0 {
		t.Fatalf("unexpected Beat 2 menus: %+v", p.asked)
	}
	detail := p.asked[1].options[0].detail
	if !strings.Contains(detail, "OpenCode: glm-5") {
		t.Errorf("Beat 2 Recommended defaults detail = %q, want OpenCode: glm-5", detail)
	}
}

func TestBeat2RecommendedDefaultsShowsClaudePresetAliasWhenDistinctFromPi(t *testing.T) {
	t.Parallel()
	srv, _ := inlineGateway(t, `[
		{"id":"claude-sonnet","owned_by":"Anthropic"},
		{"id":"claude-sonnet-4-5","owned_by":"Anthropic"}
	]`)
	env, _ := inlineSetupEnv(t, srv.URL)
	p := &inlineSetupPrompter{
		secret: "sk-test-inline-valid",
		scriptedSelector: scriptedSelector{
			answers: []selectAnswer{
				// Beat 1: pi(0), claude(3)
				{picked: []int{0, 3}},
				// Beat 2: cancel after inspecting Recommended defaults detail
				{err: errCancelled},
			},
		},
	}
	var stderr strings.Builder
	deps := inlineDeps(p, &stderr)
	deps.HTTP = srv.Client()

	if code := Run(t.Context(), []string{"setup"}, env, deps); code != 1 {
		t.Fatalf("exit %d, want 1", code)
	}
	detail := p.asked[1].options[0].detail
	if !strings.Contains(detail, "Claude Code: claude-sonnet-4-5") {
		t.Errorf("Beat 2 Recommended defaults detail = %q, want Claude Code: claude-sonnet-4-5", detail)
	}
}

func TestLauncherOnlyClaudeChoicesOverrideUserTierAndCustomPinsOnLaunch(t *testing.T) {
	t.Parallel()
	const cat = `[
		{"id":"claude-sonnet-5-5","owned_by":"Anthropic"},
		{"id":"claude-sonnet-4-5","owned_by":"Anthropic"},
		{"id":"gpt-6.1-sol","owned_by":"OpenAI"},
		{"id":"glm-5","owned_by":"Z.ai"}
	]`
	userJSON := `{"model":"claude-sonnet-5-5","env":{"ANTHROPIC_DEFAULT_SONNET_MODEL":"claude-sonnet-4-5","ANTHROPIC_CUSTOM_MODEL_OPTION":"gpt-6.1-sol"}}`

	t.Run("recommended defaults own the tier slots on launch", func(t *testing.T) {
		t.Parallel()
		srv, _ := inlineGateway(t, cat)
		env, home := inlineSetupEnv(t, srv.URL)
		userSettings := filepath.Join(home, ".claude", "settings.json")
		if err := os.MkdirAll(filepath.Dir(userSettings), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(userSettings, []byte(userJSON), 0o600); err != nil {
			t.Fatal(err)
		}
		p := &inlineSetupPrompter{
			secret: "sk-test-inline-valid",
			scriptedSelector: scriptedSelector{
				answers: []selectAnswer{
					// Claude menu: 0=Keep current, 1=Recommended defaults
					{picked: []int{1}},
					// Beat 3: 1 = No — only via launch
					{picked: []int{1}},
					// Review: 0 = Apply
					{picked: []int{0}},
				},
			},
		}
		var stderr strings.Builder
		deps := inlineDeps(p, &stderr)
		deps.HTTP = srv.Client()
		if code := Run(t.Context(), []string{"setup", "claude"}, env, deps); code != 0 {
			t.Fatalf("setup exit %d, stderr:\n%s", code, stderr.String())
		}
		runner := &inlineRunner{}
		launchDeps := Deps{Stderr: &stderr, HTTP: srv.Client(), Runner: runner}
		if code := Run(t.Context(), []string{"launch", "claude"}, env, launchDeps); code != 0 {
			t.Fatalf("launch exit %d, stderr:\n%s", code, stderr.String())
		}
		if !slices.Contains(runner.lastEnv, "ANTHROPIC_DEFAULT_SONNET_MODEL=claude-sonnet-5-5") ||
			!slices.Contains(runner.lastEnv, "ANTHROPIC_CUSTOM_MODEL_OPTION=") {
			t.Fatalf("expected Anthropic preset tier and blank custom option, got env %v", runner.lastEnv)
		}
	})

	t.Run(
		"choosing a model owns the custom option and tiers come from the catalogue",
		func(t *testing.T) {
			t.Parallel()
			srv, _ := inlineGateway(t, cat)
			env, home := inlineSetupEnv(t, srv.URL)
			userSettings := filepath.Join(home, ".claude", "settings.json")
			if err := os.MkdirAll(filepath.Dir(userSettings), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(userSettings, []byte(userJSON), 0o600); err != nil {
				t.Fatal(err)
			}
			p := &inlineSetupPrompter{
				secret: "sk-test-inline-valid",
				scriptedSelector: scriptedSelector{
					answers: []selectAnswer{
						// Claude menu: 0=Keep current, 1=Recommended defaults, 2=Choose models
						{picked: []int{2}},
						// Choose models: Anthropic 0..1, OpenAI 2, Z.ai 3 = glm-5
						{picked: []int{3}},
						// Beat 3: 1 = No — only via launch
						{picked: []int{1}},
						// Review: 0 = Apply
						{picked: []int{0}},
					},
				},
			}
			var stderr strings.Builder
			deps := inlineDeps(p, &stderr)
			deps.HTTP = srv.Client()
			if code := Run(t.Context(), []string{"setup", "claude"}, env, deps); code != 0 {
				t.Fatalf("setup exit %d, stderr:\n%s", code, stderr.String())
			}
			runner := &inlineRunner{}
			launchDeps := Deps{Stderr: &stderr, HTTP: srv.Client(), Runner: runner}
			if code := Run(t.Context(), []string{"launch", "claude"}, env, launchDeps); code != 0 {
				t.Fatalf("launch exit %d, stderr:\n%s", code, stderr.String())
			}
			if !slices.Contains(runner.lastEnv, "ANTHROPIC_DEFAULT_SONNET_MODEL=claude-sonnet-5-5") ||
				!slices.Contains(runner.lastEnv, "ANTHROPIC_CUSTOM_MODEL_OPTION=glm-5") {
				t.Fatalf(
					"expected custom glm-5 and the catalogue's claude-sonnet-5-5 tier, got env %v",
					runner.lastEnv,
				)
			}
		},
	)
}

type inlineRunner struct {
	lastEnv []string
}

func (*inlineRunner) LookPath(name string) (string, error) { return "/usr/bin/" + name, nil }
func (r *inlineRunner) Exec(_ string, _ []string, env []string) error {
	r.lastEnv = append([]string(nil), env...)
	return nil
}

type plainSetupPrompter struct {
	secret  string
	answers []string
	asked   []string
	idx     int
}

func (p *plainSetupPrompter) ReadSecret(string) (string, error) {
	return p.secret, nil
}

func (p *plainSetupPrompter) ReadLine(prompt string) (string, error) {
	p.asked = append(p.asked, prompt)
	if p.idx >= len(p.answers) {
		return "", io.EOF
	}
	a := p.answers[p.idx]
	p.idx++
	return a, nil
}

// A change cancelled at review saves nothing, even when another selected tool is already up to date.
func TestSetupCancelledChangeLeavesSavedKeyAlone(t *testing.T) {
	srv, _ := inlineGateway(t, multiModelTestCatalogue)
	env, home := inlineSetupEnv(t, srv.URL)
	run := func(secret string, want int, answers ...selectAnswer) string {
		p := &inlineSetupPrompter{secret: secret, scriptedSelector: scriptedSelector{answers: answers}}
		var stderr strings.Builder
		deps := inlineDeps(p, &stderr)
		deps.HTTP = srv.Client()
		deps.Stdin = strings.NewReader(secret + "\n")
		if code := Run(t.Context(), []string{"setup", "--key-stdin"}, env, deps); code != want {
			t.Fatalf("exit %d, want %d: %s", code, want, stderr.String())
		}
		return stderr.String()
	}
	// Pi and OpenCode, recommended defaults, Yes for all, then Apply.
	run("synthetic-key", 0, pick(0, 1), pick(0), pick(0), pick(0))
	if err := os.Remove(filepath.Join(home, ".config", "opencode", "opencode.json")); err != nil {
		t.Fatal(err)
	}
	// Pi is now up to date; OpenCode needs a change, and Cancel stops the run.
	out := run("rotated-key", 1, pick(0, 1), pick(0), pick(0), pick(3))
	got, err := os.ReadFile(creds.Path(home, srv.URL))
	if err != nil || string(got) != "synthetic-key\n" {
		t.Errorf("key file = %q, %v; want the key from before the run", got, err)
	}
	if !strings.Contains(out, "not saved by this run; existing key files unchanged") ||
		strings.Contains(out, "Saving the key") {
		t.Errorf("summary does not say the key was not saved:\n%s", out)
	}
}

func pick(picked ...int) selectAnswer { return selectAnswer{picked: picked} }

// basicChecks runs n Messages checks against handler through checkProtocols and returns their results.
func basicChecks(
	t *testing.T,
	n int,
	cache map[probeKey]probeResult,
	handler http.HandlerFunc,
) []protocolCheck {
	t.Helper()
	srv := httptest.NewServer(handler)
	defer srv.Close()
	plan := protocolPlan{deps: map[string][]probeKey{}}
	for i := range n {
		pk := probeKey{protocol: models.Messages, model: fmt.Sprintf("model-%d", i)}
		plan.checks = append(plan.checks, protocolCheck{key: pk})
	}
	run := &setupRun{p: newPresenter(config.Env{}, Deps{Stderr: io.Discard}, true)}
	gw := gateway.Client{HTTP: srv.Client(), BaseURL: srv.URL}
	checkProtocols(t.Context(), gw, "sk-test-checks", nil, plan, run, cache)
	return run.checks
}

// Not parallel: it shortens probeBudget.
func TestBasicChecksStopAtTheirSharedBudget(t *testing.T) {
	defer func(d time.Duration) { probeBudget = d }(probeBudget)
	probeBudget = 200 * time.Millisecond
	var posts atomic.Int32
	checks := basicChecks(t, maxConcurrentProbes+2, nil, func(_ http.ResponseWriter, r *http.Request) {
		posts.Add(1)
		select { // an unread request body hides the client's hang-up, so the wait is bounded here
		case <-r.Context().Done():
		case <-time.After(time.Second):
		}
	})
	if posts.Load() != maxConcurrentProbes {
		t.Errorf("%d checks sent, want %d", posts.Load(), maxConcurrentProbes)
	}
	for _, c := range checks {
		if c.err == nil ||
			!strings.Contains(c.err.Error(), "not finished: the basic checks together took longer than") {
			t.Errorf("%s: err = %v", c.key.model, c.err)
		}
	}
}

// A failed check is not remembered, so the same choice after Back sends it again; a passed one is not repeated.
func TestFailedBasicCheckIsSentAgainAfterBack(t *testing.T) {
	t.Parallel()
	var posts atomic.Int32
	cache := map[probeKey]probeResult{}
	for round, wantErr := range []bool{true, false, false} {
		checks := basicChecks(t, 1, cache, func(w http.ResponseWriter, _ *http.Request) {
			if posts.Add(1) == 1 {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			_, _ = w.Write([]byte(`{"id":"synthetic","type":"message","content":[]}`))
		})
		if (checks[0].err != nil) != wantErr {
			t.Fatalf("round %d: err = %v", round, checks[0].err)
		}
	}
	if posts.Load() != 2 {
		t.Errorf("%d checks sent, want 2", posts.Load())
	}
}

// The Claude Code catalogues below list their models as numbered here.
const (
	// Anthropic 0 haiku, 1 opus, 2 sonnet; DeepSeek 3; Google 4; OpenAI 5.
	claudeMixCatalogue = `[
	{"id":"claude-opus-5-5","owned_by":"Anthropic"},
	{"id":"claude-sonnet-5-5","owned_by":"Anthropic"},
	{"id":"claude-haiku-5-5","owned_by":"Anthropic"},
	{"id":"deepseek-v4.1-flash","owned_by":"DeepSeek"},
	{"id":"gemini-4-neon","owned_by":"Google"},
	{"id":"gpt-6-astra","owned_by":"OpenAI"}
]`
	// Alibaba 0 (1 in plain mode), Anthropic 1, DeepSeek 2, Google 3, Moonshot AI 4, OpenAI 5, Z.ai 6.
	claudeWideCatalogue = `[
	{"id":"claude-sonnet-5-5","owned_by":"Anthropic"},
	{"id":"deepseek-v4.1-flash","owned_by":"DeepSeek"},
	{"id":"gemini-4-neon","owned_by":"Google"},
	{"id":"glm-5","owned_by":"Z.ai"},
	{"id":"gpt-6-astra","owned_by":"OpenAI"},
	{"id":"kimi-k3","owned_by":"Moonshot AI"},
	{"id":"qwen3-coder-480b","owned_by":"Alibaba"}
]`
	// Anthropic 0 fable, 1 haiku, 2 opus 4.6, 3 opus 5.5, 4 sonnet; Google 5.
	claudeFableCatalogue = `[
	{"id":"claude-opus-5-5","owned_by":"Anthropic"},
	{"id":"claude-opus-4-6","owned_by":"Anthropic"},
	{"id":"claude-sonnet-5-5","owned_by":"Anthropic"},
	{"id":"claude-haiku-5-5","owned_by":"Anthropic"},
	{"id":"claude-fable-5-2","owned_by":"Anthropic"},
	{"id":"gemini-4-neon","owned_by":"Google"}
]`
	// Aiven 0, Anthropic 1, DeepSeek 2, Google 3, Moonshot AI 4, OpenAI 5, Z.ai 6.
	claudeAivenCatalogue = `[
	{"id":"claude-opus-5-5","owned_by":"Aiven"},
	{"id":"claude-sonnet-5-5","owned_by":"Anthropic"},
	{"id":"deepseek-v4.1-flash","owned_by":"DeepSeek"},
	{"id":"gemini-4-neon","owned_by":"Google"},
	{"id":"kimi-k3","owned_by":"Moonshot AI"},
	{"id":"gpt-6-astra","owned_by":"OpenAI"},
	{"id":"glm-5","owned_by":"Z.ai"}
]`
)

func optionLabels(c choice) []string {
	var out []string
	for _, o := range c.options {
		out = append(out, o.label)
	}
	return out
}

// claudeSlots reads the dedicated settings as "main custom fable opus sonnet haiku", "-" for no custom option, or ""
// when setup wrote no file.
func claudeSlots(t *testing.T, home string) string {
	t.Helper()
	path := filepath.Join(home, claude.SettingsFile)
	if _, err := os.Stat(path); os.IsNotExist(err) {
		return ""
	}
	env := readJSONKey(t, path, "env").(map[string]any)
	got := []any{readJSONKey(t, path, "model"), cmp.Or(env["ANTHROPIC_CUSTOM_MODEL_OPTION"], any("-"))}
	for _, tier := range []string{"FABLE", "OPUS", "SONNET", "HAIKU"} {
		got = append(got, env["ANTHROPIC_DEFAULT_"+tier+"_MODEL"])
	}
	return strings.TrimSuffix(fmt.Sprintln(got...), "\n")
}

// claudeAdHoc is the hint both model lists give: the launcher passes Aiven's settings itself, so the command works
// whether or not Aiven is Claude Code's default.
const claudeAdHoc = "Other granted models still work with aiven-ai-gateway claude --model <id>."

// Inline rows answer: Models for Claude Code (Recommended defaults, Choose models), the model list, the default
// among the picks, Default provider (1 is launch only), Review (0 is Apply). Plain rows type the same steps.
func TestSetupChoosesModelsForClaudeCode(t *testing.T) {
	t.Parallel()
	limit := func(five []bool, sixth, anthropic int) func(*testing.T, string, []choice) {
		return func(t *testing.T, _ string, asked []choice) {
			refuse := asked[1].refuse
			if got := refuse(five, sixth); got != claudeLimitRefusal {
				t.Errorf("sixth tick: %q, want the refusal", got)
			}
			if got := refuse(five, anthropic); got != "" {
				t.Errorf("Claude tick refused: %q", got)
			}
			five[slices.Index(five, true)] = false
			if got := refuse(five, sixth); got != "" {
				t.Errorf("fifth tick refused: %q", got)
			}
		}
	}
	for _, tc := range []struct {
		name, catalogue string
		argv            []string
		refused         string // the model whose basic check the gateway answers with HTTP 400
		settings        string // ~/.claude/settings.json before the run
		answers         []selectAnswer
		plain           []string
		code            int
		left            int
		slots           string
		notes           []string // shown in Choose models and again in Review
		says            []string
		probes          []string
		check           func(t *testing.T, home string, asked []choice)
	}{
		{
			name: "others take custom option then unticked tiers", catalogue: claudeMixCatalogue,
			answers: []selectAnswer{
				{picked: []int{1}}, {picked: []int{4, 5, 3}}, {picked: []int{0}}, {picked: []int{1}}, {picked: []int{0}},
			},
			slots: "gemini-4-neon gemini-4-neon gpt-6-astra deepseek-v4.1-flash claude-sonnet-5-5 claude-haiku-5-5",
			notes: []string{
				"gemini-4-neon takes the custom model option", "gpt-6-astra takes the fable tier",
				"deepseek-v4.1-flash takes the opus tier",
			},
			probes: []string{"deepseek-v4.1-flash", "gemini-4-neon", "gpt-6-astra"},
			says:   []string{claudeAdHoc},
			check: func(t *testing.T, _ string, asked []choice) {
				if got := optionLabels(asked[0]); !slices.Equal(got, []string{"Recommended defaults", "Choose models"}) {
					t.Errorf("menu = %q", got)
				}
				list := asked[1]
				ticked := []bool{false, false, true, true, true, false}
				if !list.multi || !list.ordered || len(list.options) != 6 ||
					list.status(ticked) != fmt.Sprintf(claudeLimitStatus, 2, claude.MaxOtherModels) {
					t.Errorf("model list = %+v, status %q", list, list.status(ticked))
				}
				want := []string{"gemini-4-neon", "gpt-6-astra", "deepseek-v4.1-flash"}
				if got := optionLabels(asked[2]); !slices.Equal(got, want) {
					t.Errorf("default list = %q", got)
				}
			},
		},
		{
			name: "back from default list keeps picks", catalogue: claudeMixCatalogue,
			answers: []selectAnswer{
				{picked: []int{1}}, {picked: []int{5, 4}}, {err: errBack}, {picked: []int{5, 4}},
				{picked: []int{0}}, {picked: []int{1}}, {picked: []int{0}},
			},
			slots: "gpt-6-astra gpt-6-astra gemini-4-neon claude-opus-5-5 claude-sonnet-5-5 claude-haiku-5-5",
			check: func(t *testing.T, _ string, asked []choice) {
				again := asked[3]
				if !again.options[4].picked || !again.options[5].picked || !slices.Equal(again.order, []int{5, 4}) {
					t.Errorf("reopened list lost the picks: order %v, options %+v", again.order, again.options)
				}
			},
		},
		{
			name: "first ticked Claude model takes its tier, second is named", catalogue: claudeFableCatalogue,
			answers: []selectAnswer{
				{picked: []int{1}}, {picked: []int{0, 2, 3, 5}}, {picked: []int{0}}, {picked: []int{1}}, {picked: []int{0}},
			},
			slots: "claude-fable-5-2 gemini-4-neon claude-fable-5-2 claude-opus-4-6 claude-sonnet-5-5 claude-haiku-5-5",
			notes: []string{
				"gemini-4-neon takes the custom model option",
				"Not in a tier, choose with /model in Claude Code: claude-opus-5-5",
			},
		},
		{
			name: "haiku tier going to another vendor is warned about", catalogue: claudeWideCatalogue,
			answers: []selectAnswer{
				{picked: []int{1}}, {picked: []int{0, 2, 3, 4, 5}}, {picked: []int{0}}, {picked: []int{1}}, {picked: []int{0}},
			},
			slots: "qwen3-coder-480b qwen3-coder-480b deepseek-v4.1-flash gemini-4-neon gpt-6-astra kimi-k3",
			notes: []string{
				"kimi-k3 takes the haiku tier",
				"Claude Code also sends background requests to the haiku tier: they go to kimi-k3.",
			},
			check: limit([]bool{true, false, true, true, true, true, false}, 6, 1),
		},
		{
			name: "Aiven-owned claude alias counts as another vendor", catalogue: claudeAivenCatalogue,
			answers: []selectAnswer{{picked: []int{1}}, {err: errCancelled}}, code: 1,
			check: func(t *testing.T, home string, asked []choice) {
				first := asked[1].options[0]
				if first.label != "claude-opus-5-5" || !strings.HasSuffix(first.detail, "Aiven") {
					t.Errorf("first option = %+v", first)
				}
				if got := asked[0].options[1].detail; got != "pick from 7 granted models" {
					t.Errorf("Choose models detail = %q", got)
				}
				limit([]bool{true, false, true, true, true, true, false}, 6, 1)(t, home, asked)
			},
		},
		{
			name: "ungranted current model heads menu", catalogue: claudeMixCatalogue,
			settings: `{"model":"retired-model"}`,
			answers:  []selectAnswer{{err: errCancelled}}, code: 1,
			check: func(t *testing.T, _ string, asked []choice) {
				want := []string{"Leave unchanged (cancel setup)", "Recommended defaults", "Choose models"}
				if got := optionLabels(asked[0]); !slices.Equal(got, want) ||
					!strings.Contains(asked[0].title, "(current retired-model is not granted)") {
					t.Errorf("menu %q = %q, want %q", asked[0].title, got, want)
				}
			},
		},
		{
			name: "pick that fails its check blocks Apply", catalogue: claudeMixCatalogue, refused: "gpt-6-astra",
			answers: []selectAnswer{
				{picked: []int{1}}, {picked: []int{4, 5}}, {picked: []int{0}}, {picked: []int{1}}, {picked: []int{0}},
			},
			code: 1, left: 1, says: []string{"gpt-6-astra", "model not served"},
		},
		{
			name: "Review of several tools names slots beside Apply all", catalogue: claudeMixCatalogue,
			argv: []string{"setup"},
			// Tools: OpenCode and Claude Code; Customize per tool; hub: Claude Code; its three lists; hub: Done.
			answers: []selectAnswer{
				{picked: []int{1, 3}}, {picked: []int{5}}, {picked: []int{1}}, {picked: []int{1}}, {picked: []int{4, 5}},
				{picked: []int{0}}, {picked: []int{3}}, {picked: []int{1}}, {picked: []int{0}},
			},
			slots: "gemini-4-neon gemini-4-neon gpt-6-astra claude-opus-5-5 claude-sonnet-5-5 claude-haiku-5-5",
			notes: []string{"gemini-4-neon takes the custom model option", "gpt-6-astra takes the fable tier"},
		},
		{
			name: "refused pick fails Claude Code only", catalogue: claudeMixCatalogue, refused: "gpt-6-astra",
			argv: []string{"setup"},
			// Tools: OpenCode and Claude Code; Customize per tool; hub: Claude Code; its three lists; hub: Done.
			answers: []selectAnswer{
				{picked: []int{1, 3}}, {picked: []int{5}}, {picked: []int{1}}, {picked: []int{1}}, {picked: []int{4, 5}},
				{picked: []int{0}}, {picked: []int{3}}, {picked: []int{1}}, {picked: []int{0}},
			},
			code: 1, says: []string{"gpt-6-astra", "model not served"},
			check: func(t *testing.T, home string, _ []choice) {
				if _, err := os.Stat(filepath.Join(home, ".config", "opencode", "opencode.json")); err != nil {
					t.Errorf("OpenCode, whose check passed, was not written: %v", err)
				}
			},
		},
		{
			name: "plain list refuses six models from other vendors", catalogue: claudeWideCatalogue,
			plain: []string{"2", "1,2,3,4,5,6,7", "2,4", "2", "n", "1"},
			slots: "gemini-4-neon gemini-4-neon claude-sonnet-5-5 claude-sonnet-5-5 claude-sonnet-5-5 claude-sonnet-5-5",
			says:  []string{claudeLimitNote, claudePlainLimit, claudeAdHoc},
		},
		{
			name: "without Claude models every pick counts", catalogue: openWeightSixCatalogue,
			answers: []selectAnswer{
				{picked: []int{1}}, {picked: []int{0, 1, 2, 3, 4}}, {picked: []int{0}}, {picked: []int{1}}, {picked: []int{0}},
			},
			slots: "qwen3-coder-30b qwen3-coder-30b gemma-3-27b kimi-k3 gpt-oss-20b glm-4.7-flash",
			says:  []string{claudeAdHoc},
			check: func(t *testing.T, _ string, asked []choice) {
				five := []bool{true, true, true, true, true, false}
				if got := asked[1].refuse(five, 5); got != allLimitRefusal {
					t.Errorf("sixth tick: %q, want the refusal", got)
				}
				if got, want := asked[1].status(five), "Up to 5 models, 5 chosen."; got != want {
					t.Errorf("status %q, want %q", got, want)
				}
			},
		},
		{
			name: "plain list without Claude models refuses six", catalogue: openWeightSixCatalogue,
			plain: []string{"2", "1,2,3,4,5,6", "1,2", "1", "n", "1"},
			slots: "qwen3-coder-30b qwen3-coder-30b gemma-3-27b qwen3-coder-30b qwen3-coder-30b qwen3-coder-30b",
			says:  []string{allLimitNote, allPlainLimit, claudeAdHoc},
		},
		{
			name: "plain list takes ids and Back keeps picks", catalogue: claudeMixCatalogue,
			plain: []string{"2", "gemini-4-neon,gpt-6-astra", "b", "", "2", "n", "1"},
			slots: "gpt-6-astra gemini-4-neon gpt-6-astra claude-opus-5-5 claude-sonnet-5-5 claude-haiku-5-5",
			notes: []string{"gpt-6-astra takes the fable tier"},
			says:  []string{claudeKeptNote + "gemini-4-neon, gpt-6-astra"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			srv, probes := inlineGateway(t, tc.catalogue)
			if tc.refused != "" {
				served := srv.Config.Handler
				srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					body, _ := io.ReadAll(r.Body)
					if strings.Contains(string(body), `"`+tc.refused+`"`) {
						w.WriteHeader(http.StatusBadRequest)
						_, _ = w.Write([]byte(`{"error":{"message":"model not served"}}`))
						return
					}
					r.Body = io.NopCloser(bytes.NewReader(body))
					served.ServeHTTP(w, r)
				})
			}
			env, home := inlineSetupEnv(t, srv.URL)
			if tc.settings != "" {
				path := filepath.Join(home, ".claude", "settings.json")
				if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(tc.settings), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			var stderr strings.Builder
			inline := &inlineSetupPrompter{
				secret: "synthetic-key", scriptedSelector: scriptedSelector{answers: tc.answers},
			}
			deps, argv := inlineDeps(inline, &stderr), []string{"setup", "claude"}
			if tc.argv != nil {
				argv = tc.argv
			}
			if tc.plain != nil {
				deps = Deps{
					Stderr: &stderr, Stdout: io.Discard, Runner: allInstalled{},
					Prompter: &plainSetupPrompter{secret: "synthetic-key", answers: tc.plain},
				}
				argv = append(argv, "--plain")
			}
			deps.HTTP = srv.Client()
			code := Run(t.Context(), argv, env, deps)
			out := stderr.String()
			if code != tc.code || len(inline.answers) != tc.left {
				t.Fatalf(
					"exit %d, %d answers left; want %d and %d:\n%s",
					code,
					len(inline.answers),
					tc.code,
					tc.left,
					out,
				)
			}
			if got := claudeSlots(t, home); got != tc.slots {
				t.Errorf("slots = %s\nwant    %s", got, tc.slots)
			}
			for _, note := range tc.notes {
				if strings.Count(out, note) != 2 {
					t.Errorf(
						"%q shown %d times, want in Choose models and in Review:\n%s",
						note,
						strings.Count(out, note),
						out,
					)
				}
			}
			for _, text := range tc.says {
				if !strings.Contains(out, text) {
					t.Errorf("no %q in:\n%s", text, out)
				}
			}
			if got := slices.Sorted(
				slices.Values(probes()["/v1/messages"]),
			); tc.probes != nil &&
				!slices.Equal(got, tc.probes) {
				t.Errorf("Messages checks = %v, want %v", got, tc.probes)
			}
			if tc.check != nil {
				tc.check(t, home, inline.asked)
			}
			if tc.code != 0 || tc.plain != nil {
				return
			}
			// A repeat --yes run leaves the chosen mix where it is.
			before := claudeSlots(t, home)
			stderr.Reset()
			if code := Run(t.Context(), []string{"setup", "claude", "--yes"}, env, deps); code != 0 ||
				claudeSlots(t, home) != before ||
				!strings.Contains(stderr.String(), "Already configured; no file needs a change.") {
				t.Errorf(
					"repeat setup exit %d changed %s to %s:\n%s",
					code,
					before,
					claudeSlots(t, home),
					stderr.String(),
				)
			}
		})
	}
}

// Model ids are read as displayed: an offered id stands for itself, in its own case, and no word is a shortcut.
func TestPlainModelListsReadIdsAsDisplayed(t *testing.T) {
	t.Parallel()
	offered := []string{"all", "Vendor-Mixed", "pi"}
	for answer, want := range map[string][]string{
		"Vendor-Mixed": {"Vendor-Mixed"}, "all": {"all"}, "2, pi": {"Vendor-Mixed", "pi"}, "vendor-mixed": nil,
		"codex": nil,
	} {
		if got, ok := parseModelPicks(answer, offered); ok != (want != nil) || !slices.Equal(got, want) {
			t.Errorf("parseModelPicks(%q) = %q, %v; want %q", answer, got, ok, want)
		}
	}
}

// Catalogue text reaches the terminal without its control characters.
func TestClaudeModelListsPrintCatalogueTextWithoutControlCharacters(t *testing.T) {
	t.Parallel()
	const alias = "glm\x1b[31m-5"
	table := []models.Model{{Alias: alias, Owner: "Ven\x1b[2Jdor"}}
	var stderr strings.Builder
	deps := Deps{Prompter: &plainSetupPrompter{answers: []string{""}}, Stderr: &stderr}
	picks, err := pickClaudeModelsPlain(
		deps,
		newPresenter(config.Env{}, deps, true),
		table,
		[]string{alias},
		[]string{alias},
	)
	label := claudeLabel(harness.ModelSelection{Model: alias, Models: []string{alias, "other"}})
	notes, _ := claudeSlotNotes(table, harness.ModelSelection{Model: alias, Models: []string{alias}})
	shown := stderr.String() + label + strings.Join(notes, "")
	if err != nil || !slices.Equal(picks, []string{alias}) || len(notes) == 0 ||
		strings.Contains(shown, "\x1b") {
		t.Errorf("picks %q, %v; shown %q", picks, err, shown)
	}
}

// Both Claude model pickers (inline and plain) and projectOverrideNote carry the active --profile
// and --project selection during setup --idp while keeping the short key-mode command unchanged.
func TestClaudeAdHocAndProjectOverrideNotesKeepSignInSelection(t *testing.T) {
	t.Parallel()
	const project = "0f8fad5b-d9cb-469f-a165-70867728950e"
	table := []models.Model{{Alias: "claude-sonnet-5-5", Owner: "Anthropic"}}
	for _, tc := range []struct {
		name, profile, project, wantLaunch string
	}{
		{"static key", "", "", "my-aig claude"},
		{"sign-in profile", "work", "", "my-aig launch --profile work claude"},
		{
			"sign-in profile with project override",
			"work",
			project,
			"my-aig launch --profile work --project " + project + " claude",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			wantNote := "Other granted models still work with " + tc.wantLaunch + " --model <id>."

			var inlineErr strings.Builder
			sel := &scriptedSelector{answers: []selectAnswer{{picked: []int{0}}}}
			pInline := presenter{
				ui:      newUI(&inlineErr, false, nil, true),
				inline:  sel,
				cmd:     "my-aig",
				profile: tc.profile,
				project: tc.project,
			}
			if _, err := pickClaudeModels(Deps{}, pInline, table, nil); err != nil {
				t.Fatalf("inline pickClaudeModels: %v", err)
			}
			if !strings.Contains(inlineErr.String(), wantNote) {
				t.Errorf("inline picker stderr lacks %q:\n%s", wantNote, inlineErr.String())
			}

			var plainErr strings.Builder
			plainDeps := Deps{Prompter: &plainSetupPrompter{answers: []string{"1"}}, Stderr: &plainErr}
			pPlain := presenter{
				ui:      newUI(&plainErr, false, nil, true),
				cmd:     "my-aig",
				profile: tc.profile,
				project: tc.project,
			}
			if _, err := pickClaudeModelsPlain(
				plainDeps,
				pPlain,
				table,
				[]string{"claude-sonnet-5-5"},
				nil,
			); err != nil {
				t.Fatalf("plain pickClaudeModelsPlain: %v", err)
			}
			if !strings.Contains(plainErr.String(), wantNote) {
				t.Errorf("plain picker stderr lacks %q:\n%s", wantNote, plainErr.String())
			}

			note := projectOverrideNote(
				config.Env{UserHome: "/home/u"},
				pInline.launchCmd("claude"),
				configuredModel{overrideFile: "/proj/.claude/settings.local.json", overrideModel: "retired"},
			)
			wantOverride := tc.wantLaunch + " ignores that model, plain claude started here uses it"
			if !strings.Contains(note, wantOverride) {
				t.Errorf("projectOverrideNote = %q, want %q", note, wantOverride)
			}
		})
	}
}

// openWeightSixCatalogue grants six open-weight models and no Claude model.
const openWeightSixCatalogue = `[
	{"id":"glm-5","owned_by":"Z.ai"},
	{"id":"glm-4.7-flash","owned_by":"Z.ai"},
	{"id":"kimi-k3","owned_by":"Moonshot"},
	{"id":"qwen3-coder-30b","owned_by":"Alibaba"},
	{"id":"gpt-oss-20b","owned_by":"OpenAI"},
	{"id":"gemma-3-27b","owned_by":"Google"}
]`

// A shared vendor preset is Claude Code's default model only: its tiers stay on granted Claude models. Without any,
// Claude Code takes the whole preset, fast tier included.
func TestSharedVendorPresetKeepsClaudeCodeTiersOnGrantedClaude(t *testing.T) {
	t.Parallel()
	const fable = `[
	{"id":"claude-sonnet-5-5","owned_by":"Anthropic"},
	{"id":"claude-fable-5-2","owned_by":"Anthropic"},
	{"id":"glm-5","owned_by":"Z.ai"}
]`
	for name, tc := range map[string]struct {
		catalogue string
		preset    int // index of Open-weight in the shared Default model list
		slots     string
	}{
		"tiers take Claude stand-in": {
			multiModelTestCatalogue, 3,
			"glm-5 glm-5 claude-sonnet-5-5 claude-sonnet-5-5 claude-sonnet-5-5 claude-sonnet-5-5",
		},
		"granted fable keeps its tier": {
			fable, 2, "glm-5 glm-5 claude-fable-5-2 claude-sonnet-5-5 claude-sonnet-5-5 claude-sonnet-5-5",
		},
		"no Claude model takes the preset tiers": {
			openWeightSixCatalogue, 1, "glm-5 - glm-5 glm-5 glm-5 glm-4.7-flash",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			srv, _ := inlineGateway(t, tc.catalogue)
			env, home := inlineSetupEnv(t, srv.URL)
			// Harnesses: Pi and Claude Code; the preset; Default provider: launch only; Review: Apply all.
			p := &inlineSetupPrompter{secret: "synthetic-key", scriptedSelector: scriptedSelector{
				answers: []selectAnswer{
					{picked: []int{0, 3}}, {picked: []int{tc.preset}}, {picked: []int{1}}, {picked: []int{0}},
				},
			}}
			var stderr strings.Builder
			deps := inlineDeps(p, &stderr)
			deps.HTTP = srv.Client()
			if code := Run(t.Context(), []string{"setup"}, env, deps); code != 0 {
				t.Fatalf("setup exit %d: %s", code, stderr.String())
			}
			if got := p.asked[1].options[tc.preset]; got.label != "Open-weight" || got.detail != "glm-5" {
				t.Errorf("Default model option %d = %+v", tc.preset, got)
			}
			if got := claudeSlots(t, home); got != tc.slots {
				t.Errorf("slots = %s\nwant    %s", got, tc.slots)
			}
		})
	}
	table := []models.Model{
		{Alias: "claude-sonnet-5-5", Owner: "Anthropic"},
		{Alias: "glm-5", Owner: "Z.ai"},
	}
	preset := harness.ModelSelection{Preset: models.PresetOpenWeight}
	if got := sharedSelection("claude", table, harness.ModelSelection{}); !got.IsZero() {
		t.Errorf("Recommended defaults for Claude Code = %+v, want zero", got)
	}
	if got := sharedSelection("pi", table, preset); got.Preset != preset.Preset || got.Model != "" {
		t.Errorf("preset for pi = %+v, want unchanged", got)
	}
}

// A custom model's label is its raw catalogue id; the inline list renders details as they are.
func TestCustomizeHubSanitizesDraftLabels(t *testing.T) {
	sel := &scriptedSelector{}
	deps := inlineDeps(sel, io.Discard)
	p := newPresenter(config.Env{}, deps, false)
	eligible := []*setupTarget{
		{out: &targetOutcome{tool: "pi"}},
		{out: &targetOutcome{tool: "opencode"}},
	}
	draft := map[string]toolDraft{"pi": {
		selection: harness.ModelSelection{Model: "evil\x1b[31m\u202emodel"},
		label:     "evil\x1b[31m\u202emodel",
		set:       true,
	}}
	_, _ = selectCustomizeHub(deps, p, config.Env{}, eligible, nil, draft)
	if len(sel.asked) == 0 {
		t.Fatal("hub asked nothing")
	}
	if got, want := sel.asked[0].options[0].detail, "evil[31mmodel"; got != want {
		t.Errorf("hub detail %q, want %q", got, want)
	}
}

// A key pasted into a model field by mistake is not printed back in setup's messages about that field,
// and rendered errors and inline menu paths strip ANSI escapes.
func TestModelShapedLikeKeyIsHiddenInSetupMessages(t *testing.T) {
	t.Parallel()
	key := "AVNS_" + strings.Repeat("a", 24)
	c := configuredModel{overrideFile: "/p/.claude/settings.local.json", overrideModel: key}
	env := config.Env{UserHome: "/home/u"}
	var renderedFail, renderedRail strings.Builder
	refusal := notGranted(env.UserHome, "/p/\x1b[31msettings.json", key, nil).Error()
	fail(Deps{Stderr: &renderedFail}, refusal)
	newUI(&renderedRail, false, nil, true).railWarn(refusal)
	for name, got := range map[string]string{
		"warning":  projectOverrideWarning(env, "claude", c),
		"note":     projectOverrideNote(env, "avn-aig claude", c),
		"refusal":  renderedFail.String(),
		"railWarn": renderedRail.String(),
	} {
		if strings.Contains(got, key) || !strings.Contains(got, "<redacted>") {
			t.Errorf("%s printed the key: %q", name, got)
		}
		if strings.ContainsRune(got, '\x1b') {
			t.Errorf("%s kept escape sequence: %q", name, got)
		}
	}
	target := &setupTarget{nativeFile: "/home/u/.claude/\x1b[31msettings.json"}
	if got := nativeDefaultFile(target, env); strings.ContainsRune(got, '\x1b') {
		t.Errorf("nativeDefaultFile kept escape sequence: %q", got)
	}
}

func codexProfileModel(t *testing.T, home string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(home, ".codex", "aiven.config.toml"))
	if err != nil {
		t.Fatal(err)
	}
	var cfg struct{ Model string }
	if err := toml.Unmarshal(raw, &cfg); err != nil {
		t.Fatal(err)
	}
	return cfg.Model
}

func TestInlineCodexDefault(t *testing.T) {
	t.Parallel()
	const (
		frontierCat = `[{"id":"claude-sonnet-5-5","owned_by":"Anthropic"},{"id":"gpt-6.1-sol","owned_by":"OpenAI"},{"id":"gpt-6.2-sol","owned_by":"OpenAI"}]`
		fallbackCat = `[{"id":"claude-sonnet-5-5","owned_by":"Anthropic"},{"id":"gpt-6.1-sol","owned_by":"OpenAI"}]`
	)
	for _, tc := range []struct {
		name, catalogue, wantModel string
		argv                       []string
		menuIdx                    int
		answers                    []selectAnswer
	}{
		{
			name: "fresh 6.2 enter", catalogue: frontierCat, argv: []string{"setup", "codex"},
			answers: []selectAnswer{{keys: "\r"}, pick(1), pick(0)}, wantModel: "gpt-6.2-sol",
		},
		{
			name: "fresh 6.1 fallback enter", catalogue: fallbackCat, argv: []string{"setup", "codex"},
			answers: []selectAnswer{{keys: "\r"}, pick(1), pick(0)}, wantModel: "gpt-6.1-sol",
		},
		{
			name: "up-arrow picks anthropic", catalogue: frontierCat, argv: []string{"setup", "codex"},
			answers: []selectAnswer{{keys: "\x1b[A\r"}, pick(1), pick(0)}, wantModel: "claude-sonnet-5-5",
		},
		{
			name: "customize hub enter", catalogue: frontierCat, argv: []string{"setup"}, menuIdx: 3,
			answers: []selectAnswer{
				pick(1, 2), pick(3), pick(1), {keys: "\r"}, pick(3), pick(1), pick(0),
			},
			wantModel: "gpt-6.2-sol",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			srv, probes := inlineGateway(t, tc.catalogue)
			env, home := inlineSetupEnv(t, srv.URL)
			p := &inlineSetupPrompter{
				secret:           "synthetic-key",
				scriptedSelector: scriptedSelector{answers: tc.answers},
			}
			var stderr strings.Builder
			deps := inlineDeps(p, &stderr)
			deps.HTTP = srv.Client()

			if code := Run(t.Context(), tc.argv, env, deps); code != 0 {
				t.Fatalf("exit %d, stderr:\n%s", code, stderr.String())
			}
			if p.lines != 0 {
				t.Errorf("inline TTY called ReadLine %d times", p.lines)
			}
			if len(p.asked) <= tc.menuIdx {
				t.Fatalf("asked %d menus, want > %d", len(p.asked), tc.menuIdx)
			}
			menu := p.asked[tc.menuIdx]
			labels := optionLabels(menu)
			if menu.title != "Default model for Codex" || menu.cursor != 1 ||
				len(labels) < 2 || !slices.Equal(labels[:2], []string{"Anthropic", "OpenAI"}) {
				t.Errorf("codex menu = (%q, cursor=%d, labels=%v)", menu.title, menu.cursor, labels)
			}
			if got := codexProfileModel(t, home); got != tc.wantModel {
				t.Errorf("profile model = %q, want %q", got, tc.wantModel)
			}
			if got := probes()["/v1/responses"]; !slices.Equal(got, []string{tc.wantModel}) {
				t.Errorf("responses probes = %v, want [%s]", got, tc.wantModel)
			}
		})
	}
}

// Without a curated preset, single-tool setup offers the automatic default by name, and picking it switches a
// configured model rather than keeping it. No proprietary preset is offered for open-weight models.
func TestSingleToolSetupWithoutPresetOffersRecommendedDefaults(t *testing.T) {
	t.Parallel()
	const fastOnly = `[
	{"id":"gemma-3-27b","owned_by":"Google"},
	{"id":"gpt-oss-20b","owned_by":"OpenAI"},
	{"id":"qwen3-coder-30b","owned_by":"Alibaba"}
]`
	srv, _ := inlineGateway(t, fastOnly)
	env, home := inlineSetupEnv(t, srv.URL)
	setup := func(answers ...selectAnswer) choice {
		t.Helper()
		p := &inlineSetupPrompter{
			secret:           "synthetic-key",
			scriptedSelector: scriptedSelector{answers: answers},
		}
		var stderr strings.Builder
		deps := inlineDeps(p, &stderr)
		deps.HTTP = srv.Client()
		if code := Run(
			t.Context(),
			[]string{"setup", "codex"},
			env,
			deps,
		); code != 0 ||
			len(p.answers) != 0 {
			t.Fatalf("exit %d, %d answers left:\n%s", code, len(p.answers), stderr.String())
		}
		return p.asked[0]
	}
	// Custom model…, its list, launch only, Apply.
	first := setup(pick(1), pick(2), pick(1), pick(0))
	def := first.options[0].detail
	if got := optionLabels(
		first,
	); !slices.Equal(got, []string{"Recommended defaults", "Custom model…"}) ||
		first.cursor != 0 ||
		def == "" {
		t.Errorf("fresh menu = %q, cursor %d, default %q", got, first.cursor, def)
	}
	custom := codexProfileModel(t, home)
	if custom == def {
		t.Fatalf("custom pick %q is the default; choose another", custom)
	}
	// Recommended defaults, launch only, Apply.
	again := setup(pick(1), pick(1), pick(0))
	want := []string{"Keep current (" + custom + ")", "Recommended defaults", "Custom model…"}
	if got := optionLabels(again); !slices.Equal(got, want) || again.cursor != 0 {
		t.Errorf("configured menu = %q, cursor %d; want %q, cursor 0", got, again.cursor, want)
	}
	if got := codexProfileModel(t, home); got != def {
		t.Errorf("profile model = %q, want the default %q", got, def)
	}
	for _, tc := range []struct {
		name   string
		table  []models.Model
		labels []string
		main   string
	}{
		{"single open-weight model", []models.Model{{Alias: "glm-5", Owner: "Z.ai"}}, []string{"Open-weight", "Custom model…"}, "glm-5"},
		{
			"fast open-weight only",
			[]models.Model{{Alias: "gpt-oss-20b", Owner: "OpenAI"}, {Alias: "gemma-3-27b", Owner: "Google"}},
			[]string{"Recommended defaults", "Custom model…"}, "gpt-oss-20b",
		},
	} {
		for _, tool := range []string{"codex", "pi", "opencode", "omp"} {
			_, _, items, _ := buildModelMenu(tool, config.Env{}, tc.table, configuredModel{}, 1, 1)
			var labels []string
			for _, it := range items {
				labels = append(labels, it.option.label)
			}
			main, _ := items[0].sel.ResolveMain(tc.table)
			if !slices.Equal(labels, tc.labels) || main != tc.main {
				t.Errorf(
					"%s, %s: menu %q selects %q first; want %q selecting %q",
					tc.name,
					tool,
					labels,
					main,
					tc.labels,
					tc.main,
				)
			}
		}
	}
}

// Claude Code's Choose models menu and picker count and offer only chat-capable models, matching claudePickChecks.
func TestClaudeChooseModelsExcludesNonChatModels(t *testing.T) {
	t.Parallel()
	table := []models.Model{
		{Alias: "claude-sonnet-5-5", Owner: "Anthropic", Type: new("chat")},
		{Alias: "glm-5", Owner: "Z.ai", Type: new("")},
		{Alias: "bge-reranker-v2", Owner: "BAAI", Type: new("rerank")},
		{Alias: "qwen3-embedding-8b", Owner: "Alibaba", Type: new("embedding")},
		{Alias: "clef-decision", Owner: "Aiven", Type: new("decision")},
	}

	_, items := claudeMenu("Models for Claude Code", config.Env{}, table, configuredModel{})
	choose := items[len(items)-1]
	if choose.option.label != "Choose models" || choose.option.detail != "pick from 2 granted models" {
		t.Fatalf("Choose models item = %+v; want count 2", choose.option)
	}

	var offered []string
	for _, g := range claudeModelGroups(table) {
		for _, m := range g.Models {
			offered = append(offered, m.Alias)
		}
	}
	if !slices.Equal(offered, []string{"claude-sonnet-5-5", "glm-5"}) {
		t.Errorf("claudeModelGroups offered %q; want [claude-sonnet-5-5 glm-5]", offered)
	}

	var stderr strings.Builder
	deps := Deps{Prompter: &plainSetupPrompter{answers: []string{"1"}}, Stderr: &stderr}
	picks, err := pickClaudeModelsPlain(
		deps,
		newPresenter(config.Env{}, deps, true),
		table,
		offered,
		nil,
	)
	if err != nil || !slices.Equal(picks, []string{"claude-sonnet-5-5"}) {
		t.Fatalf("pickClaudeModelsPlain() = %q, %v", picks, err)
	}
	for _, excluded := range []string{"bge-reranker-v2", "qwen3-embedding-8b", "clef-decision"} {
		if strings.Contains(stderr.String(), excluded) {
			t.Errorf("plain Choose models output offered non-chat model %q:\n%s", excluded, stderr.String())
		}
	}
}
