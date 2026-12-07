// Copyright (c) 2026 Aiven, Helsinki, Finland. https://aiven.io/

// Package aivenapi manages an organization's AI Gateway provider credentials through the Aiven API's
// `/v1/organization/{organization_id}/ai-gateway/provider-credentials` endpoints.
package aivenapi

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/aiven-open/ai-gateway-cli/internal/redact"
)

// Timeout bounds every request. A credential test waits for the vendor, so it is longer than the gateway's.
const Timeout = 30 * time.Second

const (
	maxBody      = 1 << 20
	maxErrorBody = 4096
	maxMessage   = 512
)

var (
	// ErrUnauthorized is a 401: the Aiven API token is unknown, revoked or expired.
	ErrUnauthorized = errors.New("the Aiven API rejected the token (401)")
	// ErrUnexpected is a 2xx response without the fields the endpoint promises.
	ErrUnexpected = errors.New("unexpected response from the Aiven API")
)

const (
	// codeNotOrganizationAdmin is the Aiven API error code for a caller without organization admin.
	codeNotOrganizationAdmin = "user_not_organization_admin"
	// CodeValidationFailed is the 422 Aiven API error code when pre-swap credential validation fails.
	CodeValidationFailed = "ai_gateway_provider_credential_validation_failed"
	// CodeNotFound is the 404 Aiven API error code when a provider credential id is unknown.
	CodeNotFound = "ai_gateway_provider_credential_not_found"
	// CodeConflict is the 409 Aiven API error code when a credential is paused or no longer current.
	CodeConflict = "ai_gateway_provider_credential_conflict"
	// CodeAlreadyExists is the 409 Aiven API error code when a credential already exists for a provider.
	CodeAlreadyExists = "ai_gateway_provider_credential_already_exists"
)

// HTTPError is a non-2xx response with its bounded, credential-redacted message and code.
type HTTPError struct {
	Status  int
	Message string
	// Code is the Aiven API's error_code, such as feature_not_enabled; empty when absent.
	Code string
}

func (e *HTTPError) Error() string {
	text := fmt.Sprintf("the Aiven API returned HTTP %d", e.Status)
	switch {
	case e.Status == http.StatusUnauthorized:
		text = ErrUnauthorized.Error()
	case e.Status == http.StatusForbidden && e.Code == codeNotOrganizationAdmin:
		text = "the Aiven API refused the request (403); organization admin permission is required"
	case e.Status == http.StatusForbidden:
		// Other 403s, such as feature_not_enabled, reach organization admins too; the message says why.
		text = "the Aiven API refused the request (403)"
	case e.Status == http.StatusNotFound && e.Code == CodeNotFound:
		text = "provider credential not found (404)"
	case e.Status == http.StatusConflict && e.Code == CodeAlreadyExists:
		text = "provider credential already exists (409)"
	case e.Status == http.StatusConflict && e.Code == CodeConflict:
		text = "provider credential conflict (409)"
	case e.Status == http.StatusUnprocessableEntity && e.Code == CodeValidationFailed:
		text = "provider credential validation failed (422); the key was not saved"
	}
	if e.Message != "" {
		text += ": " + e.Message
	}
	return text
}

// Unwrap classifies a 401 as ErrUnauthorized.
func (e *HTTPError) Unwrap() error {
	if e.Status == http.StatusUnauthorized {
		return ErrUnauthorized
	}
	return nil
}

// UnreachableError is a transport failure: DNS, refused connection, TLS or timeout.
type UnreachableError struct {
	BaseURL string
	Err     error
	// Limit is how long the request was allowed to take.
	Limit time.Duration
}

func (e *UnreachableError) Error() string {
	if e.timeout() {
		limit := e.Limit
		if limit <= 0 {
			limit = Timeout
		}
		return fmt.Sprintf("the Aiven API at %s did not answer within %s", e.BaseURL, limit)
	}
	// Emit fixed diagnostics only; raw url.Error messages can embed malformed redirect Location headers.
	prefix := "cannot reach the Aiven API at " + e.BaseURL + ": "
	switch {
	case errors.Is(e.Err, context.Canceled):
		return prefix + "request cancelled"
	case isTLSError(e.Err):
		return prefix + "TLS verification failed"
	case isDNSError(e.Err):
		return prefix + "DNS lookup failed"
	case errors.Is(e.Err, syscall.ECONNREFUSED):
		return prefix + "connection refused"
	case isOpError(e.Err):
		return prefix + "connection failed"
	default:
		return prefix + "transport failure"
	}
}

func isTLSError(err error) bool {
	var certVerify *tls.CertificateVerificationError
	var recordErr tls.RecordHeaderError
	var alertErr tls.AlertError
	var unknownAuth x509.UnknownAuthorityError
	var hostErr x509.HostnameError
	var invalidErr x509.CertificateInvalidError
	var rootsErr x509.SystemRootsError
	return errors.As(err, &certVerify) ||
		errors.As(err, &recordErr) ||
		errors.As(err, &alertErr) ||
		errors.As(err, &unknownAuth) ||
		errors.As(err, &hostErr) ||
		errors.As(err, &invalidErr) ||
		errors.As(err, &rootsErr)
}

func isDNSError(err error) bool {
	var dnsErr *net.DNSError
	return errors.As(err, &dnsErr)
}

func isOpError(err error) bool {
	var opErr *net.OpError
	return errors.As(err, &opErr)
}

func (e *UnreachableError) Unwrap() error { return e.Err }

func (e *UnreachableError) timeout() bool {
	var ne net.Error
	return errors.Is(e.Err, context.DeadlineExceeded) || (errors.As(e.Err, &ne) && ne.Timeout())
}

// NewHTTPClient returns the client used unless a caller injects one.
func NewHTTPClient() *http.Client { return &http.Client{Timeout: Timeout} }

// Client calls one Aiven API origin with one token.
type Client struct {
	HTTP *http.Client
	// BaseURL is an HTTPS origin without a trailing slash, as config.APIOrigin returns it.
	BaseURL string
	Token   string
}

// Credential is a stored provider credential's metadata; the API never returns the secret.
type Credential struct {
	CredentialID  string  `json:"credential_id"`
	Provider      string  `json:"provider"`
	CanonicalHost string  `json:"canonical_host"`
	KeySuffix     string  `json:"key_suffix"`
	Disabled      bool    `json:"disabled"`
	DisableTime   *string `json:"disable_time"`
	CreatedBy     string  `json:"created_by_user_id"`
	CreateTime    string  `json:"create_time"`
	UpdateTime    string  `json:"update_time"`
}

// Paused reports whether the credential is paused (disabled or carrying a disable_time timestamp).
func (c Credential) Paused() bool {
	return c.Disabled || (c.DisableTime != nil && *c.DisableTime != "")
}

// ProviderStatus is one vendor's active credential, if any.
type ProviderStatus struct {
	Provider   string      `json:"provider"`
	Credential *Credential `json:"credential"`
}

// Listing is the body of the list endpoint.
type Listing struct {
	Providers []ProviderStatus `json:"providers"`
}

// TestResult is the outcome of one credential test. StatusCode is set when the vendor answers.
type TestResult struct {
	Outcome    string  `json:"outcome"`
	StatusCode *int    `json:"status_code"`
	Message    *string `json:"message,omitempty"`
}

// Verified reports whether the vendor accepted the credential: it listed models, or completed inference where model
// listing is not available. Every other outcome, including a key restricted from listing models, is not verified.
func (r TestResult) Verified() bool {
	return r.Outcome == string(OutcomeVerified) || r.Outcome == string(OutcomeInferenceVerified)
}

func validPrintableASCII(s string, maxLen int) bool {
	if len(s) == 0 || len(s) > maxLen {
		return false
	}
	for i := range len(s) {
		if b := s[i]; b < 0x21 || b > 0x7e {
			return false
		}
	}
	return true
}

func validTimestamp(s string) bool {
	if !validPrintableASCII(s, 64) {
		return false
	}
	_, err := time.Parse(time.RFC3339Nano, s)
	return err == nil
}

func validCredential(c Credential, expectedProvider Provider) bool {
	p, ok := ParseProvider(c.Provider)
	if !ok || (expectedProvider != "" && p != expectedProvider) {
		return false
	}
	if _, ok := ParseCredentialID(c.CredentialID); !ok {
		return false
	}
	if !ValidHost(p, c.CanonicalHost) || !ValidKeySuffix(c.KeySuffix) {
		return false
	}
	if c.DisableTime != nil && !validTimestamp(*c.DisableTime) {
		return false
	}
	if c.CreateTime != "" && !validTimestamp(c.CreateTime) {
		return false
	}
	if c.UpdateTime != "" && !validTimestamp(c.UpdateTime) {
		return false
	}
	if c.CreatedBy != "" && !validPrintableASCII(c.CreatedBy, 64) {
		return false
	}
	return true
}

func (c Client) path(org string, parts ...string) string {
	p := "/v1/organization/" + url.PathEscape(org) + "/ai-gateway/provider-credentials"
	for _, part := range parts {
		p += "/" + url.PathEscape(part)
	}
	return p
}

func (c Client) itemPath(org, credentialID string) string {
	return "/v1/organization/" + url.PathEscape(org) +
		"/ai-gateway/provider-credential/" + url.PathEscape(credentialID)
}

// List returns every supported vendor's active credential in org, skipping unknown providers so
// adding a provider server-side does not break existing clients.
func (c Client) List(ctx context.Context, org string) (Listing, error) {
	var raw Listing
	if err := c.do(ctx, http.MethodGet, c.path(org), nil, &raw); err != nil {
		return Listing{}, err
	}
	if raw.Providers == nil {
		return Listing{}, ErrUnexpected
	}
	filtered := make([]ProviderStatus, 0, len(raw.Providers))
	for _, p := range raw.Providers {
		prov, ok := ParseProvider(p.Provider)
		if !ok {
			continue
		}
		if p.Credential != nil && !validCredential(*p.Credential, prov) {
			return Listing{}, ErrUnexpected
		}
		filtered = append(filtered, p)
	}
	return Listing{Providers: filtered}, nil
}

// Create stores apiKey as org's initial credential for provider at host.
func (c Client) Create(
	ctx context.Context,
	org string,
	provider Provider,
	host, apiKey string,
) (Credential, error) {
	body := map[string]string{
		"provider":       string(provider),
		"canonical_host": host,
		"api_key":        apiKey,
	}
	var out struct {
		Credential *Credential `json:"credential"`
	}
	if err := c.do(ctx, http.MethodPost, c.path(org), body, &out, apiKey); err != nil {
		return Credential{}, err
	}
	if out.Credential == nil || !validCredential(*out.Credential, provider) ||
		out.Credential.CanonicalHost != host {
		return Credential{}, ErrUnexpected
	}
	return *out.Credential, nil
}

// Replace rotates credentialID in org to apiKey at host, returning the new active credential.
func (c Client) Replace(
	ctx context.Context,
	org, credentialID string,
	provider Provider,
	host, apiKey string,
) (Credential, error) {
	body := map[string]string{"canonical_host": host, "api_key": apiKey}
	var out struct {
		Credential *Credential `json:"credential"`
	}
	if err := c.do(
		ctx,
		http.MethodPut,
		c.itemPath(org, credentialID),
		body,
		&out,
		apiKey,
	); err != nil {
		return Credential{}, err
	}
	if out.Credential == nil || !validCredential(*out.Credential, provider) ||
		out.Credential.CanonicalHost != host {
		return Credential{}, ErrUnexpected
	}
	return *out.Credential, nil
}

// SetDisabled pauses (disabled=true) or resumes (disabled=false) credentialID in org.
func (c Client) SetDisabled(
	ctx context.Context,
	org, credentialID string,
	disabled bool,
) (Credential, error) {
	body := map[string]bool{"disabled": disabled}
	var out struct {
		Credential *Credential `json:"credential"`
	}
	if err := c.do(
		ctx,
		http.MethodPatch,
		c.itemPath(org, credentialID),
		body,
		&out,
	); err != nil {
		return Credential{}, err
	}
	if out.Credential == nil || !validCredential(*out.Credential, "") ||
		out.Credential.CredentialID != credentialID ||
		out.Credential.Disabled != disabled {
		return Credential{}, ErrUnexpected
	}
	return *out.Credential, nil
}

// Delete erases credentialID in org.
func (c Client) Delete(ctx context.Context, org, credentialID string) error {
	return c.do(ctx, http.MethodDelete, c.itemPath(org, credentialID), nil, nil)
}

// TestStored tests the credential identified by credentialID against the vendor without changing it.
func (c Client) TestStored(
	ctx context.Context,
	org string,
	provider Provider,
	credentialID string,
) (TestResult, error) {
	body := map[string]string{
		"mode":          "stored",
		"provider":      string(provider),
		"credential_id": credentialID,
	}
	return c.test(ctx, org, body)
}

// TestCandidate tests apiKey at host against the vendor without storing it.
func (c Client) TestCandidate(
	ctx context.Context,
	org string,
	provider Provider,
	host, apiKey string,
) (TestResult, error) {
	body := map[string]string{
		"mode":           "candidate",
		"provider":       string(provider),
		"canonical_host": host,
		"api_key":        apiKey,
	}
	return c.test(ctx, org, body, apiKey)
}

func (c Client) test(
	ctx context.Context,
	org string,
	body map[string]string,
	secrets ...string,
) (TestResult, error) {
	var out TestResult
	if err := c.do(ctx, http.MethodPost, c.path(org, "test"), body, &out, secrets...); err != nil {
		return TestResult{}, err
	}
	if _, ok := ParseOutcome(out.Outcome); !ok {
		return TestResult{}, ErrUnexpected
	}
	if out.StatusCode != nil && (*out.StatusCode < 100 || *out.StatusCode > 599) {
		return TestResult{}, ErrUnexpected
	}
	if out.Message != nil {
		msg := sanitizeText(*out.Message, c.knownSecrets(secrets))
		if msg == "" {
			out.Message = nil
		} else {
			out.Message = &msg
		}
	}
	return out, nil
}

// requestLimit is the time one request has: the shortest of Timeout, the client's own timeout and
// what ctx has left.
func requestLimit(ctx context.Context, hc *http.Client) time.Duration {
	limit := Timeout
	if hc != nil && hc.Timeout > 0 {
		limit = min(limit, hc.Timeout)
	}
	if deadline, ok := ctx.Deadline(); ok {
		rem := max(time.Until(deadline).Round(time.Millisecond), time.Millisecond)
		limit = min(limit, rem)
	}
	return limit
}

// do sends one request and decodes a 2xx body into out when out is not nil. The token and secrets are redacted from
// any error message the API returns.
func (c Client) do(
	ctx context.Context,
	method, path string,
	body, out any,
	secrets ...string,
) error {
	var reader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(data)
	}
	limit := requestLimit(ctx, c.HTTP)
	ctx, cancel := context.WithTimeout(ctx, Timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, c.BaseURL+path, reader)
	if err != nil {
		return &UnreachableError{BaseURL: c.BaseURL, Err: err, Limit: limit}
	}
	authHeader, _ := authorizationHeader(c.Token)
	req.Header.Set("Authorization", authHeader)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	// The token and any secret must reach only the configured origin, so a 3xx is an error rather than followed.
	hc := http.Client{}
	if c.HTTP != nil {
		hc = *c.HTTP
	}
	hc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := hc.Do(req)
	if err != nil {
		return &UnreachableError{BaseURL: c.BaseURL, Err: err, Limit: limit}
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		data, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBody))
		msg, code := errorMessage(data, c.knownSecrets(secrets))
		return &HTTPError{Status: resp.StatusCode, Message: msg, Code: code}
	}
	if out == nil {
		return nil
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxBody)).Decode(out); err != nil {
		if stalled := (&UnreachableError{BaseURL: c.BaseURL, Err: err, Limit: limit}); stalled.timeout() {
			return stalled
		}
		return ErrUnexpected
	}
	return nil
}

func (c Client) knownSecrets(secrets []string) []string {
	_, authSecret := authorizationHeader(c.Token)
	known := make([]string, 0, len(secrets)+2)
	known = append(known, c.Token)
	if authSecret != c.Token {
		known = append(known, authSecret)
	}
	return append(known, secrets...)
}

func authorizationHeader(token string) (header, secret string) {
	switch {
	case len(token) > len("Bearer ") && strings.EqualFold(token[:len("Bearer ")], "bearer "):
		secret = token[len("Bearer "):]
		return "Bearer " + secret, secret
	case len(token) > len("aivenv1 ") && strings.EqualFold(token[:len("aivenv1 ")], "aivenv1 "):
		secret = token[len("aivenv1 "):]
		return "aivenv1 " + secret, secret
	default:
		return "Bearer " + token, token
	}
}

// credentialText matches what may be a credential in an API message: a bearer or aivenv1 token, a value shaped like a
// known credential, or the value of a field named like one. The name and the scheme word stay.
var credentialText = regexp.MustCompile(
	`(?i)(\b(?:bearer|aivenv1)\s+)\S+|` + redact.Token + `|(["']?` + redact.Name +
		`["']?\s*[:=]\s*)(?:"(?:[^"\\]|\\.)*"|'[^']*'|(?:bearer\s+)?[^\s,;}]+)`,
)

// errorMessage extracts a message and error code from an Aiven API JSON error envelope, then
// strips control characters and redacts credentials.
func errorMessage(data []byte, known []string) (msg, code string) {
	var body struct {
		Message     any `json:"message"`
		Code        any `json:"code"`
		ErrorCode   any `json:"error_code"`
		ProbeResult any `json:"probe_result"`
		Error       any `json:"error"`
		Errors      []struct {
			Message     any `json:"message"`
			ErrorCode   any `json:"error_code"`
			ProbeResult any `json:"probe_result"`
		} `json:"errors"`
	}
	if json.Unmarshal(data, &body) != nil {
		return "", ""
	}
	if len(body.Errors) > 0 {
		code, _ = body.Errors[0].ErrorCode.(string)
	}
	if code == "" {
		code, _ = body.ErrorCode.(string)
	}
	if code == "" {
		code, _ = body.Code.(string)
	}
	msg, _ = body.Message.(string)
	if msg == "" && len(body.Errors) > 0 {
		msg, _ = body.Errors[0].Message.(string)
	}
	if errObj, ok := body.Error.(map[string]any); ok {
		if code == "" {
			code, _ = errObj["code"].(string)
		}
		if msg == "" {
			msg, _ = errObj["message"].(string)
		}
	} else if msg == "" {
		msg, _ = body.Error.(string)
	}
	probeObj, _ := body.ProbeResult.(map[string]any)
	if probeObj == nil && len(body.Errors) > 0 {
		probeObj, _ = body.Errors[0].ProbeResult.(map[string]any)
	}
	if probeText := formatProbeResult(probeObj); probeText != "" {
		switch {
		case msg == "":
			msg = probeText
		case !strings.Contains(msg, probeText):
			msg += "; " + probeText
		}
	}
	return sanitizeText(msg, known), sanitizeCode(code, known)
}

func sanitizeCode(code string, known []string) string {
	if isRecognizedCode(code) {
		return code
	}
	return sanitizeText(code, known)
}

func isRecognizedCode(code string) bool {
	switch code {
	case codeNotOrganizationAdmin,
		CodeValidationFailed,
		CodeNotFound,
		CodeConflict,
		CodeAlreadyExists:
		return true
	default:
		return false
	}
}

func formatProbeResult(d map[string]any) string {
	if d == nil {
		return ""
	}
	outcome, _ := d["outcome"].(string)
	detailMsg, _ := d["message"].(string)
	var parts string
	if outcome != "" {
		parts = outcome
		if sc, ok := d["status_code"].(float64); ok && sc >= 100 && sc <= 599 &&
			sc == float64(int(sc)) {
			parts += " (provider HTTP " + strconv.Itoa(int(sc)) + ")"
		}
	}
	switch {
	case parts != "" && detailMsg != "":
		return parts + ": " + detailMsg
	case parts != "":
		return parts
	default:
		return detailMsg
	}
}

func sanitizeText(msg string, known []string) string {
	// CSI and control/bidi characters go before redaction: one inside a credential would otherwise
	// split it or hide its tail.
	msg = strings.TrimSpace(redact.Display(msg))
	for _, k := range known {
		if k != "" {
			msg = strings.ReplaceAll(msg, k, "[redacted]")
		}
	}
	msg = redact.JWS(msg, func(string) string { return "[redacted]" })
	msg = credentialText.ReplaceAllStringFunc(msg, func(m string) string {
		sub := credentialText.FindStringSubmatch(m)
		return sub[1] + sub[2] + "[redacted]"
	})
	if runes := []rune(msg); len(runes) > maxMessage {
		msg = string(runes[:maxMessage]) + "…"
	}
	return msg
}
