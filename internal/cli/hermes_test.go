// Copyright (c) 2026 Aiven, Helsinki, Finland. https://aiven.io/

package cli_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/aiven-open/ai-gateway-cli/internal/config"
	"github.com/aiven-open/ai-gateway-cli/internal/gateway"
)

func TestHermesLaunchSelectsAivenProviderOnlyWithoutNativeArguments(t *testing.T) {
	for _, tc := range []struct{ native, want []string }{
		{nil, []string{"hermes", "--provider", "custom:aiven", "-m", "claude-sonnet"}},
		{[]string{"chat", "-q", "hi"}, []string{"hermes", "chat", "-q", "hi"}},
		{[]string{"-m", "other/literal model"}, []string{"hermes", "-m", "other/literal model"}},
	} {
		t.Run(strings.Join(tc.native, " "), func(t *testing.T) {
			s := newSession(t, newGatewayDouble(t)).loggedIn(keyValid)
			if r := s.setupAndLaunch("hermes", tc.native...); r.code != 0 {
				t.Fatalf("%d %s", r.code, r.stderr)
			}
			if got := s.launched().argv; !slices.Equal(got, tc.want) {
				t.Fatalf("argv = %q, want %q", got, tc.want)
			}
		})
	}
}

// Hermes without a provider of its own will not start on --provider alone, so setup says so unless Aiven becomes
// the default or the user already has one.
func TestHermesSetupWarnsWhenNoDefaultProviderIsSelected(t *testing.T) {
	const hint = "Hermes has no default provider yet, so it may not chat: make Aiven the default, or run `hermes setup` first.\n"
	for _, tc := range []struct {
		name, config string
		asDefault    bool
		want         bool
	}{
		{"fresh profile only", "", false, true},
		{"fresh as default", "", true, false},
		{"model without provider", "model:\n  default: other/model\n", false, true},
		{"empty provider", "model:\n  provider: ''\n", false, true},
		{"plain model name", "model: other/model\n", false, true},
		{"own provider", "model:\n  provider: openrouter\n", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newSession(t, newGatewayDouble(t)).stdin(keyValid)
			if tc.config != "" {
				writeFile(t, filepath.Join(s.fakeHome, hermesFile), tc.config)
			}
			args := []string{"setup", "hermes", "--key-stdin", "--yes"}
			if tc.asDefault {
				// Permission to run Hermes, the model, Aiven as the default, then Apply.
				s.deps.Prompter = &scriptedPrompter{answers: []string{"y", "1", "1", "1"}}
				args = args[:3]
			}
			r := s.run(args...)
			if r.code != 0 || strings.Contains(r.stderr, hint) != tc.want ||
				strings.Contains(r.stderr, "Aiven is now the native default") != tc.asDefault {
				t.Fatalf("exit %d, hint wanted %v:\n%s", r.code, tc.want, r.stderr)
			}
			// A rerun with nothing to change still says so.
			if r := s.run("setup", "hermes", "--yes"); !tc.asDefault &&
				strings.Contains(r.stderr, hint) != tc.want {
				t.Errorf("rerun: hint wanted %v:\n%s", tc.want, r.stderr)
			}
		})
	}
}

// The plan made before the key is read knows no model, so the pinned limit is settled by the final plan.
func TestHermesSetupAsDefaultReplacesPinnedContextLength(t *testing.T) {
	s := newSession(t, newGatewayDouble(t)).stdin(keyValid)
	path := filepath.Join(s.fakeHome, hermesFile)
	writeFile(t, path, "model:\n  provider: openrouter\n  context_length: 32000\n")
	// Permission to run Hermes, the model, Aiven as the default, then Apply.
	s.deps.Prompter = &scriptedPrompter{answers: []string{"y", "1", "1", "1"}}
	if r := s.run("setup", "hermes", "--key-stdin"); r.code != 0 {
		t.Fatalf("%d %s", r.code, r.stderr)
	}
	if got, _ := os.ReadFile(
		path,
	); !strings.Contains(string(got), "  context_length: 1000000\n") ||
		strings.Contains(string(got), "32000") {
		t.Errorf("config.yaml = %q", got)
	}
}

// Hermes also reads a key from model.api, so the file changes shown before applying hide it.
func TestHermesSetupPreviewHidesModelAPIKey(t *testing.T) {
	s := newSession(t, newGatewayDouble(t)).stdin(keyValid)
	path := filepath.Join(s.fakeHome, hermesFile)
	writeFile(t, path, "model:\n  provider: openrouter\n  api: SYNTHETIC_model_secret\n")
	// Permission to run Hermes, the model, Aiven as the default, the file changes, then Apply.
	s.deps.Prompter = &scriptedPrompter{answers: []string{"y", "1", "1", "2", "1"}}
	r := s.run("setup", "hermes", "--key-stdin")
	if r.code != 0 || strings.Contains(r.stderr, "SYNTHETIC_model_secret") ||
		!strings.Contains(r.stderr, "+  provider: custom:aiven\n") {
		t.Fatalf("%d %s", r.code, r.stderr)
	}
	if got, _ := os.ReadFile(path); !strings.Contains(string(got), "  api: SYNTHETIC_model_secret\n") {
		t.Errorf("config.yaml = %q", got)
	}
}

// The model chosen in setup is the one a later launch selects.
func TestHermesLaunchUsesModelChosenInSetup(t *testing.T) {
	s := newSession(t, newGatewayDouble(t)).stdin(keyValid)
	// Permission to run Hermes, the second listed model, launch only, then Apply.
	s.deps.Prompter = &scriptedPrompter{answers: []string{"y", "2", "2", "1"}}
	if r := s.run("setup", "hermes", "--key-stdin"); r.code != 0 {
		t.Fatalf("%d %s", r.code, r.stderr)
	}
	if r := s.run("launch", "hermes"); r.code != 0 {
		t.Fatalf("%d %s", r.code, r.stderr)
	}
	want := []string{"hermes", "--provider", "custom:aiven", "-m", "gpt-sol"}
	if got := s.launched().argv; !slices.Equal(got, want) {
		t.Fatalf("argv = %q, want %q", got, want)
	}
}

// probes records the path, model and output budget of each inference request the gateway double receives.
func probes(g *gatewayDouble) *[]string {
	var mu sync.Mutex
	seen := &[]string{}
	inner := g.Config.Handler
	g.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			data, _ := io.ReadAll(r.Body)
			var body struct {
				Model     string `json:"model"`
				MaxTokens int    `json:"max_tokens"`
			}
			_ = json.Unmarshal(data, &body)
			mu.Lock()
			*seen = append(*seen, fmt.Sprintf("%s %s %d", r.URL.Path, body.Model, body.MaxTokens))
			mu.Unlock()
			r.Body = io.NopCloser(bytes.NewReader(data))
		}
		inner.ServeHTTP(w, r)
	})
	return seen
}

// Hermes speaks Chat Completions to every model, so setup sends that one check, with the model chosen for it.
func TestHermesSetupProbesChosenModelOnChatCompletions(t *testing.T) {
	g := newGatewayDouble(t)
	seen := probes(g)
	s := newSession(t, g).stdin(keyValid)
	// Permission to run Hermes, the second listed model, launch only, then Apply.
	s.deps.Prompter = &scriptedPrompter{answers: []string{"y", "2", "2", "1"}}
	if r := s.run("setup", "hermes", "--key-stdin"); r.code != 0 {
		t.Fatalf("%d %s", r.code, r.stderr)
	}
	want := []string{fmt.Sprintf("/v1/chat/completions gpt-sol %d", gateway.ProbeMaxTokens)}
	if !slices.Equal(*seen, want) {
		t.Errorf("probes = %q, want %q", *seen, want)
	}
}

// A config that already starts on Aiven keeps its default model, so the key being saved must grant that model too.
func TestHermesSetupChecksRetainedAivenDefault(t *testing.T) {
	for _, tc := range []struct {
		model, want string
		probes      []string
		code        int
	}{
		{"claude-opus", "OK Chat Completions with claude-opus: HTTP 200",
			[]string{"claude-sonnet", "claude-opus"}, 0},
		{"claude-retired", "selects claude-retired, which this key does not grant", nil, 1},
	} {
		t.Run(tc.model, func(t *testing.T) {
			g := newGatewayDouble(t)
			seen := probes(g)
			s := newSession(t, g).stdin(keyValid)
			path := filepath.Join(s.fakeHome, hermesFile)
			original := "model:\n  provider: custom:aiven\n  default: " + tc.model + "\n"
			writeFile(t, path, original)
			r := s.run("setup", "hermes", "--key-stdin", "--yes")
			if r.code != tc.code || !strings.Contains(r.stderr, tc.want) {
				t.Fatalf("exit %d, want %d and %q in:\n%s", r.code, tc.code, tc.want, r.stderr)
			}
			var models []string
			for _, probe := range *seen {
				models = append(models, strings.Fields(probe)[1])
			}
			// The checks run side by side, so they arrive in either order.
			slices.Sort(models)
			slices.Sort(tc.probes)
			if !slices.Equal(models, tc.probes) {
				t.Errorf("probed %q, want %q", models, tc.probes)
			}
			if got, _ := os.ReadFile(path); (string(got) == original) != (tc.code != 0) {
				t.Errorf("config.yaml = %q", got)
			}
		})
	}
}

func TestHermesSetupRefusesNonChatRetainedDefault(t *testing.T) {
	gw := newCatalogMockGateway(t, catalogGatewayOpts{
		entries: []string{nonChatEntry("a-vectorizer", "embedding"), customChatEntry},
	})
	s := newCatalogSession(t, gw).stdin(keyValid)
	path := filepath.Join(s.fakeHome, hermesFile)
	const original = "model:\n  provider: custom:aiven\n  default: a-vectorizer\n"
	writeFile(t, path, original)
	r := s.run("setup", "hermes", "--key-stdin", "--yes")
	if r.code != 1 || !strings.Contains(r.stderr, "which is not a chat model") {
		t.Fatalf("exit %d, stderr:\n%s", r.code, r.stderr)
	}
	if probes := gw.recordedProbes(); len(probes) != 0 {
		t.Errorf("probed %+v, want none", probes)
	}
	if got, _ := os.ReadFile(path); string(got) != original {
		t.Errorf("config.yaml = %q, want unchanged", got)
	}
}

func TestHermesLaunchIgnoresSavedNonChatPreference(t *testing.T) {
	gw := newCatalogMockGateway(t, catalogGatewayOpts{
		entries: []string{nonChatEntry("a-vectorizer", "embedding"), customChatEntry},
	})
	s := newCatalogSession(t, gw).loggedIn(keyValid).configured("hermes")
	if err := config.SaveModelPrefs(
		s.fakeHome, s.env.BaseURL, map[string]string{"hermes": "a-vectorizer"}, nil,
	); err != nil {
		t.Fatal(err)
	}
	r := s.run("launch", "hermes")
	if r.code != 0 || len(s.runner.calls) != 1 {
		t.Fatalf("exit %d, calls %+v, stderr:\n%s", r.code, s.runner.calls, r.stderr)
	}
	want := []string{"hermes", "--provider", "custom:aiven", "-m", "z-custom-chat"}
	if !slices.Equal(s.runner.calls[0].argv, want) {
		t.Errorf("argv = %q, want %q", s.runner.calls[0].argv, want)
	}
}

func TestHermesSetupKeepsOtherSettingsAndStopsOnUnreadableConfig(t *testing.T) {
	g := newGatewayDouble(t)
	s := newSession(t, g).stdin(keyValid)
	path := filepath.Join(s.fakeHome, hermesFile)
	const original = "# exact preserved bytes\nmodel:\n  provider: openrouter\n  default: other/model\n"
	writeFile(t, path, original)
	if r := s.run("setup", "hermes", "--key-stdin", "--yes"); r.code != 0 {
		t.Fatalf("%d %s", r.code, r.stderr)
	}
	if got, _ := os.ReadFile(
		path,
	); !strings.HasPrefix(
		string(got),
		original+"providers:\n  aiven:\n",
	) {
		t.Fatalf("config.yaml = %q", got)
	}

	g = newGatewayDouble(t)
	s = newSession(t, g).stdin(keyValid)
	path = filepath.Join(s.fakeHome, hermesFile)
	writeFile(t, path, "[invalid mapping")
	r := s.run("setup", "hermes", "--key-stdin", "--yes")
	// Hermes runs only after the key was checked, so the one listing request precedes the config error.
	journal := g.journal()
	if r.code != 1 || len(journal) != 1 || !strings.Contains(r.stderr, path) {
		t.Fatalf("%d %s requests=%d", r.code, r.stderr, len(journal))
	}
	if req := journal[0]; req.Method != http.MethodGet || req.URL.Path != "/v1/models" ||
		req.URL.RawQuery != "" {
		t.Fatalf("request = %s %s?%s", req.Method, req.URL.Path, req.URL.RawQuery)
	}
	if got, _ := os.ReadFile(path); string(got) != "[invalid mapping" {
		t.Fatal("malformed config.yaml changed")
	}
	if _, err := os.Stat(s.keyPath()); !os.IsNotExist(err) {
		t.Fatal("key saved after the config error")
	}
}
