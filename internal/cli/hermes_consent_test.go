// Copyright (c) 2026 Aiven, Helsinki, Finland. https://aiven.io/

package cli_test

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/goccy/go-yaml"

	"github.com/aiven-open/ai-gateway-cli/internal/config"
	"github.com/aiven-open/ai-gateway-cli/internal/harness/hermes"
)

// hermesAt stands in for Hermes for one subtest. It names path as its config file, answers each section from the file
// there as the resolver does, and records every query in events beside the prompts the user saw.
func hermesAt(t *testing.T, path string, events *[]string) {
	t.Helper()
	prev := hermes.Query
	hermes.Query = func(_ string, args ...string) ([]byte, error) {
		*events = append(*events, "query "+strings.Join(args, " "))
		if len(args) == 1 && args[0] == "--version" {
			return []byte("Hermes Agent v1.0.0 (2026.9.24)\n"), nil
		}
		if len(args) == 2 && args[1] == "path" {
			return []byte("Preparing the isolated Hermes runtime…\n" + path + "\n"), nil
		}
		data, err := os.ReadFile(path)
		var cfg map[string]any
		if err == nil {
			err = yaml.Unmarshal(data, &cfg)
		}
		if value, set := cfg[args[2]]; err == nil && set {
			return json.Marshal(value)
		}
		if args[2] == "custom_providers" || args[2] == "model_aliases" {
			return nil, hermes.KeyNotSet{Key: args[2]}
		}
		// Hermes resolves a section it has no mapping for to an empty one.
		return []byte("{}\n"), nil
	}
	t.Cleanup(func() { hermes.Query = prev })
}

// consentSession makes an interactive session whose answers are recorded in events before Hermes sees any query.
func consentSession(t *testing.T, events *[]string, answers ...string) (*session, *gatewayDouble) {
	t.Helper()
	g := newGatewayDouble(t)
	s := newSession(t, g).stdin(keyValid)
	s.deps.Prompter = &consentPrompter{
		answers: answers,
		onLine:  func(prompt string) { *events = append(*events, "prompt "+prompt) },
	}
	return s, g
}

// recorded keeps the events with prefix.
func recorded(events []string, prefix string) []string {
	var out []string
	for _, event := range events {
		if strings.HasPrefix(event, prefix) {
			out = append(out, event)
		}
	}
	return out
}

// consentAsked counts the prompts that asked to run Hermes.
func consentAsked(events []string) int {
	asked := 0
	for _, prompt := range recorded(events, "prompt ") {
		if strings.Contains(prompt, "Run Hermes") {
			asked++
		}
	}
	return asked
}

// assertHermesUntouched requires that the run wrote no file, saved no key and saved no launcher preference.
func assertHermesUntouched(t *testing.T, s *session) {
	t.Helper()
	if files := s.homeFiles(); len(files) != 0 {
		t.Errorf("wrote %v", files)
	}
	if _, err := os.Stat(s.keyPath()); !os.IsNotExist(err) {
		t.Error("key saved")
	}
	if _, err := os.Stat(config.ModelPrefsPath(s.fakeHome)); !os.IsNotExist(err) {
		t.Error("launcher preference saved")
	}
}

// assertNoInference requires that the only gateway request was the model listing.
func assertNoInference(t *testing.T, g *gatewayDouble) {
	t.Helper()
	journal := g.journal()
	if len(journal) != 1 || journal[0].Method != http.MethodGet ||
		journal[0].URL.Path != "/v1/models" || journal[0].URL.RawQuery != "" {
		t.Errorf("gateway requests = %v", journal)
	}
}

// Hermes may prepare its runtime whenever setup runs it, so the binary runs only after the user approves it: the
// picker's other answers, a refusal at the question, and a launch without a saved key all leave it unrun.
func TestHermesConsent(t *testing.T) {
	t.Run("picker skip, another tool and cancel never run Hermes", func(t *testing.T) {
		var events []string
		s, _ := consentSession(t, &events, "s")
		hermesAt(t, filepath.Join(s.fakeHome, hermesFile), &events)
		if r := s.run("setup", "--key-stdin"); r.code != 0 ||
			!strings.Contains(r.stderr, "To configure a harness later") {
			t.Fatalf("exit %d: %s", r.code, r.stderr)
		}
		if queries := recorded(events, "query "); len(queries) != 0 {
			t.Fatalf("Hermes ran before the picker: %q", queries)
		}
		assertHermesUntouched(t, s)

		var otherEvents []string
		other, _ := consentSession(t, &otherEvents, "claude")
		hermesAt(t, filepath.Join(other.fakeHome, hermesFile), &otherEvents)
		if r := other.run("setup", "--key-stdin", "--yes"); r.code != 0 {
			t.Fatalf("claude setup: exit %d: %s", r.code, r.stderr)
		}
		if queries := recorded(otherEvents, "query "); len(queries) != 0 {
			t.Fatalf("Hermes ran although claude was chosen: %q", queries)
		}
		if _, err := os.Stat(filepath.Join(other.fakeHome, toolFiles["claude"])); err != nil {
			t.Errorf("claude was not configured: %v", err)
		}

		var cancelEvents []string
		cancelled, _ := consentSession(t, &cancelEvents)
		hermesAt(t, filepath.Join(cancelled.fakeHome, hermesFile), &cancelEvents)
		r := cancelled.run("setup", "--key-stdin")
		if r.code != 1 || !strings.Contains(r.stderr, "Setup cancelled; nothing was changed.") {
			t.Fatalf("exit %d: %s", r.code, r.stderr)
		}
		if queries := recorded(cancelEvents, "query "); len(queries) != 0 {
			t.Fatalf("Hermes ran after the picker was cancelled: %q", queries)
		}
		assertHermesUntouched(t, cancelled)
	})

	t.Run("a refusal, an empty answer or end of input cancels the run", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			answers []string
			reason  string
		}{
			{"no", []string{"n"}, "aiven-ai-gateway: cancelled"},
			{"empty", []string{""}, "aiven-ai-gateway: cancelled"},
			{"end of input", nil, "no answer: input ended"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				var events []string
				s, g := consentSession(t, &events, tc.answers...)
				hermesAt(t, filepath.Join(s.fakeHome, hermesFile), &events)
				r := s.run("setup", "hermes", "--key-stdin")
				if r.code != 1 || !strings.Contains(r.stderr, "Setup cancelled\n") ||
					!strings.Contains(r.stderr, tc.reason) ||
					!strings.Contains(r.stderr, "may install dependencies and write files") {
					t.Fatalf("exit %d: %s", r.code, r.stderr)
				}
				if asked := consentAsked(events); asked != 1 {
					t.Errorf("asked %d times, want 1", asked)
				}
				if queries := recorded(events, "query "); len(queries) != 0 {
					t.Errorf("Hermes ran without permission: %q", queries)
				}
				assertNoInference(t, g)
				assertHermesUntouched(t, s)
			})
		}
	})

	t.Run("refusal on multi-tool selection skips Hermes and configures rest", func(t *testing.T) {
		var events []string
		// Pick claude and hermes, decline Hermes consent, then pick defaults & apply for claude.
		s, _ := consentSession(t, &events, "claude, hermes", "n", "1", "2", "1")
		hermesAt(t, filepath.Join(s.fakeHome, hermesFile), &events)
		r := s.run("setup", "--key-stdin")
		if r.code != 0 {
			t.Fatalf("exit %d: %s", r.code, r.stderr)
		}
		if !strings.Contains(r.stderr, "Hermes") || !strings.Contains(r.stderr, "declined") {
			t.Errorf("summary omits declined Hermes: %s", r.stderr)
		}
		if queries := recorded(events, "query "); len(queries) != 0 {
			t.Errorf("Hermes ran without permission: %q", queries)
		}
		assertNotExist(t, filepath.Join(s.fakeHome, hermesFile), "hermes config.yaml")
		if _, err := os.Stat(filepath.Join(s.fakeHome, toolFiles["claude"])); err != nil {
			t.Errorf("claude was not configured: %v", err)
		}
		if _, err := os.Stat(s.keyPath()); err != nil {
			t.Errorf("key was not saved for claude: %v", err)
		}
	})

	t.Run("refusal on sole picker Hermes cancels run", func(t *testing.T) {
		var events []string
		s, g := consentSession(t, &events, "hermes", "n")
		hermesAt(t, filepath.Join(s.fakeHome, hermesFile), &events)
		r := s.run("setup", "--key-stdin")
		if r.code != 1 || !strings.Contains(r.stderr, "Setup cancelled\n") {
			t.Fatalf("exit %d: %s", r.code, r.stderr)
		}
		if queries := recorded(events, "query "); len(queries) != 0 {
			t.Errorf("Hermes ran without permission: %q", queries)
		}
		assertNoInference(t, g)
		assertHermesUntouched(t, s)
	})

	t.Run("setup refuses unsupported Hermes version after consent", func(t *testing.T) {
		var events []string
		s, g := consentSession(t, &events, "y")
		path := filepath.Join(s.fakeHome, hermesFile)
		prev := hermes.Query
		hermes.Query = func(_ string, args ...string) ([]byte, error) {
			events = append(events, "query "+strings.Join(args, " "))
			if len(args) == 2 && args[1] == "path" {
				return []byte(path + "\n"), nil
			}
			if len(args) == 1 && args[0] == "--version" {
				return []byte("Hermes Agent v0.20.0 (2026.8.3)\n"), nil
			}
			return nil, os.ErrInvalid
		}
		t.Cleanup(func() { hermes.Query = prev })
		r := s.run("setup", "hermes", "--key-stdin")
		if r.code != 1 || !strings.Contains(r.stderr, "hermes 0.20.0 is not supported") {
			t.Fatalf("exit %d: %s", r.code, r.stderr)
		}
		if len(events) != 3 || !strings.HasPrefix(events[0], "prompt ") ||
			events[1] != "query config path" || events[2] != "query --version" {
			t.Errorf("events = %q, want consent prompt then config path and --version", events)
		}
		assertNoInference(t, g)
		assertHermesUntouched(t, s)
	})

	t.Run("launch refuses unsupported Hermes version", func(t *testing.T) {
		var events []string
		g := newGatewayDouble(t)
		s := newSession(t, g).loggedIn(keyValid)
		path := filepath.Join(s.fakeHome, hermesFile)
		prev := hermes.Query
		hermes.Query = func(_ string, args ...string) ([]byte, error) {
			events = append(events, "query "+strings.Join(args, " "))
			if len(args) == 2 && args[1] == "path" {
				return []byte(path + "\n"), nil
			}
			if len(args) == 1 && args[0] == "--version" {
				return []byte("Hermes Agent v0.20.0 (2026.8.3)\n"), nil
			}
			return nil, os.ErrInvalid
		}
		t.Cleanup(func() { hermes.Query = prev })
		r := s.run("launch", "hermes")
		if r.code != 1 || !strings.Contains(r.stderr, "hermes 0.20.0 is not supported") {
			t.Fatalf("exit %d: %s", r.code, r.stderr)
		}
		if !slices.Equal(events, []string{"query config path", "query --version"}) {
			t.Errorf("events = %q, want config path then --version", events)
		}
		if len(g.journal()) != 0 || len(s.runner.calls) != 0 {
			t.Error("launch reached gateway or exec'd on unsupported version")
		}
	})

	t.Run("no terminal and no --yes stops with guidance", func(t *testing.T) {
		var events []string
		g := newGatewayDouble(t)
		s := newSession(t, g).stdin(keyValid)
		hermesAt(t, filepath.Join(s.fakeHome, hermesFile), &events)
		r := s.run("setup", "hermes", "--key-stdin")
		if r.code != 1 || !strings.Contains(r.stderr, "terminal") ||
			!strings.Contains(r.stderr, "--yes") {
			t.Fatalf("exit %d: %s", r.code, r.stderr)
		}
		if queries := recorded(events, "query "); len(queries) != 0 {
			t.Errorf("Hermes ran without permission: %q", queries)
		}
		assertNoInference(t, g)
		assertHermesUntouched(t, s)
	})

	t.Run("yes runs Hermes after the prompt and keeps its config path", func(t *testing.T) {
		var events []string
		s, _ := consentSession(t, &events, "y", "2", "2", "1")
		path := filepath.Join(s.fakeHome, "profiles", "work", "config.yaml")
		writeFile(t, path, "# work profile\nmodel:\n  provider: openrouter\n")
		hermesAt(t, path, &events)
		r := s.run("setup", "hermes", "--key-stdin")
		if r.code != 0 {
			t.Fatalf("exit %d: %s", r.code, r.stderr)
		}
		if len(events) < 3 || !strings.HasPrefix(events[0], "prompt ") ||
			events[1] != "query config path" ||
			events[2] != "query --version" {
			t.Fatalf("events = %q, want the prompt before config path and --version", events)
		}
		if asked := consentAsked(events); asked != 1 {
			t.Errorf("asked %d times, want 1", asked)
		}
		if !strings.Contains(r.stderr, "profiles/work/config.yaml") {
			t.Errorf("preview does not name the path Hermes returned: %s", r.stderr)
		}
		if got, err := os.ReadFile(
			path,
		); err != nil ||
			!strings.Contains(string(got), "providers:\n  aiven:\n") {
			t.Errorf("config.yaml = %q, %v", got, err)
		}
		if _, err := os.Stat(s.keyPath()); err != nil {
			t.Errorf("key not saved: %v", err)
		}
	})

	t.Run("cancelling at Review keeps the file and key unchanged", func(t *testing.T) {
		var events []string
		s, _ := consentSession(t, &events, "y", "2", "2", "4")
		path := filepath.Join(s.fakeHome, "profiles", "work", "config.yaml")
		const original = "# work profile\nmodel:\n  provider: openrouter\n"
		writeFile(t, path, original)
		hermesAt(t, path, &events)
		r := s.run("setup", "hermes", "--key-stdin")
		if r.code != 1 || !strings.Contains(r.stderr, "Setup cancelled\n") {
			t.Fatalf("exit %d: %s", r.code, r.stderr)
		}
		if got, _ := os.ReadFile(path); string(got) != original {
			t.Errorf("config.yaml = %q, want it unchanged", got)
		}
		if _, err := os.Stat(s.keyPath()); !os.IsNotExist(err) {
			t.Error("key saved after the Review was cancelled")
		}
	})

	t.Run("going back to the picker does not authorize Hermes again", func(t *testing.T) {
		var events []string
		s, _ := consentSession(t, &events, "hermes", "y", "b", "hermes", "2", "2", "c")
		hermesAt(t, filepath.Join(s.fakeHome, hermesFile), &events)
		r := s.run("setup", "--key-stdin")
		if r.code != 1 || !strings.Contains(r.stderr, "Setup cancelled\n") {
			t.Fatalf("exit %d: %s", r.code, r.stderr)
		}
		if asked := consentAsked(events); asked != 1 {
			t.Errorf("asked %d times, want the one approval reused", asked)
		}
		// Hermes is inspected once per run and that view is reused across planning passes and backtracking.
		want := []string{
			"query config path",
			"query --version",
			"query config get providers --json",
			"query config get model --json",
			"query config get model_aliases --json",
			"query config get custom_providers --json",
		}
		queries := recorded(events, "query ")
		if !slices.Equal(queries, want) {
			t.Errorf("queries = %q, want single inspection %q", queries, want)
		}
		// The one approval covers every inspection; none may precede it.
		consentAt := slices.IndexFunc(events, func(event string) bool {
			return strings.HasPrefix(event, "prompt ") && strings.Contains(event, "Run Hermes")
		})
		for i, event := range events {
			if strings.HasPrefix(event, "query ") && (consentAt < 0 || i < consentAt) {
				t.Errorf("%q ran before Hermes was approved", event)
			}
		}
		assertHermesUntouched(t, s)
	})

	t.Run("--yes grants permission without a prompt", func(t *testing.T) {
		var events []string
		g := newGatewayDouble(t)
		s := newSession(t, g).stdin(keyValid)
		path := filepath.Join(s.fakeHome, "profiles", "work", "config.yaml")
		hermesAt(t, path, &events)
		r := s.run("setup", "hermes", "--key-stdin", "--yes")
		if r.code != 0 {
			t.Fatalf("exit %d: %s", r.code, r.stderr)
		}
		if asked := consentAsked(events); asked != 0 {
			t.Errorf("asked %d times although --yes was given", asked)
		}
		if len(events) == 0 || events[0] != "query config path" {
			t.Errorf("events = %q", events)
		}
		if got, err := os.ReadFile(
			path,
		); err != nil ||
			!strings.Contains(string(got), "providers:\n  aiven:\n") {
			t.Errorf("config.yaml = %q, %v", got, err)
		}
	})

	t.Run("non-Hermes named setup never asks", func(t *testing.T) {
		var events []string
		g := newGatewayDouble(t)
		s := newSession(t, g).stdin(keyValid)
		s.deps.Prompter = &consentPrompter{
			onLine: func(prompt string) { events = append(events, "prompt "+prompt) },
		}
		hermesAt(t, filepath.Join(s.fakeHome, hermesFile), &events)
		if r := s.run("setup", "claude", "--key-stdin", "--yes"); r.code != 0 {
			t.Fatalf("exit %d: %s", r.code, r.stderr)
		}
		if prompts := recorded(events, "prompt "); len(prompts) != 0 {
			t.Errorf("prompted %q", prompts)
		}
		if queries := recorded(events, "query "); len(queries) != 0 {
			t.Errorf("Hermes ran: %q", queries)
		}
	})

	t.Run("launch without a key fails before running Hermes", func(t *testing.T) {
		var events []string
		g := newGatewayDouble(t)
		s := newSession(t, g)
		hermesAt(t, filepath.Join(s.fakeHome, hermesFile), &events)
		r := s.run("launch", "hermes")
		want := "Gateway: " + s.env.BaseURL + "\naiven-ai-gateway: no key stored. Run: aiven-ai-gateway login\n"
		if r.code != 1 || r.stderr != want {
			t.Fatalf("exit %d, stderr %q, want %q", r.code, r.stderr, want)
		}
		if queries := recorded(events, "query "); len(queries) != 0 {
			t.Errorf("Hermes ran: %q", queries)
		}
		if len(g.journal()) != 0 || len(s.runner.calls) != 0 {
			t.Error("launch reached the gateway or exec'd")
		}
	})

	t.Run("launch with a key inspects a broken config without listing models", func(t *testing.T) {
		var events []string
		g := newGatewayDouble(t)
		s := newSession(t, g).loggedIn(keyValid)
		path := filepath.Join(s.fakeHome, hermesFile)
		writeFile(t, path, "[invalid mapping")
		hermesAt(t, path, &events)
		r := s.run("launch", "hermes")
		if r.code != 1 || !strings.Contains(r.stderr, "setup is missing or incompatible") ||
			!strings.Contains(r.stderr, "Run: aiven-ai-gateway setup hermes") {
			t.Fatalf("exit %d: %s", r.code, r.stderr)
		}
		if queries := recorded(events, "query "); !slices.Equal(
			queries,
			[]string{"query config path", "query --version"},
		) {
			t.Errorf("queries = %q, want one path read and version check", queries)
		}
		if len(g.journal()) != 0 || len(s.runner.calls) != 0 {
			t.Error("launch listed models or exec'd after the config failed")
		}
	})
}
