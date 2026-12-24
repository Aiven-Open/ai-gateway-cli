// Copyright (c) 2026 Aiven, Helsinki, Finland. https://aiven.io/

package cli_test

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aiven-open/ai-gateway-cli/internal/cli"
	"github.com/aiven-open/ai-gateway-cli/internal/harness"
	"github.com/aiven-open/ai-gateway-cli/internal/harness/claude"
	"github.com/aiven-open/ai-gateway-cli/internal/harness/omp"
	"github.com/aiven-open/ai-gateway-cli/internal/harness/pi"
)

func TestListedModelsAppearInCLIAndCatalogueConfigurations(t *testing.T) {
	t.Parallel()
	g := newGatewayDouble(t)
	g.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			_, _ = w.Write(
				[]byte(
					`{"data":[{"id":"private-customer-model","display_name":"Private customer display","owned_by":"Private customer"},{"id":"claude-sonnet"},{"id":"gpt-6.1-sol"},{"id":"gpt-oss-120b"}]}`,
				),
			)
			return
		}
		_, _ = w.Write([]byte(`{"choices":[],"content":[],"output":[]}`))
	})
	for _, tool := range []string{"pi", "omp", "claude", "codex", "opencode"} {
		t.Run(tool, func(t *testing.T) {
			t.Parallel()
			s := newSession(t, g).stdin(keyValid)
			for _, args := range [][]string{
				{"login"},
				{"models"},
				{"setup", tool, "--yes"},
				{"launch", tool},
			} {
				r := s.run(args...)
				if r.code != 0 {
					t.Fatalf("%v: code=%d stderr=%s", args, r.code, r.stderr)
				}
				if (args[0] == "login" || args[0] == "models") &&
					!strings.Contains(r.stdout, "private-customer-model") {
					t.Fatalf("%v did not show a listed model", args)
				}
			}
			paths := []string{filepath.Join(s.fakeHome, toolFiles[tool])}
			if tool == "codex" {
				paths = append(paths, filepath.Join(s.fakeHome, ".codex", "aiven.config.toml"))
			}
			for _, path := range paths {
				data, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				if (tool == "pi" || tool == "omp" || tool == "opencode") &&
					!strings.Contains(string(data), "private-customer-model") {
					t.Fatal("catalogue configuration omitted a listed entry")
				}
			}
		})
	}
}

func TestCancellationAfterASuccessfulProtocolPreventsAllWrites(t *testing.T) {
	t.Parallel()
	g := newGatewayDouble(t)
	s := newSession(t, g).stdin(keyValid)
	s.deps.Prompter = &scriptedPrompter{answers: []string{"all"}}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	g.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			_, _ = w.Write(
				[]byte(`{"data":[{"id":"claude-sonnet"},{"id":"gpt-6.1-sol"},{"id":"gpt-oss-120b"}]}`),
			)
			return
		}
		if r.URL.Path == "/v1/chat/completions" {
			cancel()
		}
		_, _ = w.Write([]byte(`{"choices":[],"content":[],"output":[]}`))
	})
	if code := cli.Run(ctx, []string{"setup", "--key-stdin", "--yes"}, s.env, s.deps); code != 1 {
		t.Fatalf("cancelled setup code = %d", code)
	}
	for _, rel := range toolFiles {
		if _, err := os.Stat(filepath.Join(s.fakeHome, rel)); !os.IsNotExist(err) {
			t.Errorf("cancelled setup wrote %s", rel)
		}
	}
	if _, err := os.Stat(s.keyPath()); !os.IsNotExist(err) {
		t.Fatal("cancelled setup saved a key")
	}
}

func TestFailedProtocolCheckPreservesSavedKeyAndReportsNoNewSave(t *testing.T) {
	t.Parallel()
	s := newSession(t, newGatewayDouble(t)).loggedIn(keyNoInfer)
	keyBefore, err := os.ReadFile(s.keyPath())
	if err != nil {
		t.Fatal(err)
	}
	r := s.run("setup", "claude", "--yes")
	if r.code != 1 ||
		!strings.Contains(r.stderr, "not saved by this run; existing key files unchanged") {
		t.Fatalf("misleading failed-check summary: code=%d stderr=%s", r.code, r.stderr)
	}
	if after, err := os.ReadFile(s.keyPath()); err != nil || string(after) != string(keyBefore) {
		t.Fatalf("failed check changed existing credential: %v", err)
	}
}

func TestSetupChecksConfiguredProtocolsAndWritesOnlyReadyTools(t *testing.T) {
	t.Parallel()
	for _, source := range []string{"stdin", "saved", "environment"} {
		t.Run(source, func(t *testing.T) {
			t.Parallel()
			g := newGatewayDouble(t)
			s := newSession(t, g).stdin(keyValid)
			var mu sync.Mutex
			counts := map[string]int{}
			g.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				counts[r.URL.Path]++
				mu.Unlock()
				if r.Method == http.MethodGet {
					_, _ = w.Write(
						[]byte(`{"data":[{"id":"claude-sonnet"},{"id":"gpt-6.1-sol"},{"id":"gpt-oss-120b"}]}`),
					)
					return
				}
				var body map[string]any
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Error(err)
				}
				for _, forbidden := range []string{"store", "stream", "tools"} {
					if _, ok := body[forbidden]; ok {
						t.Errorf("minimal probe included %s", forbidden)
					}
				}
				switch r.URL.Path {
				case "/v1/chat/completions":
					// Pi and OMP check Chat Completions with gpt-oss-120b, OpenCode with claude-sonnet: one model's
					// refusal must not fail a tool that checked another.
					if body["model"] != "gpt-oss-120b" && body["model"] != "claude-sonnet" ||
						body["max_tokens"] != float64(16) {
						t.Errorf("chat body = %v", body)
					}
					if body["model"] == "claude-sonnet" {
						_, _ = w.Write([]byte(`{"object":"chat.completion","choices":[]}`))
						break
					}
					w.WriteHeader(http.StatusBadRequest)
					_, _ = w.Write([]byte(`{"error":{"message":"Unrecognized request argument supplied: store"}}`))
				case "/v1/messages":
					if body["model"] != "claude-sonnet" || body["max_tokens"] != float64(16) {
						t.Errorf("messages body = %v", body)
					}
					_, _ = w.Write([]byte(`{"type":"message","content":[]}`))
				case "/v1/responses":
					if body["model"] != "gpt-6.1-sol" || body["max_output_tokens"] != float64(16) {
						t.Errorf("responses body = %v", body)
					}
					_, _ = w.Write([]byte(`{"object":"response","output":[]}`))
				default:
					t.Errorf("unexpected endpoint %s", r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
				}
			})
			args := []string{"setup", "--yes"}
			switch source {
			case "stdin":
				args = append(args, "--key-stdin")
			case "saved":
				s.loggedIn(keyValid)
			case "environment":
				s.env.Environ = append(s.env.Environ, "AIVEN_AI_GATEWAY_KEY="+keyValid)
			}
			answers := []string{"all"}
			if source == "environment" {
				answers = []string{"y", "all"}
			}
			s.deps.Prompter = &scriptedPrompter{answers: answers}
			for _, tool := range []string{"pi", "omp", "opencode"} {
				writeFile(t, filepath.Join(s.fakeHome, toolFiles[tool]), "{}")
			}
			r := s.run(args...)
			if r.code != 1 {
				t.Fatalf("partial failure code = %d: %s", r.code, r.stderr)
			}
			for _, want := range []string{"Chat Completions", "Messages", "Responses", "HTTP 400", "HTTP 200", "Unrecognized request argument supplied: store", "basic check", "tool's own requests"} {
				if !strings.Contains(r.stderr, want) {
					t.Errorf("missing %q in %s", want, r.stderr)
				}
			}
			if strings.Contains(r.stderr, "refused that key") ||
				strings.Contains(r.stderr, "rejected the key") ||
				strings.Contains(r.stderr, keyValid) {
				t.Errorf("request refusal misclassified or key exposed: %s", r.stderr)
			}
			for _, tool := range []string{"pi", "omp"} {
				if data, err := os.ReadFile(
					filepath.Join(s.fakeHome, toolFiles[tool]),
				); err != nil ||
					string(data) != "{}" {
					t.Errorf("failed %s changed: %q %v", tool, data, err)
				}
			}
			if data, err := os.ReadFile(
				filepath.Join(s.fakeHome, toolFiles["opencode"]),
			); err != nil ||
				string(data) == "{}" {
				t.Errorf("ready opencode not written: %q %v", data, err)
			}
			for _, tool := range []string{"claude", "codex"} {
				if _, err := os.Stat(filepath.Join(s.fakeHome, toolFiles[tool])); err != nil {
					t.Errorf("ready %s not written: %v", tool, err)
				}
			}
			mu.Lock()
			defer mu.Unlock()
			for endpoint, want := range map[string]int{"/v1/models": 1, "/v1/chat/completions": 2, "/v1/messages": 1, "/v1/responses": 1} {
				if counts[endpoint] != want {
					t.Errorf(
						"%s count = %d, want %d: one per distinct protocol and model",
						endpoint,
						counts[endpoint],
						want,
					)
				}
			}
		})
	}
}

func TestPiAndOmpConfigureModelProtocolsWithoutCompatibilityOverrides(t *testing.T) {
	t.Parallel()
	for _, tool := range []string{"pi", "omp"} {
		t.Run(tool, func(t *testing.T) {
			t.Parallel()
			g := newGatewayDouble(t)
			s := newSession(t, g).stdin(keyValid)
			g.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet {
					_, _ = w.Write(
						[]byte(
							`{"data":[{"id":"claude-sonnet"},{"id":"gpt-6.1-sol"},{"id":"gpt-oss-120b"},{"id":"deepseek-v3.2"}]}`,
						),
					)
					return
				}
				_, _ = w.Write([]byte(`{"choices":[],"content":[],"output":[]}`))
			})
			r := s.run("setup", tool, "--key-stdin", "--yes")
			if r.code != 0 {
				t.Fatal(r.stderr)
			}
			path := filepath.Join(s.fakeHome, toolFiles[tool])
			var cfg map[string]any
			if tool == "omp" {
				cfg = readYAML(t, path)
			} else {
				cfg = readJSON(t, path)
			}
			provider := cfg["providers"].(map[string]any)["aiven"].(map[string]any)
			entries, ok := provider["models"].([]any)
			if !ok || len(entries) != 4 {
				t.Fatalf("missing explicit protocol models: %v", provider)
			}
			want := map[string]string{
				"claude-sonnet": "anthropic-messages",
				"gpt-6.1-sol":   "openai-responses",
				"gpt-oss-120b":  "openai-completions",
				"deepseek-v3.2": "openai-completions",
			}
			for _, entry := range entries {
				m := entry.(map[string]any)
				api := want[m["id"].(string)]
				base := g.URL + "/v1"
				if api == "anthropic-messages" {
					base = g.URL
				}
				if m["api"] != api || m["baseUrl"] != base {
					t.Errorf("route = %v, want %s %s", m, api, base)
				}
				if _, exists := m["compat"]; exists {
					t.Errorf("generated compat: %v", m)
				}
			}
			if _, exists := provider["compat"]; exists {
				t.Errorf("generated provider compat: %v", provider)
			}
			if tool == "omp" {
				if _, err := omp.Ready(s.fakeHome, g.URL, nil); err != nil {
					t.Fatal(err)
				}
			} else if _, err := pi.Ready(s.fakeHome, g.URL, nil); err != nil {
				t.Fatal(err)
			}
			first := entries[0].(map[string]any)
			originalAPI, originalOrigin := first["api"], first["baseUrl"]
			for _, field := range []string{"api", "baseUrl"} {
				first[field] = "incorrect"
				writeFile(t, path, string(harness.JSON(cfg)))
				var err error
				if tool == "omp" {
					_, err = omp.Ready(s.fakeHome, g.URL, nil)
				} else {
					_, err = pi.Ready(s.fakeHome, g.URL, nil)
				}
				if err == nil {
					t.Errorf("Ready accepted incorrect model %s", field)
				}
				first["api"], first["baseUrl"] = originalAPI, originalOrigin
			}
		})
	}
}

func TestUnknownOnlyCatalogueUsesChatRegardlessOfDisplayOwner(t *testing.T) {
	t.Parallel()
	for _, tool := range []string{"pi", "omp"} {
		t.Run(tool, func(t *testing.T) {
			t.Parallel()
			g := newGatewayDouble(t)
			s := newSession(t, g).stdin(keyValid)
			g.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet {
					_, _ = w.Write(
						[]byte(
							`{"data":[{"id":"private-router","owned_by":"Anthropic","display_name":"Claude Haiku"}]}`,
						),
					)
					return
				}
				if r.URL.Path != "/v1/chat/completions" {
					t.Errorf("wrong inferred protocol %s", r.URL.Path)
				}
				_, _ = w.Write([]byte(`{"choices":[]}`))
			})
			r := s.run("setup", tool, "--key-stdin", "--yes")
			if r.code != 0 || !strings.Contains(r.stderr, "Chat Completions with private-router") {
				t.Fatalf("code=%d stderr=%s", r.code, r.stderr)
			}
			for _, path := range []string{s.keyPath(), filepath.Join(s.fakeHome, toolFiles[tool])} {
				if _, err := os.Stat(path); err != nil {
					t.Errorf("listed route missing %s: %v", path, err)
				}
			}
		})
	}
}

func TestBasicChecksUseEachToolsConfiguredModel(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, tool, file, content, catalogue string
		want                                 map[string]string
	}{
		{"pi prefers the default representatives", "pi", "", "",
			`[{"id":"claude-haiku"},{"id":"claude-sonnet"},{"id":"gpt-5-mini"},{"id":"gpt-6.1-sol"},{"id":"gpt-oss-120b"}]`,
			map[string]string{"/v1/messages": "claude-sonnet", "/v1/responses": "gpt-6.1-sol", "/v1/chat/completions": "gpt-oss-120b"}},
		{"codex checks its profile model", "codex", ".codex/aiven.config.toml", "model = \"gpt-5-mini\"\n",
			`[{"id":"gpt-5-mini"},{"id":"gpt-6.1-sol"}]`, map[string]string{"/v1/responses": "gpt-5-mini"}},
		{"claude checks its pinned model without the context suffix", "claude", ".claude/aiven.settings.json", `{"model":"claude-opus-5-5[1m]"}`,
			`[{"id":"claude-opus-5-5"},{"id":"claude-sonnet"}]`, map[string]string{"/v1/messages": "claude-opus-5-5"}},
		{"claude resolves a native alias through its slot", "claude", ".claude/aiven.settings.json", `{"model":"opus"}`,
			`[{"id":"claude-opus-5-5"},{"id":"claude-sonnet"}]`, map[string]string{"/v1/messages": "claude-opus-5-5"}},
		{"claude checks a kept ANTHROPIC_MODEL over the model", "claude", ".claude/aiven.settings.json",
			`{"model":"claude-sonnet","env":{"ANTHROPIC_MODEL":"claude-opus-5-5[1M]"}}`,
			`[{"id":"claude-opus-5-5"},{"id":"claude-sonnet"}]`, map[string]string{"/v1/messages": "claude-opus-5-5"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			g := newGatewayDouble(t)
			var mu sync.Mutex
			got := map[string]string{}
			g.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet {
					_, _ = w.Write([]byte(`{"data":` + tc.catalogue + `}`))
					return
				}
				var body struct {
					Model string `json:"model"`
				}
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Error(err)
				}
				mu.Lock()
				got[r.URL.Path] = body.Model
				mu.Unlock()
				_, _ = w.Write([]byte(`{"choices":[],"content":[],"output":[]}`))
			})
			s := newSession(t, g).stdin(keyValid)
			if tc.file != "" {
				writeFile(t, filepath.Join(s.fakeHome, tc.file), tc.content)
			}
			if r := s.run("setup", tc.tool, "--key-stdin", "--yes"); r.code != 0 {
				t.Fatalf("code=%d stderr=%s", r.code, r.stderr)
			}
			mu.Lock()
			defer mu.Unlock()
			if !maps.Equal(got, tc.want) {
				t.Errorf("checked models %v, want %v", got, tc.want)
			}
		})
	}
}

// A tool whose configured model the key does not grant would keep requesting it, and the key is shared, so setup saves
// neither the key nor any tool, and sends no inference request.
func TestSetupRefusesAConfiguredModelTheKeyDoesNotGrant(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, file, content string
		tools               []string
	}{
		{"codex profile beside pi", ".codex/aiven.config.toml", "model = \"gpt-retired\"\n", []string{"codex", "pi"}},
		{"claude model beside pi", ".claude/aiven.settings.json", `{"model":"claude-retired[1m]"}`, []string{"claude", "pi"}},
		{"claude ANTHROPIC_MODEL", ".claude/aiven.settings.json", `{"model":"claude-sonnet","env":{"ANTHROPIC_MODEL":"claude-retired"}}`, []string{"claude"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			g := newGatewayDouble(t)
			s := newSession(t, g).stdin(keyValid)
			writeFile(t, filepath.Join(s.fakeHome, tc.file), tc.content)
			args := []string{"setup", tc.tools[0], "--key-stdin", "--yes"}
			if len(tc.tools) > 1 {
				// Several tools are picked interactively; Enter keeps each native default.
				s.deps.Prompter = &scriptedPrompter{answers: []string{strings.Join(tc.tools, ","), "", ""}}
				args = []string{"setup", "--key-stdin"}
			}
			r := s.run(args...)
			if r.code == 0 ||
				!strings.Contains(r.stderr, "claude-retired") && !strings.Contains(r.stderr, "gpt-retired") ||
				!strings.Contains(r.stderr, "does not grant") {
				t.Fatalf("exit %d, stderr %s", r.code, r.stderr)
			}
			for _, req := range g.journal() {
				if req.Method != http.MethodGet {
					t.Errorf("sent %s %s", req.Method, req.URL.Path)
				}
			}
			if _, err := os.Stat(s.keyPath()); !os.IsNotExist(err) {
				t.Errorf("key saved: %v", err)
			}
			if data, _ := os.ReadFile(filepath.Join(s.fakeHome, tc.file)); string(data) != tc.content {
				t.Errorf("%s changed: %s", tc.file, data)
			}
			if _, err := os.Stat(filepath.Join(s.fakeHome, ".pi/agent/models.json")); !os.IsNotExist(err) {
				t.Errorf("pi configured: %v", err)
			}
		})
	}
}

// With the gateway as the native default, setup also writes the user's settings.json, whose model must be granted too.
func TestSetupChecksTheModelOfEveryClaudeSettingsFileItWrites(t *testing.T) {
	g := newGatewayDouble(t)
	s := newSession(t, g).stdin(keyValid)
	s.writeUserSettings("settings.json", `{"model":"claude-retired"}`)
	s.deps.Prompter = &callbackPrompter{answers: []string{"y"}}
	r := s.run("setup", "claude", "--key-stdin")
	if r.code == 0 || !strings.Contains(r.stderr, "claude-retired") ||
		!strings.Contains(r.stderr, "does not grant") {
		t.Fatalf("exit %d, stdout %s, stderr %s", r.code, r.stdout, r.stderr)
	}
	if _, err := os.Stat(s.keyPath()); !os.IsNotExist(err) {
		t.Errorf("key saved: %v", err)
	}
}

// Even when setup leaves the user's settings.json untouched, Claude Code layers it on launch, so setup refuses an
// ungranted effective model naming the file that selected it and saves no key.
func TestSetupRefusesUngrantedEffectiveClaudeLayer(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		userSettings string
		wantFile     string
	}{
		{
			name:         "user settings with asDefault false",
			userSettings: `{"model":"claude-retired"}`,
			wantFile:     ".claude/settings.json",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			g := newGatewayDouble(t)
			s := newSession(t, g).stdin(keyValid)
			if tc.userSettings != "" {
				s.writeUserSettings("settings.json", tc.userSettings)
			}
			r := s.run("setup", "claude", "--key-stdin", "--yes")
			wantPath := "~/" + tc.wantFile
			if r.code == 0 || !strings.Contains(r.stderr, wantPath) ||
				!strings.Contains(r.stderr, "claude-retired") ||
				!strings.Contains(r.stderr, "does not grant") {
				t.Fatalf("exit %d, stderr %s", r.code, r.stderr)
			}
			for _, req := range g.journal() {
				if req.Method != http.MethodGet {
					t.Errorf("sent %s %s", req.Method, req.URL.Path)
				}
			}
			if _, err := os.Stat(s.keyPath()); !os.IsNotExist(err) {
				t.Errorf("key saved: %v", err)
			}
			if _, err := os.Stat(
				filepath.Join(s.fakeHome, ".claude/aiven.settings.json"),
			); !os.IsNotExist(
				err,
			) {
				t.Errorf("aiven.settings.json written: %v", err)
			}
		})
	}
}

// A project Claude file that selects a model the key does not grant is not setup's to repair: setup carries on with
// the model it plans, writes the user-level file, saves the key, and says so once in the run and once in the summary.
func TestSetupContinuesPastAProjectClaudeFileSelectingAnUngrantedModel(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, file, content string }{
		{"shared settings", "settings.json", `{"model":"claude-retired"}`},
		{"local settings", "settings.local.json", `{"env":{"ANTHROPIC_MODEL":"claude-retired[1m]"}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			g := newGatewayDouble(t)
			probes := recordProbes(t, g)
			s := newSession(t, g).stdin(keyValid)
			s.env.WorkDir = filepath.Join(s.fakeHome, "work")
			s.writeProjectSettings(tc.file, tc.content)
			project := filepath.Join(s.env.WorkDir, ".claude", tc.file)
			r := s.run("setup", "claude", "--key-stdin", "--yes")
			if r.code != 0 {
				t.Fatalf("exit %d, stderr %s", r.code, r.stderr)
			}
			short := "~/work/.claude/" + tc.file
			for _, want := range []string{
				"Claude Code: this folder has its own settings in " + short +
					". They select claude-retired, which this key does not grant. " +
					"Setup does not change project files.",
				"configured; this folder has its own settings in " + short +
					" that select claude-retired, which this key does not grant; " +
					"aiven-ai-gateway claude ignores that model, plain claude started here uses it",
				"Default model     claude-sonnet\n",
				"    Default model: claude-sonnet\n",
			} {
				if strings.Count(r.stderr, want) != 1 {
					t.Errorf("want exactly one %q in %s", want, r.stderr)
				}
			}
			if got := probes()["/v1/messages"]; !slices.Equal(got, []string{"claude-sonnet"}) {
				t.Errorf("probed %v, want [claude-sonnet]", got)
			}
			cfg := readJSON(t, filepath.Join(s.fakeHome, claude.SettingsFile))
			if cfg["model"] != "claude-sonnet[1m]" {
				t.Errorf("aiven.settings.json model = %v, want claude-sonnet[1m]", cfg["model"])
			}
			if _, err := os.Stat(s.keyPath()); err != nil {
				t.Errorf("key not saved: %v", err)
			}
			if data, _ := os.ReadFile(project); string(data) != tc.content {
				t.Errorf("project file changed: %s", data)
			}
		})
	}
}

// With Aiven as Claude Code's default, plain claude started in the folder reads the project file, so setup refuses:
// when this run would make Aiven the default, and when an earlier run already did.
func TestSetupWithAivenDefaultRefusesProjectClaudeFileSelectingUngrantedModel(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		native  bool
		args    []string
		answers []string
	}{
		// Enter takes the first model choice, then Yes to Aiven as the default.
		"chosen in this run": {args: []string{"--plain"}, answers: []string{"", "1", "1"}},
		"already default":    {native: true, args: []string{"--yes"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newSession(t, newGatewayDouble(t)).stdin(keyValid)
			s.env.WorkDir = filepath.Join(s.fakeHome, "work")
			s.writeProjectSettings("settings.json", `{"model":"claude-retired"}`)
			if tc.native {
				s.writeUserSettings("settings.json", `{"env":{"ANTHROPIC_BASE_URL":"`+s.env.BaseURL+`"}}`)
			}
			before := s.homeFiles()
			if tc.answers != nil {
				s.deps.Prompter = &scriptedPrompter{answers: tc.answers}
			}
			r := s.run(append([]string{"setup", "claude", "--key-stdin"}, tc.args...)...)
			const want = "~/work/.claude/settings.json selects claude-retired, which this key does not grant"
			if r.code != 1 || !strings.Contains(r.stderr, want) || !slices.Equal(s.homeFiles(), before) {
				t.Fatalf(
					"exit %d, files %v, want 1, %v and %q in:\n%s",
					r.code,
					s.homeFiles(),
					before,
					want,
					r.stderr,
				)
			}
		})
	}
}

// Setup probes the effective model across Claude's layers, allows blank ANTHROPIC_MODEL overrides to clear earlier
// ungranted pins, and handles empty or model-less settings files without false errors.
func TestSetupClaudeLayeredEffectiveModelProbingAndOverrides(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                      string
		userSettings, proj, local string
		wantProbed                string
	}{
		{
			name:         "user layer selects different granted model",
			userSettings: `{"model":"claude-opus-5-5"}`,
			wantProbed:   "claude-opus-5-5",
		},
		{
			name:       "project layer selects different granted model",
			proj:       `{"model":"claude-opus-5-5[1m]"}`,
			wantProbed: "claude-opus-5-5",
		},
		{
			name:         "blank ANTHROPIC_MODEL in higher layer clears earlier ungranted pin",
			userSettings: `{"env":{"ANTHROPIC_MODEL":"claude-retired"}}`,
			local:        `{"env":{"ANTHROPIC_MODEL":""}}`,
			wantProbed:   "claude-opus-5-5",
		},
		{
			name:         "empty user settings",
			userSettings: `{}`,
			wantProbed:   "claude-opus-5-5",
		},
		{
			name:         "permissions-only user settings",
			userSettings: `{"permissions":{"allow":["Bash(ls)"]}}`,
			wantProbed:   "claude-opus-5-5",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			g := newGatewayDouble(t)
			var mu sync.Mutex
			var probed []string
			g.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet {
					_, _ = w.Write([]byte(`{"data":[{"id":"glm"},{"id":"claude-opus-5-5"}]}`))
					return
				}
				var body struct {
					Model string `json:"model"`
				}
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Error(err)
				}
				mu.Lock()
				probed = append(probed, r.URL.Path+":"+body.Model)
				mu.Unlock()
				_, _ = w.Write([]byte(`{"type":"message","content":[]}`))
			})
			s := newSession(t, g).stdin(keyValid)
			if tc.userSettings != "" {
				s.writeUserSettings("settings.json", tc.userSettings)
			}
			if tc.proj != "" {
				s.writeProjectSettings("settings.json", tc.proj)
			}
			if tc.local != "" {
				s.writeProjectSettings("settings.local.json", tc.local)
			}
			if r := s.run("setup", "claude", "--key-stdin", "--yes"); r.code != 0 {
				t.Fatalf("exit %d, stderr %s", r.code, r.stderr)
			}
			mu.Lock()
			defer mu.Unlock()
			want := "/v1/messages:" + tc.wantProbed
			if len(probed) != 1 || probed[0] != want {
				t.Errorf("probed = %v, want [%s]", probed, want)
			}
		})
	}
}

func TestAuthenticationFailureStopsTheRemainingChecks(t *testing.T) {
	t.Parallel()
	g := newGatewayDouble(t)
	var first atomic.Bool
	unblock := make(chan struct{})
	t.Cleanup(func() { close(unblock) })
	g.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			_, _ = w.Write(
				[]byte(`{"data":[{"id":"claude-sonnet"},{"id":"gpt-6.1-sol"},{"id":"gpt-oss-120b"}]}`),
			)
			return
		}
		if first.CompareAndSwap(false, true) {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":{"message":"Authentication Error"}}`))
			return
		}
		// Hold concurrent probes open until client cancellation or test cleanup; client-side cancelProbes must stop them.
		select {
		case <-r.Context().Done():
		case <-unblock:
		}
	})
	s := newSession(t, g).stdin(keyValid)
	r := s.run("setup", "pi", "--key-stdin", "--yes")
	if r.code != 1 || !strings.Contains(r.stderr, "not attempted after authentication failure") {
		t.Fatalf("code=%d stderr=%s", r.code, r.stderr)
	}
	if _, err := os.Stat(s.keyPath()); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("key saved after an authentication failure: %v", err)
	}
}

func TestConcurrentProbesDeterministicOrderAndPartialFailure(t *testing.T) {
	t.Parallel()
	g := newGatewayDouble(t)
	var inFlight atomic.Int32
	var maxInFlight atomic.Int32
	barrier := make(chan struct{})
	var once sync.Once
	g.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			_, _ = w.Write(
				[]byte(`{"data":[{"id":"claude-sonnet"},{"id":"gpt-6.1-sol"},{"id":"gpt-oss-120b"}]}`),
			)
			return
		}
		cur := inFlight.Add(1)
		defer inFlight.Add(-1)
		for {
			prev := maxInFlight.Load()
			if cur <= prev || maxInFlight.CompareAndSwap(prev, cur) {
				break
			}
		}
		if cur >= 2 {
			once.Do(func() { close(barrier) })
		}
		select {
		case <-barrier:
		case <-time.After(time.Second):
		}
		switch r.URL.Path {
		case "/v1/messages":
			_, _ = w.Write([]byte(`{"type":"message","content":[]}`))
		case "/v1/chat/completions":
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"message":"chat failed"}}`))
		case "/v1/responses":
			_, _ = w.Write([]byte(`{"object":"response","output":[]}`))
		}
	})
	s := newSession(t, g).stdin(keyValid)
	s.deps.Prompter = &scriptedPrompter{answers: []string{"claude,codex,copilot"}}
	r := s.run("setup", "--key-stdin", "--yes")
	if r.code != 1 {
		t.Fatalf("expected partial failure exit 1, got %d:\n%s", r.code, r.stderr)
	}
	if maxInFlight.Load() < 2 {
		t.Errorf("max concurrent probes = %d, want >= 2", maxInFlight.Load())
	}
	// Deterministic sorted protocol order: Messages (anthropic-messages) < Chat Completions (openai-completions) < Responses (openai-responses).
	msgIdx := strings.Index(r.stderr, "OK Messages with claude-sonnet")
	chatIdx := strings.Index(r.stderr, "FAILED Chat Completions with claude-sonnet")
	respIdx := strings.Index(r.stderr, "OK Responses with gpt-6.1-sol")
	if msgIdx < 0 || chatIdx < 0 || respIdx < 0 || msgIdx >= chatIdx || chatIdx >= respIdx {
		t.Errorf("protocol output not in deterministic sorted order (msg=%d chat=%d resp=%d):\n%s",
			msgIdx, chatIdx, respIdx, r.stderr)
	}
	// Healthy tools (claude, codex) were configured while failing tool (copilot) was not.
	if _, err := os.Stat(filepath.Join(s.fakeHome, ".claude/aiven.settings.json")); err != nil {
		t.Errorf("claude not configured despite passing: %v", err)
	}
	if _, err := os.Stat(filepath.Join(s.fakeHome, ".codex/aiven.config.toml")); err != nil {
		t.Errorf("codex not configured despite passing: %v", err)
	}
	if _, err := os.Stat(filepath.Join(s.fakeHome, toolFiles["copilot"])); !os.IsNotExist(err) {
		t.Errorf("copilot written despite failing probe: %v", err)
	}
}

// OpenCode sends a Claude default over Messages, so setup checks that protocol and not Chat
// Completions, which OpenCode no longer uses for it.
func TestOpencodeChecksAClaudeDefaultOverMessages(t *testing.T) {
	t.Parallel()
	g := newGatewayDouble(t)
	g.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			_, _ = w.Write([]byte(`{"data":[{"id":"claude-sonnet"},{"id":"glm"}]}`))
			return
		}
		if r.URL.Path == "/v1/messages" {
			_, _ = w.Write([]byte(`{"type":"message","content":[]}`))
			return
		}
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":{"message":"wrong protocol"}}`))
	})
	s := newSession(t, g).stdin(keyValid)
	r := s.run("setup", "opencode", "--key-stdin", "--yes")
	if r.code != 0 || !strings.Contains(r.stderr, "OK Messages with claude-sonnet") {
		t.Fatalf("code=%d stderr=%s", r.code, r.stderr)
	}
	if _, err := os.Stat(filepath.Join(s.fakeHome, toolFiles["opencode"])); err != nil {
		t.Errorf("opencode not written: %v", err)
	}
}

// A check that runs out of time is sent once and reported as a timeout, whether the headers or the body stall.
func TestSetupSendsTimedOutCheckOnce(t *testing.T) {
	t.Parallel()
	for _, stalledBody := range []bool{false, true} {
		t.Run(
			map[bool]string{false: "no headers", true: "stalled body"}[stalledBody],
			func(t *testing.T) {
				t.Parallel()
				g := newGatewayDouble(t)
				release := make(chan struct{})
				t.Cleanup(func() { close(release) })
				var posts atomic.Int32
				base := g.Config.Handler
				g.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.Method != http.MethodPost {
						base.ServeHTTP(w, r)
						return
					}
					posts.Add(1)
					if stalledBody {
						w.WriteHeader(http.StatusOK)
						w.(http.Flusher).Flush()
					}
					<-release
				})
				s := newSession(t, g).stdin(keyValid)
				client := *g.Client()
				client.Timeout = 300 * time.Millisecond
				s.deps.HTTP = &client
				r := s.run("setup", "--key-stdin", "--yes", "claude")
				if r.code != 1 || posts.Load() != 1 {
					t.Fatalf("exit %d after %d checks, stderr %q", r.code, posts.Load(), r.stderr)
				}
				if !strings.Contains(r.stderr, "did not answer within 300ms") ||
					strings.Contains(r.stderr, "cannot reach gateway") {
					t.Errorf("timeout reported as %q", r.stderr)
				}
			},
		)
	}
}
