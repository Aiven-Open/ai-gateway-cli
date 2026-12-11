// Copyright (c) 2026 Aiven, Helsinki, Finland. https://aiven.io/

package cli_test

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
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
				// The model, Aiven as the default, then Apply.
				s.deps.Prompter = &scriptedPrompter{answers: []string{"1", "1", "1"}}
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
	// The model, Aiven as the default, then Apply.
	s.deps.Prompter = &scriptedPrompter{answers: []string{"1", "1", "1"}}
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
	// The model, Aiven as the default, the file changes, then Apply.
	s.deps.Prompter = &scriptedPrompter{answers: []string{"1", "1", "2", "1"}}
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
	// The second listed model, launch only, then Apply.
	s.deps.Prompter = &scriptedPrompter{answers: []string{"2", "2", "1"}}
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

// Hermes speaks Chat Completions to every model, so that is the one protocol its setup tests.
func TestHermesSetupProbesOnlyChatCompletions(t *testing.T) {
	g := newGatewayDouble(t)
	s := newSession(t, g).stdin(keyValid)
	if r := s.run(
		"setup",
		"hermes",
		"--key-stdin",
		"--yes",
	); r.code != 0 ||
		!strings.Contains(r.stderr, "OK Chat Completions with claude-sonnet: HTTP 200") {
		t.Fatalf("%d %s", r.code, r.stderr)
	}
	var posts []string
	for _, req := range g.journal() {
		if req.Method == "POST" {
			posts = append(posts, req.URL.Path)
		}
	}
	if !slices.Equal(posts, []string{"/v1/chat/completions"}) {
		t.Errorf("probes = %q", posts)
	}
}

// A config that already starts on Aiven keeps its default model, so the key being saved must grant that model too.
func TestHermesSetupChecksRetainedAivenDefault(t *testing.T) {
	for _, tc := range []struct {
		model, want string
		code        int
	}{
		{"claude-opus", "OK Chat Completions with claude-opus: HTTP 200", 0},
		{"claude-retired", "selects claude-retired, which this key does not grant", 1},
	} {
		t.Run(tc.model, func(t *testing.T) {
			s := newSession(t, newGatewayDouble(t)).stdin(keyValid)
			path := filepath.Join(s.fakeHome, hermesFile)
			original := "model:\n  provider: custom:aiven\n  default: " + tc.model + "\n"
			writeFile(t, path, original)
			r := s.run("setup", "hermes", "--key-stdin", "--yes")
			if r.code != tc.code || !strings.Contains(r.stderr, tc.want) {
				t.Fatalf("exit %d, want %d and %q in:\n%s", r.code, tc.code, tc.want, r.stderr)
			}
			if got, _ := os.ReadFile(path); (string(got) == original) != (tc.code != 0) {
				t.Errorf("config.yaml = %q", got)
			}
		})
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
	if r.code != 1 || len(g.journal()) != 0 || !strings.Contains(r.stderr, path) {
		t.Fatalf("%d %s requests=%d", r.code, r.stderr, len(g.journal()))
	}
	if got, _ := os.ReadFile(path); string(got) != "[invalid mapping" {
		t.Fatal("malformed config.yaml changed")
	}
}
