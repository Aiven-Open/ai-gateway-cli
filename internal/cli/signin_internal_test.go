// Copyright (c) 2026 Aiven, Helsinki, Finland. https://aiven.io/

package cli

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/aiven-open/ai-gateway-cli/internal/aivenapi"
	"github.com/aiven-open/ai-gateway-cli/internal/config"
	"github.com/aiven-open/ai-gateway-cli/internal/gateway"
	"github.com/aiven-open/ai-gateway-cli/internal/harness"
	"github.com/aiven-open/ai-gateway-cli/internal/idp"
)

// sourceFunc adapts a function to idp.Source.
type sourceFunc func(context.Context, idp.TokenSet) (idp.TokenSet, error)

func (f sourceFunc) Token(ctx context.Context, prev idp.TokenSet) (idp.TokenSet, error) {
	return f(ctx, prev)
}

var _ idp.Source = sourceFunc(nil)

// raceProfile saves an exec profile "work" under a new home and returns what a token request for it needs.
func raceProfile(t *testing.T) (config.Env, Deps, idp.Key, string) {
	t.Helper()
	home := t.TempDir()
	p := idp.Profile{
		BaseURL: "https://gateway.example", Mode: idp.ModeOIDC, Provider: idp.Exec,
		Exec: &idp.ExecConfig{Command: filepath.Join(home, "helper")},
	}
	if err := idp.SaveProfile(t.Context(), home, "work", p); err != nil {
		t.Fatal(err)
	}
	key := idp.CacheKey("work", p)
	tokens := filepath.Join(home, filepath.FromSlash(idp.TokensDir), key.String()+".json")
	return config.Env{UserHome: home}, Deps{Stderr: io.Discard, Now: time.Now}, key, tokens
}

func refreshedToken(context.Context, idp.TokenSet) (idp.TokenSet, error) {
	return idp.TokenSet{
		AccessToken: "header.payload.signature",
		ExpiresAt:   time.Now().Add(time.Hour),
	}, nil
}

// A token request that loaded the profile before logout --profile removed it cannot leave a token behind, whether
// logout finished before the request took the cache lock or ran while the request held it.
func TestTokenRequestRacingLogoutLeavesNoToken(t *testing.T) {
	t.Parallel()
	t.Run("logout finishes before the refresh", func(t *testing.T) {
		t.Parallel()
		env, deps, key, tokens := raceProfile(t)
		// The token command has loaded the profile, then logout runs to the end.
		if code := logoutProfile(t.Context(), "work", env, deps); code != 0 {
			t.Fatalf("logout exit %d", code)
		}
		_, err := profileCache(env, deps, "work", key).Token(t.Context(), key, sourceFunc(refreshedToken))
		if !errors.Is(err, idp.ErrNotCurrent) {
			t.Errorf("token after logout: %v, want ErrNotCurrent", err)
		}
		if _, err := os.Stat(tokens); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("token file after logout: %v, want none", err)
		}
	})
	t.Run("logout runs during the refresh", func(t *testing.T) {
		t.Parallel()
		env, deps, key, tokens := raceProfile(t)
		entered, release := make(chan struct{}), make(chan struct{})
		src := sourceFunc(func(ctx context.Context, prev idp.TokenSet) (idp.TokenSet, error) {
			close(entered)
			<-release
			return refreshedToken(ctx, prev)
		})
		tokenErr := make(chan error, 1)
		go func() {
			_, err := profileCache(env, deps, "work", key).Token(t.Context(), key, src)
			tokenErr <- err
		}()
		<-entered
		removed := make(chan struct{})
		logoutCode := make(chan int, 1)
		go func() {
			logoutCode <- logoutProfileAfterRemove(t.Context(), "work", env, deps, func() {
				close(removed)
			})
		}()
		// The profile goes first; the cache deletion then waits for the lock the refresh holds.
		<-removed
		select {
		case code := <-logoutCode:
			t.Fatalf("logout returned %d while the refresh held the cache lock", code)
		default:
		}
		close(release)
		if err := <-tokenErr; !errors.Is(err, idp.ErrNotCurrent) {
			t.Errorf("token during logout: %v, want ErrNotCurrent", err)
		}
		if code := <-logoutCode; code != 0 {
			t.Errorf("logout exit %d", code)
		}
		if _, err := os.Stat(tokens); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("token file after logout: %v, want none", err)
		}
	})
}

// Group overage needs a group-specific marker; _claim_sources alone may describe another distributed claim, which
// _claim_names, when present, names.
func TestOverageNeedsAGroupMarker(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		claims map[string]any
		want   bool
	}{
		"groups among _claim_names": {map[string]any{"_claim_names": map[string]any{"groups": "src1"}}, true},
		"hasgroups":                 {map[string]any{"hasgroups": true}, true},
		"_claim_sources without groups": {
			map[string]any{"_claim_sources": map[string]any{"src1": map[string]any{}}}, true,
		},
		"_claim_sources beside groups": {
			map[string]any{"_claim_sources": map[string]any{}, "groups": []any{"g1"}}, false,
		},
		"other distributed claim": {
			map[string]any{"_claim_names": map[string]any{"roles": "src1"}, "groups": []any{}}, false,
		},
		"only roles distributed, no groups claim": {
			map[string]any{
				"_claim_names":   map[string]any{"roles": "src1"},
				"_claim_sources": map[string]any{"src1": map[string]any{}},
			}, false,
		},
		"hasgroups beside another distributed claim": {
			map[string]any{"_claim_names": map[string]any{"roles": "src1"}, "hasgroups": true}, true,
		},
		"hasgroups false": {map[string]any{"hasgroups": false}, false},
		"groups listed":   {map[string]any{"groups": []any{"g1"}}, false},
	} {
		if got := overage(tc.claims); got != tc.want {
			t.Errorf("%s: overage = %v, want %v", name, got, tc.want)
		}
	}
}

// Expiry is judged on the exact time left, so a token with under a second left is not reported as expired, while the
// display still rounds to whole seconds.
func TestDoctorJudgesExpiryBeforeRounding(t *testing.T) {
	t.Parallel()
	now := time.Unix(1_800_000_000, 0)
	enc := base64.RawURLEncoding.EncodeToString
	tok := enc([]byte(`{"alg":"none"}`)) + "." + enc([]byte(`{"exp":1800000000}`)) + ".sig"
	for name, tc := range map[string]struct {
		now  time.Time
		want string
	}{
		"half a second left": {now.Add(-500 * time.Millisecond), "the token has 0s left"},
		"expired":            {now.Add(time.Second), "the token expired 1s ago"},
	} {
		var out bytes.Buffer
		r := &checkReport{u: newUI(&out, false, nil, true)}
		r.claims(tok, tc.now)
		if !strings.Contains(out.String(), tc.want) {
			t.Errorf("%s: doctor printed %q, want %q", name, out.String(), tc.want)
		}
	}
}

// Windows reads skip the permission check, so doctor does not claim the ACL was verified there.
func TestDoctorDoesNotClaimAnUncheckedACL(t *testing.T) {
	t.Parallel()
	got := privateText()
	if runtime.GOOS == "windows" && !strings.Contains(got, "not verified") ||
		strings.Contains(got, "limited by its ACL") {
		t.Errorf("privateText() = %q", got)
	}
}

// A float JSON exp claim (such as 1861920000.0) is accepted by doctor just as idp.Cache accepts it.
func TestDoctorAcceptsFloatExpClaims(t *testing.T) {
	t.Parallel()
	now := time.Unix(1_861_910_000, 0)
	enc := base64.RawURLEncoding.EncodeToString
	tok := enc(
		[]byte(`{"alg":"none"}`),
	) + "." + enc(
		[]byte(`{"exp":1861920000.0,"iat":1861900000.5}`),
	) + ".sig"
	var out bytes.Buffer
	r := &checkReport{u: newUI(&out, false, nil, true)}
	r.claims(tok, now)
	if !strings.Contains(out.String(), "expires: 2029-01-01T00:00:00Z") ||
		strings.Contains(out.String(), "no exp claim") {
		t.Errorf("doctor float exp output:\n%s", out.String())
	}
}

// Bare setup must not pre-select candidates that already failed preflight (such as copilot under --idp).
func TestPickToolsBeat1DoesNotPreselectPreflightErrors(t *testing.T) {
	t.Parallel()
	sel := &scriptedSelector{answers: []selectAnswer{{picked: []int{0}}}}
	var out bytes.Buffer
	p := presenter{ui: newUI(&out, false, nil, true), inline: sel}
	candidates := []*setupTarget{
		{out: &targetOutcome{tool: "codex"}, badge: "not configured"},
		{
			out:          &targetOutcome{tool: "copilot"},
			badge:        "! config error",
			preflightErr: errors.New("no sign-in"),
		},
	}
	picked, err := pickToolsBeat1(Deps{}, p, candidates, nil, nil)
	if err != nil {
		t.Fatalf("pickToolsBeat1: %v", err)
	}
	if len(picked) != 1 || picked[0] != "codex" {
		t.Fatalf("picked = %v, want [codex]", picked)
	}
	if len(sel.asked) != 1 || len(sel.asked[0].options) != 2 {
		t.Fatalf("asked = %+v", sel.asked)
	}
	if !sel.asked[0].options[0].picked {
		t.Errorf("healthy candidate should be pre-selected")
	}
	if sel.asked[0].options[1].picked {
		t.Errorf("preflight-failed candidate must not be pre-selected")
	}
}

// failSignInGateway distinguishes a project with only non-chat models from one with no models.
func TestFailSignInGatewayNamesMissingChatModels(t *testing.T) {
	t.Parallel()
	var errb bytes.Buffer
	code := failSignInGateway(Deps{Stderr: &errb}, "", "", errNoChatModels)
	if code != 1 ||
		!strings.Contains(errb.String(), "the sign-in grants no chat models in this project") ||
		strings.Contains(errb.String(), "the sign-in grants no models") {
		t.Errorf("failSignInGateway(errNoChatModels) = %d, stderr %q", code, errb.String())
	}
}

// doctor classifies 403 provider_credential_disabled before generic sign-in project guidance,
// uses the invoked binary name and profile org, and emits a hint parseProviderCredentials accepts.
func TestDoctorClassifiesPausedProviderCredentialBeforeGeneric403(t *testing.T) {
	t.Parallel()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"error":{"code":"provider_credential_disabled",` +
			`"message":"Provider API key for OpenAI is paused."}}`))
	}))
	t.Cleanup(srv.Close)

	for _, tc := range []struct {
		name    string
		org     string
		wantOrg string
		wantArg string
	}{
		{"profile with org", "org7a8b9c", "org7a8b9c", "--org org7a8b9c --provider <provider>"},
		{"profile without org", "", "org1a2b3c", "--org <organization-id> --provider <provider>"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var out bytes.Buffer
			r := &checkReport{u: newUI(&out, false, nil, true)}
			gw := gateway.Client{HTTP: srv.Client(), BaseURL: srv.URL}
			r.models(t.Context(), gw, "tok", true, "my-aig", tc.org)
			got := out.String()
			if !r.failed {
				t.Fatalf("expected failed report; out:\n%s", got)
			}
			wantCmd := "my-aig provider-credentials resume " + tc.wantArg
			if !strings.Contains(got, "Resume it in Aiven Console or run: "+wantCmd) {
				t.Fatalf("doctor output lacks full resume hint %q:\n%s", wantCmd, got)
			}
			if strings.Contains(got, "several projects") || strings.Contains(got, "mapped to your sign-in") {
				t.Errorf("doctor emitted generic 403 project guidance for paused credential:\n%s", got)
			}
			_, after, ok := strings.Cut(
				got,
				"Resume it in Aiven Console or run: my-aig provider-credentials ",
			)
			if !ok {
				t.Fatalf("could not extract hint command from:\n%s", got)
			}
			fields := strings.Fields(strings.TrimSpace(after))
			for i, f := range fields {
				switch f {
				case "<organization-id>":
					fields[i] = "org1a2b3c"
				case "<provider>":
					fields[i] = "openai"
				}
			}
			parsed, err := parseProviderCredentials(fields, "my-aig")
			if err != nil {
				t.Fatalf("parseProviderCredentials(%q) failed: %v", fields, err)
			}
			if parsed.sub != "resume" || parsed.org != tc.wantOrg || parsed.provider != aivenapi.OpenAI {
				t.Errorf("parsed = %+v, want resume org=%q provider=openai", parsed, tc.wantOrg)
			}
		})
	}
}

// A logout that removed a profile and then resumes after a concurrent same-name login saved fresh
// tokens must not erase the new login's cached tokens.
func TestProfileLifecycleKeepsSavedLogin(t *testing.T) {
	t.Parallel()
	env := config.Env{UserHome: t.TempDir()}
	deps := Deps{Stderr: io.Discard, Now: time.Now}
	profile := idp.Profile{
		BaseURL: "https://gateway.example", Mode: idp.ModeOIDC, Provider: idp.PKCE,
		OIDC: &idp.OIDCConfig{
			Issuer:   "https://issuer.example",
			ClientID: "client",
			Scopes:   []string{"openid"},
		},
	}
	tok := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"none"}`)) + "." +
		base64.RawURLEncoding.EncodeToString([]byte(`{}`)) + ".sig"
	tokens := idp.TokenSet{
		AccessToken:  tok,
		RefreshToken: "synthetic-refresh-value",
		ExpiresAt:    time.Now().Add(time.Hour),
	}
	if err := saveSignIn(
		t.Context(),
		env,
		deps,
		"work",
		idp.Profile{},
		false,
		profile,
		tokens,
	); err != nil {
		t.Fatal(err)
	}
	removed, resume, code := make(chan struct{}), make(chan struct{}), make(chan int, 1)
	t.Cleanup(func() {
		select {
		case <-resume:
		default:
			close(resume)
		}
	})
	go func() {
		code <- logoutProfileAfterRemove(t.Context(), "work", env, deps, func() {
			close(removed)
			<-resume
		})
	}()
	select {
	case <-removed:
	case got := <-code:
		t.Fatalf("logout returned before removal: %d", got)
	case <-t.Context().Done():
		t.Fatal(t.Context().Err())
	}
	if _, err := idp.LoadProfile(env.UserHome, "work"); !errors.Is(err, idp.ErrNoProfile) {
		t.Fatalf("profile during logout = %v, want missing", err)
	}
	if err := saveSignIn(
		t.Context(),
		env,
		deps,
		"work",
		idp.Profile{},
		false,
		profile,
		tokens,
	); err != nil {
		t.Fatal(err)
	}
	key := idp.CacheKey("work", profile)
	name := filepath.Join(env.UserHome, filepath.FromSlash(idp.TokensDir), key.String()+".json")
	if _, err := os.Stat(name); err != nil {
		t.Fatalf("login cache after save: %v", err)
	}
	close(resume)
	if got := <-code; got != 0 {
		t.Fatalf("logout returned %d", got)
	}
	saved, err := idp.LoadProfile(env.UserHome, "work")
	if err != nil {
		t.Fatalf("profile after both operations: %v", err)
	}
	if _, err := helperToken(t.Context(), env, deps, "work", saved, false, ""); err != nil {
		t.Errorf("both operations succeeded; profile exists but its token helper returned %v", err)
	}
}

// Setup's signInToken and launch's grantedModels enforce idp.MinHelperTTL consistently with token.
func TestSignInSetupAndLaunchEnforceMinHelperTTL(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a POSIX token helper")
	}
	t.Parallel()
	home := t.TempDir()
	script := filepath.Join(home, "short-helper.sh")
	tok := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"none"}`)) + "." +
		base64.RawURLEncoding.EncodeToString([]byte(`{}`)) + ".sig"
	body := "#!/bin/sh\necho '{\"access_token\":\"" + tok + "\",\"expires_in\":120}'\n"
	if err := os.WriteFile(script, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	prof := idp.Profile{
		BaseURL: "https://gateway.example", Mode: idp.ModeOIDC, Provider: idp.Exec,
		Exec: &idp.ExecConfig{Command: script},
	}
	if err := idp.SaveProfile(t.Context(), home, "work", prof); err != nil {
		t.Fatal(err)
	}
	env := config.Env{UserHome: home, BaseURL: prof.BaseURL}
	var stderr bytes.Buffer
	deps := Deps{Stderr: &stderr, Now: time.Now}
	signIn := &harness.IdP{Profile: "work", Gateway: prof.BaseURL}
	p := newPresenter(env, deps, false)

	s := &setupSession{
		ctx:     t.Context(),
		env:     env,
		deps:    deps,
		p:       p,
		signIn:  signIn,
		profile: prof,
	}
	if _, err := s.signInToken(); err == nil || !strings.Contains(err.Error(), "expires too soon") {
		t.Errorf("signInToken = %v, want expires too soon", err)
	}
	stderr.Reset()
	if _, _, code := grantedModels(
		t.Context(),
		"",
		env,
		deps,
		p,
		launchAuth{signIn: signIn, profile: prof},
	); code != 1 || !strings.Contains(stderr.String(), "expires too soon") {
		t.Errorf(
			"grantedModels = exit %d, stderr %q; want exit 1 with expires too soon",
			code,
			stderr.String(),
		)
	}
	if _, err := helperToken(t.Context(), env, deps, "work", prof, false, ""); !errors.Is(
		err,
		idp.ErrShortLived,
	) {
		t.Errorf("helperToken = %v, want ErrShortLived", err)
	}
}
