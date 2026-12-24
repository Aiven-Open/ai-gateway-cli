// Copyright (c) 2026 Aiven, Helsinki, Finland. https://aiven.io/

package cli_test

import (
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/aiven-open/ai-gateway-cli/internal/idp"
)

// homeSnapshot reads every file under the session's home and project, the key file included.
func (s *session) homeSnapshot() map[string]string {
	s.t.Helper()
	files := map[string]string{}
	for _, root := range []string{s.fakeHome, s.env.WorkDir} {
		_ = filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
			if err == nil && !d.IsDir() {
				data, _ := os.ReadFile(p)
				files[p] = string(data)
			}
			return nil
		})
	}
	return files
}

// cacheState is how a P21 case starts: no token cache at all, a cached token within the refresh margin, which setup
// must refresh to check models, or a fresh one.
type cacheState string

const (
	cacheCold       cacheState = "cold"
	cacheNearExpiry cacheState = "near expiry"
	cacheFresh      cacheState = "fresh"
)

// signInSetup is a session whose exec profile "work" prints signInToken, with its token cache in state.
func signInSetup(t *testing.T, state cacheState) (*session, idp.Profile) {
	t.Helper()
	s := newSession(t, newGatewayDouble(t))
	p := execProfile(s.env.BaseURL, helperScript(t, "echo '"+signInToken+"'"))
	switch state {
	case cacheCold:
		if err := idp.SaveProfile(t.Context(), s.fakeHome, "work", p); err != nil {
			t.Fatal(err)
		}
	case cacheNearExpiry:
		exp := fixedNow.Add(2 * time.Minute)
		s.signedIn("work", p, testJWT(`{"exp":`+strconv.FormatInt(exp.Unix(), 10)+`}`), exp)
	case cacheFresh:
		s.signedIn("work", p, signInToken, signInExpiry)
	}
	return s, p
}

// P21 holds for the token cache too: a setup --idp that is cancelled or declined creates, rewrites and locks nothing
// under the home, whether the sign-in check had to fetch a token or could use the cached one.
func TestAbortedSetupWithAProfileLeavesTheTokenCacheAlone(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("the token helper is a POSIX shell script")
	}
	for _, state := range []cacheState{cacheCold, cacheNearExpiry, cacheFresh} {
		t.Run(string(state)+", cancelled harness selection", func(t *testing.T) {
			t.Parallel()
			s, _ := signInSetup(t, state)
			s.runner.missing = []string{"pi", "opencode", "claude", "omp"}
			s.deps.Prompter = &scriptedPrompter{}
			before := s.homeSnapshot()
			r := s.run("setup", "--idp", "--profile", "work", "--plain")
			if r.code != 1 || !strings.Contains(r.stderr, "Setup cancelled; nothing was changed.") {
				t.Fatalf("exit %d, stderr %q", r.code, r.stderr)
			}
			assertUnchanged(t, s, state, before)
		})
		t.Run(string(state)+", declined preview", func(t *testing.T) {
			t.Parallel()
			s, _ := signInSetup(t, state)
			s.deps.Prompter = &answerPrompter{answer: "n"}
			before := s.homeSnapshot()
			r := s.run("setup", "codex", "--idp", "--profile", "work")
			if r.code != 0 || !strings.Contains(r.stderr, "declined; no files written") {
				t.Fatalf("exit %d, stderr %q", r.code, r.stderr)
			}
			assertUnchanged(t, s, state, before)
		})
	}
}

func assertUnchanged(t *testing.T, s *session, state cacheState, before map[string]string) {
	t.Helper()
	if after := s.homeSnapshot(); !maps.Equal(before, after) {
		t.Errorf(
			"aborted setup changed files: before %q, after %q",
			slices.Sorted(maps.Keys(before)),
			slices.Sorted(maps.Keys(after)),
		)
	}
	dir := filepath.Join(s.fakeHome, filepath.FromSlash(idp.TokensDir))
	if _, err := os.Stat(dir); state == cacheCold && !errors.Is(err, os.ErrNotExist) {
		t.Errorf("aborted setup created %s (stat error: %v)", dir, err)
	}
}

// rotatingIdP makes the session's identity provider issue a new refresh grant on each refresh and refuse a spent one,
// as a provider with refresh token rotation does, and returns the grants the token endpoint was sent.
func rotatingIdP(s *session, grant string) *[]string {
	var spent []string
	gateway := s.deps.HTTP.Transport
	client := *s.deps.HTTP
	client.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host != "idp.example" {
			return gateway.RoundTrip(r)
		}
		status, text := http.StatusOK, ""
		switch r.URL.Path {
		case "/.well-known/openid-configuration":
			text = `{"issuer":"https://idp.example","authorization_endpoint":"https://idp.example/authorize",` +
				`"token_endpoint":"https://idp.example/token"}`
		case "/token":
			if err := r.ParseForm(); err != nil {
				return nil, err
			}
			spent = append(spent, r.Form.Get("refresh_token"))
			if r.Form.Get("refresh_token") != grant {
				status, text = http.StatusBadRequest, `{"error":"invalid_grant"}`
				break
			}
			grant += "-rotated"
			text = fmt.Sprintf(
				`{"access_token":%q,"token_type":"Bearer","expires_in":3600,"refresh_token":%q}`,
				signInToken, grant,
			)
		default:
			return nil, fmt.Errorf("unexpected identity provider path %q", r.URL.Path)
		}
		return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(text))}, nil
	})
	s.deps.HTTP = &client
	return &spent
}

// A rotating oidc-pkce refresh grant is spent only by a run that can keep its replacement, so setup does not refresh
// before approval: a near-expiry token still meeting idp.MinHelperTTL checks with that token, a shorter-lived token is
// refused with expires too soon, and an expired token asks for login first — all without spending the grant or writing
// files, so the sign-in still refreshes afterwards.
func TestSetupBeforeApprovalSpendsNoRotatingRefreshGrant(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		expires time.Time
		code    int
		stderr  string
	}{
		"within refresh margin": {fixedNow.Add(270 * time.Second), 0, "declined; no files written"},
		"below helper minimum":  {fixedNow.Add(2 * time.Minute), 1, "expires too soon"},
		"expired": {
			fixedNow.Add(-time.Minute), 1,
			"setup does not refresh a sign-in before you approve a change. " +
				"Run: aiven-ai-gateway login --idp --profile work first",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newSession(t, newGatewayDouble(t))
			s.deps.Prompter = &answerPrompter{answer: "n"}
			p := s.pkceProfile()
			if err := idp.SaveProfile(t.Context(), s.fakeHome, "work", p); err != nil {
				t.Fatal(err)
			}
			cache := idp.Cache{
				UserHome: s.fakeHome,
				Now:      func() time.Time { return tc.expires.Add(-time.Hour) },
			}
			if err := cache.Store(t.Context(), idp.CacheKey("work", p), idp.TokenSet{
				AccessToken: signInToken, ExpiresAt: tc.expires, RefreshToken: "grant-original",
			}); err != nil {
				t.Fatal(err)
			}
			spent := rotatingIdP(s, "grant-original")
			before := s.homeSnapshot()
			r := s.run("setup", "codex", "--idp", "--profile", "work")
			if r.code != tc.code || !strings.Contains(r.stderr, tc.stderr) {
				t.Fatalf("exit %d, stderr %q", r.code, r.stderr)
			}
			if len(*spent) != 0 {
				t.Errorf("setup sent refresh grants %q before approval", *spent)
			}
			assertUnchanged(t, s, cacheFresh, before)
			token := s.run("token", "--profile", "work")
			if token.code != 0 || token.stdout != signInToken+"\n" ||
				!slices.Equal(*spent, []string{"grant-original"}) {
				t.Errorf("token after setup: exit %d, stderr %q, grants %q; want the original grant refreshed",
					token.code, token.stderr, *spent)
			}
		})
	}
}

// A setup naming a profile that does not exist fails before any prompt and creates nothing, not even ~/.config.
func TestSetupWithAnUnknownProfileCreatesNothing(t *testing.T) {
	t.Parallel()
	s := newSession(t, newGatewayDouble(t))
	r := s.run("setup", "codex", "--idp", "--profile", "work")
	if r.code != 1 || !strings.Contains(r.stderr, `no sign-in profile "work"`) {
		t.Fatalf("exit %d, stderr %q", r.code, r.stderr)
	}
	if entries, err := os.ReadDir(s.fakeHome); err != nil || len(entries) != 0 {
		t.Errorf("home after the refused setup: %v, %v; want it empty", entries, err)
	}
}

// Once a change is approved, setup caches the token its sign-in check fetched, so the tool's first token request
// needs no refresh; a fresh cached token stays as it was.
func TestApprovedSetupWithAProfileCachesTheTokenItFetched(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("the token helper is a POSIX shell script")
	}
	for _, state := range []cacheState{cacheCold, cacheNearExpiry, cacheFresh} {
		t.Run(string(state), func(t *testing.T) {
			t.Parallel()
			s, p := signInSetup(t, state)
			s.deps.Prompter = &answerPrompter{answer: ""}
			r := s.run("setup", "codex", "--idp", "--profile", "work")
			if r.code != 0 || !strings.Contains(r.stderr, "Codex       configured") ||
				strings.Contains(r.stderr, "caching the sign-in token failed") {
				t.Fatalf("exit %d, stderr %q", r.code, r.stderr)
			}
			data, err := os.ReadFile(s.cachedTokens("work", p))
			if err != nil || !strings.Contains(string(data), signInToken) {
				t.Errorf("token cache after approval: %q, %v; want it to hold the helper's token", data, err)
			}
		})
	}
}
