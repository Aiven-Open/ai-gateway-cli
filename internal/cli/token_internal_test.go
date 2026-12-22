// Copyright (c) 2026 Aiven, Helsinki, Finland. https://aiven.io/

package cli

import (
	"bytes"
	"encoding/base64"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/aiven-open/ai-gateway-cli/internal/config"
	"github.com/aiven-open/ai-gateway-cli/internal/creds"
	"github.com/aiven-open/ai-gateway-cli/internal/idp"
)

func TestSignInCommandsExcludeAivenCredentials(t *testing.T) {
	t.Parallel()
	apiVar, keyVar := config.TokenVar, creds.EnvVar
	if runtime.GOOS == "windows" {
		apiVar, keyVar = strings.ToLower(apiVar), strings.ToLower(keyVar)
	}
	environ := []string{apiVar + "=fixture-api", keyVar + "=fixture-gateway", "HELPER_SETTING=keep"}
	env := config.Env{Environ: environ}
	az, err := profileSource(env, Deps{}, idp.Profile{
		BaseURL: "https://gateway.example", Mode: idp.ModeOIDC, Provider: idp.EntraAz,
		EntraAz: &idp.EntraAzConfig{Tenant: "example.com", Resource: "api://gateway"},
	})
	if err != nil {
		t.Fatal(err)
	}
	helper, err := profileSource(env, Deps{}, idp.Profile{
		BaseURL: "https://gateway.example", Mode: idp.ModeOIDC, Provider: idp.Exec,
		Exec: &idp.ExecConfig{Command: filepath.Join(t.TempDir(), "helper")},
	})
	if err != nil {
		t.Fatal(err)
	}
	for name, child := range map[string][]string{
		"az":      az.(idp.EntraAzSource).Environ,
		"helper":  helper.(idp.ExecSource).Environ,
		"browser": browserCommand("https://idp.example", environ).Env,
	} {
		if !slices.Contains(child, "HELPER_SETTING=keep") {
			t.Errorf("%s lost the unrelated environment setting", name)
		}
		for _, kv := range child {
			key, _, _ := strings.Cut(kv, "=")
			if strings.EqualFold(key, config.TokenVar) || strings.EqualFold(key, creds.EnvVar) {
				t.Errorf("%s received %s", name, key)
			}
		}
	}
	if got := browserCommand("https://idp.example", environ[:2]).Env; got == nil || len(got) != 0 {
		t.Error("browser must get an explicit empty environment when all entries were filtered")
	}
}

func TestProfileSourcesSpawnWithoutAivenCredentials(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("fake providers are shell scripts")
	}
	dir := t.TempDir()
	program := filepath.Join(dir, "az")
	script := `#!/bin/sh
if [ "${AIVEN_TOKEN+x}${AIVEN_AI_GATEWAY_KEY+x}" != "" ] || [ "$HELPER_SETTING" != keep ]; then
    exit 1
fi
case "$1" in
    account) printf '%s\n' '{"accessToken":"fixture-access","expires_on":2000000000}' ;;
    *) printf '%s\n' '{"access_token":"fixture-access","expires_in":3600}' ;;
esac
`
	if err := os.WriteFile(program, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	env := config.Env{Environ: []string{
		"PATH=" + strings.Join(append([]string{dir}, guiToolDirs...), string(os.PathListSeparator)),
		config.TokenVar + "=fixture-api", creds.EnvVar + "=fixture-gateway", "HELPER_SETTING=keep",
	}}
	base := idp.Profile{BaseURL: "https://gateway.example", Mode: idp.ModeOIDC}
	az, helper := base, base
	az.Provider, az.EntraAz = idp.EntraAz, &idp.EntraAzConfig{
		Tenant:   "example.com",
		Resource: "api://gateway",
	}
	helper.Provider, helper.Exec = idp.Exec, &idp.ExecConfig{Command: program}
	for _, profile := range []idp.Profile{az, helper} {
		src, err := profileSource(env, Deps{}, profile)
		if err != nil {
			t.Fatal(err)
		}
		if az, ok := src.(idp.EntraAzSource); ok && az.Program != program {
			t.Fatalf("az resolved to %q, want the test program at %q", az.Program, program)
		}
		tokens, err := src.Token(t.Context(), idp.TokenSet{})
		if err != nil || tokens.AccessToken != "fixture-access" {
			t.Errorf("%s did not receive the expected environment: %v", profile.Provider, err)
		}
	}
}

// An IDE started from the Dock runs tools with launchd's PATH, so the token command puts the Homebrew and installer
// directories first when they are missing, once each, and leaves Windows alone.
func TestToolPATHAddsMissingInstallerDirectories(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		environ, want []string
		goos          string
	}{
		{
			name:    "launchd path",
			environ: []string{"HOME=/h", "PATH=/usr/bin:/bin"},
			want:    []string{"HOME=/h", "PATH=/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin"},
			goos:    "darwin",
		},
		{
			name:    "one present",
			environ: []string{"PATH=/usr/local/bin:/usr/bin"},
			want:    []string{"PATH=/opt/homebrew/bin:/usr/local/bin:/usr/bin"},
			goos:    "darwin",
		},
		{
			name:    "both present",
			environ: []string{"PATH=/usr/bin:/opt/homebrew/bin:/usr/local/bin"},
			want:    []string{"PATH=/usr/bin:/opt/homebrew/bin:/usr/local/bin"},
			goos:    "linux",
		},
		{
			name:    "no path",
			environ: []string{"HOME=/h"},
			want:    []string{"HOME=/h", "PATH=/opt/homebrew/bin:/usr/local/bin"},
			goos:    "linux",
		},
		{
			name:    "last path wins",
			environ: []string{"PATH=/a", "PATH=/b"},
			want:    []string{"PATH=/a", "PATH=/opt/homebrew/bin:/usr/local/bin:/b"},
			goos:    "darwin",
		},
		{
			name:    "windows",
			environ: []string{`PATH=C:\Windows`},
			want:    []string{`PATH=C:\Windows`},
			goos:    "windows",
		},
	} {
		in := slices.Clone(tc.environ)
		if got := toolPATH(tc.environ, tc.goos); !slices.Equal(got, tc.want) {
			t.Errorf("%s: toolPATH = %q, want %q", tc.name, got, tc.want)
		}
		if !slices.Equal(in, tc.environ) {
			t.Errorf("%s: toolPATH changed its input to %q", tc.name, tc.environ)
		}
	}
}

// az is looked up only in absolute PATH directories, as an executable regular file, so the working directory cannot
// supply it. It changes the working directory, so it is not parallel.
func TestLookPathInFindsOnlyAbsoluteExecutables(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("az is found through PATH on Windows")
	}
	root := t.TempDir()
	plain, exe, dir := filepath.Join(
		root,
		"plain",
	), filepath.Join(
		root,
		"exe",
	), filepath.Join(
		root,
		"dir",
	)
	for _, d := range []string{plain, exe, filepath.Join(dir, "az")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(plain, "az"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(exe, "az"), []byte("x"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Chdir(root)
	for path, want := range map[string]string{
		dir + ":" + plain + ":" + exe: filepath.Join(exe, "az"),
		"exe:" + plain:                "",
		"":                            "",
	} {
		if got := lookPathIn("az", path); got != want {
			t.Errorf("lookPathIn(az, %q) = %q, want %q", path, got, want)
		}
	}
}

// No browser opens over SSH or on a Unix session without a display, so login skips opening one and suggests entra-az or exec.
func TestHeadlessSession(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		environ []string
		goos    string
		want    bool
	}{
		{[]string{"SSH_CONNECTION=10.0.0.1 22 10.0.0.2 50000"}, "darwin", true},
		{[]string{"SSH_TTY=/dev/ttys001"}, "windows", true},
		{[]string{"SSH_CONNECTION="}, "darwin", false},
		{nil, "darwin", false},
		{nil, "windows", false},
		{nil, "linux", true},
		{[]string{"DISPLAY=:0"}, "linux", false},
		{[]string{"WAYLAND_DISPLAY=wayland-0"}, "freebsd", false},
	} {
		if got := headlessSession(tc.environ, tc.goos); got != tc.want {
			t.Errorf("headlessSession(%q, %s) = %v, want %v", tc.environ, tc.goos, got, tc.want)
		}
	}
}

// Control, bidi and CSI sequences inside a secret or JWT must be stripped before redaction, so
// safe() cannot reassemble a raw credential afterwards.
func TestScrubAndShownModelStripControlCharsBeforeRedacting(t *testing.T) {
	t.Parallel()
	enc := base64.RawURLEncoding.EncodeToString
	jwtHead := enc([]byte(`{"alg":"RS256"}`))
	jwtClaims := enc([]byte(`{"sub":"alice"}`))
	jwtFull := jwtHead + "." + jwtClaims + ".signature123456"

	cases := []struct {
		name      string
		raw       string
		forbidden string
	}{
		{
			name:      "nul inside sk key",
			raw:       "bad key sk-12345\x0067890abcdef",
			forbidden: "sk-1234567890abcdef",
		},
		{
			name:      "bidi override inside sk key",
			raw:       "bad key sk-12345\u202e67890abcdef",
			forbidden: "sk-1234567890abcdef",
		},
		{
			name:      "cr inside jwt",
			raw:       "token " + jwtHead + ".\r" + jwtClaims + ".signature123456",
			forbidden: jwtFull,
		},
		{
			name:      "nul inside jwt",
			raw:       "token " + jwtHead[:3] + "\x00" + jwtHead[3:] + "." + jwtClaims + ".signature123456",
			forbidden: jwtFull,
		},
		{
			name:      "csi inside sk key",
			raw:       "bad key sk-1234\x1b[31m567890abcdef\x1b[0m",
			forbidden: "sk-1234567890abcdef",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := scrub(tc.raw); strings.Contains(got, tc.forbidden) ||
				!strings.Contains(got, "[redacted]") {
				t.Errorf("scrub(%q) = %q, must redact %q", tc.raw, got, tc.forbidden)
			}
			if got := shownModel(tc.raw); strings.Contains(got, tc.forbidden) ||
				!strings.Contains(got, "<redacted>") {
				t.Errorf("shownModel(%q) = %q, must redact %q", tc.raw, got, tc.forbidden)
			}
			var errb bytes.Buffer
			failScrubbed(Deps{Stderr: &errb}, tc.raw+"\nsecond line")
			out := errb.String()
			if strings.Contains(out, tc.forbidden) ||
				!strings.Contains(out, "[redacted]; second line") {
				t.Errorf("failScrubbed(%q) = %q", tc.raw, out)
			}
		})
	}
}
