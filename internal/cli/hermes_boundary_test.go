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
	"github.com/aiven-open/ai-gateway-cli/internal/fsutil"
	"github.com/aiven-open/ai-gateway-cli/internal/harness/hermes"
	"github.com/aiven-open/ai-gateway-cli/internal/harness/hermes/hermestest"
)

// storedSecret is a credential planted in auth.json; nothing printed may echo it.
const storedSecret = "sk-planted-store-secret"

// runInspectionQueries is one per-run Hermes inspection plus the single config-path check at Apply or launch handoff.
var runInspectionQueries = []string{
	"config path",
	"--version",
	"config get providers --json",
	"config get model --json",
	"config get model_aliases --json",
	"config get custom_providers --json",
	"config path",
}

// switchInspectionQueries adds one post-write providers check only when setup switches an existing route.
var switchInspectionQueries = append(
	slices.Clone(runInspectionQueries),
	"config get providers --json",
)

// countHermesQueries wraps hermestest.Query to record every Hermes invocation in calls.
func countHermesQueries(t *testing.T) *[]string {
	t.Helper()
	var calls []string
	prev := hermes.Query
	hermes.Query = func(home string, args ...string) ([]byte, error) {
		calls = append(calls, strings.Join(args, " "))
		return hermestest.Query(home, args...)
	}
	t.Cleanup(func() { hermes.Query = prev })
	return &calls
}

// changeAtReview runs change once after setup planned and reviewed the target and before Apply writes.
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

// changeOnCatalogue runs change once the model listing was fetched, between Ready and launch handoff.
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

func assertNoSecret(t *testing.T, outputs ...string) {
	t.Helper()
	for _, text := range outputs {
		if strings.Contains(text, storedSecret) || strings.Contains(text, keyValid) {
			t.Errorf("output holds a secret: %q", text)
		}
	}
}

// Setup and launch inspect Hermes once per run and validate profile, file bytes and credential stores at Apply / handoff.
func TestHermesSingleInspection(t *testing.T) {
	t.Run("setup --yes runs one Hermes inspection plus Apply boundary check", func(t *testing.T) {
		g := newGatewayDouble(t)
		s := newSession(t, g).stdin(keyValid)
		calls := countHermesQueries(t)
		r := s.run("setup", "hermes", "--key-stdin", "--yes")
		if r.code != 0 {
			t.Fatalf("exit %d: %s", r.code, r.stderr)
		}
		if !slices.Equal(*calls, runInspectionQueries) {
			t.Errorf("calls (%d) = %q, want %q", len(*calls), *calls, runInspectionQueries)
		}
	})

	t.Run(
		"interactive setup runs one Hermes inspection plus Apply boundary check",
		func(t *testing.T) {
			g := newGatewayDouble(t)
			s := newSession(t, g).stdin(keyValid)
			calls := countHermesQueries(t)
			s.deps.Prompter = &consentPrompter{answers: []string{"y", "2", "2", "1"}}
			r := s.run("setup", "hermes", "--key-stdin")
			if r.code != 0 {
				t.Fatalf("exit %d: %s", r.code, r.stderr)
			}
			if !slices.Equal(*calls, runInspectionQueries) {
				t.Errorf("calls (%d) = %q, want %q", len(*calls), *calls, runInspectionQueries)
			}
			path := filepath.Join(s.fakeHome, hermesFile)
			if got := readFileOrFail(t, path); !strings.Contains(got, "providers:\n  aiven:\n") {
				t.Errorf("config.yaml = %q", got)
			}
			if _, err := os.Stat(s.keyPath()); err != nil {
				t.Errorf("key not saved: %v", err)
			}
		},
	)

	t.Run("refusal at consent inspects nothing", func(t *testing.T) {
		g := newGatewayDouble(t)
		s := newSession(t, g).stdin(keyValid)
		calls := countHermesQueries(t)
		s.deps.Prompter = &consentPrompter{answers: []string{"n"}}
		r := s.run("setup", "hermes", "--key-stdin")
		if r.code != 1 || !strings.Contains(r.stderr, "Setup cancelled") {
			t.Fatalf("exit %d: %s", r.code, r.stderr)
		}
		if len(*calls) != 0 {
			t.Errorf("Hermes was queried %d times without permission: %q", len(*calls), *calls)
		}
		assertNotExist(t, filepath.Join(s.fakeHome, hermesFile), "config.yaml")
		assertNothingSaved(t, s)
	})

	t.Run("edit during config queries refuses setup and preserves edit", func(t *testing.T) {
		g := newGatewayDouble(t)
		s := newSession(t, g).stdin(keyValid)
		path := filepath.Join(s.fakeHome, hermesFile)
		const original = "# before\nmodel:\n  provider: openrouter\n"
		const edited = "# unrelated user edit during query\nmodel:\n  provider: openrouter\n"
		writeFile(t, path, original)
		prev := hermes.Query
		hermes.Query = func(home string, args ...string) ([]byte, error) {
			if len(args) == 4 && args[2] == "custom_providers" {
				writeFile(t, path, edited)
			}
			return hermestest.Query(home, args...)
		}
		t.Cleanup(func() { hermes.Query = prev })
		r := s.run("setup", "hermes", "--key-stdin", "--yes")
		if r.code != 1 || !strings.Contains(r.stderr, "changed while Hermes was inspected") {
			t.Fatalf("exit %d: %s", r.code, r.stderr)
		}
		if got := readFileOrFail(t, path); got != edited {
			t.Errorf("config.yaml = %q, want concurrent edit preserved", got)
		}
		if backup := latestBackup(t, path); backup != "" {
			t.Errorf("wrote unexpected backup: %q", backup)
		}
		assertNothingSaved(t, s)
	})

	t.Run("fresh profile file scaffolded during config queries is adopted", func(t *testing.T) {
		g := newGatewayDouble(t)
		s := newSession(t, g).stdin(keyValid)
		path := filepath.Join(s.fakeHome, hermesFile)
		const scaffolded = "_config_version: 61\n"
		prev := hermes.Query
		hermes.Query = func(home string, args ...string) ([]byte, error) {
			if len(args) == 4 && args[2] == "providers" {
				writeFile(t, path, scaffolded)
			}
			return hermestest.Query(home, args...)
		}
		t.Cleanup(func() { hermes.Query = prev })
		r := s.run("setup", "hermes", "--key-stdin", "--yes")
		if r.code != 0 {
			t.Fatalf("exit %d: %s", r.code, r.stderr)
		}
		got := readFileOrFail(t, path)
		if !strings.Contains(got, "_config_version: 61") ||
			!strings.Contains(got, "providers:\n  aiven:\n") {
			t.Errorf("config.yaml = %q, want scaffolded content preserved with aiven provider", got)
		}
	})

	t.Run("active profile switch during review refuses setup", func(t *testing.T) {
		g := newGatewayDouble(t)
		s := newSession(t, g).stdin(keyValid)
		path := filepath.Join(s.fakeHome, hermesFile)
		const original = "# default profile\nmodel:\n  provider: openrouter\n"
		writeFile(t, path, original)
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
		changeAtReview(s, func() {
			writeFile(t, copied, original)
			switched = true
		})
		s.deps.Prompter = &consentPrompter{answers: []string{"y", "2", "2", "1"}}
		r := s.run("setup", "hermes", "--key-stdin")
		if r.code != 1 || !strings.Contains(r.stderr, "Hermes changed its active profile") {
			t.Fatalf("exit %d: %s", r.code, r.stderr)
		}
		if got := readFileOrFail(t, path); got != original {
			t.Errorf("original config changed: %q", got)
		}
		if got := readFileOrFail(t, copied); got != original {
			t.Errorf("copied profile changed: %q", got)
		}
		assertNothingSaved(t, s)
	})

	t.Run("credential stored during review refuses setup", func(t *testing.T) {
		g := newGatewayDouble(t)
		s := newSession(t, g).stdin(keyValid)
		path := filepath.Join(s.fakeHome, hermesFile)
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

	t.Run("credential stored during unchanged key-only run refuses key save", func(t *testing.T) {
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
			t.Errorf("config.yaml changed: %q", got)
		}
		if _, err := os.Stat(s.keyPath()); !os.IsNotExist(err) {
			t.Error("key saved despite stored credential")
		}
		assertNoSecret(t, r.stderr)
	})

	t.Run("setup switches Hermes from first gateway to second gateway", func(t *testing.T) {
		first := newGatewayDouble(t)
		second := newGatewayDouble(t)
		s := newSession(t, first).stdin(keyValid)
		if r := s.run("setup", "hermes", "--key-stdin", "--yes"); r.code != 0 {
			t.Fatalf("first setup: %d %s", r.code, r.stderr)
		}
		s.env.BaseURL = second.URL
		s.deps.HTTP = second.Client()
		s.stdin(keyValid)
		calls := countHermesQueries(t)
		r := s.run("setup", "hermes", "--key-stdin", "--yes")
		if r.code != 0 {
			t.Fatalf("second setup: %d %s", r.code, r.stderr)
		}
		if !slices.Equal(*calls, switchInspectionQueries) {
			t.Errorf("calls (%d) = %q, want %q", len(*calls), *calls, switchInspectionQueries)
		}
		got := readFileOrFail(t, filepath.Join(s.fakeHome, hermesFile))
		if !strings.Contains(got, second.URL+"/v1") || strings.Contains(got, first.URL+"/v1") {
			t.Errorf("config.yaml did not switch to second gateway: %q", got)
		}
	})

	t.Run(
		"managed pin matching old user file refuses gateway switch and rolls back",
		func(t *testing.T) {
			first := newGatewayDouble(t)
			second := newGatewayDouble(t)
			s := newSession(t, first).stdin(keyValid)
			if r := s.run("setup", "hermes", "--key-stdin", "--yes"); r.code != 0 {
				t.Fatalf("first setup: %d %s", r.code, r.stderr)
			}
			path := filepath.Join(s.fakeHome, hermesFile)
			beforeSwitch := readFileOrFail(t, path)
			// Simulate a managed overlay that keeps pinning first.URL even after config.yaml is written.
			pinned := `{"aiven":{"api":"` + first.URL + `/v1"}}`
			prev := hermes.Query
			hermes.Query = func(home string, args ...string) ([]byte, error) {
				if len(args) == 4 && args[1] == "get" && args[2] == "providers" {
					return []byte(pinned + "\n"), nil
				}
				return hermestest.Query(home, args...)
			}
			t.Cleanup(func() { hermes.Query = prev })

			s.env.BaseURL = second.URL
			s.deps.HTTP = second.Client()
			s.stdin(keyValid)
			r := s.run("setup", "hermes", "--key-stdin", "--yes")
			if r.code != 1 || !strings.Contains(r.stderr, "pinned by managed settings") {
				t.Fatalf("exit %d: %s", r.code, r.stderr)
			}
			if got := readFileOrFail(t, path); got != beforeSwitch {
				t.Errorf("config.yaml not rolled back: %q", got)
			}
			if _, err := os.Stat(s.keyPath()); !os.IsNotExist(err) {
				t.Error("second gateway key was saved despite pinned managed route")
			}
		},
	)

	t.Run("failed rollback keeps backup and reports error", func(t *testing.T) {
		first := newGatewayDouble(t)
		second := newGatewayDouble(t)
		s := newSession(t, first).stdin(keyValid)
		if r := s.run("setup", "hermes", "--key-stdin", "--yes"); r.code != 0 {
			t.Fatalf("first setup: %d %s", r.code, r.stderr)
		}
		path := filepath.Join(s.fakeHome, hermesFile)
		pinned := `{"aiven":{"api":"` + first.URL + `/v1"}}`
		prev := hermes.Query
		hermes.Query = func(home string, args ...string) ([]byte, error) {
			if len(args) == 4 && args[1] == "get" && args[2] == "providers" {
				return []byte(pinned + "\n"), nil
			}
			return hermestest.Query(home, args...)
		}
		t.Cleanup(func() { hermes.Query = prev })

		// Allow the forward write to config.yaml, then fail the rollback write.
		writes := 0
		s.deps.WriteFile = func(p string, data []byte, mode os.FileMode) error {
			if p == path {
				writes++
				if writes == 2 {
					return errors.New("disk full")
				}
			}
			return fsutil.WriteAtomic(p, data, mode)
		}
		s.env.BaseURL = second.URL
		s.deps.HTTP = second.Client()
		s.stdin(keyValid)
		r := s.run("setup", "hermes", "--key-stdin", "--yes")
		if r.code != 1 || !strings.Contains(r.stderr, "rollback failed") ||
			!strings.Contains(r.stderr, "backup kept at") {
			t.Fatalf("exit %d: %s", r.code, r.stderr)
		}
		if backup := latestBackup(t, path); backup == "" {
			t.Error("backup was deleted despite failed rollback")
		}
		if _, err := os.Stat(s.keyPath()); !os.IsNotExist(err) {
			t.Error("second gateway key was saved despite failed rollback")
		}
	})

	t.Run("config file changed during review refuses write", func(t *testing.T) {
		g := newGatewayDouble(t)
		s := newSession(t, g).stdin(keyValid)
		path := filepath.Join(s.fakeHome, hermesFile)
		const original = "# work profile\nmodel:\n  provider: openrouter\n"
		const modified = "# edited concurrently\nmodel:\n  provider: anthropic\n"
		writeFile(t, path, original)
		changeAtReview(s, func() {
			writeFile(t, path, modified)
		})
		s.deps.Prompter = &consentPrompter{answers: []string{"y", "2", "2", "1"}}
		r := s.run("setup", "hermes", "--key-stdin")
		if r.code != 1 {
			t.Fatalf("exit %d: %s", r.code, r.stderr)
		}
		if got := readFileOrFail(t, path); got != modified {
			t.Errorf("config.yaml = %q, want concurrent edit preserved", got)
		}
		assertNothingSaved(t, s)
	})

	for _, tc := range []struct {
		name string
		args []string
		argv []string
	}{
		{
			"launch without native arguments",
			[]string{"launch", "hermes"},
			[]string{"hermes", "--provider", "custom:aiven", "-m", "claude-sonnet"},
		},
		{
			"shortcut without native arguments",
			[]string{"hermes"},
			[]string{"hermes", "--provider", "custom:aiven", "-m", "claude-sonnet"},
		},
		{
			"launch with native arguments",
			[]string{"launch", "hermes", "--", "--quiet"},
			[]string{"hermes", "--quiet"},
		},
	} {
		t.Run(tc.name+" runs one inspection plus handoff check", func(t *testing.T) {
			g := newGatewayDouble(t)
			s := newSession(t, g).loggedIn(keyValid).configured("hermes")
			calls := countHermesQueries(t)
			r := s.run(tc.args...)
			if r.code != 0 {
				t.Fatalf("exit %d: %s", r.code, r.stderr)
			}
			if !slices.Equal(*calls, runInspectionQueries) {
				t.Errorf("calls (%d) = %q, want %q", len(*calls), *calls, runInspectionQueries)
			}
			if len(s.runner.calls) != 1 || !slices.Equal(s.runner.calls[0].argv, tc.argv) {
				t.Fatalf("exec calls = %v, want %q", s.runner.calls, tc.argv)
			}
		})

		t.Run(tc.name+" refuses profile switch during catalogue", func(t *testing.T) {
			g := newGatewayDouble(t)
			s := newSession(t, g).loggedIn(keyValid).configured("hermes")
			path := filepath.Join(s.fakeHome, hermesFile)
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
			if r.code != 1 || !strings.Contains(r.stderr, "Hermes changed its active profile") {
				t.Fatalf("exit %d: %s", r.code, r.stderr)
			}
			if len(s.runner.calls) != 0 {
				t.Errorf("exec calls = %v, want none", s.runner.calls)
			}
		})
	}

	t.Run("credential stored during catalogue refuses launch", func(t *testing.T) {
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

	t.Run("named profile launch pins HERMES_HOME", func(t *testing.T) {
		t.Setenv("LOCALAPPDATA", "")
		g := newGatewayDouble(t)
		s := newSession(t, g).loggedIn(keyValid)
		profileDir := filepath.Join(filepath.Dir(hermestest.Path(s.fakeHome)), "profiles", "work")
		profilePath := filepath.Join(profileDir, "config.yaml")
		prev := hermes.Query
		hermes.Query = func(home string, args ...string) ([]byte, error) {
			if len(args) == 2 && args[1] == "path" {
				return []byte(profilePath + "\n"), nil
			}
			if len(args) == 4 && args[1] == "get" {
				// Answer from profilePath instead of default path.
				data, err := os.ReadFile(profilePath)
				if err == nil {
					tmp := t.TempDir()
					writeFile(t, hermestest.Path(tmp), string(data))
					return hermestest.Query(tmp, args...)
				}
			}
			return hermestest.Query(home, args...)
		}
		t.Cleanup(func() { hermes.Query = prev })
		if r := s.stdin(keyValid).run("setup", "hermes", "--key-stdin", "--yes"); r.code != 0 {
			t.Fatalf("setup: %d %s", r.code, r.stderr)
		}
		r := s.run("launch", "hermes")
		if r.code != 0 || len(s.runner.calls) != 1 {
			t.Fatalf("launch: %d %s (calls=%v)", r.code, r.stderr, s.runner.calls)
		}
		if !slices.Contains(s.runner.calls[0].env, "HERMES_HOME="+profileDir) {
			t.Errorf("exec env missing HERMES_HOME=%s: %v", profileDir, s.runner.calls[0].env)
		}
	})
}
