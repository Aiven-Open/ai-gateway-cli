// Copyright (c) 2026 Aiven, Helsinki, Finland. https://aiven.io/

package cli_test

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/aiven-open/ai-gateway-cli/internal/creds"
	"github.com/aiven-open/ai-gateway-cli/internal/gateway"
	"github.com/aiven-open/ai-gateway-cli/internal/harness/hermes"
	"github.com/aiven-open/ai-gateway-cli/internal/harness/hermes/hermestest"
)

// resolveAs makes Hermes resolve each named section to answer, while the others stay as the file says.
func resolveAs(t *testing.T, answer map[string]string) {
	t.Helper()
	hermes.Query = func(home string, args ...string) ([]byte, error) {
		if len(args) == 4 && args[1] == "get" && args[3] == "--json" {
			if value, ok := answer[args[2]]; ok {
				return []byte(value + "\n"), nil
			}
		}
		return hermestest.Query(home, args...)
	}
	t.Cleanup(func() { hermes.Query = hermestest.Query })
}

func readFileOrFail(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func assertNotExist(t *testing.T, path, what string) {
	t.Helper()
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("%s exists: %v", what, err)
	}
}

func TestHermesResolved(t *testing.T) {
	chatProbe := func(model string) string {
		return fmt.Sprintf("/v1/chat/completions %s %d", model, gateway.ProbeMaxTokens)
	}

	t.Run("managed aliases refuse setup and launch", func(t *testing.T) {
		g := newGatewayDouble(t)
		// A clean resolved view first writes a usable config and saves the key.
		s := newSession(t, g).stdin(keyValid)
		resolveAs(t, nil)
		if r := s.run("setup", "hermes", "--key-stdin", "--yes"); r.code != 0 {
			t.Fatalf("clean setup: %d %s", r.code, r.stderr)
		}
		path := filepath.Join(s.fakeHome, hermesFile)
		before := readFileOrFail(t, path)
		// The file writes no aliases; Hermes resolves one from managed settings.
		resolveAs(t, map[string]string{"model_aliases": `{"claude-sonnet":{"model":"other"}}`})
		r := s.run("setup", "hermes", "--yes")
		if r.code != 1 || !strings.Contains(r.stderr, "a model alias named claude-sonnet") {
			t.Fatalf("setup: exit %d, %s", r.code, r.stderr)
		}
		if got := readFileOrFail(t, path); got != before {
			t.Error("refused setup changed config.yaml")
		}
		r = s.run("launch", "hermes")
		if r.code != 1 || !strings.Contains(r.stderr, "a model alias named claude-sonnet") ||
			len(s.runner.calls) != 0 {
			t.Fatalf("launch: exit %d, calls %d, %s", r.code, len(s.runner.calls), r.stderr)
		}
	})

	t.Run("raw aliases pass with a clean resolved view", func(t *testing.T) {
		g := newGatewayDouble(t)
		s := newSession(t, g).stdin(keyValid)
		path := filepath.Join(s.fakeHome, hermesFile)
		const alias = "model_aliases:\n  claude-sonnet: {model: other}\n"
		writeFile(t, path, alias)
		resolveAs(t, map[string]string{"model_aliases": "{}"})
		if r := s.run("setup", "hermes", "--key-stdin", "--yes"); r.code != 0 {
			t.Fatalf("setup: %d %s", r.code, r.stderr)
		}
		if got := readFileOrFail(t, path); !strings.Contains(got, alias) {
			t.Errorf("config.yaml lost the user's aliases: %q", got)
		}
		if r := s.run("launch", "hermes"); r.code != 0 {
			t.Fatalf("launch: %d %s", r.code, r.stderr)
		}
		want := []string{"hermes", "--provider", "custom:aiven", "-m", "claude-sonnet"}
		if got := s.launched().argv; !slices.Equal(got, want) {
			t.Errorf("argv = %q, want %q", got, want)
		}
	})

	t.Run("nested alias refuses setup", func(t *testing.T) {
		g := newGatewayDouble(t)
		seen := probes(g)
		s := newSession(t, g).stdin(keyValid)
		resolveAs(t, map[string]string{"model": `{"aliases":{"claude-sonnet":"other"}}`})
		r := s.run("setup", "hermes", "--key-stdin", "--yes")
		if r.code != 1 || !strings.Contains(r.stderr, "a model alias named claude-sonnet") {
			t.Fatalf("exit %d, %s", r.code, r.stderr)
		}
		assertNotExist(t, filepath.Join(s.fakeHome, hermesFile), "config.yaml")
		if len(*seen) != 0 {
			t.Errorf("probes = %q", *seen)
		}
	})

	for _, tc := range []struct{ name, model, retained string }{
		{
			"default first",
			`{"provider":"custom:aiven","default":"claude-opus","model":"gpt-sol","name":"glm"}`,
			"claude-opus",
		},
		{
			"model second",
			`{"provider":"custom:aiven","model":"gpt-sol","name":"glm"}`,
			"gpt-sol",
		},
		{
			"name last",
			`{"provider":"custom:aiven","name":"glm"}`,
			"glm",
		},
	} {
		t.Run("resolved default keeps "+tc.name, func(t *testing.T) {
			g := newGatewayDouble(t)
			seen := probes(g)
			s := newSession(t, g).stdin(keyValid)
			path := filepath.Join(s.fakeHome, hermesFile)
			writeFile(t, path, "model:\n  provider: openrouter\n")
			// The file names another provider; Hermes resolves the aiven one and this default.
			resolveAs(t, map[string]string{"model": tc.model})
			if r := s.run("setup", "hermes", "--key-stdin", "--yes"); r.code != 0 {
				t.Fatalf("setup: %d %s", r.code, r.stderr)
			}
			want := []string{chatProbe("claude-sonnet"), chatProbe(tc.retained)}
			slices.Sort(want)
			got := slices.Clone(*seen)
			slices.Sort(got)
			if !slices.Equal(got, want) {
				t.Errorf("probes = %q, want %q", got, want)
			}
			if got := readFileOrFail(t, path); !strings.Contains(got, "provider: openrouter") {
				t.Errorf("setup replaced the kept model: %q", got)
			}
			if r := s.run("launch", "hermes"); r.code != 0 {
				t.Fatalf("launch: %d %s", r.code, r.stderr)
			}
			wantArgv := []string{"hermes", "--provider", "custom:aiven", "-m", "claude-sonnet"}
			if got := s.launched().argv; !slices.Equal(got, wantArgv) {
				t.Errorf("argv = %q, want %q", got, wantArgv)
			}
		})
	}

	t.Run("ungranted resolved default refuses before probing", func(t *testing.T) {
		g := newGatewayDouble(t)
		seen := probes(g)
		s := newSession(t, g).stdin(keyValid)
		path := filepath.Join(s.fakeHome, hermesFile)
		const original = "model:\n  provider: openrouter\n"
		writeFile(t, path, original)
		resolveAs(t, map[string]string{"model": `{"provider":"custom:aiven","default":"claude-retired"}`})
		r := s.run("setup", "hermes", "--key-stdin", "--yes")
		if r.code != 1 ||
			!strings.Contains(r.stderr, "selects claude-retired, which this key does not grant") {
			t.Fatalf("exit %d, %s", r.code, r.stderr)
		}
		if len(*seen) != 0 {
			t.Errorf("probes = %q", *seen)
		}
		if got := readFileOrFail(t, path); got != original {
			t.Errorf("config.yaml = %q", got)
		}
		assertNotExist(t, s.keyPath(), "key file")
	})

	t.Run("raw default without a resolved provider is not kept", func(t *testing.T) {
		g := newGatewayDouble(t)
		seen := probes(g)
		s := newSession(t, g).stdin(keyValid)
		path := filepath.Join(s.fakeHome, hermesFile)
		writeFile(t, path, "model:\n  provider: custom:aiven\n  default: claude-retired\n")
		// The file says aiven; Hermes resolves another provider, so no default of ours is kept.
		resolveAs(t, map[string]string{"model": `{"provider":"openrouter","default":"claude-retired"}`})
		if r := s.run("setup", "hermes", "--key-stdin", "--yes"); r.code != 0 {
			t.Fatalf("setup: %d %s", r.code, r.stderr)
		}
		want := []string{chatProbe("claude-sonnet")}
		if got := slices.Clone(*seen); !slices.Equal(got, want) {
			t.Errorf("probes = %q, want %q", got, want)
		}
	})

	t.Run("resolved default equal to the chosen model probes once", func(t *testing.T) {
		g := newGatewayDouble(t)
		seen := probes(g)
		s := newSession(t, g).stdin(keyValid)
		path := filepath.Join(s.fakeHome, hermesFile)
		writeFile(t, path, "model:\n  provider: openrouter\n")
		resolveAs(t, map[string]string{"model": `{"provider":"custom:aiven","default":"claude-sonnet"}`})
		if r := s.run("setup", "hermes", "--key-stdin", "--yes"); r.code != 0 {
			t.Fatalf("setup: %d %s", r.code, r.stderr)
		}
		want := []string{chatProbe("claude-sonnet")}
		if got := slices.Clone(*seen); !slices.Equal(got, want) {
			t.Errorf("probes = %q, want %q", got, want)
		}
	})

	for _, tc := range []struct {
		name   string
		answer map[string]string
	}{
		{
			"effective entry name",
			map[string]string{
				"model": `{"provider":"custom:team-gateway","default":"claude-opus"}`,
			},
		},
		{
			"planned name when the entry is unnamed",
			map[string]string{
				"model":     `{"provider":"custom:team-gateway","default":"claude-opus"}`,
				"providers": `{"aiven":{}}`,
			},
		},
	} {
		t.Run("resolved default by "+tc.name, func(t *testing.T) {
			g := newGatewayDouble(t)
			seen := probes(g)
			s := newSession(t, g).stdin(keyValid)
			path := filepath.Join(s.fakeHome, hermesFile)
			writeFile(
				t,
				path,
				"model:\n  provider: openrouter\nproviders:\n  aiven:\n    name: Team Gateway\n",
			)
			resolveAs(t, tc.answer)
			if r := s.run("setup", "hermes", "--key-stdin", "--yes"); r.code != 0 {
				t.Fatalf("setup: %d %s", r.code, r.stderr)
			}
			want := []string{chatProbe("claude-sonnet"), chatProbe("claude-opus")}
			slices.Sort(want)
			got := slices.Clone(*seen)
			slices.Sort(got)
			if !slices.Equal(got, want) {
				t.Errorf("probes = %q, want %q", got, want)
			}
		})
	}

	t.Run("resolved alias of the kept default refuses setup", func(t *testing.T) {
		g := newGatewayDouble(t)
		seen := probes(g)
		s := newSession(t, g).stdin(keyValid)
		resolveAs(t, map[string]string{
			"model":         `{"provider":"custom:aiven","default":"claude-opus"}`,
			"model_aliases": `{"claude-opus":{"model":"other"}}`,
		})
		r := s.run("setup", "hermes", "--key-stdin", "--yes")
		if r.code != 1 || !strings.Contains(r.stderr, "a model alias named claude-opus") {
			t.Fatalf("exit %d, %s", r.code, r.stderr)
		}
		assertNotExist(t, filepath.Join(s.fakeHome, hermesFile), "config.yaml")
		if len(*seen) != 0 {
			t.Errorf("probes = %q", *seen)
		}
	})

	t.Run("replacing the default probes only the chosen model", func(t *testing.T) {
		g := newGatewayDouble(t)
		seen := probes(g)
		s := newSession(t, g).stdin(keyValid)
		path := filepath.Join(s.fakeHome, hermesFile)
		writeFile(t, path, "model:\n  provider: openrouter\n  default: claude-retired\n")
		resolveAs(t, map[string]string{"model": `{"provider":"custom:aiven","default":"claude-retired"}`})
		// Permission to run Hermes, the model, Aiven as the default, then Apply.
		s.deps.Prompter = &scriptedPrompter{answers: []string{"y", "1", "1", "1"}}
		if r := s.run("setup", "hermes", "--key-stdin"); r.code != 0 {
			t.Fatalf("setup: %d %s", r.code, r.stderr)
		}
		want := []string{chatProbe("claude-sonnet")}
		if got := slices.Clone(*seen); !slices.Equal(got, want) {
			t.Errorf("probes = %q, want %q", got, want)
		}
		if got := readFileOrFail(t, path); !strings.Contains(got, "default: claude-sonnet") {
			t.Errorf("config.yaml = %q", got)
		}
	})

	t.Run("production query", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("runs the POSIX helper through sh")
		}
		g := newGatewayDouble(t)
		s := newSession(t, g).stdin(keyValid)
		dir := t.TempDir()
		record := filepath.Join(dir, "record")
		mode := filepath.Join(dir, "mode")
		writeFile(t, mode, "ok\n")
		script := `#!/bin/sh
printf '%s\n' "$*" >> "$HERMES_TEST_RECORD"
case "${` + creds.EnvVar + `+set}" in
set) echo key=present >> "$HERMES_TEST_RECORD" ;;
*) echo key=absent >> "$HERMES_TEST_RECORD" ;;
esac
if [ "$(cat "$HERMES_TEST_MODE")" = channel ]; then
  case "$3" in
  model_aliases) printf 'Config key not set: model_aliases\n'; exit 1 ;;
  esac
fi
case "$1" in
--version) printf 'Hermes Agent v1.0.0 (2026.9.24)\n'; exit 0 ;;
esac
case "$2" in
path) printf '%s\n' "$HERMES_TEST_HOME/.hermes/config.yaml" ;;
get)
  case "$3" in
  providers) printf '{}\n' ;;
  model) printf '""\n' ;;
  model_aliases) printf 'Config key not set: model_aliases\n' >&2; exit 1 ;;
  custom_providers) printf 'Config key not set: custom_providers\n' >&2; exit 1 ;;
  esac ;;
esac
`
		if err := os.WriteFile(filepath.Join(dir, "hermes"), []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
		t.Setenv("HOME", s.fakeHome)
		t.Setenv("HERMES_TEST_HOME", s.fakeHome)
		t.Setenv("HERMES_TEST_RECORD", record)
		t.Setenv("HERMES_TEST_MODE", mode)
		t.Setenv(creds.EnvVar, "sk-test-synthetic")
		saved := hermes.Query
		hermes.Query = hermes.QueryBinary
		t.Cleanup(func() { hermes.Query = saved })

		if r := s.run("setup", "hermes", "--key-stdin", "--yes"); r.code != 0 {
			t.Fatalf("setup: %d %s", r.code, r.stderr)
		}
		var calls []string
		for _, line := range strings.Split(
			strings.TrimSuffix(readFileOrFail(t, record), "\n"),
			"\n",
		) {
			switch line {
			case "key=present":
				t.Error("the gateway key reached Hermes")
			case "key=absent":
			default:
				calls = append(calls, line)
			}
		}
		want := []string{
			"config path",
			"--version",
			"config get providers --json",
			"config get model --json",
			"config get model_aliases --json",
			"config get custom_providers --json",
			"config path",
		}
		if !slices.Equal(calls, want) {
			t.Errorf("calls = %q, want %q", calls, want)
		}
		if got := readFileOrFail(t, filepath.Join(s.fakeHome, hermesFile)); !strings.Contains(
			got,
			"providers:",
		) {
			t.Errorf("config.yaml = %q", got)
		}

		// The same line on stdout instead of stderr is not the exact answer.
		writeFile(t, mode, "channel\n")
		refused := newSession(t, g).stdin(keyValid)
		t.Setenv("HOME", refused.fakeHome)
		t.Setenv("HERMES_TEST_HOME", refused.fakeHome)
		r := refused.run("setup", "hermes", "--key-stdin", "--yes")
		if r.code != 1 || !strings.Contains(r.stderr, "hermes config get model_aliases") ||
			strings.Contains(r.stderr, "Config key not set") {
			t.Fatalf("exit %d, %s", r.code, r.stderr)
		}
		assertNotExist(t, filepath.Join(refused.fakeHome, hermesFile), "config.yaml")
	})
}
