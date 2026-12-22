// Copyright (c) 2026 Aiven, Helsinki, Finland. https://aiven.io/

package idp_test

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aiven-open/ai-gateway-cli/internal/idp"
)

// fakeIdP is an HTTPS OpenID provider: discovery, a token endpoint that checks the PKCE verifier against the
// challenge the sign-in sent, and any routes a test overrides.
type fakeIdP struct {
	srv       *httptest.Server
	mu        sync.Mutex
	challenge string
	redirect  string
	forms     []url.Values
	access    string
	stray     atomic.Int32
}

func newFakeIdP(t *testing.T, override map[string]http.HandlerFunc) *fakeIdP {
	t.Helper()
	f := &fakeIdP{access: jwt(time.Now().Add(time.Hour))}
	routes := map[string]http.HandlerFunc{
		"/.well-known/openid-configuration": func(w http.ResponseWriter, _ *http.Request) {
			_ = json.NewEncoder(w).Encode(map[string]string{
				"issuer":                 f.srv.URL,
				"authorization_endpoint": f.srv.URL + "/authorize?tenant=t1&client_id=discard&state=discard",
				"token_endpoint":         f.srv.URL + "/token",
			})
		},
		"/token":     f.token,
		"/elsewhere": func(http.ResponseWriter, *http.Request) { f.stray.Add(1) },
	}
	maps.Copy(routes, override)
	mux := http.NewServeMux()
	for path, h := range routes {
		mux.HandleFunc(path, h)
	}
	f.srv = httptest.NewUnstartedServer(mux)
	f.srv.StartTLS()
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeIdP) client() idp.OIDCClient {
	return idp.OIDCClient{
		HTTP: f.srv.Client(), Issuer: f.srv.URL, ClientID: "cli-app",
		Scopes: []string{"openid", "offline_access", "api://gw/inference"},
	}
}

func (f *fakeIdP) token(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || r.ParseForm() != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	f.mu.Lock()
	f.forms = append(f.forms, r.PostForm)
	challenge, redirect := f.challenge, f.redirect
	f.mu.Unlock()
	ok := false
	switch r.PostForm.Get("grant_type") {
	case "authorization_code":
		sum := sha256.Sum256([]byte(r.PostForm.Get("code_verifier")))
		ok = r.PostForm.Get("code") == "the-code" && r.PostForm.Get("client_id") == "cli-app" &&
			r.PostForm.Get("redirect_uri") == redirect &&
			base64.RawURLEncoding.EncodeToString(sum[:]) == challenge
	case "refresh_token":
		ok = r.PostForm.Get("refresh_token") == "rt-good"
	}
	if !ok {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":"invalid_grant","error_description":"bad grant"}`))
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{
		"access_token":  f.access,
		"token_type":    "Bearer",
		"expires_in":    3600,
		"refresh_token": "rt-rotated",
	})
}

// form returns the i-th token request form, or nil.
func (f *fakeIdP) form(i int) url.Values {
	f.mu.Lock()
	defer f.mu.Unlock()
	if i >= len(f.forms) {
		return nil
	}
	return f.forms[i]
}

// authRequest is what the sign-in asked the browser to open.
type authRequest struct {
	query    url.Values
	redirect *url.URL
}

// browser returns a Loopback.Open that records the authorization request and runs respond, as the browser would,
// once the sign-in waits for it.
func (f *fakeIdP) browser(
	t *testing.T,
	respond func(authRequest),
) (func(string) error, *sync.WaitGroup) {
	t.Helper()
	var wg sync.WaitGroup
	return func(raw string) error {
		u, err := url.Parse(raw)
		if err != nil {
			return err
		}
		q := u.Query()
		redirect, err := url.Parse(q.Get("redirect_uri"))
		if err != nil {
			return err
		}
		f.mu.Lock()
		f.challenge, f.redirect = q.Get("code_challenge"), q.Get("redirect_uri")
		f.mu.Unlock()
		wg.Go(func() { respond(authRequest{query: q, redirect: redirect}) })
		return nil
	}, &wg
}

// callback sends a request to the callback on dial, an address, with Host host and query q, and returns the
// status and headers of the answer; 0 and nil when there was none.
func callback(t *testing.T, method, dial, host, path string, q url.Values) (int, http.Header) {
	t.Helper()
	req, err := http.NewRequest(method, "http://"+dial+path+"?"+q.Encode(), nil)
	if err != nil {
		t.Error(err)
		return 0, nil
	}
	req.Host = host
	resp, err := (&http.Client{Transport: &http.Transport{}}).Do(req)
	if err != nil {
		t.Error(err)
		return 0, nil
	}
	_ = resp.Body.Close()
	return resp.StatusCode, resp.Header
}

func codeFor(a authRequest) url.Values {
	return url.Values{"code": {"the-code"}, "state": {a.query.Get("state")}}
}

func TestLoginBindsAndRedirectsTo127001ByDefault(t *testing.T) {
	t.Parallel()
	f := newFakeIdP(t, nil)
	var seen authRequest
	open, wg := f.browser(t, func(a authRequest) {
		seen = a
		callback(t, http.MethodGet, a.redirect.Host, a.redirect.Host, "/callback", codeFor(a))
	})
	got, err := f.client().Login(t.Context(), idp.Loopback{Open: open})
	wg.Wait()
	if err != nil {
		t.Fatal(err)
	}
	if seen.redirect.Scheme != "http" || seen.redirect.Hostname() != "127.0.0.1" ||
		seen.redirect.Port() == "0" || seen.redirect.Path != "/callback" {
		t.Errorf("redirect_uri = %s, want http://127.0.0.1:<port>/callback", seen.redirect)
	}
	q := seen.query
	if q.Get("code_challenge_method") != "S256" || q.Get("response_type") != "code" ||
		q.Get("tenant") != "t1" || q.Get("scope") != "openid offline_access api://gw/inference" ||
		len(q.Get("state")) < 43 || len(q["state"]) != 1 ||
		q.Get("client_id") != "cli-app" || len(q["client_id"]) != 1 {
		t.Errorf("authorization request = %v", q)
	}
	if v := f.form(0).Get("code_verifier"); len(v) < 43 || v == q.Get("state") {
		t.Errorf("code_verifier %q is shorter than 43 characters or reuses state", v)
	}
	if got.AccessToken != f.access || got.RefreshToken != "rt-rotated" ||
		time.Until(got.ExpiresAt) < 59*time.Minute {
		t.Errorf("token set = %+v", got)
	}
}

func TestLoginOnLocalhostServesBothLoopbackAddresses(t *testing.T) {
	t.Parallel()
	dials := []string{"127.0.0.1"}
	if l, err := net.Listen("tcp6", "[::1]:0"); err == nil {
		_ = l.Close()
		dials = append(dials, "::1")
	} else {
		t.Logf("no IPv6 loopback, checking 127.0.0.1 only: %v", err)
	}
	for _, dial := range dials {
		f := newFakeIdP(t, nil)
		var redirect *url.URL
		open, wg := f.browser(t, func(a authRequest) {
			redirect = a.redirect
			for _, other := range dials {
				// A request with the wrong state answers 400 on every listener without ending the sign-in.
				addr := net.JoinHostPort(other, a.redirect.Port())
				forged := url.Values{"code": {"x"}, "state": {"forged"}}
				if got, _ := callback(
					t,
					http.MethodGet,
					addr,
					a.redirect.Host,
					"/callback",
					forged,
				); got != 400 {
					t.Errorf("forged callback on %s: HTTP %d, want 400", addr, got)
				}
			}
			addr := net.JoinHostPort(dial, a.redirect.Port())
			callback(t, http.MethodGet, addr, a.redirect.Host, "/callback", codeFor(a))
		})
		_, err := f.client().Login(t.Context(), idp.Loopback{RedirectHost: "localhost", Open: open})
		wg.Wait()
		if err != nil {
			t.Fatalf("callback on %s: %v", dial, err)
		}
		if redirect.Hostname() != "localhost" || redirect.Path != "/callback" {
			t.Errorf("redirect_uri = %s, want http://localhost:<port>/callback", redirect)
		}
	}
}

func TestLoginRefusesRedirectHostsOtherThanLoopbackNames(t *testing.T) {
	t.Parallel()
	f := newFakeIdP(t, nil)
	for _, host := range []string{"0.0.0.0", "::1", "[::1]", "example.com", "LOCALHOST"} {
		opened := false
		_, err := f.client().Login(t.Context(), idp.Loopback{
			RedirectHost: host, Open: func(string) error { opened = true; return nil },
		})
		if err == nil || opened {
			t.Errorf(
				"redirect host %q: err %v, opened %v; want refused before the browser",
				host,
				err,
				opened,
			)
		}
	}
}

func TestCallbackAnswersOnlyTheRunningSignIn(t *testing.T) {
	t.Parallel()
	f := newFakeIdP(t, nil)
	open, wg := f.browser(t, func(a authRequest) {
		addr, host := a.redirect.Host, a.redirect.Host
		good := codeFor(a)
		for _, tc := range []struct {
			name, method, host, path string
			q                        url.Values
			want                     int
		}{
			{"other path", http.MethodGet, host, "/other", good, 404},
			{"POST", http.MethodPost, host, "/callback", good, 405},
			{"other Host", http.MethodGet, "evil.example:80", "/callback", good, 400},
			{"no state", http.MethodGet, host, "/callback", url.Values{"code": {"c"}}, 400},
			{"wrong state", http.MethodGet, host, "/callback",
				url.Values{"code": {"c"}, "state": {a.query.Get("state") + "x"}}, 400},
		} {
			if got, _ := callback(t, tc.method, addr, tc.host, tc.path, tc.q); got != tc.want {
				t.Errorf("%s: HTTP %d, want %d", tc.name, got, tc.want)
			}
		}
		_, header := callback(t, http.MethodGet, addr, host, "/callback", good)
		if header == nil {
			return
		}
		for name, want := range map[string]string{
			"Content-Security-Policy": "default-src 'none'", "X-Content-Type-Options": "nosniff",
			"X-Frame-Options": "DENY", "Referrer-Policy": "no-referrer", "Cache-Control": "no-store",
		} {
			if got := header.Get(name); got != want {
				t.Errorf("%s = %q, want %q", name, got, want)
			}
		}
	})
	if _, err := f.client().Login(t.Context(), idp.Loopback{Open: open}); err != nil {
		t.Fatalf("stray requests ended the sign-in: %v", err)
	}
	wg.Wait()
}

func TestCallbackLeavesTheExchangeResultToTheTerminal(t *testing.T) {
	t.Parallel()
	f := newFakeIdP(t, map[string]http.HandlerFunc{
		"/token": func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(
				w,
				`{"error":"invalid_grant","error_description":"authorization code expired"}`,
			)
		},
	})
	open, wg := f.browser(t, func(a authRequest) {
		a.redirect.RawQuery = codeFor(a).Encode()
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, a.redirect.String(), nil)
		if err != nil {
			t.Error(err)
			return
		}
		resp, err := (&http.Client{Transport: &http.Transport{}, Timeout: 5 * time.Second}).Do(req)
		if err != nil {
			t.Error(err)
			return
		}
		defer func() { _ = resp.Body.Close() }()
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Error(err)
			return
		}
		if resp.StatusCode != http.StatusOK ||
			!strings.Contains(string(body), "Sign-in response received.") ||
			!strings.Contains(string(body), "return to the terminal for the result.") {
			t.Errorf(
				"callback returned HTTP %d, %q; want a receipt directing the user to the terminal",
				resp.StatusCode,
				body,
			)
		}
	})
	_, err := f.client().Login(t.Context(), idp.Loopback{Open: open})
	wg.Wait()
	var oauthErr *idp.OAuthError
	if !errors.As(err, &oauthErr) || oauthErr.Code != "invalid_grant" ||
		oauthErr.Description != "authorization code expired" {
		t.Fatalf("login returned %v, want the expired-code error from exchange", err)
	}
}

func TestLoginReportsTheProviderErrorAndIssuerMixUp(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		extra url.Values
		check func(error) bool
	}{
		"provider error": {
			url.Values{"error": {"access_denied"}, "error_description": {"user said no\x1b[2J"}},
			func(err error) bool {
				oe := new(idp.OAuthError)
				return errors.As(err, &oe) && oe.Code == "access_denied" && !strings.Contains(err.Error(), "\x1b")
			},
		},
		"other issuer": {
			url.Values{"code": {"the-code"}, "iss": {"https://evil.example"}},
			func(err error) bool { return err != nil && strings.Contains(err.Error(), "issuer") },
		},
	} {
		f := newFakeIdP(t, nil)
		open, wg := f.browser(t, func(a authRequest) {
			q := url.Values{"state": {a.query.Get("state")}}
			for k, v := range tc.extra {
				q[k] = v
			}
			callback(t, http.MethodGet, a.redirect.Host, a.redirect.Host, "/callback", q)
		})
		_, err := f.client().Login(t.Context(), idp.Loopback{Open: open})
		wg.Wait()
		if !tc.check(err) {
			t.Errorf("%s: %v", name, err)
		}
		if f.form(0) != nil {
			t.Errorf("%s: code exchanged after a failed callback", name)
		}
	}
}

func TestLoginTimesOutWithoutACallback(t *testing.T) {
	t.Parallel()
	f := newFakeIdP(t, nil)
	_, err := f.client().Login(t.Context(), idp.Loopback{
		Open: func(string) error { return nil }, Timeout: 50 * time.Millisecond,
	})
	if err == nil || !strings.Contains(err.Error(), "did not finish") {
		t.Fatalf("got %v, want a timeout", err)
	}
}

func TestProviderCallsRefuseRedirects(t *testing.T) {
	t.Parallel()
	redirect := func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/elsewhere", http.StatusTemporaryRedirect)
	}
	discovery := newFakeIdP(
		t,
		map[string]http.HandlerFunc{"/.well-known/openid-configuration": redirect},
	)
	if _, err := discovery.client().
		Discover(t.Context()); err == nil ||
		!strings.Contains(err.Error(), "redirect") {
		t.Errorf("discovery: %v, want a refused redirect", err)
	}
	token := newFakeIdP(t, map[string]http.HandlerFunc{"/token": redirect})
	_, err := token.client().Token(t.Context(), idp.TokenSet{RefreshToken: "rt-good"})
	if err == nil || !strings.Contains(err.Error(), "redirect") {
		t.Errorf("token: %v, want a refused redirect", err)
	}
	if n := discovery.stray.Load() + token.stray.Load(); n != 0 {
		t.Errorf("redirect followed %d times", n)
	}
}

func TestDiscoveryRefusesForeignIssuerPlainHTTPAndOversizedDocuments(t *testing.T) {
	t.Parallel()
	serve := func(doc map[string]string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			u := "https://" + r.Host
			full := map[string]string{
				"issuer": u, "authorization_endpoint": u + "/authorize", "token_endpoint": u + "/token",
			}
			for k, v := range doc {
				full[k] = v
			}
			_ = json.NewEncoder(w).Encode(full)
		}
	}
	for name, h := range map[string]http.HandlerFunc{
		"foreign issuer":      serve(map[string]string{"issuer": "https://evil.example"}),
		"plain HTTP token":    serve(map[string]string{"token_endpoint": "http://127.0.0.1/token"}),
		"oversized":           serve(map[string]string{"padding": strings.Repeat("x", 1<<20)}),
		"not JSON":            func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("<html>")) },
		"server error":        func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(500) },
		"no S256 among plain": serveMethods([]string{"plain"}),
	} {
		f := newFakeIdP(t, map[string]http.HandlerFunc{"/.well-known/openid-configuration": h})
		if _, err := f.client().Discover(t.Context()); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	plain := idp.OIDCClient{Issuer: "http://issuer.example"}
	if _, err := plain.Discover(t.Context()); err == nil {
		t.Error("plain HTTP issuer accepted")
	}
}

func serveMethods(methods []string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		u := "https://" + r.Host
		_ = json.NewEncoder(w).Encode(map[string]any{
			"issuer": u, "authorization_endpoint": u + "/authorize", "token_endpoint": u + "/token",
			"code_challenge_methods_supported": methods,
		})
	}
}

func TestRefreshRotatesOrAsksForSignIn(t *testing.T) {
	t.Parallel()
	f := newFakeIdP(t, nil)
	client := f.client()
	now := time.Unix(0, 0).UTC()
	client.Now = func() time.Time { return now }
	got, err := client.Token(t.Context(), idp.TokenSet{RefreshToken: "rt-good"})
	if err != nil || got.AccessToken != f.access || got.RefreshToken != "rt-rotated" {
		t.Fatalf("refresh = %+v, %v", got, err)
	}
	if want := now.Add(time.Hour); !got.ExpiresAt.Equal(want) {
		t.Errorf("refresh expiry = %v, want %v", got.ExpiresAt, want)
	}
	if form := f.form(0); form.Get("client_id") != "cli-app" || form.Get("client_secret") != "" ||
		form.Get("scope") != "openid offline_access api://gw/inference" {
		t.Errorf("refresh form = %v", form)
	}
	for _, prev := range []idp.TokenSet{{RefreshToken: "rt-revoked"}, {}} {
		if _, err := f.client().Token(t.Context(), prev); !errors.Is(err, idp.ErrLoginRequired) {
			t.Errorf("refresh with %q: %v, want ErrLoginRequired", prev.RefreshToken, err)
		}
	}
	if f.form(1).Get("refresh_token") != "rt-revoked" || f.form(2) != nil {
		t.Error("the revoked grant should be submitted exactly once")
	}
}

func TestTokenExchangeRefusesAnOversizedResponse(t *testing.T) {
	t.Parallel()
	f := newFakeIdP(t, map[string]http.HandlerFunc{
		"/token": func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, `{"access_token":"opaque-token","expires_in":3600}`)
			_, _ = io.WriteString(w, strings.Repeat(" ", 1<<20))
		},
	})
	_, err := f.client().Token(t.Context(), idp.TokenSet{RefreshToken: "rt-good"})
	if err == nil || !strings.Contains(err.Error(), "response is larger than") {
		t.Errorf("exchange: %v, want a response-size error", err)
	}
}

func TestTokenExchangeMasksEchoedGrantCredentials(t *testing.T) {
	t.Parallel()
	for _, grant := range []string{"refresh_token", "authorization_code"} {
		t.Run(grant, func(t *testing.T) {
			t.Parallel()
			echoedValues := make(chan []string, 1)
			f := newFakeIdP(t, map[string]http.HandlerFunc{
				"/token": func(w http.ResponseWriter, r *http.Request) {
					if err := r.ParseForm(); err != nil {
						t.Error(err)
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					var echoed []string
					for _, name := range []string{"refresh_token", "code", "code_verifier"} {
						if value := r.PostForm.Get(name); value != "" {
							echoed = append(echoed, value)
						}
					}
					echoedValues <- echoed
					w.WriteHeader(http.StatusBadRequest)
					_ = json.NewEncoder(w).Encode(idp.OAuthError{
						Code: "invalid_grant", Description: "Rejected values " + strings.Join(echoed, " and "),
					})
				},
			})
			var err error
			if grant == "refresh_token" {
				_, err = f.client().Token(t.Context(), idp.TokenSet{RefreshToken: "opaque-refresh-fixture"})
				if !errors.Is(err, idp.ErrLoginRequired) {
					t.Fatalf("refresh error = %v, want ErrLoginRequired", err)
				}
			} else {
				open, wg := f.browser(t, func(a authRequest) {
					callback(t, http.MethodGet, a.redirect.Host, a.redirect.Host, "/callback", codeFor(a))
				})
				_, err = f.client().Login(t.Context(), idp.Loopback{Open: open})
				wg.Wait()
			}
			var oauthErr *idp.OAuthError
			if !errors.As(err, &oauthErr) || !strings.Contains(err.Error(), "Rejected values") {
				t.Fatalf("exchange error = %v, want the provider rejection", err)
			}
			echoed := <-echoedValues
			want := 1
			if grant == "authorization_code" {
				want = 2
			}
			if len(echoed) != want || strings.Count(err.Error(), "[redacted]") != want {
				t.Errorf("exchange error = %v, want %d masked grant credentials", err, want)
			}
			for _, value := range echoed {
				if strings.Contains(err.Error(), value) || strings.Contains(oauthErr.Description, value) {
					t.Error("exchange error exposed a grant credential")
				}
			}
		})
	}
}

func pkceProfile(issuer string) idp.Profile {
	return idp.Profile{
		BaseURL:        "https://ai.aiven.io",
		OrganizationID: "org1a2b3c4d5e6",
		Account:        "dev@example.com",
		Mode:           idp.ModeOIDC,
		Provider:       idp.PKCE,
		OIDC: &idp.OIDCConfig{
			Issuer:   issuer,
			ClientID: "cli-app",
			Scopes:   []string{"openid", "api://gw/inference"},
		},
	}
}
