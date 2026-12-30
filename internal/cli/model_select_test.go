// Copyright (c) 2026 Aiven, Helsinki, Finland. https://aiven.io/

package cli_test

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/aiven-open/ai-gateway-cli/internal/config"
	"github.com/aiven-open/ai-gateway-cli/internal/harness/claude"
)

const (
	keyOpenWeightLA    = "sk-test-open-weight-la"
	keyProductionOwned = "sk-test-production-owned"
	keyGeminiFour      = "sk-test-gemini-four"
	keyMixedFrontier   = "sk-test-mixed-frontier"
	keyFastOpenWeight  = "sk-test-fast-open-weight"
)

func init() {
	keyModels[keyGeminiFour] = []string{
		`{"id":"gemini-4-argon","object":"model","created":0,"owned_by":"Google"}`,
		`{"id":"gemini-4-carbon","object":"model","created":0,"owned_by":"Google"}`,
		`{"id":"gemini-4-hydrogen","object":"model","created":0,"owned_by":"Google"}`,
		`{"id":"gemini-4-neon","object":"model","created":0,"owned_by":"Google"}`,
	}
	keyModels[keyMixedFrontier] = bareEntries(
		"claude-sonnet-5-5",
		"deepseek-v4.1-flash-1017",
		"gemini-4-neon",
		"gpt-6.1-sol",
		"gpt-6.2-sol",
	)
	keyModels[keyFastOpenWeight] = bareEntries("gemma-3-27b", "gpt-oss-20b", "qwen3-coder-30b")
	keyModels[keyOpenWeightLA] = []string{
		`{"id":"deepseek-v3.2","object":"model","created":0,"owned_by":"DeepSeek","context_window_tokens":163840}`,
		`{"id":"devstral-2-123b","object":"model","created":0,"owned_by":"Mistral AI","context_window_tokens":262144}`,
		`{"id":"glm-4.7-flash","object":"model","created":0,"owned_by":"Z.ai","context_window_tokens":200000}`,
		`{"id":"glm-5","object":"model","created":0,"owned_by":"Z.ai","context_window_tokens":1000000}`,
		`{"id":"gpt-oss-120b","object":"model","created":0,"owned_by":"OpenAI","context_window_tokens":131072}`,
		`{"id":"qwen3-coder-480b","object":"model","created":0,"owned_by":"Alibaba","context_window_tokens":262144}`,
	}
	keyModels[keyProductionOwned] = []string{
		`{"id":"claude-haiku-4-5","object":"model","created":0,"owned_by":"Anthropic"}`,
		`{"id":"claude-haiku-5.5","object":"model","created":0,"owned_by":"Anthropic"}`,
		`{"id":"claude-opus-5-5","object":"model","created":0,"owned_by":"Anthropic","context_window_tokens":1000000}`,
		`{"id":"claude-sonnet-5-5","object":"model","created":0,"owned_by":"Anthropic","context_window_tokens":1000000}`,
		`{"id":"deepseek-v3.2","object":"model","created":0,"owned_by":"DeepSeek"}`,
		`{"id":"gemini-3.8-flash","object":"model","created":0,"owned_by":"Google","context_window_tokens":1048576}`,
		`{"id":"gemini-4-argon","object":"model","created":0,"owned_by":"Google","context_window_tokens":1048576}`,
		`{"id":"glm-4.7-flash","object":"model","created":0,"owned_by":"Z.ai"}`,
		`{"id":"glm-5","object":"model","created":0,"owned_by":"Z.ai"}`,
		`{"id":"gpt-5.4","object":"model","created":0,"owned_by":"OpenAI"}`,
		`{"id":"gpt-6.1-sol","object":"model","created":0,"owned_by":"OpenAI"}`,
	}
}

func recordProbes(t *testing.T, g *gatewayDouble) func() map[string][]string {
	t.Helper()
	var mu sync.Mutex
	probes := map[string][]string{}
	base := g.Config.Handler
	g.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			var body struct {
				Model string `json:"model"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
			}
			mu.Lock()
			probes[r.URL.Path] = append(probes[r.URL.Path], body.Model)
			mu.Unlock()
		}
		base.ServeHTTP(w, r)
	})
	return func() map[string][]string {
		mu.Lock()
		defer mu.Unlock()
		out := make(map[string][]string, len(probes))
		for k, v := range probes {
			out[k] = append([]string(nil), v...)
		}
		return out
	}
}

// End-to-end setup -> launch persistence test through cli.Run: choosing glm-5 (Open-weight preset) during setup
// with direct invocation OFF causes subsequent `launch pi|opencode|omp` to inject aiven/glm-5, lets explicit
// --model/-m args override, and falls back cleanly when the persisted alias is no longer granted.
func TestSetupToLaunchPersistsChosenModelWithoutNativeDefault(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		tool, flag, nativeDefaultFile string
	}{
		{"pi", "--model", ".pi/agent/settings.json"},
		{"opencode", "-m", ".config/opencode/opencode.json"},
		{"omp", "--model", ".omp/agent/config.yml"},
	} {
		t.Run(tc.tool, func(t *testing.T) {
			t.Parallel()
			g := newGatewayDouble(t)
			s := newSession(t, g).stdin(keyProductionOwned)
			// Beat 2: 1=Anthropic, 2=OpenAI, 3=Gemini, 4=Open-weight (deepseek-v3.2); Beat 3: 2=No (launch only); Review: y=Apply.
			s.deps.Prompter = &scriptedPrompter{answers: []string{"4", "2", "y"}}
			r := s.run("setup", tc.tool, "--key-stdin", "--plain")
			if r.code != 0 {
				t.Fatalf("setup %s: exit %d, stderr:\n%s", tc.tool, r.code, r.stderr)
			}

			// Verify ai-gateway-models.json persisted deepseek-v3.2 with mode 0600 on Unix.
			prefsPath := config.ModelPrefsPath(s.fakeHome)
			if runtime.GOOS != "windows" {
				info, err := os.Stat(prefsPath)
				if err != nil {
					t.Fatalf("prefs file missing: %v", err)
				}
				if info.Mode().Perm() != 0o600 {
					t.Errorf("prefs mode = %o, want 0600", info.Mode().Perm())
				}
			}
			gotPref, err := config.LoadModelPref(s.fakeHome, s.env.BaseURL, tc.tool)
			if err != nil || gotPref != "deepseek-v3.2" {
				t.Fatalf("LoadModelPref = %q, %v; want deepseek-v3.2", gotPref, err)
			}
			// Direct invocation stayed OFF.
			if tc.tool != "opencode" {
				if _, err := os.Stat(filepath.Join(s.fakeHome, tc.nativeDefaultFile)); !os.IsNotExist(err) {
					t.Errorf("native default %s written despite No", tc.nativeDefaultFile)
				}
			} else {
				cfg := readJSON(t, filepath.Join(s.fakeHome, tc.nativeDefaultFile))
				if _, hasModel := cfg["model"]; hasModel {
					t.Errorf("opencode.json set model despite No: %v", cfg["model"])
				}
			}

			// 1. launch without args injects --model for pi/omp and leaves root interactive opencode clean.
			if lr := s.run("launch", tc.tool); lr.code != 0 {
				t.Fatalf("launch %s: exit %d, stderr:\n%s", tc.tool, lr.code, lr.stderr)
			}
			wantFirstArgv := []string{tc.tool, tc.flag, "aiven/deepseek-v3.2"}
			if tc.tool == "opencode" {
				wantFirstArgv = []string{"opencode"}
			}
			if got := s.runner.calls[0].argv; !slices.Equal(got, wantFirstArgv) {
				t.Fatalf("launch argv = %v, want %v", got, wantFirstArgv)
			}

			// 1b. launch with non-model native args also injects aiven/deepseek-v3.2 (and after run/mini for OpenCode).
			var extraArgs, wantExtraArgv []string
			switch tc.tool {
			case "pi":
				extraArgs = []string{"--continue"}
				wantExtraArgv = []string{"pi", "--model", "aiven/deepseek-v3.2", "--continue"}
			case "omp":
				extraArgs = []string{"-p", "hi"}
				wantExtraArgv = []string{"omp", "--model", "aiven/deepseek-v3.2", "-p", "hi"}
			case "opencode":
				extraArgs = []string{"run", "--pure", "hi"}
				wantExtraArgv = []string{"opencode", "run", "-m", "aiven/deepseek-v3.2", "--pure", "hi"}
			}
			if lr := s.run(append([]string{"launch", tc.tool, "--"}, extraArgs...)...); lr.code != 0 {
				t.Fatalf("launch extra args %s: exit %d, stderr:\n%s", tc.tool, lr.code, lr.stderr)
			}
			if got := s.runner.calls[1].argv; !slices.Equal(got, wantExtraArgv) {
				t.Fatalf("extra args argv = %v, want %v", got, wantExtraArgv)
			}

			// 2. Explicit native --model/-m after -- still overrides.
			if lr := s.run("launch", tc.tool, "--", tc.flag, "aiven/glm-5"); lr.code != 0 {
				t.Fatalf("launch override: exit %d, stderr:\n%s", lr.code, lr.stderr)
			}
			if got := s.runner.calls[2].argv; !slices.Equal(
				got,
				[]string{tc.tool, tc.flag, "aiven/glm-5"},
			) {
				t.Fatalf("override argv = %v", got)
			}

			// 2b. Meta flags (--help) and non-session subcommands (opencode models) pass through unchanged.
			if lr := s.run("launch", tc.tool, "--", "--help"); lr.code != 0 {
				t.Fatalf("launch --help: exit %d, stderr:\n%s", lr.code, lr.stderr)
			}
			if got := s.runner.calls[3].argv; !slices.Equal(got, []string{tc.tool, "--help"}) {
				t.Fatalf("--help argv = %v", got)
			}

			// 3. When key no longer grants glm-5 (keyClaudeOnly grants claude-sonnet/opus/haiku), launch falls back cleanly.
			s.loggedIn(keyClaudeOnly)
			// Refresh tool catalogue so claude-sonnet exists in models.json/opencode.json/models.yml.
			if rr := s.run("setup", tc.tool, "--yes"); rr.code != 0 {
				t.Fatalf("refresh setup: exit %d, stderr:\n%s", rr.code, rr.stderr)
			}
			var fallbackArgs, wantFallback []string
			if tc.tool == "opencode" {
				fallbackArgs = []string{"launch", "opencode", "run", "hi"}
				wantFallback = []string{"opencode", "run", "-m", "aiven/claude-sonnet", "hi"}
			} else {
				fallbackArgs = []string{"launch", tc.tool}
				wantFallback = []string{tc.tool, tc.flag, "aiven/claude-sonnet"}
			}
			if lr := s.run(fallbackArgs...); lr.code != 0 {
				t.Fatalf("launch fallback: exit %d, stderr:\n%s", lr.code, lr.stderr)
			}
			if got := s.runner.calls[4].argv; !slices.Equal(got, wantFallback) {
				t.Fatalf("fallback argv = %v, want %v", got, wantFallback)
			}
		})
	}
}

func assertNoProprietaryPreset(t *testing.T, stderr string) {
	t.Helper()
	for _, preset := range []string{") Anthropic (", ") OpenAI (", ") Gemini ("} {
		if strings.Contains(stderr, preset) {
			t.Errorf("open-weight key offers %q:\n%s", preset, stderr)
		}
	}
}

// Without a curated preset, plain single-tool setup offers the catalogue default before Custom model…, and choosing
// it on a rerun replaces a saved custom model rather than reusing it.
func TestSetupPlainRecommendedDefaultsWithoutPresetReplacesSavedModel(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ tool, flag string }{
		{"codex", ""}, {"pi", "--model"}, {"opencode", "-m"}, {"omp", "--model"},
	} {
		t.Run(tc.tool, func(t *testing.T) {
			t.Parallel()
			s := newSession(t, newGatewayDouble(t)).stdin(keyFastOpenWeight)
			// Default model: 2=Custom model…, then gemma-3-27b; Default provider: n (launch only); Review: y.
			s.deps.Prompter = &scriptedPrompter{answers: []string{"2", "gemma-3-27b", "n", "y"}}
			r := s.run("setup", tc.tool, "--key-stdin", "--plain")
			if r.code != 0 || !strings.Contains(r.stderr, "1) Recommended defaults (qwen3-coder-30b)") ||
				!strings.Contains(r.stderr, "2) Custom model… (pick from 3 granted models)") {
				t.Fatalf("fresh setup: exit %d, stderr %s", r.code, r.stderr)
			}
			assertNoProprietaryPreset(t, r.stderr)
			// Default model: 2=Recommended defaults; Default provider: n; Review: y.
			s.deps.Prompter = &scriptedPrompter{answers: []string{"2", "n", "y"}}
			r = s.run("setup", tc.tool, "--plain")
			if r.code != 0 || !strings.Contains(r.stderr, "1) Keep current (gemma-3-27b)") ||
				!strings.Contains(r.stderr, "2) Recommended defaults (qwen3-coder-30b)") {
				t.Fatalf("rerun: exit %d, stderr %s", r.code, r.stderr)
			}
			if tc.tool == "codex" {
				if got := codexConfigOf(t, s).Model; got != "qwen3-coder-30b" {
					t.Errorf("codex model = %q, want qwen3-coder-30b", got)
				}
				return
			}
			if got, err := config.LoadModelPref(s.fakeHome, s.env.BaseURL, tc.tool); err != nil ||
				got != "qwen3-coder-30b" {
				t.Errorf("saved model = %q, %v; want qwen3-coder-30b", got, err)
			}
			if tc.tool == "opencode" {
				if lr := s.run("launch", "opencode", "run", "hi"); lr.code != 0 {
					t.Fatalf("launch run: exit %d, stderr %s", lr.code, lr.stderr)
				}
				if got := s.runner.calls[0].argv; !slices.Equal(
					got,
					[]string{"opencode", "run", "-m", "aiven/qwen3-coder-30b", "hi"},
				) {
					t.Errorf("launch run argv = %v", got)
				}
				return
			}
			if lr := s.run("launch", tc.tool); lr.code != 0 {
				t.Fatalf("launch: exit %d, stderr %s", lr.code, lr.stderr)
			}
			want := []string{tc.tool, tc.flag, "aiven/qwen3-coder-30b"}
			if got := s.runner.calls[0].argv; !slices.Equal(got, want) {
				t.Errorf("launch argv = %v, want %v", got, want)
			}
		})
	}
}

func TestSetupPlainFreshOpenWeightPresetOnLAKey(t *testing.T) {
	t.Parallel()
	for _, tool := range []string{"claude", "codex", "pi", "opencode", "omp"} {
		t.Run(tool, func(t *testing.T) {
			t.Parallel()
			g := newGatewayDouble(t)
			probes := recordProbes(t, g)
			s := newSession(t, g).stdin(keyOpenWeightLA)
			// Beat 2: Enter (1=Open-weight), Beat 3: n (launch only), Review: y (apply).
			s.deps.Prompter = &scriptedPrompter{answers: []string{"", "n", "y"}}
			r := s.run("setup", tool, "--key-stdin", "--plain")
			if r.code != 0 {
				t.Fatalf("exit %d, stderr %s", r.code, r.stderr)
			}
			first := "1) Open-weight (deepseek-v3.2"
			if tool == "claude" {
				first = "1) Recommended defaults (deepseek-v3.2)"
			}
			if !strings.Contains(r.stderr, first) {
				t.Fatalf("expected %q as default option 1:\n%s", first, r.stderr)
			}
			assertNoProprietaryPreset(t, r.stderr)
			gotProbes := probes()
			switch tool {
			case "claude":
				if !slices.Equal(gotProbes["/v1/messages"], []string{"deepseek-v3.2"}) {
					t.Fatalf("claude probes = %v", gotProbes)
				}
				cfg := readJSON(t, filepath.Join(s.fakeHome, claude.SettingsFile))
				env := cfg["env"].(map[string]any)
				if cfg["model"] != "deepseek-v3.2" || env["ANTHROPIC_DEFAULT_HAIKU_MODEL"] != "glm-4.7-flash" {
					t.Fatalf("claude settings = %v", cfg)
				}
			case "codex":
				if !slices.Equal(gotProbes["/v1/responses"], []string{"deepseek-v3.2"}) {
					t.Fatalf("codex probes = %v", gotProbes)
				}
				if got := codexConfigOf(t, s).Model; got != "deepseek-v3.2" {
					t.Fatalf("codex model = %q, want deepseek-v3.2", got)
				}
			case "pi":
				if !slices.Contains(gotProbes["/v1/chat/completions"], "deepseek-v3.2") ||
					!strings.Contains(r.stderr, "pi --model aiven/deepseek-v3.2\n") {
					t.Fatalf("pi probes=%v stderr=%s", gotProbes, r.stderr)
				}
			case "opencode":
				if !slices.Equal(gotProbes["/v1/chat/completions"], []string{"deepseek-v3.2"}) ||
					!strings.Contains(
						r.stderr,
						"aiven-ai-gateway opencode run <message>\n    Saved model (run, or interactive aiven-ai-gateway opencode mini on v2): deepseek-v3.2\n",
					) ||
					strings.Contains(r.stderr, "Default model: deepseek-v3.2") ||
					strings.Contains(r.stderr, "opencode -m ") {
					t.Fatalf("opencode probes=%v stderr=%s", gotProbes, r.stderr)
				}
			case "omp":
				if !slices.Contains(gotProbes["/v1/chat/completions"], "deepseek-v3.2") ||
					!strings.Contains(r.stderr, "omp --model aiven/deepseek-v3.2\n") {
					t.Fatalf("omp probes=%v stderr=%s", gotProbes, r.stderr)
				}
			}
		})
	}
}

func TestSetupZeroInstalledToolsExitsBeforeKeyAndNonInteractiveWithoutYesSavesNoKey(t *testing.T) {
	t.Parallel()

	t.Run("zero installed harnesses exits before obtainKey", func(t *testing.T) {
		t.Parallel()
		g := newGatewayDouble(t)
		s := newSession(t, g)
		s.runner.missing = []string{"pi", "opencode", "codex", "claude", "omp", "copilot", "hermes"}
		p := &scriptedPrompter{}
		s.deps.Prompter = p
		r := s.run("setup")
		if r.code != 0 || len(g.journal()) != 0 || len(p.prompts) != 0 ||
			!strings.Contains(r.stderr, "No supported coding harnesses found on PATH.") ||
			!strings.Contains(r.stderr, "aiven-ai-gateway login") {
			t.Fatalf("exit %d, requests %d, prompts %q, stderr:\n%s",
				r.code, len(g.journal()), p.prompts, r.stderr)
		}
		if _, err := os.Stat(s.keyPath()); !os.IsNotExist(err) {
			t.Error("key file created with zero installed tools")
		}
	})

	t.Run("non-interactive without --yes saves neither key nor model prefs", func(t *testing.T) {
		t.Parallel()
		g := newGatewayDouble(t)
		s := newSession(t, g).stdin(keyValid)
		// Prompter is nil (non-interactive) and --yes is omitted.
		r := s.run("setup", "pi", "--key-stdin")
		if r.code != 0 || !strings.Contains(r.stderr, "without a terminal, rerun with --yes to apply") {
			t.Fatalf("exit %d, stderr:\n%s", r.code, r.stderr)
		}
		if _, err := os.Stat(s.keyPath()); !os.IsNotExist(err) {
			t.Error("non-interactive setup without --yes saved key")
		}
		if _, err := os.Stat(config.ModelPrefsPath(s.fakeHome)); !os.IsNotExist(err) {
			t.Error("non-interactive setup without --yes saved model prefs")
		}
	})

	t.Run("cancelled setup saves neither key nor model prefs", func(t *testing.T) {
		t.Parallel()
		g := newGatewayDouble(t)
		s := newSession(t, g).stdin(keyProductionOwned)
		// Choose Open-weight (deepseek-v3.2), No direct (2), Decline (n).
		s.deps.Prompter = &scriptedPrompter{answers: []string{"4", "2", "n"}}
		r := s.run("setup", "pi", "--key-stdin", "--plain")
		if r.code != 0 || !strings.Contains(r.stderr, "declined") {
			t.Fatalf("exit %d, stderr:\n%s", r.code, r.stderr)
		}
		if _, err := os.Stat(s.keyPath()); !os.IsNotExist(err) {
			t.Error("declined setup saved key")
		}
		if _, err := os.Stat(config.ModelPrefsPath(s.fakeHome)); !os.IsNotExist(err) {
			t.Error("declined setup saved model prefs")
		}
	})
}

func TestSetupYesRefusesUngrantedModelAndSuggestsProviderAlias(t *testing.T) {
	t.Parallel()
	g := newGatewayDouble(t)
	s := newSession(t, g).stdin(keyProductionOwned)
	s.writeUserSettings("settings.json", `{"model":"eu.anthropic.claude-sonnet-5.5"}`)
	r := s.run("setup", "claude", "--key-stdin", "--yes")
	if r.code == 0 || !strings.Contains(r.stderr, "eu.anthropic.claude-sonnet-5.5") ||
		!strings.Contains(r.stderr, "try claude-sonnet-5-5") {
		t.Fatalf("exit %d, stderr:\n%s", r.code, r.stderr)
	}
	if _, err := os.Stat(s.keyPath()); !os.IsNotExist(err) {
		t.Error("key saved despite ungranted model")
	}
}

// R2: (a) User ~/.claude/settings.json with ANTHROPIC_MODEL=claude-retired + direct invocation OFF +
// selecting Open-weight succeeds, probes glm-5, writes blank ANTHROPIC_MODEL in aiven.settings.json, and
// launch claude runs glm-5; (b) project .claude/settings.local.json ungranted refuses without fake repair.
func TestClaudeUntouchedUserAndProjectLayerRecoveryBoundaries(t *testing.T) {
	t.Parallel()

	t.Run(
		"user ANTHROPIC_MODEL ungranted repaired in dedicated settings with direct OFF",
		func(t *testing.T) {
			t.Parallel()
			g := newGatewayDouble(t)
			probes := recordProbes(t, g)
			s := newSession(t, g).stdin(keyOpenWeightLA)
			s.writeUserSettings("settings.json", `{"env":{"ANTHROPIC_MODEL":"claude-retired"}}`)
			// Beat 2: 1=Keep unchanged, 2=Recommended defaults (Open-weight deepseek-v3.2); Beat 3: 2=No; Review: 1=Apply.
			s.deps.Prompter = &scriptedPrompter{answers: []string{"2", "2", "1"}}
			r := s.run("setup", "claude", "--key-stdin", "--plain")
			if r.code != 0 {
				t.Fatalf("setup exit %d, stderr:\n%s", r.code, r.stderr)
			}
			if got := probes()["/v1/messages"]; !slices.Equal(got, []string{"deepseek-v3.2"}) {
				t.Fatalf("probes = %v, want [deepseek-v3.2]", got)
			}
			cfg := readJSON(t, filepath.Join(s.fakeHome, claude.SettingsFile))
			env := cfg["env"].(map[string]any)
			if cfg["model"] != "deepseek-v3.2" || env["ANTHROPIC_MODEL"] != "" {
				t.Fatalf("aiven.settings.json = %v, want model=deepseek-v3.2 and blank ANTHROPIC_MODEL", cfg)
			}
			// Untouched ~/.claude/settings.json stays as user left it.
			userCfg := readJSON(t, filepath.Join(s.fakeHome, ".claude", "settings.json"))
			if userCfg["env"].(map[string]any)["ANTHROPIC_MODEL"] != "claude-retired" {
				t.Fatalf("user settings.json was unexpectedly modified: %v", userCfg)
			}
			// launch claude must run deepseek-v3.2, not claude-retired.
			if lr := s.run("launch", "claude"); lr.code != 0 {
				t.Fatalf("launch claude exit %d: %s", lr.code, lr.stderr)
			}
			if got, _ := s.launched().envVar("ANTHROPIC_MODEL"); got != "deepseek-v3.2" {
				t.Errorf("launch ANTHROPIC_MODEL = %q, want deepseek-v3.2", got)
			}
		},
	)

	t.Run(
		"project settings.local.json ungranted is warned about once and the model step runs",
		func(t *testing.T) {
			t.Parallel()
			g := newGatewayDouble(t)
			probes := recordProbes(t, g)
			s := newSession(t, g).stdin(keyOpenWeightLA)
			s.env.WorkDir = filepath.Join(s.fakeHome, "work")
			s.writeProjectSettings("settings.local.json", `{"env":{"ANTHROPIC_MODEL":"claude-retired"}}`)
			// Models: 1=Recommended defaults (deepseek-v3.2); Default provider: 2=No; Review: 1=Apply.
			s.deps.Prompter = &scriptedPrompter{answers: []string{"1", "2", "1"}}
			r := s.run("setup", "claude", "--key-stdin", "--plain")
			if r.code != 0 {
				t.Fatalf("exit %d, stderr:\n%s", r.code, r.stderr)
			}
			for _, want := range []string{
				"Claude Code: this folder has its own settings in ~/work/.claude/settings.local.json. " +
					"They select claude-retired, which this key does not grant. " +
					"Setup does not change project files.",
				"configured; this folder has its own settings in ~/work/.claude/settings.local.json " +
					"that select claude-retired, which this key does not grant; " +
					"aiven-ai-gateway claude ignores that model, plain claude started here uses it",
				"Default model     deepseek-v3.2\n",
			} {
				if strings.Count(r.stderr, want) != 1 {
					t.Errorf("want exactly one %q in:\n%s", want, r.stderr)
				}
			}
			if got := probes()["/v1/messages"]; !slices.Equal(got, []string{"deepseek-v3.2"}) {
				t.Errorf("probes = %v, want [deepseek-v3.2]", got)
			}
			if cfg := readJSON(
				t,
				filepath.Join(s.fakeHome, claude.SettingsFile),
			); cfg["model"] != "deepseek-v3.2" {
				t.Errorf("aiven.settings.json = %v, want model deepseek-v3.2", cfg)
			}
			if _, err := os.Stat(s.keyPath()); err != nil {
				t.Errorf("key not saved: %v", err)
			}
			// Launch ignores the same project pin: the child runs what setup checked, in env and in the overlay.
			if lr := s.run("launch", "claude"); lr.code != 0 {
				t.Fatalf("launch claude exit %d: %s", lr.code, lr.stderr)
			}
			c := s.launched()
			var overlay struct {
				Env map[string]string `json:"env"`
			}
			if err := json.Unmarshal([]byte(c.argv[2]), &overlay); err != nil {
				t.Fatal(err)
			}
			for name, want := range map[string]string{
				"ANTHROPIC_MODEL":                "deepseek-v3.2",
				"ANTHROPIC_DEFAULT_OPUS_MODEL":   "deepseek-v3.2",
				"ANTHROPIC_DEFAULT_SONNET_MODEL": "deepseek-v3.2",
				"ANTHROPIC_DEFAULT_HAIKU_MODEL":  "glm-4.7-flash",
				"ANTHROPIC_DEFAULT_FABLE_MODEL":  "deepseek-v3.2",
				"ANTHROPIC_BASE_URL":             g.URL,
			} {
				if got, _ := c.envVar(name); got != want {
					t.Errorf("child %s = %q, want %q", name, got, want)
				}
				if got, ok := overlay.Env[name]; ok && got != want {
					t.Errorf("overlay %s = %q, want %q", name, got, want)
				}
			}
		},
	)
}

// R4: Repeat setup (--yes --plain) probes the persisted launcher model (deepseek-v3.2) rather than SonnetOrFirst.
func TestRepeatSetupProbesPersistedLauncherModel(t *testing.T) {
	t.Parallel()
	g := newGatewayDouble(t)
	s := newSession(t, g).stdin(keyProductionOwned)
	// First setup: choose Open-weight (option 4 -> deepseek-v3.2), direct OFF (2), Apply (1).
	s.deps.Prompter = &scriptedPrompter{answers: []string{"4", "2", "1"}}
	if r := s.run("setup", "opencode", "--key-stdin", "--plain"); r.code != 0 {
		t.Fatalf("first setup exit %d: %s", r.code, r.stderr)
	}
	// Second setup: --yes --plain with no prompt must probe deepseek-v3.2 (persisted), not claude-sonnet-5-5!
	probes := recordProbes(t, g)
	s.deps.Prompter = nil
	r := s.run("setup", "opencode", "--yes", "--plain")
	if r.code != 0 {
		t.Fatalf("repeat setup exit %d: %s", r.code, r.stderr)
	}
	if got := probes()["/v1/chat/completions"]; !slices.Equal(got, []string{"deepseek-v3.2"}) {
		t.Fatalf("repeat setup probed %v, want [deepseek-v3.2]", got)
	}
	if !strings.Contains(
		r.stderr,
		"aiven-ai-gateway opencode run <message>\n    Saved model (run, or interactive aiven-ai-gateway opencode mini on v2): deepseek-v3.2\n",
	) ||
		strings.Contains(r.stderr, "Default model: deepseek-v3.2") ||
		strings.Contains(r.stderr, "opencode -m ") {
		t.Errorf("repeat setup output did not retain deepseek-v3.2 cleanly:\n%s", r.stderr)
	}
}

func TestSetupPlainChoosesGeminiModelForClaudeCode(t *testing.T) {
	t.Parallel()
	g := newGatewayDouble(t)
	probes := recordProbes(t, g)
	s := newSession(t, g).stdin(keyProductionOwned)
	// Beat 2: 2=Choose models, then gemini-4-argon by id; Beat 3: 2=No; Review: 1=Apply.
	s.deps.Prompter = &scriptedPrompter{answers: []string{"2", "gemini-4-argon", "2", "1"}}
	r := s.run("setup", "claude", "--key-stdin", "--plain")
	if r.code != 0 {
		t.Fatalf("setup exit %d: %s", r.code, r.stderr)
	}
	if got := probes()["/v1/messages"]; !slices.Equal(got, []string{"gemini-4-argon"}) {
		t.Fatalf("probes = %v, want [gemini-4-argon]", got)
	}
	cfg := readJSON(t, filepath.Join(s.fakeHome, claude.SettingsFile))
	env := cfg["env"].(map[string]any)
	if cfg["model"] != "gemini-4-argon[1m]" ||
		env["ANTHROPIC_CUSTOM_MODEL_OPTION"] != "gemini-4-argon[1m]" ||
		env["ANTHROPIC_DEFAULT_HAIKU_MODEL"] != "claude-haiku-5.5" {
		t.Fatalf("claude settings = %v", cfg)
	}
}

func TestSetupGeminiPresetDefaultsToNeon(t *testing.T) {
	t.Parallel()
	s := newSession(t, newGatewayDouble(t)).stdin(keyGeminiFour)
	// Beat 2: 1=Gemini; Beat 3: 2=No; Review: y=Apply.
	s.deps.Prompter = &scriptedPrompter{answers: []string{"1", "2", "y"}}
	r := s.run("setup", "opencode", "--key-stdin", "--plain")
	if r.code != 0 ||
		!strings.Contains(
			r.stderr,
			"aiven-ai-gateway opencode run <message>\n    Saved model (run, or interactive aiven-ai-gateway opencode mini on v2): gemini-4-neon\n",
		) ||
		strings.Contains(r.stderr, "Default model: gemini-4-neon") ||
		strings.Contains(r.stderr, "opencode -m ") {
		t.Fatalf("exit %d, stderr:\n%s", r.code, r.stderr)
	}
}

// Mutant: FindPreset takes the first alias of the whole catalogue, or sonnet from unfiltered models.
func TestClaudeDefaultFollowsCatalogueOwnership(t *testing.T) {
	for key, want := range map[string]string{
		keyOwnedFable:    "claude-fable-5-2",
		keyPrivateSonnet: "claude-haiku-5-5",
		// An owner no reviewed list names keeps its Claude id. Mutant: IsClaude refuses unreviewed owners.
		keyUnreviewedOwner: "claude-sonnet-5-5",
	} {
		s := newSession(t, newGatewayDouble(t)).loggedIn(key)
		if r := s.run("setup", "claude", "--yes"); r.code != 0 {
			t.Fatalf("%s: exit %d, stderr %q", key, r.code, r.stderr)
		}
		path := filepath.Join(s.fakeHome, filepath.FromSlash(claude.SettingsFile))
		got, _ := readJSON(t, path)["model"].(string)
		if got != want {
			t.Errorf("%s: default model %q, want %q", key, got, want)
		}
	}
}

// A saved launcher preference or unwired native model setting does not make a tool read as configured.
func TestSavedPreferenceAloneLeavesBadgeNew(t *testing.T) {
	for _, tc := range []struct {
		name  string
		tool  string
		label string
		setup func(t *testing.T, s *session)
		want  string
	}{
		{
			name:  "pi saved preference alone",
			tool:  "pi",
			label: "Pi (pi)",
			setup: func(t *testing.T, s *session) {
				prefs := map[string]string{"pi": "deepseek-v3.2"}
				if err := config.SaveModelPrefs(s.fakeHome, s.env.BaseURL, prefs, nil); err != nil {
					t.Fatal(err)
				}
			},
			want: "Keep current (deepseek-v3.2)",
		},
		{
			name:  "claude unwired settings with granted model",
			tool:  "claude",
			label: "Claude Code (claude)",
			setup: func(t *testing.T, s *session) {
				s.writeUserSettings("settings.json", `{"model":"claude-sonnet-5-5"}`)
			},
		},
		{
			name:  "codex unwired profile with granted model",
			tool:  "codex",
			label: "Codex (codex)",
			setup: func(t *testing.T, s *session) {
				writeFile(
					t,
					filepath.Join(s.fakeHome, ".codex", "aiven.config.toml"),
					"model_provider = \"aiven\"\nmodel = \"gpt-5.4\"\n",
				)
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newSession(t, newGatewayDouble(t)).loggedIn(keyProduction)
			for _, other := range []string{"pi", "opencode", "codex", "claude", "omp", "copilot", "hermes"} {
				if other != tc.tool {
					s.runner.missing = append(s.runner.missing, other)
				}
			}
			tc.setup(t, s)
			s.deps.Prompter = &scriptedPrompter{answers: []string{tc.tool, "", "n", "1"}}
			r := s.run("setup", "--plain")
			if !strings.Contains(r.stderr, tc.label+" — new\n") ||
				strings.Contains(r.stderr, tc.label+" — configured") {
				t.Errorf("badge is not new: %q", r.stderr)
			}
			if tc.want != "" && !strings.Contains(r.stderr, tc.want) {
				t.Errorf("%q not offered: %q", tc.want, r.stderr)
			}
		})
	}
}

// Enter on a rerun keeps the launcher model saved earlier instead of switching to the first preset.
// Mutant: inspectConfiguredModel returns an empty configuredModel for launcher tools.
func TestSingleToolRerunKeepsSavedLauncherModel(t *testing.T) {
	for _, tool := range []string{"pi", "opencode", "omp"} {
		t.Run(tool, func(t *testing.T) {
			s := newSession(t, newGatewayDouble(t)).loggedIn(keyProduction)
			if r := s.run("setup", tool, "--yes"); r.code != 0 {
				t.Fatalf("setup: %s", r.stderr)
			}
			prefs := map[string]string{tool: "deepseek-v3.2"}
			if err := config.SaveModelPrefs(s.fakeHome, s.env.BaseURL, prefs, nil); err != nil {
				t.Fatal(err)
			}
			// Enter on the model menu, n on the default provider, 1 at review if anything changed.
			s.deps.Prompter = &scriptedPrompter{answers: []string{"", "n", "1"}}
			r := s.run("setup", tool, "--plain")
			got, err := config.LoadModelPref(s.fakeHome, s.env.BaseURL, tool)
			if r.code != 0 || err != nil || got != "deepseek-v3.2" ||
				!strings.Contains(r.stderr, "Keep current (deepseek-v3.2)") {
				t.Fatalf("exit %d, preference %q %v, stderr %q", r.code, got, err, r.stderr)
			}
		})
	}
}

func TestSetupPlainCodexDefault(t *testing.T) {
	t.Parallel()
	const refuseProfile = "model = \"gpt-retired\"\n"
	for _, tc := range []struct {
		name, tool, key, existing, answer, wantPrompt, wantModel, wantStderr string
		refuse                                                               bool
	}{
		{"fresh 6.2", "codex", keyMixedFrontier, "", "", "2", "gpt-6.2-sol", "", false},
		{"6.1 fallback", "codex", keyProduction, "", "", "2", "gpt-6.1-sol", "", false},
		{"claude-only", "codex", keyClaudeOnly, "", "", "1", "claude-sonnet", "", false},
		{"manual anthropic", "codex", keyMixedFrontier, "", "1", "2", "claude-sonnet-5-5", "", false},
		{"manual gemini", "codex", keyMixedFrontier, "", "3", "2", "gemini-4-neon", "", false},
		{"manual open-weight", "codex", keyMixedFrontier, "", "4", "2", "deepseek-v4.1-flash-1017", "", false},
		{"existing granted", "codex", keyMixedFrontier, "claude-sonnet-5-5", "", "1", "claude-sonnet-5-5", "1) Keep current (claude-sonnet-5-5)", false},
		{"existing ungranted", "codex", keyMixedFrontier, "gpt-retired", "", "1", "", "1) Leave unchanged (cancel setup)", true},
		{"opencode enter", "opencode", keyMixedFrontier, "", "", "1", "", "aiven-ai-gateway opencode run <message>\n    Saved model (run, or interactive aiven-ai-gateway opencode mini on v2): claude-sonnet-5-5\n", false},
		{"opencode openai", "opencode", keyMixedFrontier, "", "2", "1", "", "aiven-ai-gateway opencode run <message>\n    Saved model (run, or interactive aiven-ai-gateway opencode mini on v2): gpt-6.2-sol\n", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			g := newGatewayDouble(t)
			probes := recordProbes(t, g)
			s := newSession(t, g).stdin(tc.key)
			profilePath := filepath.Join(s.fakeHome, ".codex/aiven.config.toml")
			if tc.existing != "" {
				writeFile(t, profilePath, "model = \""+tc.existing+"\"\n")
			}
			answers := []string{tc.answer, "2", "y"}
			if tc.refuse {
				answers = []string{tc.answer}
			}
			prompt := &scriptedPrompter{answers: answers}
			s.deps.Prompter = prompt
			r := s.run("setup", tc.tool, "--key-stdin", "--plain")
			wantAsk := "Choose model option (Enter for " + tc.wantPrompt + "): "
			if len(prompt.prompts) == 0 || prompt.prompts[0] != wantAsk {
				t.Errorf("prompts = %q, want %q", prompt.prompts, wantAsk)
			}
			if tc.wantStderr != "" && !strings.Contains(r.stderr, tc.wantStderr) {
				t.Errorf("stderr missing %q:\n%s", tc.wantStderr, r.stderr)
			}
			if tc.refuse {
				if r.code == 0 || !strings.Contains(r.stderr, "does not grant") {
					t.Fatalf("exit %d, stderr:\n%s", r.code, r.stderr)
				}
				if got := probes(); len(got) != 0 {
					t.Errorf("sent probes on refusal: %v", got)
				}
				if _, err := os.Stat(s.keyPath()); !os.IsNotExist(err) {
					t.Error("saved key on ungranted refusal")
				}
				if data, _ := os.ReadFile(profilePath); string(data) != refuseProfile {
					t.Errorf("profile changed on refusal: %q", data)
				}
				return
			}
			if r.code != 0 {
				t.Fatalf("setup exit %d: %s", r.code, r.stderr)
			}
			if tc.tool == "codex" {
				if got := codexConfigOf(t, s).Model; got != tc.wantModel {
					t.Errorf("profile model = %q, want %q", got, tc.wantModel)
				}
				if got := probes()["/v1/responses"]; !slices.Equal(got, []string{tc.wantModel}) {
					t.Errorf("responses probes = %v, want [%s]", got, tc.wantModel)
				}
			}
		})
	}
}

func TestSetupOpencodeAdvertisedCommandMatchesNativeModel(t *testing.T) {
	t.Parallel()

	t.Run("launch-only preserves non-Aiven native model and advertises run", func(t *testing.T) {
		t.Parallel()
		s := newSession(t, newGatewayDouble(t)).stdin(keyValid)
		ocPath := filepath.Join(s.fakeHome, ".config", "opencode", "opencode.json")
		writeFile(t, ocPath, `{"model":"anthropic/native-default"}`)
		// Beat 2: 1=Anthropic (claude-sonnet), Beat 3: 2=No (launch only), Review: y=Apply.
		s.deps.Prompter = &scriptedPrompter{answers: []string{"1", "2", "y"}}
		r := s.run("setup", "opencode", "--key-stdin", "--plain")
		if r.code != 0 {
			t.Fatalf("setup failed (exit %d):\n%s", r.code, r.stderr)
		}
		if !strings.Contains(r.stderr, "2) No — only via 'aiven-ai-gateway opencode run' (v2: mini)") ||
			strings.Contains(r.stderr, "No — only via 'aiven-ai-gateway opencode'") {
			t.Errorf("Beat 3 prompt did not scope launch-only OpenCode:\n%s", r.stderr)
		}
		if !strings.Contains(r.stderr, "  Run/mini model    claude-sonnet\n") ||
			!strings.Contains(r.stderr, "  Plain opencode    anthropic/native-default\n") ||
			strings.Contains(r.stderr, "  Default model     claude-sonnet\n") {
			t.Errorf("Review table did not match native opencode.json model:\n%s", r.stderr)
		}
		if !strings.Contains(
			r.stderr,
			"Start a session\n  aiven-ai-gateway opencode run <message>\n    Saved model (run, or interactive aiven-ai-gateway opencode mini on v2): claude-sonnet\n    Interactive aiven-ai-gateway opencode uses global opencode.json (anthropic/native-default)\n",
		) ||
			strings.Contains(r.stderr, "    Default model: claude-sonnet") ||
			strings.Contains(r.stderr, "Or start the native tool directly") {
			t.Errorf("Start a session summary did not match native model:\n%s", r.stderr)
		}
		if cfg := readJSON(t, ocPath); cfg["model"] != "anthropic/native-default" {
			t.Errorf("opencode.json model = %v, want anthropic/native-default", cfg["model"])
		}
		if lr := s.run("launch", "opencode"); lr.code != 0 ||
			!slices.Equal(s.runner.calls[0].argv, []string{"opencode"}) {
			t.Fatalf("root launch: exit %d, calls %+v, stderr %q", lr.code, s.runner.calls, lr.stderr)
		}
		if lr := s.run("launch", "opencode", "run", "hi"); lr.code != 0 ||
			!slices.Equal(
				s.runner.calls[1].argv,
				[]string{"opencode", "run", "-m", "aiven/claude-sonnet", "hi"},
			) {
			t.Fatalf("run launch: exit %d, calls %+v, stderr %q", lr.code, s.runner.calls, lr.stderr)
		}
	})

	t.Run("native default enabled advertises bare opencode with Default model", func(t *testing.T) {
		t.Parallel()
		s := newSession(t, newGatewayDouble(t)).stdin(keyValid)
		ocPath := filepath.Join(s.fakeHome, ".config", "opencode", "opencode.json")
		// Beat 2: 1=Anthropic (claude-sonnet), Beat 3: 1=Yes (make Aiven default), Review: y=Apply.
		s.deps.Prompter = &scriptedPrompter{answers: []string{"1", "1", "y"}}
		r := s.run("setup", "opencode", "--key-stdin", "--plain")
		if r.code != 0 {
			t.Fatalf("setup failed (exit %d):\n%s", r.code, r.stderr)
		}
		if !strings.Contains(r.stderr, "  Default model     claude-sonnet\n") ||
			!strings.Contains(r.stderr, "  Default provider  Aiven\n") {
			t.Errorf("Review table missing Aiven default:\n%s", r.stderr)
		}
		if !strings.Contains(
			r.stderr,
			"Start a session\n  aiven-ai-gateway opencode\n    Default model: claude-sonnet\n",
		) ||
			!strings.Contains(r.stderr, "Or start the native tool directly\n  opencode\n") {
			t.Errorf("Start a session missing bare opencode command:\n%s", r.stderr)
		}
		if cfg := readJSON(t, ocPath); cfg["model"] != "aiven/claude-sonnet" {
			t.Errorf("opencode.json model = %v, want aiven/claude-sonnet", cfg["model"])
		}
	})

	t.Run(
		"existing matching Aiven native default with variant advertises bare opencode",
		func(t *testing.T) {
			t.Parallel()
			for _, native := range []string{"aiven/claude-sonnet", "aiven/claude-sonnet#high"} {
				s := newSession(t, newGatewayDouble(t)).stdin(keyValid)
				ocPath := filepath.Join(s.fakeHome, ".config", "opencode", "opencode.json")
				writeFile(t, ocPath, `{"model":"`+native+`"}`)
				r := s.run("setup", "opencode", "--key-stdin", "--yes", "--plain")
				if r.code != 0 {
					t.Fatalf("%s setup failed (exit %d):\n%s", native, r.code, r.stderr)
				}
				if !strings.Contains(r.stderr, "  Default model     claude-sonnet\n") ||
					strings.Contains(r.stderr, "  Run/mini model") {
					t.Errorf("%s Review table mismatch:\n%s", native, r.stderr)
				}
				if !strings.Contains(
					r.stderr,
					"Start a session\n  aiven-ai-gateway opencode\n    Default model: claude-sonnet\n",
				) {
					t.Errorf(
						"%s Start a session did not match existing Aiven native default:\n%s",
						native,
						r.stderr,
					)
				}
			}
		},
	)
}
