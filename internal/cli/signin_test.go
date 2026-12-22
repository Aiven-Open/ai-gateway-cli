// Copyright (c) 2026 Aiven, Helsinki, Finland. https://aiven.io/

package cli_test

import (
	"encoding/base64"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aiven-open/ai-gateway-cli/internal/fsutil"
	"github.com/aiven-open/ai-gateway-cli/internal/gateway"
	"github.com/aiven-open/ai-gateway-cli/internal/idp"
)

// testJWT is an unsigned access token shaped as an identity provider issues one: base64url header, claims and
// signature.
func testJWT(claims string) string {
	enc := base64.RawURLEncoding.EncodeToString
	return enc(
		[]byte(`{"alg":"RS256","typ":"JWT"}`),
	) + "." + enc(
		[]byte(claims),
	) + "." + enc(
		[]byte("signature"),
	)
}

// Sign-in tokens the gateway double accepts; signInProjects is a user of several projects, so the gateway refuses
// it unless the request selects one, and Entra left its groups out as too many.
var (
	signInToken = testJWT(
		`{"iss":"https://idp.example","aud":"api://gateway","iat":1861916400,"exp":1861920000}`,
	)
	signInProjects = testJWT(
		`{"iss":"https://idp.example","aud":"api://gateway","exp":1861920000,` +
			`"_claim_names":{"groups":"src1"},"_claim_sources":{"src1":{}}}`,
	)
	signInExpiry = time.Unix(1861920000, 0)
)

const signInProject = "0f8fad5b-d9cb-469f-a165-70867728950e"

// pkceProfile is a browser sign-in profile for the session's gateway.
func (s *session) pkceProfile() idp.Profile {
	return idp.Profile{
		BaseURL: s.env.BaseURL, Mode: idp.ModeOIDC, Provider: idp.PKCE,
		OIDC: &idp.OIDCConfig{
			Issuer: "https://idp.example", ClientID: "client-id",
			Scopes: []string{"openid", "offline_access", "api://gateway/inference"},
		},
	}
}

// signedIn saves profile p as name with tok cached until exp, as login --idp would, without going through it.
func (s *session) signedIn(name string, p idp.Profile, tok string, exp time.Time) *session {
	s.t.Helper()
	ctx := s.t.Context()
	if err := idp.SaveProfile(ctx, s.fakeHome, name, p); err != nil {
		s.t.Fatal(err)
	}
	// Store refuses an expired token set, so an expired one is stored as of before it expired.
	cache := idp.Cache{UserHome: s.fakeHome, Now: func() time.Time { return exp.Add(-time.Hour) }}
	if err := cache.Store(
		ctx,
		idp.CacheKey(name, p),
		idp.TokenSet{AccessToken: tok, ExpiresAt: exp},
	); err != nil {
		s.t.Fatal(err)
	}
	return s
}

// cachedTokens is the token cache file of profile name, p.
func (s *session) cachedTokens(name string, p idp.Profile) string {
	return filepath.Join(
		s.fakeHome,
		filepath.FromSlash(idp.TokensDir),
		idp.CacheKey(name, p).String()+".json",
	)
}

// helperScript writes an executable token helper that runs body and returns its absolute path.
func helperScript(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "token-helper")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body+"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

func execProfile(baseURL, command string) idp.Profile {
	return idp.Profile{
		BaseURL: baseURL, Mode: idp.ModeOIDC, Provider: idp.Exec, Exec: &idp.ExecConfig{Command: command},
	}
}

// Tools read the token command's whole stdout as the token, so it is exactly the token and a newline. The command
// closes the stdin a tool gives it, so nothing it starts can wait on it.
func TestTokenPrintsOnlyTheTokenAndANewline(t *testing.T) {
	t.Parallel()
	s := newSession(t, newGatewayDouble(t))
	s.signedIn("work", s.pkceProfile(), signInToken, signInExpiry)
	stdin, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = w.Close(); _ = stdin.Close() })
	s.deps.Stdin = stdin
	for _, args := range [][]string{{"token", "--profile", "work"}, {"token", "--profile=work"}} {
		r := s.run(args...)
		if r.code != 0 || r.stdout != signInToken+"\n" || r.stderr != "" {
			t.Fatalf("%q: exit %d, stdout %q, stderr %q", args, r.code, r.stdout, r.stderr)
		}
	}
	if _, err := stdin.Read(make([]byte, 1)); !errors.Is(err, os.ErrClosed) {
		t.Errorf("stdin read after token: %v, want it closed", err)
	}
}

// A failed token command writes nothing on stdout, so a tool cannot send an error as a token, and its stderr never
// repeats a token, from the arguments or from a provider.
func TestTokenFailureLeavesStdoutEmptyAndHidesTokens(t *testing.T) {
	t.Parallel()
	s := newSession(t, newGatewayDouble(t))
	s.signedIn("expired", s.pkceProfile(), signInToken, fixedNow.Add(-time.Minute))
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"token"}, "token: --profile <name> is required"},
		{[]string{"token", "--profile"}, "token: --profile needs a value"},
		{[]string{"token", "--profile="}, "token: --profile needs a value"},
		{[]string{"token", signInToken}, "token: unexpected argument. Run: aiven-ai-gateway --help"},
		{[]string{"token", "--profile", signInToken}, "a profile name holds only"},
		{[]string{"token", "--profile=" + signInToken}, "a profile name holds only"},
		{[]string{"token", "--profile", "missing"}, `no sign-in profile "missing"`},
		{[]string{"token", "--profile", "expired"}, "Run: aiven-ai-gateway login --idp --profile expired"},
		{[]string{"token", "--profile", "expired", "--gateway", signInToken}, "--gateway needs an HTTPS gateway origin"},
		{[]string{"token", "--profile", "expired", "--gateway=http://gateway.example"}, "--gateway needs an HTTPS"},
		{[]string{"token", "--profile", "expired", "--gateway"}, "token: --gateway needs a value"},
		{[]string{"token", "--profile", "expired", "--refresh=" + signInToken}, "token: unexpected argument"},
		{
			[]string{"token", "--profile", "expired", "--gateway", "https://other.example"},
			"not the gateway this tool was set up for",
		},
	} {
		r := s.run(tc.args...)
		if r.code != 1 || r.stdout != "" || !strings.Contains(r.stderr, tc.want) ||
			strings.Contains(r.stderr, signInToken) {
			t.Errorf(
				"%q: exit %d, stdout %q, stderr %q; want %q",
				tc.args,
				r.code,
				r.stdout,
				r.stderr,
				tc.want,
			)
		}
	}
}

// A token helper's own output is the token on success; a helper that fails, or prints no token, prints none, even
// when its stderr held one.
func TestTokenRunsTheExecHelperAndHidesWhatItLeaks(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("token helpers here are shell scripts")
	}
	t.Parallel()
	s := newSession(t, newGatewayDouble(t))
	for name, body := range map[string]string{
		"leaks":  "echo 'refused: " + signInToken + "' >&2; exit 1",
		"prints": "echo 'not a token'",
		"good":   "echo '" + signInToken + "'",
	} {
		if err := idp.SaveProfile(
			t.Context(), s.fakeHome, name, execProfile(s.env.BaseURL, helperScript(t, body)),
		); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"leaks", "prints"} {
		r := s.run("token", "--profile", name)
		if r.code != 1 || r.stdout != "" || r.stderr == "" || strings.Contains(r.stderr, signInToken) {
			t.Errorf("%s: exit %d, stdout %q, stderr %q", name, r.code, r.stdout, r.stderr)
		}
	}
	r := s.run("token", "--profile", "good")
	if r.code != 0 || r.stdout != signInToken+"\n" || r.stderr != "" {
		t.Errorf("good: exit %d, stdout %q, stderr %q", r.code, r.stdout, r.stderr)
	}
}

// A tool's token command names the gateway it was set up for, in any spelling config.Load normalises, and gets the
// token only while the profile signs in to that gateway; a profile name reused for another gateway gets none.
func TestTokenPrintsOnlyForTheGatewayTheToolWasSetUpFor(t *testing.T) {
	t.Parallel()
	s := newSession(t, newGatewayDouble(t))
	s.signedIn("work", s.pkceProfile(), signInToken, signInExpiry)
	for _, gateway := range []string{s.env.BaseURL, strings.ToUpper(s.env.BaseURL) + "/"} {
		r := s.run("token", "--profile", "work", "--gateway", gateway)
		if r.code != 0 || r.stdout != signInToken+"\n" {
			t.Errorf("--gateway %s: exit %d, stdout %q, stderr %q", gateway, r.code, r.stdout, r.stderr)
		}
	}
	other := s.pkceProfile()
	other.BaseURL = "https://other.example"
	s.signedIn("work", other, signInProjects, signInExpiry)
	r := s.run("token", "--gateway="+s.env.BaseURL, "--profile", "work")
	if r.code != 1 || r.stdout != "" ||
		!strings.Contains(r.stderr, `"work" signs in to https://other.example`) ||
		strings.Contains(r.stderr, signInProjects) {
		t.Errorf("reused profile: exit %d, stdout %q, stderr %q", r.code, r.stdout, r.stderr)
	}
}

// Tools reuse a printed token for idp.MinHelperTTL, so a token the provider issues with that or less left is refused
// rather than printed.
func TestTokenRefusesATokenThatExpiresWhileToolsReuseIt(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("token helpers here are shell scripts")
	}
	t.Parallel()
	s := newSession(t, newGatewayDouble(t))
	short := testJWT(fmt.Sprintf(`{"exp":%d}`, fixedNow.Add(120*time.Second).Unix()))
	source := helperScript(t, "echo '"+short+"'")
	if err := idp.SaveProfile(
		t.Context(),
		s.fakeHome,
		"work",
		execProfile(s.env.BaseURL, source),
	); err != nil {
		t.Fatal(err)
	}
	r := s.run("token", "--profile", "work")
	if r.code != 1 || r.stdout != "" || !strings.Contains(r.stderr, "expires too soon") ||
		strings.Contains(r.stderr, short) {
		t.Errorf("exit %d, stdout %q, stderr %q", r.code, r.stdout, r.stderr)
	}
}

// --refresh gets a new token past a fresh cached one, which the gateway refused; without it the cached one is
// printed again.
func TestTokenRefreshReplacesAFreshCachedToken(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("token helpers here are shell scripts")
	}
	t.Parallel()
	s := newSession(t, newGatewayDouble(t))
	var tokens []string
	for n := range 2 {
		tokens = append(
			tokens,
			testJWT(fmt.Sprintf(`{"exp":%d,"n":%d}`, fixedNow.Add(time.Hour).Unix(), n)),
		)
	}
	list := filepath.Join(t.TempDir(), "tokens")
	if err := os.WriteFile(list, []byte(strings.Join(tokens, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Each run prints the next line of the list.
	source := helperScript(
		t,
		`n=$(cat "$0.n" 2>/dev/null || echo 0); n=$((n + 1)); echo "$n" > "$0.n"; `+
			`sed -n "${n}p" '`+list+`'`,
	)
	if err := idp.SaveProfile(
		t.Context(),
		s.fakeHome,
		"work",
		execProfile(s.env.BaseURL, source),
	); err != nil {
		t.Fatal(err)
	}
	for i, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"token", "--profile", "work"}, tokens[0]},
		{[]string{"token", "--profile", "work"}, tokens[0]},
		{[]string{"token", "--profile", "work", "--refresh"}, tokens[1]},
		{[]string{"token", "--profile", "work"}, tokens[1]},
	} {
		if r := s.run(tc.args...); r.code != 0 || r.stdout != tc.want+"\n" {
			t.Errorf("run %d %q: exit %d, stderr %q; want token %d", i, tc.args, r.code, r.stderr, i)
		}
	}
}

// login --idp checks the token lists models, for the project given, before it saves the profile and token; signing
// in again needs only --idp --profile, and token then serves the cached token.
func TestLoginIdPChecksTheTokenThenSavesTheProfile(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("token helpers here are shell scripts")
	}
	t.Parallel()
	g := newGatewayDouble(t)
	s := newSession(t, g).loggedIn(keyValid)
	helper := helperScript(t, "echo '"+signInProjects+"'")
	ctx := t.Context()
	if err := idp.SaveProfile(
		ctx,
		s.fakeHome,
		"work",
		execProfile(s.env.BaseURL, helper),
	); err != nil {
		t.Fatal(err)
	}
	// Without a project the gateway refuses a user of several projects, and nothing is saved.
	r := s.run("login", "--idp", "--profile", "work")
	if r.code != 1 || r.stdout != "" || !strings.Contains(r.stderr, "403") ||
		!strings.Contains(
			r.stderr,
			"--project <project-uuid>",
		) || strings.Contains(r.stderr, signInProjects) {
		t.Fatalf("no project: exit %d, stdout %q, stderr %q", r.code, r.stdout, r.stderr)
	}
	if p, _ := idp.LoadProfile(s.fakeHome, "work"); p.ProjectID != "" {
		t.Fatalf("a refused login saved project %q", p.ProjectID)
	}
	r = s.run("login", "--idp", "--profile", "work", "--project", signInProject)
	if r.code != 0 || !strings.Contains(r.stdout, "claude-sonnet") ||
		!strings.Contains(r.stderr, "setup <harness> --idp --profile work") ||
		strings.Contains(r.stdout+r.stderr, signInProjects) {
		t.Fatalf("exit %d, stdout %q, stderr %q", r.code, r.stdout, r.stderr)
	}
	journal := g.journal()
	if last := journal[len(journal)-1]; last.Header.Get(gateway.ProjectHeader) != signInProject {
		t.Errorf(
			"models request selected %q, want %q",
			last.Header.Get(gateway.ProjectHeader),
			signInProject,
		)
	}
	p, err := idp.LoadProfile(s.fakeHome, "work")
	if err != nil || p.ProjectID != signInProject || p.Exec == nil || p.Exec.Command != helper {
		t.Fatalf("saved profile %+v, %v", p, err)
	}
	if got := readOrEmpty(t, s.keyPath()); got != keyValid+"\n" {
		t.Errorf("the key file holds %q after login --idp, want it unchanged", got)
	}
	// The cached token is served without running the helper again.
	if err := os.WriteFile(helper, []byte("#!/bin/sh\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if r := s.run("token", "--profile", "work"); r.code != 0 || r.stdout != signInProjects+"\n" {
		t.Fatalf("token after login: exit %d, stdout %q, stderr %q", r.code, r.stdout, r.stderr)
	}
}

// Malformed login flags are refused before any file, network or browser use, without repeating a value.
func TestLoginIdPRefusesMalformedFlags(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"--sso"}, "login: company sign-in is --idp; --sso is Aiven Console sign-in"},
		{[]string{"--profile", "work"}, "login: --profile and the other sign-in flags need --idp"},
		{[]string{"--idp"}, "login --idp: --profile <name> is required"},
		{[]string{"--idp", "--profile", "../work"}, "login --idp: a profile name holds only"},
		{[]string{"--idp", "--profile"}, "login: --profile needs a value"},
		{[]string{"--idp", "--profile", "--issuer"}, "login: --profile needs a value"},
		{[]string{"--idp", "--profile", "w", "--project", "sk-pasted-secret"}, "--project must be a project UUID"},
		{[]string{"--idp", "--profile", "w", "--organization", "a b"}, "--organization must be an organization id"},
		{[]string{"--idp", "--profile", "w", "--organization", "org-1"}, "--organization must be an organization id"},
		{[]string{"--idp", "--profile", "w", "--organization", "tenant123"}, "--organization must be an organization id"},
		{[]string{"--idp", "--profile", "w", "--provider", "saml"}, "--provider is oidc-pkce, entra-az or exec"},
		{[]string{"--idp", "--profile", "w", "--redirect-host", "evil.example"}, "--redirect-host is 127.0.0.1 or localhost"},
		{[]string{"--idp", "--profile", "w", "sk-pasted-secret"}, "login: unexpected argument. Run: aiven-ai-gateway --help"},
	} {
		s := newSession(t, newGatewayDouble(t))
		r := s.run(append([]string{"login"}, tc.args...)...)
		if r.code != 1 || r.stdout != "" || !strings.Contains(r.stderr, tc.want) ||
			strings.Contains(r.stderr, "sk-pasted-secret") || strings.Contains(r.stderr, "evil.example") {
			t.Errorf(
				"%q: exit %d, stdout %q, stderr %q; want %q",
				tc.args,
				r.code,
				r.stdout,
				r.stderr,
				tc.want,
			)
		}
		if files := s.homeFiles(); len(files) != 0 {
			t.Errorf("%q wrote %q", tc.args, files)
		}
	}
}

// A provider's settings must be complete before any sign-in starts.
func TestLoginIdPNeedsTheProvidersSettings(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"--issuer", "https://idp.example"}, "oidc-pkce needs --issuer, --client-id and --scope"},
		{[]string{"--provider", "entra-az", "--client-id", "x"}, "do not apply to entra-az"},
		{[]string{"--provider", "entra-az", "--issuer", "https://login.microsoftonline.com/t/v2.0"}, "entra-az needs --issuer"},
		{[]string{"--provider", "exec"}, "an exec profile runs a local command"},
	} {
		s := newSession(t, newGatewayDouble(t))
		r := s.run(append([]string{"login", "--idp", "--profile", "work"}, tc.args...)...)
		if r.code != 1 || !strings.Contains(r.stderr, tc.want) || len(s.homeFiles()) != 0 {
			t.Errorf("%q: exit %d, stderr %q; want %q", tc.args, r.code, r.stderr, tc.want)
		}
	}
}

func TestBareLogoutListsProfilesAndKeepsTheirTokens(t *testing.T) {
	t.Parallel()
	s := newSession(t, newGatewayDouble(t)).loggedIn(keyValid)
	p := s.pkceProfile()
	s.signedIn("work", p, signInToken, signInExpiry).
		signedIn("personal", p, signInToken, signInExpiry)
	r := s.run("logout")
	if r.code != 0 || r.stdout != "" ||
		!strings.Contains(r.stderr, "Sign-in profiles: personal, work.") ||
		!strings.Contains(r.stderr, "aiven-ai-gateway logout --profile <name>") {
		t.Fatalf("exit %d, stdout %q, stderr %q", r.code, r.stdout, r.stderr)
	}
	if _, err := os.Stat(s.keyPath()); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("key file after logout: %v, want it removed", err)
	}
	for _, name := range []string{"personal", "work"} {
		if _, err := idp.LoadProfile(s.fakeHome, name); err != nil {
			t.Errorf("profile %q after logout: %v", name, err)
		}
		if _, err := os.Stat(s.cachedTokens(name, p)); err != nil {
			t.Errorf("cached tokens for %q after logout: %v", name, err)
		}
	}
}

func TestBareLogoutRemovesKeyWithEmptyOrCorruptProfilesFile(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, contents string
		wantWarning    bool
	}{
		{name: "no profiles", contents: `{"version":1,"profiles":{}}`},
		{name: "invalid JSON", contents: `{"version":`, wantWarning: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := newSession(t, newGatewayDouble(t)).loggedIn(keyValid)
			file := filepath.Join(s.fakeHome, filepath.FromSlash(idp.ProfilesFile))
			if err := fsutil.WriteAtomic(file, []byte(tc.contents), 0o600); err != nil {
				t.Fatal(err)
			}
			r := s.run("logout")
			if r.code != 0 || !strings.Contains(r.stderr, "Local key removed.") ||
				strings.Contains(r.stderr, "Could not read sign-in profiles") != tc.wantWarning ||
				strings.Contains(r.stderr, "Sign-in profiles:") {
				t.Fatalf("exit %d, stderr %q", r.code, r.stderr)
			}
			if _, err := os.Stat(s.keyPath()); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("key file after logout: %v, want it removed", err)
			}
			if got := readOrEmpty(t, file); got != tc.contents {
				t.Errorf("profiles file after logout = %q, want %q", got, tc.contents)
			}
		})
	}
}

// logout --profile removes that profile and its tokens only: other profiles, their tokens and key files stay.
func TestLogoutProfileRemovesOnlyThatProfileAndItsTokens(t *testing.T) {
	t.Parallel()
	s := newSession(t, newGatewayDouble(t)).loggedIn(keyValid)
	work, other := s.pkceProfile(), s.pkceProfile()
	other.OIDC.ClientID = "other-client"
	s.signedIn("work", work, signInToken, signInExpiry).
		signedIn("other", other, signInToken, signInExpiry)
	r := s.run("logout", "--profile", "work")
	if r.code != 0 ||
		!strings.Contains(r.stderr, `Sign-in profile "work" and its cached tokens removed`) {
		t.Fatalf("exit %d, stderr %q", r.code, r.stderr)
	}
	if _, err := idp.LoadProfile(s.fakeHome, "work"); !errors.Is(err, idp.ErrNoProfile) {
		t.Errorf("work after logout: %v, want ErrNoProfile", err)
	}
	if _, err := os.Stat(s.cachedTokens("work", work)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("work's tokens after logout: %v, want them removed", err)
	}
	if _, err := idp.LoadProfile(s.fakeHome, "other"); err != nil {
		t.Errorf("other after logout: %v", err)
	}
	if _, err := os.Stat(s.cachedTokens("other", other)); err != nil {
		t.Errorf("other's tokens after logout: %v", err)
	}
	if got := readOrEmpty(t, s.keyPath()); got != keyValid+"\n" {
		t.Errorf("key file after logout --profile: %q", got)
	}
	r = s.run("logout", "--profile", "work")
	if r.code != 1 || !strings.Contains(r.stderr, `no sign-in profile "work"; nothing was removed`) {
		t.Errorf("second logout: exit %d, stderr %q", r.code, r.stderr)
	}
}

// doctor shows the claims the gateway checks, flags Entra group overage, and lists models with the profile's project,
// without printing the token.
func TestDoctorChecksClaimsAndModelAccessForTheProject(t *testing.T) {
	t.Parallel()
	g := newGatewayDouble(t)
	s := newSession(t, g)
	withProject := s.pkceProfile()
	withProject.ProjectID = signInProject
	s.signedIn("work", withProject, signInProjects, signInExpiry)
	s.signedIn("noproject", s.pkceProfile(), signInProjects, signInExpiry)
	wantExe, err := filepath.Abs("/usr/bin/aiven-ai-gateway")
	if err != nil {
		t.Fatal(err)
	}
	r := s.run("doctor", "--profile", "work")
	for _, want := range []string{
		"iss: https://idp.example", "aud: api://gateway",
		"project: " + signInProject + ", sent as X-Aiven-Project",
		"group overage", "more than the 5m0s refresh margin", "GET /v1/models: 1 models",
		"tools run " + wantExe,
	} {
		if !strings.Contains(r.stdout, want) {
			t.Errorf("doctor stdout lacks %q:\n%s", want, r.stdout)
		}
	}
	if r.code != 0 || strings.Contains(r.stdout+r.stderr, signInProjects) {
		t.Fatalf("exit %d, stdout %q, stderr %q", r.code, r.stdout, r.stderr)
	}
	journal := g.journal()
	if last := journal[len(journal)-1]; last.Header.Get(gateway.ProjectHeader) != signInProject {
		t.Errorf("doctor selected %q, want %q", last.Header.Get(gateway.ProjectHeader), signInProject)
	}
	r = s.run("doctor", "--profile", "noproject")
	if r.code != 1 || !strings.Contains(r.stdout, "GET /v1/models: 403") ||
		!strings.Contains(r.stdout, "login --idp --project <uuid>") {
		t.Errorf("no project: exit %d, stdout %q, stderr %q", r.code, r.stdout, r.stderr)
	}
	r = s.run("doctor")
	if r.code != 0 || !strings.Contains(r.stdout, "noproject: oidc-pkce for "+s.env.BaseURL) ||
		!strings.Contains(r.stdout, "work: oidc-pkce for "+s.env.BaseURL) {
		t.Errorf("overview: exit %d, stdout %q, stderr %q", r.code, r.stdout, r.stderr)
	}
}

// An expired token fails doctor, which names the next step.
func TestDoctorFailsAnExpiredSignIn(t *testing.T) {
	t.Parallel()
	s := newSession(t, newGatewayDouble(t))
	s.signedIn("work", s.pkceProfile(), signInToken, fixedNow.Add(-time.Minute))
	r := s.run("doctor", "--profile", "work")
	if r.code != 1 || !strings.Contains(r.stdout, "login --idp --profile work") ||
		strings.Contains(r.stdout+r.stderr, signInToken) {
		t.Errorf("exit %d, stdout %q, stderr %q", r.code, r.stdout, r.stderr)
	}
}

// A key setup is not a sign-in setup: launch --profile refuses each tool's key wiring before anything runs, rather than
// start it with the saved key.
func TestLaunchWithAProfileRefusesKeyWiring(t *testing.T) {
	t.Parallel()
	for _, tool := range []string{"claude", "codex", "pi", "omp"} {
		s := newSession(t, newGatewayDouble(t)).loggedIn(keyValid).configured(tool)
		s.signedIn("work", s.pkceProfile(), signInToken, signInExpiry)
		r := s.run("launch", "--profile", "work", tool)
		if r.code != 1 || len(s.runner.calls) != 0 ||
			!strings.Contains(r.stderr, "--idp --profile work") {
			t.Errorf("%s: exit %d, calls %d, stderr %q", tool, r.code, len(s.runner.calls), r.stderr)
		}
	}
}

// GitHub Copilot CLI and OpenCode have no sign-in adapter: launch --profile refuses them before
// asking the gateway for anything, whether or not key setup exists, and never recommends running
// setup <tool> --idp.
func TestLaunchWithAProfileRefusesAHarnessWithoutSignIn(t *testing.T) {
	t.Parallel()
	for _, tool := range []string{"copilot", "opencode"} {
		for _, configured := range []bool{false, true} {
			g := newGatewayDouble(t)
			s := newSession(t, g)
			if configured {
				s = s.loggedIn(keyValid).configured(tool)
			}
			s.signedIn("work", s.pkceProfile(), signInToken, signInExpiry)
			before := len(g.journal())
			r := s.run("launch", "--profile", "work", tool)
			if r.code != 1 || len(s.runner.calls) != 0 ||
				!strings.Contains(r.stderr, tool+" cannot use a sign-in profile yet") ||
				strings.Contains(r.stderr, "setup "+tool+" --idp") ||
				len(g.journal()) != before {
				t.Errorf("%s (configured=%t): exit %d, calls %d, gateway %d, stderr %q",
					tool, configured, r.code, len(s.runner.calls), len(g.journal())-before, r.stderr)
			}
		}
	}
}

func TestLaunchWithAProfileRefusesMalformedFlags(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"launch", "--profile"}, "--profile needs a value"},
		{[]string{"launch", "--profile", "../x", "codex"}, "a profile name holds only"},
		{[]string{"launch", "--profile", "missing", "codex"}, `no sign-in profile "missing"`},
	} {
		s := newSession(t, newGatewayDouble(t)).loggedIn(keyValid).configured("codex")
		if r := s.run(tc.args...); r.code != 1 || !strings.Contains(r.stderr, tc.want) ||
			len(s.runner.calls) != 0 {
			t.Errorf("%q: exit %d, stderr %q; want %q", tc.args, r.code, r.stderr, tc.want)
		}
	}
}

// setup --idp refuses a harness that cannot use a sign-in profile, writes nothing, and never recommends retrying
// the refused setup <tool> --idp command.
func TestSetupWithAProfileRefusesAHarnessWithoutSignIn(t *testing.T) {
	t.Parallel()
	for _, tool := range []string{"copilot", "opencode"} {
		g := newGatewayDouble(t)
		s := newSession(t, g)
		s.signedIn("work", s.pkceProfile(), signInToken, signInExpiry)
		before := s.homeFiles()
		r := s.run("setup", tool, "--idp", "--profile", "work", "--yes")
		if r.code == 0 || !strings.Contains(r.stderr, "cannot use a sign-in profile yet") ||
			strings.Contains(r.stderr, "setup "+tool+" --idp") ||
			strings.Contains(r.stderr, "Needs attention") ||
			len(g.journal()) != 0 {
			t.Errorf("%s: exit %d, gateway %d, stderr %q", tool, r.code, len(g.journal()), r.stderr)
		}
		if after := s.homeFiles(); !slices.Equal(before, after) {
			t.Errorf("%s: files %q, want %q", tool, after, before)
		}
	}
}

func TestSetupWithAProfileRefusesMalformedFlags(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"codex", "--profile", "work"}, "--idp"},
		{[]string{"codex", "--project", signInProject}, "--idp"},
		{[]string{"codex", "--idp"}, "--profile <name> is required"},
		{[]string{"codex", "--idp", "--profile", "work", "--key-stdin"}, "--key-stdin"},
		{[]string{"codex", "--idp", "--profile", "work", "--project", "sk-pasted-secret"}, "UUID"},
		{[]string{"codex", "--idp", "--profile", "../work"}, "a profile name holds only"},
	} {
		s := newSession(t, newGatewayDouble(t))
		r := s.run(append([]string{"setup"}, tc.args...)...)
		if r.code != 1 || !strings.Contains(r.stderr, tc.want) ||
			strings.Contains(r.stderr, "sk-pasted-secret") ||
			len(s.homeFiles()) != 0 {
			t.Errorf("%q: exit %d, stderr %q; want %q", tc.args, r.code, r.stderr, tc.want)
		}
	}
}

// The gateway accepts only JWTs, whose claims are a JSON object: a cached bearer value that is not one is replaced by
// the provider's token, and a provider's compact value with other claims never reaches stdout.
func TestTokenServesOnlyJWTsWithObjectClaims(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("the token helper is a POSIX shell script")
	}
	s := newSession(t, newGatewayDouble(t))
	s.signedIn("work", execProfile(s.env.BaseURL, helperScript(t, "echo '"+signInToken+"'")),
		"fixture-opaque-bearer", signInExpiry)
	if r := s.run("token", "--profile", "work"); r.code != 0 || r.stdout != signInToken+"\n" {
		t.Errorf("fresh opaque cache entry: exit %d, stdout %q, stderr %q", r.code, r.stdout, r.stderr)
	}
	for _, claims := range []string{`[]`, `"subject"`} {
		s := newSession(t, newGatewayDouble(t))
		helper := helperScript(t, `echo '{"access_token":"`+testJWT(claims)+`","expires_in":3600}'`)
		if err := idp.SaveProfile(
			t.Context(),
			s.fakeHome,
			"work",
			execProfile(s.env.BaseURL, helper),
		); err != nil {
			t.Fatal(err)
		}
		if r := s.run("token", "--profile", "work"); r.code == 0 || r.stdout != "" {
			t.Errorf(
				"claims %s: exit %d, stdout %d bytes; want a failure and no stdout",
				claims,
				r.code,
				len(r.stdout),
			)
		}
	}
}

// The command printed for a harness that is not installed repeats the sign-in selection when the
// harness supports sign-in, and omits --idp when it does not.
func TestMissingHarnessHintKeepsTheSignInSelection(t *testing.T) {
	t.Parallel()
	const want = "install it, then run aiven-ai-gateway setup codex --idp --profile work --project " + signInProject
	for _, args := range [][]string{
		{"setup", "codex", "--idp", "--profile", "work", "--project", signInProject},
		{"launch", "--profile", "work", "--project", signInProject, "codex"},
	} {
		s := newSession(t, newGatewayDouble(t))
		s.signedIn("work", s.pkceProfile(), signInToken, signInExpiry)
		s.runner.missing = []string{"codex"}
		r := s.run(args...)
		if r.code != 1 || !strings.Contains(r.stderr, want) {
			t.Errorf("%s: exit %d, stderr %q; want %q", args[0], r.code, r.stderr, want)
		}
		if strings.Contains(r.stderr, "then run aiven-ai-gateway setup codex\n") {
			t.Errorf("%s: a hint drops the selection: %q", args[0], r.stderr)
		}
	}
	for _, tool := range []string{"copilot", "opencode"} {
		for _, args := range [][]string{
			{"setup", tool, "--idp", "--profile", "work", "--project", signInProject},
			{"launch", "--profile", "work", "--project", signInProject, tool},
		} {
			s := newSession(t, newGatewayDouble(t))
			s.signedIn("work", s.pkceProfile(), signInToken, signInExpiry)
			s.runner.missing = []string{tool}
			r := s.run(args...)
			if r.code != 1 || strings.Contains(r.stderr, "setup "+tool+" --idp") {
				t.Errorf("%s %s: exit %d, stderr %q; must not advertise unavailable --idp setup",
					args[0], tool, r.code, r.stderr)
			}
		}
	}
	s := newSession(t, newGatewayDouble(t))
	s.runner.missing = []string{"codex"}
	if r := s.run(
		"launch",
		"codex",
	); !strings.Contains(
		r.stderr,
		"then run aiven-ai-gateway setup codex\n",
	) {
		t.Errorf("key launch: stderr %q, want the plain setup command", r.stderr)
	}
}

func TestDoctorSummaryAndUserClaim(t *testing.T) {
	t.Parallel()
	g := newGatewayDouble(t)
	s := newSession(t, g)
	prof := s.pkceProfile()
	prof.ProjectID = signInProject
	s.signedIn("work", prof, signInProjects, signInExpiry)

	dr := s.run("doctor", "--profile", "work")
	if dr.code != 0 {
		t.Fatalf("doctor: exit %d, stdout:\n%s", dr.code, dr.stdout)
	}
	for _, want := range []string{"Summary", "all checks passed"} {
		if !strings.Contains(dr.stdout, want) {
			t.Errorf("doctor stdout lacks %q:\n%s", want, dr.stdout)
		}
	}

	namedTok := testJWT(fmt.Sprintf(
		`{"iss":"https://idp.example","aud":"api://gateway","preferred_username":"alice@contoso.com","roles":["ai-users"],"exp":%d}`,
		signInExpiry.Unix(),
	))
	s.signedIn("named", prof, namedTok, signInExpiry)
	nd := s.run("doctor", "--profile", "named")
	if !strings.Contains(nd.stdout, "user: alice@contoso.com") ||
		!strings.Contains(nd.stdout, "roles: ai-users") {
		t.Errorf("doctor stdout lacks preferred_username or roles line:\n%s", nd.stdout)
	}
}

// Signed in as: in login --idp and user/roles claims in doctor must show identity and roles while
// normalizing and redacting credential-shaped or control/bidi-split claim values before clipping.
func TestSignInIdentityAndDoctorMaskCredentialShapedClaims(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("token helpers here are shell scripts")
	}
	t.Parallel()
	const (
		splitKey   = `sk-1234\u0000567890abcdef`
		plainKey   = "sk-1234" + "567890abcdef"
		splitAVNS  = `AVNS_\u202esecretvalue12345`
		plainAVNS  = "AVNS" + "_secretvalue12345"
		nonEyJHead = "eyAiYWxnIjoiUlMyNTYifQ"
		nonEyJJWS  = nonEyJHead + ".eyJzdWIiOiJ4In0.sig123456"
	)

	t.Run("plain identity and roles", func(t *testing.T) {
		t.Parallel()
		tok := testJWT(fmt.Sprintf(
			`{"iss":"https://idp.example","aud":"api://gateway",`+
				`"preferred_username":"alice@contoso.com","roles":["dev","admin"],"exp":%d}`,
			signInExpiry.Unix(),
		))
		gw := newCatalogMockGateway(t, catalogGatewayOpts{entries: []string{
			`{"id":"claude-sonnet-5-5","type":"chat","owned_by":"Anthropic"}`,
		}})
		s := newCatalogSession(t, gw)
		helper := helperScript(t, "echo '"+tok+"'")
		if err := idp.SaveProfile(
			t.Context(),
			s.fakeHome,
			"work",
			execProfile(s.env.BaseURL, helper),
		); err != nil {
			t.Fatal(err)
		}
		r := s.run("login", "--idp", "--profile", "work")
		if r.code != 0 {
			t.Fatalf("login --idp: exit %d, stderr:\n%s", r.code, r.stderr)
		}
		if !strings.Contains(r.stderr, "Signed in as: alice@contoso.com (roles: dev, admin)") {
			t.Errorf("login stderr lacks Signed in as line:\n%s", r.stderr)
		}
	})

	t.Run("credential-shaped and split claims are scrubbed before clipping", func(t *testing.T) {
		t.Parallel()
		pad := strings.Repeat("a", 190)
		tok := testJWT(fmt.Sprintf(
			`{"iss":"https://idp.example","aud":"api://gateway",`+
				`"preferred_username":"alice %s %s %s",`+
				`"roles":["reader","%s","%s\r%s"],`+
				`"exp":%d}`,
			splitKey, pad, nonEyJJWS,
			splitAVNS, nonEyJHead, ".eyJzdWIiOiJ4In0.sig123456",
			signInExpiry.Unix(),
		))
		gw := newCatalogMockGateway(t, catalogGatewayOpts{entries: []string{
			`{"id":"claude-sonnet-5-5","type":"chat","owned_by":"Anthropic"}`,
		}})
		s := newCatalogSession(t, gw)
		helper := helperScript(t, "echo '"+tok+"'")
		if err := idp.SaveProfile(
			t.Context(),
			s.fakeHome,
			"work",
			execProfile(s.env.BaseURL, helper),
		); err != nil {
			t.Fatal(err)
		}
		lr := s.run("login", "--idp", "--profile", "work")
		if lr.code != 0 {
			t.Fatalf("login --idp: exit %d, stderr:\n%s", lr.code, lr.stderr)
		}
		dr := s.run("doctor", "--profile", "work")
		if dr.code != 0 {
			t.Fatalf("doctor: exit %d, stdout:\n%s", dr.code, dr.stdout)
		}
		for label, text := range map[string]string{
			"login stderr":  lr.stderr,
			"login stdout":  lr.stdout,
			"doctor stdout": dr.stdout,
			"doctor stderr": dr.stderr,
		} {
			for _, secret := range []string{plainKey, plainAVNS, nonEyJJWS, nonEyJHead} {
				if strings.Contains(text, secret) {
					t.Errorf("%s leaked %q:\n%s", label, secret, text)
				}
			}
		}
		if !strings.Contains(lr.stderr, "Signed in as: alice [redacted]") ||
			!strings.Contains(lr.stderr, "(roles: reader, [redacted], [redacted])") {
			t.Errorf("login stderr did not render scrubbed Signed in as line:\n%s", lr.stderr)
		}
		if !strings.Contains(dr.stdout, "user: alice [redacted]") ||
			!strings.Contains(dr.stdout, "roles: reader, [redacted], [redacted]") {
			t.Errorf("doctor stdout did not render scrubbed user/roles lines:\n%s", dr.stdout)
		}
	})
}

// login --idp accepts a nonempty catalogue containing only non-chat models (printing them all and
// saving the profile), and on a mixed catalogue without a saved static key never directs the user
// to `models`.
func TestLoginIdPNonChatOnlyAndMixedCatalogues(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("token helpers here are shell scripts")
	}
	t.Parallel()

	t.Run("non-chat-only catalogue succeeds and prints all models", func(t *testing.T) {
		t.Parallel()
		gw := newCatalogMockGateway(t, catalogGatewayOpts{entries: []string{
			nonChatEntry("a-vectorizer", "embedding"),
			nonChatEntry("b-sorter", "rerank"),
		}})
		s := newCatalogSession(t, gw)
		helper := helperScript(t, "echo '"+signInToken+"'")
		if err := idp.SaveProfile(
			t.Context(),
			s.fakeHome,
			"work",
			execProfile(s.env.BaseURL, helper),
		); err != nil {
			t.Fatal(err)
		}
		r := s.run("login", "--idp", "--profile", "work")
		if r.code != 0 {
			t.Fatalf("login --idp non-chat-only exit = %d, stderr:\n%s", r.code, r.stderr)
		}
		for _, want := range []string{"a-vectorizer", "b-sorter"} {
			if !strings.Contains(r.stdout, want) {
				t.Errorf("stdout lacks %q:\n%s", want, r.stdout)
			}
		}
		if strings.Contains(r.stdout, "omitted") {
			t.Errorf("non-chat-only fallback should not print omitted note:\n%s", r.stdout)
		}
		if _, err := os.Stat(s.keyPath()); !os.IsNotExist(err) {
			t.Errorf("key file stat = %v, want no static key created", err)
		}
	})

	t.Run(
		"mixed catalogue without saved key omits non-chat without suggesting models",
		func(t *testing.T) {
			t.Parallel()
			gw := newCatalogMockGateway(t, catalogGatewayOpts{entries: []string{
				`{"id":"claude-sonnet-5-5","type":"chat","owned_by":"Anthropic"}`,
				nonChatEntry("a-vectorizer", "embedding"),
				nonChatEntry("b-sorter", "rerank"),
			}})
			s := newCatalogSession(t, gw)
			helper := helperScript(t, "echo '"+signInToken+"'")
			if err := idp.SaveProfile(
				t.Context(),
				s.fakeHome,
				"work",
				execProfile(s.env.BaseURL, helper),
			); err != nil {
				t.Fatal(err)
			}
			r := s.run("login", "--idp", "--profile", "work")
			if r.code != 0 {
				t.Fatalf("login --idp mixed exit = %d, stderr:\n%s", r.code, r.stderr)
			}
			if !strings.Contains(r.stdout, "claude-sonnet-5-5") ||
				strings.Contains(r.stdout, "a-vectorizer") {
				t.Errorf("mixed stdout should show chat model and omit embedding:\n%s", r.stdout)
			}
			if !strings.Contains(
				r.stdout,
				"(+ 2 non-chat models omitted; coding harnesses use chat models only)",
			) {
				t.Errorf("mixed stdout lacks accurate SSO omitted note:\n%s", r.stdout)
			}
			if strings.Contains(r.stdout, "run `") || strings.Contains(r.stdout, "aiven-ai-gateway models") {
				t.Errorf("mixed SSO stdout must not point to static-key models command:\n%s", r.stdout)
			}
		},
	)
}

// --refresh --refused-digest coalesces onto an already-refreshed token and validates its argument
// without echoing it.
func TestTokenRefreshRefusedDigestCoalescesAndValidates(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("token helpers here are shell scripts")
	}
	t.Parallel()
	tokens := []string{
		testJWT(fmt.Sprintf(`{"exp":%d,"n":10}`, signInExpiry.Unix())),
		testJWT(fmt.Sprintf(`{"exp":%d,"n":20}`, signInExpiry.Unix())),
	}
	s := newSession(t, newGatewayDouble(t))
	countFile := filepath.Join(t.TempDir(), "n")
	helper := helperScript(t, fmt.Sprintf(`
n=$(cat %q 2>/dev/null || echo 0)
n=$((n + 1))
echo "$n" > %q
if [ "$n" -eq 1 ]; then echo %q; else echo %q; fi
`, countFile, countFile, tokens[0], tokens[1]))
	if err := idp.SaveProfile(
		t.Context(),
		s.fakeHome,
		"work",
		execProfile(s.env.BaseURL, helper),
	); err != nil {
		t.Fatal(err)
	}
	if r := s.run("token", "--profile", "work"); r.code != 0 || r.stdout != tokens[0]+"\n" {
		t.Fatalf("initial token: exit %d, stdout %q, stderr %q", r.code, r.stdout, r.stderr)
	}
	d0 := idp.TokenDigest(tokens[0])
	if r := s.run("token", "--profile", "work", "--refresh", "--refused-digest", d0); r.code != 0 ||
		r.stdout != tokens[1]+"\n" {
		t.Fatalf("first refresh: exit %d, stdout %q, stderr %q", r.code, r.stdout, r.stderr)
	}
	// A delayed caller with the same refused digest gets the already-refreshed token without running helper again.
	if r := s.run("token", "--profile", "work", "--refresh", "--refused-digest", d0); r.code != 0 ||
		r.stdout != tokens[1]+"\n" {
		t.Fatalf("coalesced refresh: exit %d, stdout %q, stderr %q", r.code, r.stdout, r.stderr)
	}
	if got := strings.TrimSpace(readOrEmpty(t, countFile)); got != "2" {
		t.Errorf("helper invocations = %q, want 2 (1 initial + 1 refresh)", got)
	}
	// Invalid digest or missing --refresh is refused without repeating the argument.
	if r := s.run("token", "--profile", "work", "--refused-digest", d0); r.code != 1 ||
		!strings.Contains(r.stderr, "--refused-digest requires --refresh") {
		t.Errorf("without --refresh: exit %d, stderr %q", r.code, r.stderr)
	}
	if r := s.run(
		"token",
		"--profile",
		"work",
		"--refresh",
		"--refused-digest",
		signInToken,
	); r.code != 1 ||
		!strings.Contains(r.stderr, "--refused-digest must be a 64-character lowercase hex SHA-256") ||
		strings.Contains(r.stderr, signInToken) {
		t.Errorf("bad digest: exit %d, stderr %q", r.code, r.stderr)
	}
}

// doctor --profile enforces idp.MinHelperTTL against the cache's effective ExpiresAt consistently with token:
// when an exec helper returns expires_in: 120 with a 1-hour JWT exp, both doctor and token fail with expires too soon.
func TestDoctorRefusesShortLivedExecHelperToken(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("token helpers here are shell scripts")
	}
	t.Parallel()
	s := newSession(t, newGatewayDouble(t))
	s.deps.Now = time.Now
	longExpJWT := testJWT(
		fmt.Sprintf(`{"sub":"short-exec","exp":%d}`, time.Now().Add(time.Hour).Unix()),
	)
	helper := helperScript(
		t,
		fmt.Sprintf(`echo '{"access_token":%q,"expires_in":120}'`, longExpJWT),
	)
	if err := idp.SaveProfile(
		t.Context(),
		s.fakeHome,
		"work",
		execProfile(s.env.BaseURL, helper),
	); err != nil {
		t.Fatal(err)
	}
	dr := s.run("doctor", "--profile", "work")
	if dr.code != 1 || !strings.Contains(dr.stdout, "expires too soon") ||
		strings.Contains(dr.stdout, "more than the 5m0s refresh margin") ||
		strings.Contains(dr.stdout, "all checks passed") ||
		strings.Contains(dr.stdout+dr.stderr, longExpJWT) {
		t.Errorf("doctor: exit %d, stdout:\n%s\nstderr:\n%s", dr.code, dr.stdout, dr.stderr)
	}
	tr := s.run("token", "--profile", "work", "--gateway", s.env.BaseURL)
	if tr.code != 1 || tr.stdout != "" || !strings.Contains(tr.stderr, "expires too soon") {
		t.Errorf("token: exit %d, stdout %q, stderr %q", tr.code, tr.stdout, tr.stderr)
	}
}

// P21: setup --idp writes only after approval. Declining writes nothing, not even preferences; approving writes the
// harness files with the project selected and never a key file.
func TestSetupWithAProfileWritesNothingUntilApproved(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		answer  string
		written bool
		want    string
	}{
		{name: "declined", answer: "n", want: "Codex       declined; no files written\n"},
		{name: "approved", answer: "", written: true, want: "Codex       configured\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			g := newGatewayDouble(t)
			s := newSession(t, g)
			p := s.pkceProfile()
			p.ProjectID = signInProject
			s.signedIn("work", p, signInProjects, signInExpiry)
			s.deps.Prompter = &answerPrompter{answer: tc.answer}
			before := s.homeSnapshot()
			r := s.run("setup", "codex", "--idp", "--profile", "work")
			if r.code != 0 || !strings.Contains(r.stderr, tc.want) ||
				!strings.Contains(r.stderr, "sign-in profile work; no key file is read or written") ||
				strings.Contains(r.stdout+r.stderr, signInProjects) {
				t.Fatalf("exit %d, stdout %q, stderr %q", r.code, r.stdout, r.stderr)
			}
			after := s.homeSnapshot()
			if !tc.written {
				if len(after) != len(before) {
					t.Fatalf("declined setup changed files: before %d, after %d", len(before), len(after))
				}
				for path, data := range before {
					if after[path] != data {
						t.Errorf("declined setup changed %s", path)
					}
				}
			} else if _, err := os.Stat(filepath.Join(s.fakeHome, ".codex/aiven.config.toml")); err != nil {
				t.Errorf("approved setup did not write the codex profile: %v", err)
			}
			if _, err := os.Stat(s.keyPath()); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("setup --idp touched a key file: %v", err)
			}
			for _, req := range g.journal() {
				if req.Header.Get(gateway.ProjectHeader) != signInProject {
					t.Errorf("%s %s selected %q, want %q",
						req.Method, req.URL.Path, req.Header.Get(gateway.ProjectHeader), signInProject)
				}
			}
		})
	}
}

func TestIdPSetupBannerAndLaunchShorthand(t *testing.T) {
	t.Parallel()
	g := newGatewayDouble(t)
	s := newSession(t, g)
	prof := s.pkceProfile()
	prof.ProjectID = signInProject
	s.signedIn("work", prof, signInProjects, signInExpiry)

	r := s.run("setup", "codex", "--idp", "--profile", "work", "--yes")
	if r.code != 0 {
		t.Fatalf("setup --idp: exit %d, stderr:\n%s", r.code, r.stderr)
	}
	if !strings.Contains(r.stderr, "using your corporate sign-in") ||
		strings.Contains(r.stderr, "Checks your key") {
		t.Errorf("setup --idp printed wrong intro banner:\n%s", r.stderr)
	}
	if strings.Contains(r.stderr, "Basic protocol checks") {
		t.Errorf("setup --idp repeated passing protocol checks:\n%s", r.stderr)
	}

	lr := s.run("--profile", "work", "codex", "exec", "hi")
	if lr.code != 0 {
		t.Fatalf("--profile shorthand launch: exit %d, stderr:\n%s", lr.code, lr.stderr)
	}
}

func TestDoctorWarnsOnPiSavedCredentialConflict(t *testing.T) {
	t.Parallel()
	s := newSession(t, newGatewayDouble(t))
	prof := s.pkceProfile()
	prof.ProjectID = signInProject
	s.signedIn("work", prof, signInProjects, signInExpiry)
	writeFile(
		t,
		filepath.Join(s.fakeHome, ".pi", "agent", "auth.json"),
		`{"aiven":{"type":"api_key","key":"sk-saved-conflict"}}`,
	)
	dr := s.run("doctor", "--profile", "work")
	if dr.code != 0 {
		t.Fatalf("doctor: exit %d, stdout:\n%s\nstderr:\n%s", dr.code, dr.stdout, dr.stderr)
	}
	for _, want := range []string{"Pi", "WARN", "auth.json holds a credential saved for aiven", "/logout"} {
		if !strings.Contains(dr.stdout, want) {
			t.Errorf("doctor stdout missing %q:\n%s", want, dr.stdout)
		}
	}
	if strings.Contains(dr.stdout, "sk-saved-conflict") {
		t.Errorf("doctor leaked saved key:\n%s", dr.stdout)
	}
}

// setup and launch enforce idp.MinHelperTTL consistently with token: a local exec helper whose
// token expires in 120 s is refused by setup (writing nothing), launch (dispatching nothing), and
// token (printing zero stdout bytes).
func TestSignInSetupAndLaunchRejectUnusableHelperLifetime(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a POSIX token helper")
	}
	t.Parallel()
	s := newSession(t, newGatewayDouble(t))
	s.deps.Now = time.Now
	shortTok := testJWT(`{"sub":"short-lived"}`)
	command := helperScript(t, fmt.Sprintf(`echo '{"access_token":%q,"expires_in":120}'`, shortTok))
	if err := idp.SaveProfile(
		t.Context(),
		s.fakeHome,
		"work",
		execProfile(s.env.BaseURL, command),
	); err != nil {
		t.Fatal(err)
	}
	before := s.homeSnapshot()
	setup := s.run("setup", "codex", "--idp", "--profile", "work", "--yes")
	if setup.code != 1 || !strings.Contains(setup.stderr, "expires too soon") {
		t.Errorf("setup: exit %d, stderr %q; want exit 1 with expires too soon", setup.code, setup.stderr)
	}
	if after := s.homeSnapshot(); !maps.Equal(before, after) {
		t.Errorf("refused setup modified files")
	}
	token := s.run("token", "--profile", "work", "--gateway", s.env.BaseURL)
	if token.code != 1 || token.stdout != "" || !strings.Contains(token.stderr, "expires too soon") {
		t.Errorf("token: exit %d, stdout %q, stderr %q; want exit 1, empty stdout, expires too soon",
			token.code, token.stdout, token.stderr)
	}
	// Even with a valid sign-in Codex config already on disk, launch refuses the short-lived token.
	validHelper := helperScript(
		t,
		fmt.Sprintf(`echo '{"access_token":%q,"expires_in":3600}'`, signInToken),
	)
	if err := idp.SaveProfile(
		t.Context(),
		s.fakeHome,
		"work",
		execProfile(s.env.BaseURL, validHelper),
	); err != nil {
		t.Fatal(err)
	}
	if r := s.run("setup", "codex", "--idp", "--profile", "work", "--yes"); r.code != 0 {
		t.Fatalf("seed valid codex sign-in setup: exit %d, stderr %q", r.code, r.stderr)
	}
	if err := idp.SaveProfile(
		t.Context(),
		s.fakeHome,
		"work",
		execProfile(s.env.BaseURL, command),
	); err != nil {
		t.Fatal(err)
	}
	launch := s.run("launch", "--profile", "work", "codex", "exec", "fixture")
	if launch.code != 1 || len(s.runner.calls) != 0 ||
		!strings.Contains(launch.stderr, "expires too soon") {
		t.Errorf("launch: exit %d, calls %d, stderr %q; want exit 1, 0 calls, expires too soon",
			launch.code, len(s.runner.calls), launch.stderr)
	}
}

// setup --idp rejects a saved PKCE profile whose cached access token has 120 s left without
// spending its rotating refresh grant, calling the gateway, or writing any files.
func TestSetupRejectsShortLivedPKCEWithoutSpendingGrant(t *testing.T) {
	t.Parallel()
	g := newGatewayDouble(t)
	s := newSession(t, g)
	now := signInExpiry.Add(-120 * time.Second)
	s.deps.Now = func() time.Time { return now }
	prof := s.pkceProfile()
	if err := idp.SaveProfile(t.Context(), s.fakeHome, "work", prof); err != nil {
		t.Fatal(err)
	}
	cache := idp.Cache{UserHome: s.fakeHome, Now: s.deps.Now}
	if err := cache.Store(t.Context(), idp.CacheKey("work", prof), idp.TokenSet{
		AccessToken: signInToken, ExpiresAt: signInExpiry, RefreshToken: "fixture-grant",
	}); err != nil {
		t.Fatal(err)
	}
	spent := rotatingIdP(s, "fixture-grant")
	before := s.homeSnapshot()
	r := s.run("setup", "codex", "--idp", "--profile", "work", "--yes")
	if r.code != 1 || !strings.Contains(r.stderr, "expires too soon") ||
		!maps.Equal(before, s.homeSnapshot()) || len(g.journal()) != 0 || len(*spent) != 0 {
		t.Errorf(
			"setup: exit %d, changed=%t, gateway=%d, spent=%q, stderr=%q",
			r.code, !maps.Equal(before, s.homeSnapshot()), len(g.journal()), *spent, r.stderr,
		)
	}
}
