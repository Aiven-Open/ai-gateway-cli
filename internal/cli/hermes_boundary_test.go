// Copyright (c) 2026 Aiven, Helsinki, Finland. https://aiven.io/

package cli_test

import (
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aiven-open/ai-gateway-cli/internal/config"
	"github.com/aiven-open/ai-gateway-cli/internal/harness/hermes"
	"github.com/aiven-open/ai-gateway-cli/internal/harness/hermes/hermestest"
)

// storedSecret is the credential planted in Hermes's store; nothing the run prints may contain it.
const storedSecret = "sk-planted-store-secret"

// hermesView stands in for Hermes with resolved answers a test can change. It matches nothing itself: each answer is
// the exact JSON Hermes would print for that section, so a test changes one effective input without touching
// config.yaml.
type hermesView struct {
	path     string
	sections map[string]string
	fail     bool
	queries  int
}

func (v *hermesView) install(t *testing.T) {
	t.Helper()
	prev := hermes.Query
	hermes.Query = func(_ string, args ...string) ([]byte, error) {
		v.queries++
		if v.fail {
			return nil, errors.New("hermes exited unexpectedly")
		}
		if len(args) == 2 && args[1] == "path" {
			return []byte(v.path + "\n"), nil
		}
		if value, ok := v.sections[args[2]]; ok {
			return []byte(value + "\n"), nil
		}
		if args[2] == "custom_providers" {
			return []byte("[]\n"), nil
		}
		return []byte("{}\n"), nil
	}
	t.Cleanup(func() { hermes.Query = prev })
}

// changeAtReview runs change once after setup planned and reviewed the target and before the Apply answer: preparing
// the review reads the clock first.
func changeAtReview(s *session, change func()) {
	now := s.deps.Now
	changed := false
	s.deps.Now = func() time.Time {
		if !changed {
			changed = true
			change()
		}
		return now()
	}
}

// changeAtProviders runs change before answering the nth `config get providers` query, the read that decides the
// effective routing.
func changeAtProviders(t *testing.T, nth int, change func()) {
	t.Helper()
	prev := hermes.Query
	seen := 0
	hermes.Query = func(home string, args ...string) ([]byte, error) {
		if len(args) == 4 && args[0] == "config" && args[1] == "get" && args[2] == "providers" {
			seen++
			if seen == nth {
				change()
			}
		}
		return prev(home, args...)
	}
	t.Cleanup(func() { hermes.Query = prev })
}

// changeOnCatalogue runs change once the model listing was fetched, between Hermes's Ready check and the exec.
func changeOnCatalogue(t *testing.T, s *session, base *http.Client, change func()) {
	t.Helper()
	transport := base.Transport
	if transport == nil {
		transport = http.DefaultTransport
	}
	fired := false
	s.deps.HTTP = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		resp, err := transport.RoundTrip(r)
		if !fired && r.URL.Path == "/v1/models" {
			fired = true
			change()
		}
		return resp, err
	})}
}

// assertNothingSaved requires that the run saved neither a key nor a launcher preference.
func assertNothingSaved(t *testing.T, s *session) {
	t.Helper()
	if _, err := os.Stat(s.keyPath()); !os.IsNotExist(err) {
		t.Error("key saved")
	}
	if _, err := os.Stat(config.ModelPrefsPath(s.fakeHome)); !os.IsNotExist(err) {
		t.Error("launcher preference saved")
	}
}

// assertNoSecret requires that no output holds a secret the run read.
func assertNoSecret(t *testing.T, outputs ...string) {
	t.Helper()
	for _, text := range outputs {
		if strings.Contains(text, storedSecret) || strings.Contains(text, keyValid) {
			t.Errorf("output holds a secret: %q", text)
		}
	}
}

// retryError requires the refusal the boundary gives when Hermes no longer matches the reviewed state.
func retryError(t *testing.T, r result) {
	t.Helper()
	if r.code != 1 || !strings.Contains(r.stderr, "Hermes changed") ||
		!strings.Contains(strings.ToLower(r.stderr), "run setup again") {
		t.Fatalf("exit %d: %s", r.code, r.stderr)
	}
}

// Setup and launch decide from a Hermes inspection taken while the user reviews it. A profile, managed-settings or
// store change before the write or exec must refuse that decision instead of applying it to a different target.
func TestHermesDecisionBoundary(t *testing.T) {
	t.Run(
		"active profile switched to identical copy during review refuses setup",
		func(t *testing.T) {
			g := newGatewayDouble(t)
			s := newSession(t, g).stdin(keyValid)
			path := filepath.Join(s.fakeHome, hermesFile)
			const original = "# work profile\nmodel:\n  provider: openrouter\n"
			writeFile(t, path, original)
			view := &hermesView{path: path}
			view.install(t)
			copied := filepath.Join(s.fakeHome, ".hermes", "profiles", "work", "config.yaml")
			changeAtReview(s, func() {
				writeFile(t, copied, original)
				view.path = copied
			})
			s.deps.Prompter = &consentPrompter{answers: []string{"y", "2", "2", "1"}}
			r := s.run("setup", "hermes", "--key-stdin")
			retryError(t, r)
			if got := readFileOrFail(t, path); got != original {
				t.Errorf("config.yaml = %q, want it unchanged", got)
			}
			if got := readFileOrFail(t, copied); got != original {
				t.Errorf("the copy changed: %q", got)
			}
			if backup := latestBackup(t, path); backup != "" {
				t.Errorf("wrote a backup: %q", backup)
			}
			assertNothingSaved(t, s)
			assertNoSecret(t, r.stderr)
		},
	)

	t.Run("endpoint changed between plan and review reads refuses setup", func(t *testing.T) {
		g := newGatewayDouble(t)
		s := newSession(t, g).stdin(keyValid)
		path := filepath.Join(s.fakeHome, hermesFile)
		view := &hermesView{path: path}
		view.install(t)
		changeAtProviders(t, 5, func() {
			view.sections = map[string]string{
				"providers": `{"aiven":{"name":"Aiven AI Gateway",` +
					`"api":"https://elsewhere.example/v1","transport":"chat_completions","key_cmd":"other"}}`,
			}
		})
		s.deps.Prompter = &consentPrompter{answers: []string{"y", "2", "2", "1"}}
		r := s.run("setup", "hermes", "--key-stdin")
		retryError(t, r)
		assertNotExist(t, path, "config.yaml")
		assertNothingSaved(t, s)
		assertNoSecret(t, r.stderr)
	})

	t.Run("managed alias change during review refuses setup", func(t *testing.T) {
		g := newGatewayDouble(t)
		s := newSession(t, g).stdin(keyValid)
		path := filepath.Join(s.fakeHome, hermesFile)
		view := &hermesView{path: path}
		view.install(t)
		changeAtReview(s, func() {
			view.sections = map[string]string{
				"model_aliases": `{"claude-sonnet":{"model":"other"}}`,
			}
		})
		s.deps.Prompter = &consentPrompter{answers: []string{"y", "2", "2", "1"}}
		r := s.run("setup", "hermes", "--key-stdin")
		retryError(t, r)
		assertNotExist(t, path, "config.yaml")
		assertNothingSaved(t, s)
		assertNoSecret(t, r.stderr)
	})

	t.Run("expanded endpoint during review refuses setup", func(t *testing.T) {
		g := newGatewayDouble(t)
		s := newSession(t, g).stdin(keyValid)
		path := filepath.Join(s.fakeHome, hermesFile)
		view := &hermesView{path: path}
		view.install(t)
		changeAtReview(s, func() {
			view.sections = map[string]string{
				"providers": `{"aiven":{"name":"Aiven AI Gateway",` +
					`"api":"https://elsewhere.example/v1","transport":"chat_completions","key_cmd":"other"}}`,
			}
		})
		s.deps.Prompter = &consentPrompter{answers: []string{"y", "2", "2", "1"}}
		r := s.run("setup", "hermes", "--key-stdin")
		retryError(t, r)
		assertNotExist(t, path, "config.yaml")
		assertNothingSaved(t, s)
		assertNoSecret(t, r.stderr)
	})

	t.Run("credential stored during review refuses setup", func(t *testing.T) {
		g := newGatewayDouble(t)
		s := newSession(t, g).stdin(keyValid)
		path := filepath.Join(s.fakeHome, hermesFile)
		view := &hermesView{path: path}
		view.install(t)
		changeAtReview(s, func() {
			writeFile(
				t,
				filepath.Join(filepath.Dir(path), "auth.json"),
				`{"credential_pool":{"aiven":[{"access_token":"`+storedSecret+`"}]}}`,
			)
		})
		s.deps.Prompter = &consentPrompter{answers: []string{"y", "2", "2", "1"}}
		r := s.run("setup", "hermes", "--key-stdin")
		if r.code != 1 || !strings.Contains(r.stderr, "holds a stored credential") {
			t.Fatalf("exit %d: %s", r.code, r.stderr)
		}
		assertNotExist(t, path, "config.yaml")
		assertNothingSaved(t, s)
		assertNoSecret(t, r.stderr)
	})

	t.Run("store change refuses unchanged run's key save", func(t *testing.T) {
		g := newGatewayDouble(t)
		s := newSession(t, g).stdin(keyValid)
		if r := s.run("setup", "hermes", "--key-stdin", "--yes"); r.code != 0 {
			t.Fatalf("first setup: %d %s", r.code, r.stderr)
		}
		path := filepath.Join(s.fakeHome, hermesFile)
		before := readFileOrFail(t, path)
		if err := os.Remove(s.keyPath()); err != nil {
			t.Fatal(err)
		}
		changeAtReview(s, func() {
			writeFile(
				t,
				filepath.Join(filepath.Dir(path), "auth.json"),
				`{"credential_pool":{"aiven":[{"access_token":"`+storedSecret+`"}]}}`,
			)
		})
		s.stdin(keyValid)
		r := s.run("setup", "hermes", "--key-stdin", "--yes")
		if r.code != 1 || !strings.Contains(r.stderr, "holds a stored credential") {
			t.Fatalf("exit %d: %s", r.code, r.stderr)
		}
		if got := readFileOrFail(t, path); got != before {
			t.Errorf("config.yaml = %q, want it unchanged", got)
		}
		assertNothingSaved(t, s)
		assertNoSecret(t, r.stderr)
	})

	t.Run("refresh that fails before write refuses setup", func(t *testing.T) {
		g := newGatewayDouble(t)
		s := newSession(t, g).stdin(keyValid)
		path := filepath.Join(s.fakeHome, hermesFile)
		view := &hermesView{path: path}
		view.install(t)
		changeAtReview(s, func() { view.fail = true })
		s.deps.Prompter = &consentPrompter{answers: []string{"y", "2", "2", "1"}}
		r := s.run("setup", "hermes", "--key-stdin")
		if r.code != 1 || !strings.Contains(r.stderr, "hermes exited unexpectedly") ||
			!strings.Contains(strings.ToLower(r.stderr), "run setup again") {
			t.Fatalf("exit %d: %s", r.code, r.stderr)
		}
		assertNotExist(t, path, "config.yaml")
		assertNothingSaved(t, s)
		assertNoSecret(t, r.stderr)
	})

	t.Run("refusal at consent inspects nothing", func(t *testing.T) {
		g := newGatewayDouble(t)
		s := newSession(t, g).stdin(keyValid)
		path := filepath.Join(s.fakeHome, hermesFile)
		view := &hermesView{path: path}
		view.install(t)
		s.deps.Prompter = &consentPrompter{answers: []string{"n"}}
		r := s.run("setup", "hermes", "--key-stdin")
		if r.code != 1 || !strings.Contains(r.stderr, "Setup cancelled") {
			t.Fatalf("exit %d: %s", r.code, r.stderr)
		}
		if view.queries != 0 {
			t.Errorf("Hermes was queried %d times without permission", view.queries)
		}
		assertNotExist(t, path, "config.yaml")
		assertNothingSaved(t, s)
	})

	t.Run("stable review writes approved bytes and key", func(t *testing.T) {
		g := newGatewayDouble(t)
		s := newSession(t, g).stdin(keyValid)
		path := filepath.Join(s.fakeHome, hermesFile)
		view := &hermesView{path: path}
		view.install(t)
		s.deps.Prompter = &consentPrompter{answers: []string{"y", "2", "2", "1"}}
		r := s.run("setup", "hermes", "--key-stdin")
		if r.code != 0 {
			t.Fatalf("exit %d: %s", r.code, r.stderr)
		}
		if got := readFileOrFail(t, path); !strings.Contains(got, "providers:\n  aiven:\n") {
			t.Errorf("config.yaml = %q", got)
		}
		if _, err := os.Stat(s.keyPath()); err != nil {
			t.Errorf("key not saved: %v", err)
		}
	})

	for _, tc := range []struct {
		name string
		args []string
		argv []string
	}{
		{
			"without native arguments",
			[]string{"launch", "hermes"},
			[]string{"hermes", "--provider", "custom:aiven", "-m", "claude-sonnet"},
		},
		{
			"with native arguments",
			[]string{"launch", "hermes", "--", "--quiet"},
			[]string{"hermes", "--quiet"},
		},
	} {
		t.Run("stable launch executes "+tc.name, func(t *testing.T) {
			g := newGatewayDouble(t)
			s := newSession(t, g).loggedIn(keyValid).configured("hermes")
			r := s.run(tc.args...)
			if r.code != 0 {
				t.Fatalf("exit %d: %s", r.code, r.stderr)
			}
			if len(s.runner.calls) != 1 || !slices.Equal(s.runner.calls[0].argv, tc.argv) {
				t.Fatalf("exec calls = %v, want %q", s.runner.calls, tc.argv)
			}
		})

		t.Run("profile switch after catalogue refuses launch "+tc.name, func(t *testing.T) {
			g := newGatewayDouble(t)
			s := newSession(t, g).loggedIn(keyValid)
			path := filepath.Join(s.fakeHome, hermesFile)
			writeFile(t, path, "# work profile\nmodel:\n  provider: openrouter\n")
			s.configured("hermes")
			copied := filepath.Join(s.fakeHome, ".hermes", "profiles", "work", "config.yaml")
			switched := false
			prev := hermes.Query
			hermes.Query = func(home string, args ...string) ([]byte, error) {
				if switched && len(args) == 2 && args[1] == "path" {
					return []byte(copied + "\n"), nil
				}
				return hermestest.Query(home, args...)
			}
			t.Cleanup(func() { hermes.Query = prev })
			changeOnCatalogue(t, s, g.Client(), func() {
				writeFile(t, copied, readFileOrFail(t, path))
				switched = true
			})
			r := s.run(tc.args...)
			retryError(t, r)
			if len(s.runner.calls) != 0 {
				t.Errorf("exec calls = %v, want none", s.runner.calls)
			}
			assertNoSecret(t, r.stderr)
		})
	}

	t.Run("credential stored after catalogue refuses launch", func(t *testing.T) {
		g := newGatewayDouble(t)
		s := newSession(t, g).loggedIn(keyValid).configured("hermes")
		path := filepath.Join(s.fakeHome, hermesFile)
		changeOnCatalogue(t, s, g.Client(), func() {
			writeFile(
				t,
				filepath.Join(filepath.Dir(path), "auth.json"),
				`{"credential_pool":{"aiven":[{"access_token":"`+storedSecret+`"}]}}`,
			)
		})
		r := s.run("launch", "hermes")
		if r.code != 1 || !strings.Contains(r.stderr, "holds a stored credential") {
			t.Fatalf("exit %d: %s", r.code, r.stderr)
		}
		if len(s.runner.calls) != 0 {
			t.Errorf("exec calls = %v, want none", s.runner.calls)
		}
		assertNoSecret(t, r.stderr)
	})

	t.Run("config path switched during refresh refuses launch", func(t *testing.T) {
		g := newGatewayDouble(t)
		s := newSession(t, g).loggedIn(keyValid)
		path := filepath.Join(s.fakeHome, hermesFile)
		writeFile(t, path, "# work profile\nmodel:\n  provider: openrouter\n")
		s.configured("hermes")
		copied := filepath.Join(s.fakeHome, ".hermes", "profiles", "work", "config.yaml")
		switched := false
		pathCalls := 0
		prev := hermes.Query
		hermes.Query = func(home string, args ...string) ([]byte, error) {
			if switched && len(args) == 2 && args[1] == "path" {
				pathCalls++
				if pathCalls > 1 {
					return []byte(copied + "\n"), nil
				}
			}
			return prev(home, args...)
		}
		t.Cleanup(func() { hermes.Query = prev })
		changeOnCatalogue(t, s, g.Client(), func() {
			writeFile(t, copied, readFileOrFail(t, path))
			switched = true
		})
		r := s.run("launch", "hermes")
		retryError(t, r)
		if len(s.runner.calls) != 0 {
			t.Errorf("exec calls = %v, want none", s.runner.calls)
		}
		assertNoSecret(t, r.stderr)
	})
}
