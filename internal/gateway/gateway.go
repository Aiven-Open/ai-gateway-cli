// Copyright (c) 2026 Aiven, Helsinki, Finland. https://aiven.io/

// Package gateway reads the key's model table from AI Gateway `GET /v1/models` and checks the key can complete.
package gateway

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/aiven-open/ai-gateway-cli/internal/config"
	"github.com/aiven-open/ai-gateway-cli/internal/models"
	"github.com/aiven-open/ai-gateway-cli/internal/redact"
)

// Timeout bounds every gateway call.
const Timeout = 10 * time.Second

// MaxRetryAfter caps transient 429 Retry-After delays parsed from gateway headers.
const MaxRetryAfter = 300 * time.Second

const maxBody = 10 << 20

// ProbeMaxTokens is the probe output budget: it is the measured minimum of a reasoning model the gateway serves,
// and smaller budgets are rejected. A model needing more than ProbeMaxTokens is not covered by this check.
const ProbeMaxTokens = 16

var (
	// ErrUnauthorized is a 401: the key is unknown, revoked or expired.
	ErrUnauthorized = errors.New("key rejected by gateway (401)")
	// ErrProviderCredentialDisabled is a 403 when the organization's provider API key is paused.
	ErrProviderCredentialDisabled = errors.New("provider API key is paused (403)")
	// ErrUpstreamProviderAuth is a 403 when the upstream provider rejected the org's vendor
	// credential.
	ErrUpstreamProviderAuth = errors.New(
		"organization provider credential rejected upstream; " +
			"ask an organization administrator to test or rotate it (403)",
	)
	// ErrUpstreamQuotaExceeded is a terminal 429 when upstream provider quota or billing is exhausted.
	ErrUpstreamQuotaExceeded = errors.New(
		"upstream provider quota or billing exhausted; do not auto-retry (429)",
	)
	// ErrBudgetExceeded is a terminal 429 when a gateway budget limit is exceeded.
	ErrBudgetExceeded = errors.New(
		"gateway budget exceeded; do not auto-retry (429)",
	)
	// ErrRateLimited is a transient 429 rate limit from the gateway or upstream provider.
	ErrRateLimited = errors.New("gateway returned HTTP 429")
	// ErrNoModels means the key is valid but grants nothing.
	ErrNoModels = errors.New("key grants no models")
	// ErrUnexpected means a 2xx body without a `data` array.
	ErrUnexpected = errors.New("unexpected response from gateway")
)

// UnreachableError is a transport failure (DNS, refused, timeout).
type UnreachableError struct {
	BaseURL string
	Err     error
	// Limit is how long the request was allowed to take.
	Limit time.Duration
}

func (e *UnreachableError) Error() string {
	if e.Timeout() {
		return fmt.Sprintf("the gateway at %s did not answer within %s", e.BaseURL, e.Limit)
	}
	cause := e.Err
	if ue := new(url.Error); errors.As(cause, &ue) {
		cause = ue.Err // the request URL is already in the message
	}
	return "cannot reach gateway at " + e.BaseURL + ": " + cause.Error()
}
func (e *UnreachableError) Unwrap() error { return e.Err }

// Timeout reports whether the request ran out of its time rather than failing to connect.
func (e *UnreachableError) Timeout() bool {
	var ne net.Error
	return e.Limit > 0 && errors.As(e.Err, &ne) && ne.Timeout()
}

// requestLimit is the time one request has: the shortest of Timeout, the client's own timeout and what ctx has left.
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

// HTTPError retains bounded, credential-redacted gateway error details.
type HTTPError struct {
	Status      int
	Code        string
	Message     string
	RetryAfter  time.Duration
	shouldRetry *bool
	wireCode    string
}

func (e *HTTPError) classified() error {
	switch e.Status {
	case http.StatusUnauthorized:
		return ErrUnauthorized
	case http.StatusForbidden:
		switch e.wireCode {
		case "provider_credential_disabled":
			return ErrProviderCredentialDisabled
		case "upstream_provider_auth_error":
			return ErrUpstreamProviderAuth
		}
	case http.StatusTooManyRequests:
		if e.wireCode == "budget_exceeded" {
			return ErrBudgetExceeded
		}
		if e.wireCode == "upstream_quota_exceeded" || (e.shouldRetry != nil && !*e.shouldRetry) {
			return ErrUpstreamQuotaExceeded
		}
		return ErrRateLimited
	}
	return nil
}

// Retryable reports whether the failure is a transient 429 rate limit rather than terminal quota
// exhaustion or an authentication/policy refusal.
func (e *HTTPError) Retryable() bool {
	return e.Status == http.StatusTooManyRequests && errors.Is(e.classified(), ErrRateLimited)
}

func (e *HTTPError) Error() string {
	text := fmt.Sprintf("gateway returned HTTP %d", e.Status)
	switch c := e.classified(); {
	case c != nil && !errors.Is(c, ErrRateLimited):
		text = c.Error()
	case e.Status == http.StatusTooManyRequests && e.RetryAfter > 0:
		text = fmt.Sprintf("gateway returned HTTP 429 (retry after %s)", e.RetryAfter)
	}
	if e.Message != "" {
		text += ": " + e.Message
	}
	if runes := []rune(text); len(runes) > 600 {
		text = string(runes[:599]) + "…"
	}
	return text
}

// Unwrap classifies HTTP 401 and provider-credential 403/429 responses into package sentinels.
func (e *HTTPError) Unwrap() error { return e.classified() }

// NewHTTPClient returns the client the launcher uses unless a caller injects one.
func NewHTTPClient() *http.Client { return &http.Client{Timeout: Timeout} }

// ProjectHeader selects which of the caller's Aiven projects a sign-in token's request is for, when it has several.
const ProjectHeader = "X-Aiven-Project"

// ValidProject reports whether id can be sent as ProjectHeader.
func ValidProject(id string) bool { return config.ValidUUID(id) }

// Client talks to one gateway.
type Client struct {
	HTTP    *http.Client
	BaseURL string
	// Project, when set, is the project UUID every request sends as ProjectHeader; empty sends none.
	Project string
}

type modelEntry struct {
	ID string `json:"id"`
	// OwnedBy is the OpenAI-shaped owner; the gateway fills it from the model's creator.
	OwnedBy       string          `json:"owned_by"`
	Provider      string          `json:"provider"`
	DisplayName   string          `json:"display_name"`
	BillingSource string          `json:"billing_source"`
	Type          json.RawMessage `json:"type"`
	Context       *float64        `json:"context_window_tokens"`
	MaxInput      *float64        `json:"max_input_tokens"`
	MaxOut        *float64        `json:"max_output_tokens"`
	InUSD1M       *float64        `json:"input_usd_per_million_tokens"`
	OutUSD1M      *float64        `json:"output_usd_per_million_tokens"`
	CacheRead     *float64        `json:"cache_read_usd_per_million_tokens"`
	CacheWrite    *float64        `json:"cache_write_usd_per_million_tokens"`
}

// Models fetches every model the gateway lists for key, and for Project when one is set.
// The key travels only in the Authorization header.
func (c Client) Models(ctx context.Context, key string) ([]models.Model, error) {
	limit := requestLimit(ctx, c.HTTP)
	resp, err := c.do(ctx, http.MethodGet, "/v1/models", key, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	list, err := decode(io.LimitReader(resp.Body, maxBody))
	if err != nil {
		if stalled := (&UnreachableError{BaseURL: c.BaseURL, Err: err, Limit: limit}); stalled.Timeout() {
			return nil, stalled
		}
		if errors.Is(err, ErrNoModels) {
			return nil, err
		}
		return nil, ErrUnexpected
	}
	return list, nil
}

// Probe sends one minimal request on protocol, for Project when one is set. It does not test native client
// requests.
func (c Client) Probe(
	ctx context.Context,
	key, model string,
	protocol models.Protocol,
) (int, error) {
	payload := map[string]any{"model": model}
	path, field := "", ""
	switch protocol {
	case models.ChatCompletions, models.Messages:
		payload["messages"] = []map[string]string{{"role": "user", "content": "hi"}}
		payload["max_tokens"] = ProbeMaxTokens
		path, field = "/v1/chat/completions", "choices"
		if protocol == models.Messages {
			path, field = "/v1/messages", "content"
		}
	case models.Responses:
		payload["input"], payload["max_output_tokens"] = "hi", ProbeMaxTokens
		path, field = "/v1/responses", "output"
	default:
		return 0, fmt.Errorf("unresolved inference protocol")
	}
	body, _ := json.Marshal(payload)
	limit := requestLimit(ctx, c.HTTP)
	resp, err := c.do(ctx, http.MethodPost, path, key, bytes.NewReader(body))
	if err != nil {
		var he *HTTPError
		if errors.As(err, &he) {
			return he.Status, err
		}
		return 0, err
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if err != nil {
		// A body that stops arriving in time is the same failure as headers that never come.
		if stalled := (&UnreachableError{BaseURL: c.BaseURL, Err: err, Limit: limit}); stalled.Timeout() {
			return resp.StatusCode, stalled
		}
		return resp.StatusCode, fmt.Errorf("read basic check response: %w", err)
	}
	var envelope map[string]json.RawMessage
	if json.Unmarshal(data, &envelope) != nil {
		return resp.StatusCode, ErrUnexpected
	}
	if value, exists := envelope["error"]; exists &&
		!bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
		return resp.StatusCode, newHTTPError(resp.StatusCode, resp.Header, data, key)
	}
	var result []json.RawMessage
	if value := envelope[field]; len(value) == 0 || string(value) == "null" ||
		json.Unmarshal(value, &result) != nil {
		return resp.StatusCode, ErrUnexpected
	}
	return resp.StatusCode, nil
}

// do sends one request with key as Bearer, and Project as ProjectHeader, and maps 401, other non-2xx and transport
// failures to the package errors.
func (c Client) do(
	ctx context.Context,
	method, path, key string,
	body io.Reader,
) (*http.Response, error) {
	if c.Project != "" && !ValidProject(c.Project) {
		return nil, errors.New("the project must be a UUID")
	}
	limit := requestLimit(ctx, c.HTTP)
	ctx, cancel := context.WithTimeout(ctx, Timeout)
	// A returned body is read by the caller; keep cancellation tied to its close.
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(c.BaseURL, "/")+path, body)
	if err != nil {
		cancel()
		return nil, &UnreachableError{BaseURL: c.BaseURL, Err: err}
	}
	req.Header.Set("Authorization", "Bearer "+key)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.Project != "" {
		req.Header.Set(ProjectHeader, c.Project)
	}
	if path == "/v1/messages" {
		req.Header.Set("anthropic-version", "2023-06-01")
	}
	// The key and project must reach only the configured host, so a 3xx surfaces as an HTTPError instead of being
	// followed.
	hc := http.Client{}
	if c.HTTP != nil {
		hc = *c.HTTP
	}
	hc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := hc.Do(req)
	if err != nil {
		cancel()
		return nil, &UnreachableError{BaseURL: c.BaseURL, Err: err, Limit: limit}
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		data, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
		cancel()
		return nil, newHTTPError(resp.StatusCode, resp.Header, data, key)
	}
	resp.Body = &cancelBody{ReadCloser: resp.Body, cancel: cancel}
	return resp, nil
}

type cancelBody struct {
	io.ReadCloser
	cancel context.CancelFunc
}

func (b *cancelBody) Close() error {
	defer b.cancel()
	return b.ReadCloser.Close()
}

func newHTTPError(status int, header http.Header, data []byte, key string) *HTTPError {
	wireCode, code, msg := parseErrorPayload(data, key)
	var shouldRetry *bool
	var retryAfter time.Duration
	if header != nil {
		if raw := strings.TrimSpace(header.Get("X-Should-Retry")); raw != "" {
			if b, err := strconv.ParseBool(raw); err == nil {
				shouldRetry = &b
			}
		}
		if status == http.StatusTooManyRequests &&
			wireCode != "upstream_quota_exceeded" &&
			wireCode != "budget_exceeded" &&
			(shouldRetry == nil || *shouldRetry) {
			retryAfter = parseRetryAfter(header, time.Now())
		}
	}
	return &HTTPError{
		Status:      status,
		Code:        code,
		Message:     msg,
		RetryAfter:  retryAfter,
		shouldRetry: shouldRetry,
		wireCode:    wireCode,
	}
}

func parseRetryAfter(header http.Header, now time.Time) time.Duration {
	raw := strings.TrimSpace(header.Get("Retry-After"))
	if raw == "" {
		return 0
	}
	if secs, err := strconv.ParseInt(raw, 10, 64); err == nil {
		if secs <= 0 {
			return 0
		}
		if secs >= int64(MaxRetryAfter/time.Second) {
			return MaxRetryAfter
		}
		return time.Duration(secs) * time.Second
	}
	if dateHdr := strings.TrimSpace(header.Get("Date")); dateHdr != "" {
		if serverNow, err := http.ParseTime(dateHdr); err == nil {
			now = serverNow
		}
	}
	when, err := http.ParseTime(raw)
	if err != nil {
		return 0
	}
	delay := when.Sub(now)
	if delay <= 0 {
		return 0
	}
	if delay >= MaxRetryAfter {
		return MaxRetryAfter
	}
	return ((delay + time.Second - 1) / time.Second) * time.Second
}

func sanitizeErrorText(text, key string) string {
	// CSI and control/bidi characters go before redaction: one inside a credential would otherwise
	// split it or hide its tail.
	return redactErrorText(redact.Display(text), key)
}

// redactErrorText masks key and credential-shaped text in text that redact.Display has already cleaned.
func redactErrorText(text, key string) string {
	text = strings.TrimSpace(text)
	if key != "" {
		text = strings.ReplaceAll(text, key, "[redacted]")
	}
	return redact.MaskCredentialText(text, "[redacted]")
}

func isRecognizedWireCode(code string) bool {
	switch code {
	case "provider_credential_disabled",
		"upstream_provider_auth_error",
		"upstream_quota_exceeded",
		"budget_exceeded",
		"web_search_not_supported_with_provider_credential":
		return true
	default:
		return false
	}
}

func decodeJSONString(raw json.RawMessage) (string, bool) {
	if len(raw) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return "", false
	}
	var s string
	if json.Unmarshal(raw, &s) != nil {
		return "", false
	}
	return s, true
}

func parseErrorPayload(data []byte, key string) (wireCode, code, message string) {
	var body struct {
		Message json.RawMessage `json:"message"`
		Code    json.RawMessage `json:"code"`
		Error   json.RawMessage `json:"error"`
	}
	if json.Unmarshal(data, &body) != nil {
		return "", "", ""
	}
	rawMsg, _ := decodeJSONString(body.Message)
	rawCode, _ := decodeJSONString(body.Code)
	if len(body.Error) != 0 && !bytes.Equal(bytes.TrimSpace(body.Error), []byte("null")) {
		var str string
		var nested struct {
			Message json.RawMessage `json:"message"`
			Code    json.RawMessage `json:"code"`
		}
		if json.Unmarshal(body.Error, &str) == nil {
			rawMsg = str
		} else if json.Unmarshal(body.Error, &nested) == nil {
			rawMsg, _ = decodeJSONString(nested.Message)
			if c, ok := decodeJSONString(nested.Code); ok {
				rawCode = c
			}
		}
	}
	// Match recognized wire codes on the raw token before display redaction so keys like
	// "provider" cannot corrupt classification or treat fixed codes as credential field names.
	if isRecognizedWireCode(rawCode) {
		wireCode = rawCode
		code = rawCode
		msg := sanitizeErrorText(rawMsg, key)
		if msg != "" {
			message = code + ": " + msg
		} else {
			message = code
		}
	} else {
		cleanCode, cleanMsg := redact.Display(rawCode), redact.Display(rawMsg)
		code = redactErrorText(cleanCode, key)
		// Joined before redaction: a code such as api_key marks the message after it as a credential.
		message = cleanMsg
		if cleanCode != "" && cleanMsg != "" {
			message = cleanCode + ": " + cleanMsg
		} else if cleanCode != "" {
			message = cleanCode
		}
		message = redactErrorText(message, key)
	}
	runes := []rune(message)
	if len(runes) > 512 {
		message = string(runes[:512]) + "…"
	}
	return wireCode, code, message
}

func parseBillingSource(raw string) models.BillingSource {
	clean := strings.TrimSpace(label(raw))
	if clean == "" || strings.EqualFold(clean, string(models.BillingSourceAiven)) {
		return models.BillingSourceAiven
	}
	if strings.EqualFold(clean, string(models.BillingSourceProvider)) {
		return models.BillingSourceProvider
	}
	return models.BillingSource(strings.ToLower(clean))
}

func decode(r io.Reader) ([]models.Model, error) {
	var body struct {
		Data *[]modelEntry `json:"data"`
	}
	if err := json.NewDecoder(r).Decode(&body); err != nil {
		return nil, err
	}
	if body.Data == nil {
		return nil, ErrUnexpected
	}
	if len(*body.Data) == 0 {
		return nil, ErrNoModels
	}
	out := make([]models.Model, 0, len(*body.Data))
	for _, e := range *body.Data {
		out = append(out, models.Model{
			Alias:           e.ID,
			Owner:           label(e.OwnedBy),
			Name:            label(e.DisplayName),
			Provider:        label(e.Provider),
			BillingSource:   parseBillingSource(e.BillingSource),
			Type:            modelType(e.Type),
			InUSD1M:         price(e.InUSD1M),
			OutUSD1M:        price(e.OutUSD1M),
			CacheReadUSD1M:  price(e.CacheRead),
			CacheWriteUSD1M: price(e.CacheWrite),
			MaxOutput:       floor(e.MaxOut),
			// A listing may carry only `max_input_tokens`.
			Context: cmp.Or(floor(e.Context), floor(e.MaxInput)),
		})
	}
	return out, nil
}

// modelType is an entry's listed type, lower-cased, or nil when the entry omits the field or sends
// null or an empty string (allowing alias fallback for partial or older catalogues). A non-string
// value (such as a number or object) is treated as an unrecognized non-chat type rather than falling
// back to alias inference.
func modelType(raw json.RawMessage) *string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil
	}
	s, ok := decodeJSONString(trimmed)
	if !ok {
		return new("invalid")
	}
	clean := strings.ToLower(label(s))
	if clean == "" {
		return nil
	}
	return new(clean)
}

// label keeps catalogue text meant only for display, dropping control characters so a hostile entry cannot move the
// cursor or recolour the terminal. Ids are not passed through it: configuration and argv need them exactly.
func label(s string) string { return strings.TrimSpace(redact.Display(s)) }

// price keeps finite, non-negative rates, including an explicit zero.
func price(f *float64) *float64 {
	if f == nil || *f < 0 || math.IsInf(*f, 0) || math.IsNaN(*f) {
		return nil
	}
	return f
}

func floor(f *float64) *int {
	if f == nil {
		return nil
	}
	n := int(math.Floor(*f))
	if n <= 0 {
		return nil
	}
	return &n
}
