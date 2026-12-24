// Copyright (c) 2026 Aiven, Helsinki, Finland. https://aiven.io/

package idp

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/aiven-open/ai-gateway-cli/internal/redact"
)

// requestTimeout bounds each discovery and token call.
const requestTimeout = 8 * time.Second

// maxBody caps what is read from an identity provider response.
const maxBody = 1 << 20

// loginTimeout is how long a browser sign-in may take by default.
const loginTimeout = 5 * time.Minute

// OIDCClient talks to one OpenID Connect provider as a public native client, with no client secret.
type OIDCClient struct {
	// HTTP defaults to a client with no timeout of its own; every call has requestTimeout.
	HTTP     *http.Client
	Issuer   string
	ClientID string
	Scopes   []string
	// Now defaults to time.Now.
	Now func() time.Time
}

// Metadata is the part of the provider's discovery document the sign-in uses.
type Metadata struct {
	Issuer                string   `json:"issuer"`
	AuthorizationEndpoint string   `json:"authorization_endpoint"`
	TokenEndpoint         string   `json:"token_endpoint"`
	ChallengeMethods      []string `json:"code_challenge_methods_supported"`
}

// OAuthError is an error response from the provider, RFC 6749 section 5.2.
type OAuthError struct {
	Code        string `json:"error"`
	Description string `json:"error_description"`
}

func (e *OAuthError) Error() string {
	detail := redact.Display(e.Code)
	if description := redact.Display(e.Description); description != "" {
		detail += ": " + description
	}
	return "identity provider refused the request: " + printable(detail)
}

// Discover fetches and checks the issuer's discovery document: the issuer it names must be the one configured, and
// every endpoint must be HTTPS.
func (c OIDCClient) Discover(ctx context.Context) (Metadata, error) {
	if err := httpsURL("issuer", c.Issuer, false); err != nil {
		return Metadata{}, err
	}
	var md Metadata
	wellKnown := strings.TrimSuffix(c.Issuer, "/") + "/.well-known/openid-configuration"
	if err := c.call(ctx, http.MethodGet, wellKnown, nil, &md); err != nil {
		return Metadata{}, fmt.Errorf("discover %s: %w", c.Issuer, err)
	}
	if md.Issuer != c.Issuer {
		return Metadata{}, fmt.Errorf(
			"discover %s: document names issuer %q",
			c.Issuer,
			printable(md.Issuer),
		)
	}
	for field, endpoint := range map[string]string{
		"authorization_endpoint": md.AuthorizationEndpoint, "token_endpoint": md.TokenEndpoint,
	} {
		if err := httpsEndpoint(field, endpoint); err != nil {
			return Metadata{}, fmt.Errorf("discover %s: %w", c.Issuer, err)
		}
	}
	// Entra advertises no methods; a provider that lists some without S256 cannot do PKCE as this client does.
	if len(md.ChallengeMethods) > 0 && !slices.Contains(md.ChallengeMethods, "S256") {
		return Metadata{}, fmt.Errorf("discover %s: provider does not support PKCE S256", c.Issuer)
	}
	return md, nil
}

func httpsEndpoint(field, raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.Fragment != "" {
		return fmt.Errorf("%s must be an HTTPS URL", field)
	}
	return nil
}

// Token refreshes prev with its refresh token, as Source; without one only a new sign-in helps.
func (c OIDCClient) Token(ctx context.Context, prev TokenSet) (TokenSet, error) {
	if prev.RefreshToken == "" {
		return TokenSet{}, ErrLoginRequired
	}
	// Bound discovery and exchange together so a healthy refresh finishes within lockWait.
	ctx, cancel := context.WithTimeout(ctx, 2*requestTimeout)
	defer cancel()
	md, err := c.Discover(ctx)
	if err != nil {
		return TokenSet{}, err
	}
	return c.exchange(ctx, md, url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {prev.RefreshToken},
		"client_id":     {c.ClientID},
		"scope":         {strings.Join(c.Scopes, " ")},
	})
}

// Loopback configures a browser sign-in.
type Loopback struct {
	// RedirectHost is "" or "127.0.0.1" for http://127.0.0.1:<port>/callback, or "localhost" for
	// http://localhost:<port>/callback, served on 127.0.0.1 and, where the host has it, [::1].
	RedirectHost string
	// Open shows the user the authorization URL, typically by starting the system browser. It must not wait for
	// the sign-in to finish.
	Open func(authURL string) error
	// Timeout defaults to 5 minutes.
	Timeout time.Duration
}

// Login signs the user in through the browser with RFC 8252 loopback redirect and PKCE S256, then exchanges the
// code for tokens.
func (c OIDCClient) Login(ctx context.Context, lb Loopback) (TokenSet, error) {
	if lb.Open == nil {
		return TokenSet{}, errors.New("browser sign-in needs a way to show the sign-in page")
	}
	md, err := c.Discover(ctx)
	if err != nil {
		return TokenSet{}, err
	}
	timeout := lb.Timeout
	if timeout <= 0 {
		timeout = loginTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	listeners, redirectURI, err := listenLoopback(lb.RedirectHost)
	if err != nil {
		return TokenSet{}, err
	}
	verifier, err := randomText()
	if err != nil {
		closeAll(listeners)
		return TokenSet{}, err
	}
	state, err := randomText()
	if err != nil {
		closeAll(listeners)
		return TokenSet{}, err
	}
	authURL, err := authorizationURL(md.AuthorizationEndpoint, url.Values{
		"response_type":         {"code"},
		"client_id":             {c.ClientID},
		"redirect_uri":          {redirectURI},
		"scope":                 {strings.Join(c.Scopes, " ")},
		"state":                 {state},
		"code_challenge":        {challenge(verifier)},
		"code_challenge_method": {"S256"},
	})
	if err != nil {
		closeAll(listeners)
		return TokenSet{}, err
	}
	cb := newCallback(redirectURI, state, md.Issuer)
	srv := &http.Server{Handler: cb, ReadHeaderTimeout: 10 * time.Second}
	var serving sync.WaitGroup
	for _, l := range listeners {
		serving.Go(func() { _ = srv.Serve(l) })
	}
	defer func() {
		// Shutdown lets the callback that ended the sign-in finish its page; Close then drops anything left.
		stop, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		_ = srv.Shutdown(stop)
		cancel()
		_ = srv.Close()
		serving.Wait()
	}()
	if err := lb.Open(authURL); err != nil {
		return TokenSet{}, fmt.Errorf("open the sign-in page: %w", err)
	}
	var code string
	select {
	case r := <-cb.result:
		if r.err != nil {
			return TokenSet{}, r.err
		}
		code = r.code
	case <-ctx.Done():
		return TokenSet{}, fmt.Errorf("sign-in did not finish within %s: %w", timeout, ctx.Err())
	}
	return c.exchange(ctx, md, url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"redirect_uri":  {redirectURI},
		"client_id":     {c.ClientID},
		"code_verifier": {verifier},
	})
}

// redirectHost maps the configured redirect host to the one in redirect_uri; any other host is refused.
func redirectHost(host string) (string, error) {
	switch host {
	case "", "127.0.0.1":
		return "127.0.0.1", nil
	case "localhost":
		return "localhost", nil
	default:
		return "", fmt.Errorf("redirect host %q must be 127.0.0.1 or localhost", host)
	}
}

// listenLoopback binds the callback port before the redirect URI is built from it. For localhost it also binds
// [::1] on the same port when the host has IPv6 loopback, since a browser may resolve localhost to either; a port
// free on 127.0.0.1 but taken on [::1] is given up for another.
func listenLoopback(host string) ([]net.Listener, string, error) {
	host, err := redirectHost(host)
	if err != nil {
		return nil, "", err
	}
	ipv6 := false
	if host == "localhost" {
		if probe, err := net.Listen("tcp6", "[::1]:0"); err == nil {
			ipv6 = true
			_ = probe.Close()
		}
	}
	const attempts = 5
	for range attempts {
		v4, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			return nil, "", fmt.Errorf("listen on 127.0.0.1: %w", err)
		}
		port := strconv.Itoa(v4.Addr().(*net.TCPAddr).Port)
		redirect := "http://" + net.JoinHostPort(host, port) + "/callback"
		if !ipv6 {
			return []net.Listener{v4}, redirect, nil
		}
		v6, err := net.Listen("tcp6", net.JoinHostPort("::1", port))
		if err == nil {
			return []net.Listener{v4, v6}, redirect, nil
		}
		_ = v4.Close()
	}
	return nil, "", fmt.Errorf(
		"no port is free on both 127.0.0.1 and [::1] after %d attempts",
		attempts,
	)
}

func closeAll(ls []net.Listener) {
	for _, l := range ls {
		_ = l.Close()
	}
}

func authorizationURL(endpoint string, params url.Values) (string, error) {
	u, err := url.Parse(endpoint)
	if err != nil {
		return "", fmt.Errorf("authorization_endpoint: %w", err)
	}
	q := u.Query()
	for k, v := range params {
		q[k] = v
	}
	u.RawQuery = q.Encode()
	return u.String(), nil
}

// randomText returns 256 CSPRNG bits as 43 base64url characters, the RFC 7636 minimum verifier length.
func randomText() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

func challenge(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

type callbackResult struct {
	code string
	err  error
}

// callback receives the authorization response. A request that is not the one sign-in started — another path,
// method, Host or state — is answered and ignored, so a stray or forged request can neither finish the sign-in nor
// stop it; only a response carrying the state ends it, with a code or with the provider's error.
type callback struct {
	authority, path, state, issuer string
	result                         chan callbackResult
	once                           sync.Once
}

func newCallback(redirectURI, state, issuer string) *callback {
	u, _ := url.Parse(redirectURI)
	return &callback{
		authority: u.Host, path: u.Path, state: state, issuer: issuer,
		result: make(chan callbackResult, 1),
	}
}

func (cb *callback) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Content-Security-Policy", "default-src 'none'")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Cache-Control", "no-store")
	h.Set("Content-Type", "text/plain; charset=utf-8")
	switch {
	case r.URL.Path != cb.path:
		http.Error(w, "not found", http.StatusNotFound)
		return
	case r.Method != http.MethodGet:
		h.Set("Allow", http.MethodGet)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	case r.Host != cb.authority:
		http.Error(w, "unexpected host", http.StatusBadRequest)
		return
	}
	q := r.URL.Query()
	if subtle.ConstantTimeCompare([]byte(q.Get("state")), []byte(cb.state)) != 1 {
		http.Error(
			w,
			"this sign-in response does not belong to the running sign-in",
			http.StatusBadRequest,
		)
		return
	}
	var res callbackResult
	switch {
	case q.Get("iss") != "" && q.Get("iss") != cb.issuer:
		// RFC 9207: a response from another issuer is a mix-up.
		res.err = fmt.Errorf("sign-in response came from issuer %q", printable(q.Get("iss")))
	case q.Get("error") != "":
		res.err = &OAuthError{Code: q.Get("error"), Description: q.Get("error_description")}
	case q.Get("code") == "":
		res.err = errors.New("sign-in response carries no authorization code")
	default:
		res.code = q.Get("code")
	}
	delivered := false
	cb.once.Do(func() {
		cb.result <- res
		delivered = true
	})
	switch {
	case !delivered:
		http.Error(w, "sign-in already finished", http.StatusConflict)
	case res.err != nil:
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, "Sign-in failed. Return to the terminal for details.\n")
	default:
		_, _ = io.WriteString(w, "Signed in. You can close this tab and return to the terminal.\n")
	}
}

// tokenResponse is RFC 6749 section 5.1.
type tokenResponse struct {
	AccessToken  string `json:"access_token"`
	TokenType    string `json:"token_type"`
	ExpiresIn    int64  `json:"expires_in"`
	RefreshToken string `json:"refresh_token"`
}

func (c OIDCClient) exchange(ctx context.Context, md Metadata, form url.Values) (TokenSet, error) {
	var tr tokenResponse
	if err := c.call(ctx, http.MethodPost, md.TokenEndpoint, form, &tr); err != nil {
		return TokenSet{}, exchangeError(err, form)
	}
	return c.tokenSet(tr)
}

func exchangeError(err error, form url.Values) error {
	var known []string
	for _, name := range []string{"refresh_token", "code", "code_verifier"} {
		if value := form.Get(name); value != "" {
			known = append(known, redact.Display(value), url.QueryEscape(value))
		}
	}
	// A grant value can be a prefix of another value in the same exchange.
	slices.SortFunc(known, func(a, b string) int { return len(b) - len(a) })
	var pairs []string
	for _, value := range known {
		if value != "" {
			pairs = append(pairs, value, "[redacted]")
		}
	}
	replace := strings.NewReplacer(pairs...).Replace
	if oe, ok := errors.AsType[*OAuthError](err); ok {
		clean := &OAuthError{
			Code:        replace(redact.Display(oe.Code)),
			Description: replace(redact.Display(oe.Description)),
		}
		if form.Get("grant_type") == "refresh_token" && oe.Code == "invalid_grant" {
			return fmt.Errorf("%w (%w)", ErrLoginRequired, clean)
		}
		return clean
	}
	msg := redact.Display(err.Error())
	if clean := replace(msg); clean != msg {
		return errors.New(clean)
	}
	return err
}

func (c OIDCClient) tokenSet(tr tokenResponse) (TokenSet, error) {
	if !validAccessToken(tr.AccessToken) {
		return TokenSet{}, errors.New("identity provider returned no usable access token")
	}
	if tr.TokenType != "" && !strings.EqualFold(tr.TokenType, "Bearer") {
		return TokenSet{}, errors.New("identity provider returned an unsupported token type")
	}
	return TokenSet{
		AccessToken:  tr.AccessToken,
		RefreshToken: tr.RefreshToken,
		ExpiresAt:    expiry(c.now(), tr.ExpiresIn, tr.AccessToken),
	}, nil
}

func (c OIDCClient) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

// call sends one request to the provider and decodes its JSON answer into out. A form body is POSTed. Redirects are
// refused, since a form may carry a code, verifier or refresh token that must reach only the configured endpoint, and
// a 4xx with an OAuth error body becomes an *OAuthError.
func (c OIDCClient) call(
	ctx context.Context,
	method, endpoint string,
	form url.Values,
	out any,
) error {
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, body)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	hc := http.Client{}
	if c.HTTP != nil {
		hc = *c.HTTP
	}
	hc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := hc.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if err != nil {
		return err
	}
	if len(data) > maxBody {
		return fmt.Errorf("response is larger than %d bytes", maxBody)
	}
	switch {
	case resp.StatusCode >= 300 && resp.StatusCode < 400:
		return fmt.Errorf("refused HTTP %d redirect", resp.StatusCode)
	case resp.StatusCode >= 400 && resp.StatusCode < 500:
		oe := new(OAuthError)
		if json.Unmarshal(data, oe) == nil && oe.Code != "" {
			return oe
		}
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	case resp.StatusCode != http.StatusOK:
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("malformed JSON response: %w", err)
	}
	return nil
}

// partialJWT matches a truncated two-part JWT prefix that lacks its third segment.
var partialJWT = regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{4,}\.[A-Za-z0-9_-]{4,}`)

// printable keeps provider or helper text safe to show: terminal controls and credentials are
// removed via the shared display sanitizer, and output is capped at 300 runes.
func printable(s string) string {
	s = redact.MaskCredentialText(redact.Display(s), "[redacted]")
	s = partialJWT.ReplaceAllString(s, "[redacted]")
	if r := []rune(s); len(r) > 300 {
		s = string(r[:300]) + "…"
	}
	return s
}
