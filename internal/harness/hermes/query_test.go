// Copyright (c) 2026 Aiven, Helsinki, Finland. https://aiven.io/

package hermes

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/aiven-open/ai-gateway-cli/internal/creds"
	"github.com/aiven-open/ai-gateway-cli/internal/harness"
)

// fakeHermes puts a hermes script first on PATH that records its arguments and whether the gateway key is in its
// environment, then answers as HERMES_TEST_MODE picks.
func fakeHermes(t *testing.T) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the helper is a POSIX shell script")
	}
	dir := t.TempDir()
	record := filepath.Join(dir, "record")
	script := `#!/bin/sh
printf '%s\n' "$*" >> "$HERMES_TEST_RECORD"
case "${` + creds.EnvVar + `+set}" in
set) echo key=present >> "$HERMES_TEST_RECORD" ;;
*) echo key=absent >> "$HERMES_TEST_RECORD" ;;
esac
case "$1" in
--version)
  case "${HERMES_TEST_VERSION:-ok}" in
  ok) printf 'Hermes Agent v1.0.7 (2026.9.24) · stable · local 364f6582025d\nInstall directory: /opt/hermes\n' ;;
  old) printf 'Hermes Agent v0.20.0 (2026.8.3)\n' ;;
  pre) printf 'Hermes Agent v1.0.0-rc1\n' ;;
  bad) printf 'hermes dev build\n' ;;
  fail) exit 1 ;;
  esac
  exit 0 ;;
esac
case "$2" in
path) printf '%s\n' "$HOME/.hermes/config.yaml" ;;
get)
  case "$3" in
  providers) printf '{}\n' ;;
  model) printf '""\n' ;;
  model_aliases)
    case "${HERMES_TEST_MODE:-ok}" in
    stderr-notice)
      printf '1Password: applied 3 secrets\nConfig key not set: model_aliases\n' >&2
      exit 1 ;;
    stderr-trailing)
      printf 'Config key not set: model_aliases\nextra failure detail\n' >&2
      exit 1 ;;
    wrong-exit) printf 'Config key not set: model_aliases\n' >&2; exit 2 ;;
    wrong-channel) printf 'Config key not set: model_aliases\n'; exit 1 ;;
    wrong-key) printf 'Config key not set: model\n' >&2; exit 1 ;;
    malformed) printf 'SYNTHETIC_RAW_OUTPUT\n'; exit 0 ;;
    invalid-mapping) printf '[]\n'; exit 0 ;;
    empty) exit 0 ;;
    timeout) exec sleep 5 ;;
    overflow) head -c "$HERMES_TEST_LIMIT" /dev/zero | tr '\0' 'x'; exit 0 ;;
    overflow-whitespace)
      printf '%*s' "$HERMES_TEST_LIMIT" ''
      printf 'Config key not set: model_aliases\n' >&2
      exit 1 ;;
    esac
    printf 'Config key not set: model_aliases\n' >&2; exit 1 ;;
  custom_providers) printf 'Config key not set: custom_providers\n' >&2; exit 1 ;;
  esac ;;
esac
`
	if err := os.WriteFile(filepath.Join(dir, "hermes"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("HERMES_TEST_RECORD", record)
	t.Setenv("HOME", t.TempDir())
	t.Setenv(creds.EnvVar, "sk-test-synthetic")
	return record
}

// records is the script's log of arguments and key presence, one line per call.
func records(t *testing.T, path string) []string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
}

func TestQueryRunsHermesBinary(t *testing.T) {
	record := fakeHermes(t)
	saved := Query
	Query = QueryBinary
	t.Cleanup(func() { Query = saved })

	if _, err := Setup(harness.Input{UserHome: t.TempDir()}); err != nil {
		t.Fatalf("Setup: %v", err)
	}
	got := records(t, record)
	var calls []string
	for _, line := range got {
		if line == "key=present" {
			t.Error("the gateway key reached Hermes")
		}
		if line != "key=present" && line != "key=absent" {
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
	}
	if !slices.Equal(calls, want) {
		t.Errorf("calls = %q, want %q", calls, want)
	}
}

func TestQueryAcceptsKeyNotSetAfterStderrNotice(t *testing.T) {
	fakeHermes(t)
	t.Setenv("HERMES_TEST_MODE", "stderr-notice")
	saved := Query
	Query = QueryBinary
	t.Cleanup(func() { Query = saved })

	if _, err := Setup(harness.Input{UserHome: t.TempDir()}); err != nil {
		t.Fatalf("Setup with stderr notice: %v", err)
	}
}

func TestQueryRefusesUnsupportedVersion(t *testing.T) {
	for name, tc := range map[string]struct {
		version string
		want    string
	}{
		"older release":   {"old", "hermes 0.20.0 is not supported; install Hermes Agent 1.0.0 or newer"},
		"prerelease":      {"pre", "hermes 1.0.0-rc1 is not supported; install Hermes Agent 1.0.0 or newer"},
		"unparseable":     {"bad", "hermes --version did not report a supported Hermes Agent version"},
		"command failure": {"fail", "hermes --version failed"},
	} {
		t.Run(name, func(t *testing.T) {
			record := fakeHermes(t)
			t.Setenv("HERMES_TEST_VERSION", tc.version)
			saved := Query
			Query = QueryBinary
			t.Cleanup(func() { Query = saved })

			if _, err := Setup(harness.Input{UserHome: t.TempDir()}); err == nil ||
				!strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
			// Section queries must not run once the version check refuses the binary.
			for _, line := range records(t, record) {
				if strings.HasPrefix(line, "config get ") {
					t.Errorf("config get ran after version refusal: %q", line)
				}
			}
		})
	}
}

// Every other answer for a missing key is a failure, never an absent section.
func TestQueryRefusesAmbiguousAnswers(t *testing.T) {
	for name, tc := range map[string]struct {
		mode string
		want string
	}{
		"stderr trailing": {"stderr-trailing", "hermes config get model_aliases"},
		"wrong exit code": {"wrong-exit", "hermes config get model_aliases"},
		"wrong channel":   {"wrong-channel", "hermes config get model_aliases"},
		"wrong key":       {"wrong-key", "hermes config get model_aliases"},
		"malformed":       {"malformed", "did not print a JSON value"},
		"invalid mapping": {"invalid-mapping", "unsupported JSON array"},
		"empty output":    {"empty", "did not print a JSON value"},
	} {
		t.Run(name, func(t *testing.T) {
			record := fakeHermes(t)
			t.Setenv("HERMES_TEST_MODE", tc.mode)
			saved := Query
			Query = QueryBinary
			t.Cleanup(func() { Query = saved })
			if _, err := Setup(
				harness.Input{UserHome: t.TempDir()},
			); err == nil || !strings.Contains(err.Error(), tc.want) ||
				strings.Contains(err.Error(), "SYNTHETIC_RAW_OUTPUT") {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
			if !slices.Contains(records(t, record), "config get model_aliases --json") {
				t.Error("model_aliases was not asked")
			}
		})
	}
}

func TestQueryStopsAtDeadline(t *testing.T) {
	fakeHermes(t)
	t.Setenv("HERMES_TEST_MODE", "timeout")
	savedQuery, savedTimeout := Query, queryTimeout
	Query, queryTimeout = QueryBinary, 100*time.Millisecond
	t.Cleanup(func() { Query, queryTimeout = savedQuery, savedTimeout })
	if _, err := Setup(
		harness.Input{UserHome: t.TempDir()},
	); err == nil || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want the deadline", err)
	}
}

func TestQueryRefusesOversizedOutput(t *testing.T) {
	fakeHermes(t)
	t.Setenv("HERMES_TEST_MODE", "overflow")
	savedQuery, savedLimit := Query, maxQueryOutput
	Query, maxQueryOutput = QueryBinary, 64
	t.Cleanup(func() { Query, maxQueryOutput = savedQuery, savedLimit })
	t.Setenv("HERMES_TEST_LIMIT", strconv.Itoa(maxQueryOutput+1))
	if _, err := Setup(
		harness.Input{UserHome: t.TempDir()},
	); err == nil || !strings.Contains(err.Error(), "printed more than 64 bytes") {
		t.Fatalf("err = %v", err)
	}
}

// A runaway stdout with the not-set answer after it is an oversized answer, not a missing key.
func TestQueryReportsOversizedOutputBeforeKeyNotSet(t *testing.T) {
	fakeHermes(t)
	t.Setenv("HERMES_TEST_MODE", "overflow-whitespace")
	savedQuery, savedLimit := Query, maxQueryOutput
	// Longer than the config path the fake binary prints, so only the section answer overflows.
	Query, maxQueryOutput = QueryBinary, 1024
	t.Cleanup(func() { Query, maxQueryOutput = savedQuery, savedLimit })
	t.Setenv("HERMES_TEST_LIMIT", strconv.Itoa(maxQueryOutput+1))
	if _, err := Setup(
		harness.Input{UserHome: t.TempDir()},
	); err == nil || !strings.Contains(err.Error(), "printed more than 1024 bytes") {
		t.Fatalf("err = %v, want the oversized output", err)
	}
}

func TestSetupEndpointRefusesManagedPinMatchingUserFile(t *testing.T) {
	dir := t.TempDir()
	userPath := filepath.Join(dir, "config.yaml")
	const oldURL = "https://old.example/v1"
	const rawYAML = "providers:\n  aiven:\n    api: " + oldURL + "\n"
	if err := os.WriteFile(userPath, []byte(rawYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	managedPath := filepath.Join(dir, "managed.yaml")
	if err := os.WriteFile(managedPath, []byte(rawYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	savedManaged := managedConfigPath
	managedConfigPath = func() string { return managedPath }
	t.Cleanup(func() { managedConfigPath = savedManaged })

	savedQuery := Query
	Query = func(_ string, args ...string) ([]byte, error) {
		if len(args) == 1 && args[0] == "--version" {
			return []byte("Hermes Agent v1.0.0 (2026.9.24)\n"), nil
		}
		if len(args) == 2 && args[1] == "path" {
			return []byte(userPath + "\n"), nil
		}
		switch args[2] {
		case "providers":
			return []byte(`{"aiven":{"api":"` + oldURL + `"}}` + "\n"), nil
		case "model":
			return []byte(`""` + "\n"), nil
		default:
			return nil, KeyNotSet{Key: args[2]}
		}
	}
	t.Cleanup(func() { Query = savedQuery })

	plan, err := Setup(harness.Input{UserHome: dir, BaseURL: "https://new.example"})
	if err == nil || !strings.Contains(err.Error(), "pinned by managed settings") ||
		!strings.Contains(err.Error(), managedPath) {
		t.Fatalf("plan = %+v, err = %v, want managed pin refusal", plan, err)
	}
	if len(plan.Files) != 0 {
		t.Errorf("refused setup planned %d files", len(plan.Files))
	}
}
