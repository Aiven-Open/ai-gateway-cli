// Copyright (c) 2026 Aiven, Helsinki, Finland. https://aiven.io/

package gateway_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aiven-open/ai-gateway-cli/internal/gateway"
	"github.com/aiven-open/ai-gateway-cli/internal/models"
)

func TestModelsContextWindowFallsBackToMaxInput(t *testing.T) {
	cases := []struct {
		name, fields string
		context      *int
	}{
		{"context window alone", `"context_window_tokens":262144.9`, ptr(262144)},
		{"max input alone", `"max_input_tokens":163840`, ptr(163840)},
		{"null context window", `"context_window_tokens":null,"max_input_tokens":163840`, ptr(163840)},
		{
			"zero context window falls back",
			`"context_window_tokens":0,"max_input_tokens":163840`,
			ptr(163840),
		},
		{
			"negative context window falls back",
			`"context_window_tokens":-100,"max_input_tokens":163840`,
			ptr(163840),
		},
		{
			"context window wins",
			`"context_window_tokens":1000000,"max_input_tokens":200000`,
			ptr(1000000),
		},
		{"zero ignored", `"max_input_tokens":0`, nil},
		{"negative ignored", `"context_window_tokens":-5,"max_input_tokens":-1`, nil},
		{"neither", `"object":"model"`, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write([]byte(`{"data":[{"id":"claude-sonnet",` + tc.fields + `}]}`))
			}))
			defer srv.Close()
			ms, err := gateway.Client{
				HTTP:    gateway.NewHTTPClient(),
				BaseURL: srv.URL,
			}.Models(
				t.Context(),
				"sk",
			)
			if err != nil {
				t.Fatal(err)
			}
			if got := ms[0]; !reflect.DeepEqual(got.Context, tc.context) {
				t.Errorf("Context = %v, want %v", deref(got.Context), deref(tc.context))
			}
		})
	}
}

func ptr(n int) *int { return &n }

func fptr(f float64) *float64 { return &f }

func deref(p *int) any {
	if p == nil {
		return nil
	}
	return *p
}

func TestRedirectIsNotFollowedAndKeyNotForwarded(t *testing.T) {
	var hits atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
	}))
	defer other.Close()
	redirector := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+"/v1/models", http.StatusTemporaryRedirect)
	}))
	defer redirector.Close()

	c := gateway.Client{HTTP: redirector.Client(), BaseURL: redirector.URL}
	_, err := c.Models(t.Context(), "sk-secret")

	var httpErr *gateway.HTTPError
	if !errors.As(err, &httpErr) || httpErr.Status != http.StatusTemporaryRedirect {
		t.Fatalf("err = %v, want HTTPError 307", err)
	}
	if hits.Load() != 0 {
		t.Fatalf("redirect target received %d requests, want 0", hits.Load())
	}
}

func TestProbeSendsMinimalCompletionAndMapsStatus(t *testing.T) {
	cases := []struct {
		status int
		check  func(error) bool
	}{
		{200, func(err error) bool { return err == nil }},
		{401, func(err error) bool { return errors.Is(err, gateway.ErrUnauthorized) }},
		{
			500,
			func(err error) bool { var h *gateway.HTTPError; return errors.As(err, &h) && h.Status == 500 },
		},
		{
			302,
			func(err error) bool { var h *gateway.HTTPError; return errors.As(err, &h) && h.Status == 302 },
		},
	}
	for _, tc := range cases {
		t.Run(http.StatusText(tc.status), func(t *testing.T) {
			var got string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, _ := io.ReadAll(r.Body)
				got = r.Method + " " + r.URL.Path + " " + r.Header.Get("Authorization") + " " + string(body)
				w.Header().Set("Location", "/elsewhere")
				w.WriteHeader(tc.status)
				if tc.status == 200 {
					_, _ = w.Write([]byte(`{"choices":[]}`))
				}
			}))
			defer srv.Close()
			_, err := gateway.Client{
				HTTP:    gateway.NewHTTPClient(),
				BaseURL: srv.URL,
			}.Probe(
				t.Context(),
				"sk",
				"m\"1",
				models.ChatCompletions,
			)
			if !tc.check(err) {
				t.Fatalf("err = %v", err)
			}
			want := `POST /v1/chat/completions Bearer sk {"max_tokens":16,"messages":[{"content":"hi","role":"user"}],"model":"m\"1"}`
			if got != want {
				t.Errorf("request = %s, want %s", got, want)
			}
		})
	}
	srv := httptest.NewServer(http.NotFoundHandler())
	srv.Close()
	var unreachable *gateway.UnreachableError
	if _, err := (gateway.Client{HTTP: gateway.NewHTTPClient(), BaseURL: srv.URL}).Probe(
		t.Context(),
		"sk",
		"m",
		models.ChatCompletions,
	); !errors.As(
		err,
		&unreachable,
	) {
		t.Fatalf("closed server: err = %v, want UnreachableError", err)
	}
}

// A model may require a minimum output budget, as ergo-1.0 does on ai.aiven.io at
// 16 tokens; the probe must send enough that the check does not reject it.
func TestProbeBudgetSatisfiesAMinimumOutputBudgetModel(t *testing.T) {
	const minimum = 16
	for _, tc := range []struct {
		name     string
		protocol models.Protocol
		field    string
		body     string
	}{
		{"chat completions", models.ChatCompletions, "max_tokens", `{"choices":[]}`},
		{"messages", models.Messages, "max_tokens", `{"content":[]}`},
		{"responses", models.Responses, "max_output_tokens", `{"output":[]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var sent int
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var payload map[string]any
				_ = json.NewDecoder(r.Body).Decode(&payload)
				budget, _ := payload[tc.field].(float64)
				sent = int(budget)
				if sent < minimum {
					w.WriteHeader(http.StatusBadRequest)
					_, _ = w.Write([]byte(`{"error":{"message":"minimum output budget not met"}}`))
					return
				}
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()
			_, err := gateway.Client{HTTP: gateway.NewHTTPClient(), BaseURL: srv.URL}.
				Probe(t.Context(), "sk", "model", tc.protocol)
			if err != nil {
				t.Fatalf("Probe sent %d tokens, below the model's minimum %d: %v", sent, minimum, err)
			}
		})
	}
}

func TestModelsDecodesMaxOutput(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(
			[]byte(
				`{"data":[{"id":"claude-sonnet","max_output_tokens":64000.9},{"id":"gpt-sol","max_output_tokens":0},{"id":"glm"}]}`,
			),
		)
	}))
	defer srv.Close()
	ms, err := gateway.Client{
		HTTP:    gateway.NewHTTPClient(),
		BaseURL: srv.URL,
	}.Models(
		t.Context(),
		"sk",
	)
	if err != nil || !reflect.DeepEqual(ms[0].MaxOutput, ptr(64000)) || ms[1].MaxOutput != nil ||
		ms[2].MaxOutput != nil {
		t.Fatalf(
			"err = %v, MaxOutputs = %v %v %v",
			err,
			deref(ms[0].MaxOutput),
			deref(ms[1].MaxOutput),
			deref(ms[2].MaxOutput),
		)
	}
}

// Owner and display name are decoded verbatim apart from what could move or recolour a terminal.
func TestModelsDecodesOwnerAndDisplayNameWithoutControlCharacters(t *testing.T) {
	cases := []struct{ name, fields, owner, display string }{
		{"absent", `"object":"model"`, "", ""},
		{
			"plain",
			`"owned_by":"Anthropic","display_name":"Claude Sonnet 5.5"`,
			"Anthropic",
			"Claude Sonnet 5.5",
		},
		{
			"escape sequences",
			`"owned_by":"\u001b[31mEvil","display_name":"Name\u001b]0;title\u0007\r\n"`,
			"[31mEvil",
			"Name]0;title",
		},
		{"bidi override", `"display_name":"abc\u202edcba"`, "", "abcdcba"},
		{"padding", `"owned_by":"  zai  "`, "zai", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write([]byte(`{"data":[{"id":"claude-sonnet",` + tc.fields + `}]}`))
			}))
			defer srv.Close()
			ms, err := gateway.Client{
				HTTP:    gateway.NewHTTPClient(),
				BaseURL: srv.URL,
			}.Models(
				t.Context(),
				"sk",
			)
			if err != nil {
				t.Fatal(err)
			}
			if ms[0].Owner != tc.owner || ms[0].Name != tc.display {
				t.Errorf("owner %q, name %q; want %q, %q", ms[0].Owner, ms[0].Name, tc.owner, tc.display)
			}
		})
	}
}

func TestProbeTimeoutNamesTheLimit(t *testing.T) {
	release := make(chan struct{}) // the handler never reads the body, so it learns of no hang-up
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-release }))
	defer srv.Close()
	defer close(release)
	c := gateway.Client{HTTP: &http.Client{Timeout: 50 * time.Millisecond}, BaseURL: srv.URL}
	_, err := c.Probe(t.Context(), "sk", "m", models.Messages)
	var unreachable *gateway.UnreachableError
	if !errors.As(err, &unreachable) || !unreachable.Timeout() {
		t.Fatalf("err = %v, want a timed-out UnreachableError", err)
	}
	if want := "the gateway at " + srv.URL + " did not answer within 50ms"; err.Error() != want {
		t.Errorf("err = %q, want %q", err, want)
	}
}

func TestProbeLimitFollowsShorterContext(t *testing.T) {
	for _, tc := range []struct {
		name    string
		timeout time.Duration
		maxWant time.Duration
	}{
		{"50ms context", 50 * time.Millisecond, 50 * time.Millisecond},
		{"sub-ms context clamps positive", 200 * time.Microsecond, time.Millisecond},
	} {
		t.Run(tc.name, func(t *testing.T) {
			release := make(chan struct{})
			srv := httptest.NewServer(
				http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-release }),
			)
			defer srv.Close()
			defer close(release)
			ctx, cancel := context.WithTimeout(t.Context(), tc.timeout)
			defer cancel()
			_, err := gateway.Client{
				HTTP:    &http.Client{},
				BaseURL: srv.URL,
			}.Probe(
				ctx,
				"sk",
				"m",
				models.Messages,
			)
			var unreachable *gateway.UnreachableError
			if !errors.As(err, &unreachable) || !unreachable.Timeout() ||
				unreachable.Limit <= 0 || unreachable.Limit > tc.maxWant {
				t.Fatalf("err = %v, want a timeout with 0 < limit <= %s", err, tc.maxWant)
			}
		})
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestModelsBodyTimeoutReturnsUnreachableTimeout(t *testing.T) {
	headersFlushed := make(chan struct{})
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, `{"data":[`)
		w.(http.Flusher).Flush()
		close(headersFlushed)
		<-release
	}))
	defer srv.Close()
	defer close(release)
	var gotHeaders atomic.Bool
	base := srv.Client().Transport
	hc := &http.Client{
		Timeout: 50 * time.Millisecond,
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			resp, err := base.RoundTrip(req)
			if err == nil && resp.StatusCode == http.StatusOK {
				gotHeaders.Store(true)
			}
			return resp, err
		}),
	}
	c := gateway.Client{HTTP: hc, BaseURL: srv.URL}
	_, err := c.Models(t.Context(), "sk")
	<-headersFlushed
	if !gotHeaders.Load() {
		t.Fatal("request timed out before receiving HTTP 200 response headers")
	}
	var unreachable *gateway.UnreachableError
	if !errors.As(err, &unreachable) || !unreachable.Timeout() {
		t.Fatalf("err = %v, want a timed-out UnreachableError", err)
	}
	if want := "the gateway at " + srv.URL + " did not answer within 50ms"; err.Error() != want {
		t.Errorf("err = %q, want %q", err, want)
	}
}

func TestModelsDecodesFirstDocumentWithoutWaitingForEOF(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, `{"data":[{"id":"claude-sonnet"}]}`)
		w.(http.Flusher).Flush()
		<-release
	}))
	defer srv.Close()
	defer close(release)
	c := gateway.Client{HTTP: &http.Client{Timeout: 50 * time.Millisecond}, BaseURL: srv.URL}
	list, err := c.Models(t.Context(), "sk")
	if err != nil {
		t.Fatalf("Models = %v, want decoded list", err)
	}
	if len(list) != 1 || list[0].Alias != "claude-sonnet" {
		t.Fatalf("list = %#v, want [claude-sonnet]", list)
	}
}

// A body cut short is a broken response, not an unreachable gateway.
func TestProbeKeepsTruncatedBodyApartFromTimeout(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", "100")
		_, _ = w.Write([]byte("{"))
	}))
	defer srv.Close()
	status, err := gateway.Client{HTTP: srv.Client(), BaseURL: srv.URL}.Probe(
		t.Context(), "sk", "m", models.Messages,
	)
	var unreachable *gateway.UnreachableError
	if status != http.StatusOK || err == nil || errors.As(err, &unreachable) ||
		!strings.Contains(err.Error(), "read basic check response") {
		t.Fatalf("status %d, err = %v", status, err)
	}
}

func TestModelsDecodesPricesAndDropsNegativeOnes(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"data":[` +
			`{"id":"claude-sonnet","input_usd_per_million_tokens":3,` +
			`"output_usd_per_million_tokens":15,"cache_read_usd_per_million_tokens":0.3,` +
			`"cache_write_usd_per_million_tokens":3.75},` +
			`{"id":"gpt-sol","input_usd_per_million_tokens":-1,` +
			`"output_usd_per_million_tokens":0,"cache_read_usd_per_million_tokens":-1,` +
			`"cache_write_usd_per_million_tokens":0},` +
			`{"id":"glm","input_usd_per_million_tokens":0,"output_usd_per_million_tokens":-1}]}`))
	}))
	defer srv.Close()
	ms, err := gateway.Client{HTTP: gateway.NewHTTPClient(), BaseURL: srv.URL}.Models(
		t.Context(), "sk",
	)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(ms[0].InUSD1M, fptr(3)) || !reflect.DeepEqual(ms[0].OutUSD1M, fptr(15)) {
		t.Errorf("claude-sonnet base prices = %v %v", ms[0].InUSD1M, ms[0].OutUSD1M)
	}
	if ms[1].InUSD1M != nil || !reflect.DeepEqual(ms[1].OutUSD1M, fptr(0)) {
		t.Errorf("gpt-sol base prices = %v %v", ms[1].InUSD1M, ms[1].OutUSD1M)
	}
	if !reflect.DeepEqual(ms[2].InUSD1M, fptr(0)) || ms[2].OutUSD1M != nil {
		t.Errorf("glm base prices = %v %v", ms[2].InUSD1M, ms[2].OutUSD1M)
	}
	if !reflect.DeepEqual(ms[0].CacheReadUSD1M, fptr(0.3)) ||
		!reflect.DeepEqual(ms[0].CacheWriteUSD1M, fptr(3.75)) {
		t.Errorf("claude-sonnet cache prices = %v %v", ms[0].CacheReadUSD1M, ms[0].CacheWriteUSD1M)
	}
	if ms[1].CacheReadUSD1M != nil || !reflect.DeepEqual(ms[1].CacheWriteUSD1M, fptr(0.0)) {
		t.Errorf("gpt-sol cache prices = %v %v", ms[1].CacheReadUSD1M, ms[1].CacheWriteUSD1M)
	}
	if ms[2].CacheReadUSD1M != nil || ms[2].CacheWriteUSD1M != nil {
		t.Errorf("glm cache prices = %v %v", ms[2].CacheReadUSD1M, ms[2].CacheWriteUSD1M)
	}
}

func TestModelsDecodesBillingSourceAndNullablePrices(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"data":[` +
			`{"id":"aiven-model","owned_by":"Aiven",` +
			`"input_usd_per_million_tokens":0,"output_usd_per_million_tokens":0},` +
			`{"id":"claude-sonnet-5-5","owned_by":"anthropic","billing_source":"provider",` +
			`"input_usd_per_million_tokens":null,"output_usd_per_million_tokens":null},` +
			`{"id":"gpt-6.1-sol","owned_by":"OpenAI","provider":"openai",` +
			`"billing_source":"provider",` +
			`"input_usd_per_million_tokens":0,"output_usd_per_million_tokens":0},` +
			`{"id":"deepseek-v3.2","owned_by":"deepseek","billing_source":"aiven",` +
			`"input_usd_per_million_tokens":0.15,"output_usd_per_million_tokens":0.6},` +
			`{"id":"evil-provider","provider":"openai\u001b[31m","billing_source":"provider\u0007"},` +
			`{"id":"unknown-source","owned_by":"Aiven","billing_source":"customer",` +
			`"input_usd_per_million_tokens":0,"output_usd_per_million_tokens":0}` +
			`]}`))
	}))
	defer srv.Close()

	ms, err := gateway.Client{HTTP: gateway.NewHTTPClient(), BaseURL: srv.URL}.Models(
		t.Context(),
		"sk",
	)
	if err != nil {
		t.Fatalf("Models() error = %v", err)
	}
	if len(ms) != 6 {
		t.Fatalf("len(ms) = %d, want 6", len(ms))
	}

	// Paid router aiven-model with zero prices defaults to aiven and is unlabelled, never "Free".
	if ms[0].BillingSource != models.BillingSourceAiven || ms[0].BillingLabel() != "" ||
		ms[0].Priced() {
		t.Errorf("router model = %+v (label %q)", ms[0], ms[0].BillingLabel())
	}

	// Provider-billed Anthropic with null prices -> "Billed by Anthropic", nil prices, not Priced().
	if ms[1].BillingSource != models.BillingSourceProvider ||
		ms[1].InUSD1M != nil || ms[1].OutUSD1M != nil ||
		ms[1].BillingLabel() != "Billed by Anthropic" || ms[1].Priced() {
		t.Errorf("provider anthropic = %+v (label %q)", ms[1], ms[1].BillingLabel())
	}

	// Provider-billed OpenAI with numeric 0 prices -> "Billed by OpenAI", NEVER "Free".
	if ms[2].BillingSource != models.BillingSourceProvider ||
		ms[2].BillingLabel() != "Billed by OpenAI" || ms[2].Priced() {
		t.Errorf("provider openai = %+v (label %q)", ms[2], ms[2].BillingLabel())
	}

	// Explicit aiven with nonzero prices -> formatted USD per million and Priced() == true.
	if ms[3].BillingSource != models.BillingSourceAiven ||
		ms[3].BillingLabel() != "$0.15 / M in · $0.6 / M out" || !ms[3].Priced() {
		t.Errorf("aiven priced = %+v (label %q)", ms[3], ms[3].BillingLabel())
	}

	// Terminal control characters are stripped from provider and billing_source.
	if strings.Contains(ms[4].Provider, "\x1b") || ms[4].Provider != "openai[31m" ||
		ms[4].BillingSource != models.BillingSourceProvider {
		t.Errorf("sanitized provider = %+v", ms[4])
	}

	// Unknown billing_source is preserved without defaulting to Aiven or labelling "Free".
	if ms[5].BillingSource != models.BillingSource("customer") ||
		ms[5].EffectiveBillingSource() != models.BillingSource("customer") ||
		ms[5].BillingLabel() != "" || ms[5].Priced() {
		t.Errorf("unknown billing_source = %+v (label %q)", ms[5], ms[5].BillingLabel())
	}
}

// Non-empty catalogue model types override alias names; entries that omit the field or send null
// or an empty string decode as nil and fall back to alias inference.
func TestModelsDecodesModelType(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"data":[` +
			`{"id":"a-vectorizer","type":"embedding"},` +
			`{"id":"z-custom-chat","type":" Chat\u0007"},` +
			`{"id":"legacy-entry"},` +
			`{"id":"empty-type","type":""},` +
			`{"id":"null-type","type":null},` +
			`{"id":"null-embedding","type":null},` +
			`{"id":"number-type","type":7}` +
			`]}`))
	}))
	defer srv.Close()

	ms, err := gateway.Client{HTTP: gateway.NewHTTPClient(), BaseURL: srv.URL}.Models(
		t.Context(),
		"sk",
	)
	if err != nil {
		t.Fatalf("Models() error = %v", err)
	}
	tests := []struct {
		alias, typ string
		listed     bool
		nonChat    bool
	}{
		{"a-vectorizer", "embedding", true, true},
		{"z-custom-chat", "chat", true, false},
		{"legacy-entry", "", false, false},
		{"empty-type", "", false, false},
		{"null-type", "", false, false},
		{"null-embedding", "", false, true},
		{"number-type", "invalid", true, true},
	}
	if len(ms) != len(tests) {
		t.Fatalf("decoded %d models, want %d", len(ms), len(tests))
	}
	for i, tc := range tests {
		m := ms[i]
		if m.Alias != tc.alias || (m.Type != nil) != tc.listed ||
			(m.Type != nil && *m.Type != tc.typ) || m.IsNonChat() != tc.nonChat {
			t.Errorf("model %d = %+v (type listed %v), IsNonChat %v; want %s listed %v as %q, IsNonChat %v",
				i, m, m.Type != nil, m.IsNonChat(), tc.alias, tc.listed, tc.typ, tc.nonChat)
		}
	}
}

func TestGatewayErrorClassification401403And429(t *testing.T) {
	t.Parallel()

	const key = "synthetic-gateway-key-0000"

	cases := []struct {
		name           string
		status         int
		headers        map[string]string
		body           string
		wantSentinel   error
		wantUnauth     bool
		wantRetryable  bool
		wantCode       string
		wantRetryAfter time.Duration
		wantSubstrings []string
		forbidStrings  []string
	}{
		{
			name:           "401 remains ErrUnauthorized",
			status:         http.StatusUnauthorized,
			body:           `{"error":{"code":"access_denied","message":"Authentication Error"}}`,
			wantSentinel:   gateway.ErrUnauthorized,
			wantUnauth:     true,
			wantRetryable:  false,
			wantCode:       "access_denied",
			wantSubstrings: []string{"key rejected by gateway (401)", "Authentication Error"},
		},
		{
			name:   "403 provider_credential_disabled",
			status: http.StatusForbidden,
			body: `{"error":{"code":"provider_credential_disabled",` +
				`"message":"Provider API key for Anthropic is paused. Resume it in Aiven Console to send requests.",` +
				`"type":"permission_error"}}`,
			wantSentinel:  gateway.ErrProviderCredentialDisabled,
			wantUnauth:    false,
			wantRetryable: false,
			wantCode:      "provider_credential_disabled",
			wantSubstrings: []string{
				"provider API key is paused",
				"403",
				"provider_credential_disabled: Provider API key for Anthropic is paused.",
			},
			forbidStrings: []string{"[redacted]", "login"},
		},
		{
			name:   "403 upstream_provider_auth_error redacts secrets without mangling message",
			status: http.StatusForbidden,
			body: `{"error":{"code":"upstream_provider_auth_error",` +
				`"message":"Anthropic rejected api_key=sk-ant-secret-9999 with 401",` +
				`"type":"upstream_auth_error"}}`,
			wantSentinel:  gateway.ErrUpstreamProviderAuth,
			wantUnauth:    false,
			wantRetryable: false,
			wantCode:      "upstream_provider_auth_error",
			wantSubstrings: []string{
				"organization administrator",
				"test or rotate",
				"403",
				"Anthropic rejected api_key=[redacted]",
			},
			forbidStrings: []string{"sk-ant-secret-9999", "login"},
		},
		{
			name:   "403 unclassified preserves HTTP 403 error without auth sentinel",
			status: http.StatusForbidden,
			body: `{"error":{"code":"web_search_not_supported_with_provider_credential",` +
				`"message":"Web search disabled"}}`,
			wantSentinel:  nil,
			wantUnauth:    false,
			wantRetryable: false,
			wantCode:      "web_search_not_supported_with_provider_credential",
			wantSubstrings: []string{
				"gateway returned HTTP 403",
				"web_search_not_supported_with_provider_credential: Web search disabled",
			},
		},
		{
			name:   "429 upstream_quota_exceeded is terminal",
			status: http.StatusTooManyRequests,
			headers: map[string]string{
				"X-Should-Retry": "false",
			},
			body: `{"error":{"code":"upstream_quota_exceeded",` +
				`"message":"Monthly quota exhausted"}}`,
			wantSentinel:   gateway.ErrUpstreamQuotaExceeded,
			wantUnauth:     false,
			wantRetryable:  false,
			wantCode:       "upstream_quota_exceeded",
			wantRetryAfter: 0,
			wantSubstrings: []string{"quota", "do not auto-retry", "429", "Monthly quota exhausted"},
		},
		{
			name:   "429 budget_exceeded is terminal and ignores multi-day Retry-After",
			status: http.StatusTooManyRequests,
			headers: map[string]string{
				"Retry-After": "2592000",
			},
			body: `{"error":{"code":"budget_exceeded",` +
				`"message":"Monthly budget reached"}}`,
			wantSentinel:   gateway.ErrBudgetExceeded,
			wantUnauth:     false,
			wantRetryable:  false,
			wantCode:       "budget_exceeded",
			wantRetryAfter: 0,
			wantSubstrings: []string{
				"budget exceeded",
				"do not auto-retry",
				"429",
				"budget_exceeded: Monthly budget reached",
			},
			forbidStrings: []string{"retry after", "5m0s", "[redacted]"},
		},
		{
			name:           "429 x-should-retry false without code is terminal and ignores Retry-After",
			status:         http.StatusTooManyRequests,
			headers:        map[string]string{"X-Should-Retry": "false", "Retry-After": "45"},
			body:           `{"error":{"message":"Billing limit reached"}}`,
			wantSentinel:   gateway.ErrUpstreamQuotaExceeded,
			wantUnauth:     false,
			wantRetryable:  false,
			wantRetryAfter: 0,
			wantSubstrings: []string{
				"quota or billing exhausted",
				"do not auto-retry",
				"Billing limit reached",
			},
		},
		{
			name:           "429 transient Retry-After seconds parsed cleanly",
			status:         http.StatusTooManyRequests,
			headers:        map[string]string{"Retry-After": "42"},
			body:           `{"error":{"code":"rate_limit_exceeded","message":"Slow down"}}`,
			wantSentinel:   gateway.ErrRateLimited,
			wantUnauth:     false,
			wantRetryable:  true,
			wantCode:       "rate_limit_exceeded",
			wantRetryAfter: 42 * time.Second,
			wantSubstrings: []string{"HTTP 429", "retry after 42s", "Slow down"},
		},
		{
			name:           "429 transient Retry-After clamped to MaxRetryAfter",
			status:         http.StatusTooManyRequests,
			headers:        map[string]string{"Retry-After": "99999"},
			body:           `{"error":{"message":"Try later"}}`,
			wantSentinel:   gateway.ErrRateLimited,
			wantUnauth:     false,
			wantRetryable:  true,
			wantRetryAfter: gateway.MaxRetryAfter,
			wantSubstrings: []string{"HTTP 429", "retry after 5m0s", "Try later"},
		},
		{
			name:   "429 transient Retry-After HTTP-date parsed against Date header",
			status: http.StatusTooManyRequests,
			headers: map[string]string{
				"Date":        "Mon, 07 Dec 2026 03:00:00 GMT",
				"Retry-After": "Mon, 07 Dec 2026 03:00:25 GMT",
			},
			body:           `{"error":{"message":"Rate limited"}}`,
			wantSentinel:   gateway.ErrRateLimited,
			wantUnauth:     false,
			wantRetryable:  true,
			wantRetryAfter: 25 * time.Second,
			wantSubstrings: []string{"HTTP 429", "retry after 25s"},
		},
		{
			name:           "429 invalid or zero Retry-After drops delay safely",
			status:         http.StatusTooManyRequests,
			headers:        map[string]string{"Retry-After": "-10"},
			body:           `{"message":"rate limit"}`,
			wantSentinel:   gateway.ErrRateLimited,
			wantUnauth:     false,
			wantRetryable:  true,
			wantRetryAfter: 0,
			wantSubstrings: []string{"gateway returned HTTP 429: rate limit"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var hits atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				hits.Add(1)
				for k, v := range tc.headers {
					w.Header().Set(k, v)
				}
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()

			status, err := (gateway.Client{HTTP: gateway.NewHTTPClient(), BaseURL: srv.URL}).Probe(
				t.Context(),
				key,
				"claude-sonnet-5-5",
				models.Messages,
			)
			if status != tc.status {
				t.Fatalf("status = %d, want %d", status, tc.status)
			}
			if hits.Load() != 1 {
				t.Fatalf("requests = %d, want 1 (must not auto-retry)", hits.Load())
			}
			if errors.Is(err, gateway.ErrUnauthorized) != tc.wantUnauth {
				t.Errorf("errors.Is(ErrUnauthorized) = %v, want %v (err=%v)",
					errors.Is(err, gateway.ErrUnauthorized), tc.wantUnauth, err)
			}
			if tc.wantSentinel != nil && !errors.Is(err, tc.wantSentinel) {
				t.Errorf("errors.Is(%v) = false (err=%v)", tc.wantSentinel, err)
			}
			if errors.Is(tc.wantSentinel, gateway.ErrRateLimited) &&
				errors.Is(err, gateway.ErrUpstreamQuotaExceeded) {
				t.Errorf("transient 429 matched ErrUpstreamQuotaExceeded: %v", err)
			}
			if errors.Is(tc.wantSentinel, gateway.ErrUpstreamQuotaExceeded) &&
				errors.Is(err, gateway.ErrRateLimited) {
				t.Errorf("terminal 429 matched ErrRateLimited: %v", err)
			}

			var he *gateway.HTTPError
			if !errors.As(err, &he) {
				t.Fatalf("err = %T, want *gateway.HTTPError", err)
			}
			if he.Code != tc.wantCode {
				t.Errorf("Code = %q, want %q", he.Code, tc.wantCode)
			}
			if he.Retryable() != tc.wantRetryable {
				t.Errorf("Retryable() = %v, want %v", he.Retryable(), tc.wantRetryable)
			}
			if he.RetryAfter != tc.wantRetryAfter {
				t.Errorf("RetryAfter = %v, want %v", he.RetryAfter, tc.wantRetryAfter)
			}
			msg := err.Error()
			for _, sub := range tc.wantSubstrings {
				if !strings.Contains(msg, sub) {
					t.Errorf("error %q missing %q", msg, sub)
				}
			}
			for _, bad := range tc.forbidStrings {
				if strings.Contains(msg, bad) {
					t.Errorf("error %q unexpectedly contains %q", msg, bad)
				}
			}

			// Verify Client.Models surfaces identical classification on /v1/models.
			if _, merr := (gateway.Client{HTTP: gateway.NewHTTPClient(), BaseURL: srv.URL}).Models(
				t.Context(),
				key,
			); tc.wantSentinel != nil && !errors.Is(merr, tc.wantSentinel) {
				t.Errorf("Models() errors.Is(%v) = false (err=%v)", tc.wantSentinel, merr)
			}
		})
	}
}

func TestGatewayErrorPayloadResilienceAndRedaction(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name           string
		key            string
		status         int
		headers        map[string]string
		body           string
		wantSentinel   error
		wantCode       string
		wantRetryAfter time.Duration
		wantSubstrings []string
		forbidStrings  []string
	}{
		{
			name:         "synthetic key matching wire token preserves 403 classification",
			key:          "provider",
			status:       http.StatusForbidden,
			body:         `{"error":{"code":"provider_credential_disabled","message":"Key paused"}}`,
			wantSentinel: gateway.ErrProviderCredentialDisabled,
			wantCode:     "provider_credential_disabled",
			wantSubstrings: []string{
				"provider_credential_disabled: Key paused",
			},
			forbidStrings: []string{"[redacted]_credential_disabled"},
		},
		{
			name:         "synthetic key matching quota token suppresses Retry-After on 429",
			key:          "quota",
			status:       http.StatusTooManyRequests,
			headers:      map[string]string{"Retry-After": "30"},
			body:         `{"error":{"code":"upstream_quota_exceeded","message":"Billing limit"}}`,
			wantSentinel: gateway.ErrUpstreamQuotaExceeded,
			wantCode:     "upstream_quota_exceeded",
			wantSubstrings: []string{
				"upstream_quota_exceeded: Billing limit",
			},
			forbidStrings: []string{"retry after", "[redacted]_exceeded"},
		},
		{
			name:   "non-string error.type preserves code and message",
			key:    "sk-test-key",
			status: http.StatusForbidden,
			body: `{"type":99,"error":{"code":"provider_credential_disabled",` +
				`"message":"Key is paused","type":123}}`,
			wantSentinel: gateway.ErrProviderCredentialDisabled,
			wantCode:     "provider_credential_disabled",
			wantSubstrings: []string{
				"provider_credential_disabled: Key is paused",
			},
		},
		{
			name:   "object error.type and non-string message keep recognized code",
			key:    "sk-test-key",
			status: http.StatusForbidden,
			body: `{"error":{"code":"upstream_provider_auth_error",` +
				`"message":["rejected"],"type":{"kind":"policy"}}}`,
			wantSentinel: gateway.ErrUpstreamProviderAuth,
			wantCode:     "upstream_provider_auth_error",
			wantSubstrings: []string{
				"upstream_provider_auth_error",
			},
		},
		{
			name:           "padded unknown 429 code stays transient and preserves Retry-After",
			key:            "sk-test-key",
			status:         http.StatusTooManyRequests,
			headers:        map[string]string{"Retry-After": "12"},
			body:           `{"error":{"code":" upstream_quota_exceeded ","message":"Transient"}}`,
			wantSentinel:   gateway.ErrRateLimited,
			wantCode:       "upstream_quota_exceeded",
			wantRetryAfter: 12 * time.Second,
			wantSubstrings: []string{
				"retry after 12s",
			},
			forbidStrings: []string{"do not auto-retry"},
		},
		{
			name:     "unrecognized credential-named code redacts combined message",
			key:      "sk-test-key",
			status:   http.StatusForbidden,
			body:     `{"error":{"code":"api_key","message":"fixture-secret"}}`,
			wantCode: "api_key",
			wantSubstrings: []string{
				"gateway returned HTTP 403",
				"api_key: [redacted]",
			},
			forbidStrings: []string{"fixture-secret"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				for k, v := range tc.headers {
					w.Header().Set(k, v)
				}
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()

			_, err := (gateway.Client{HTTP: gateway.NewHTTPClient(), BaseURL: srv.URL}).Probe(
				t.Context(),
				tc.key,
				"claude-sonnet-5-5",
				models.Messages,
			)
			if tc.wantSentinel != nil && !errors.Is(err, tc.wantSentinel) {
				t.Errorf("errors.Is(%v) = false (err=%v)", tc.wantSentinel, err)
			}
			var he *gateway.HTTPError
			if !errors.As(err, &he) {
				t.Fatalf("err = %T, want *gateway.HTTPError", err)
			}
			if he.Code != tc.wantCode {
				t.Errorf("Code = %q, want %q", he.Code, tc.wantCode)
			}
			if he.Status == http.StatusTooManyRequests && he.RetryAfter != tc.wantRetryAfter {
				t.Errorf("RetryAfter = %v, want %v", he.RetryAfter, tc.wantRetryAfter)
			}
			msg := err.Error()
			for _, sub := range tc.wantSubstrings {
				if !strings.Contains(msg, sub) {
					t.Errorf("error %q missing %q", msg, sub)
				}
			}
			for _, bad := range tc.forbidStrings {
				if strings.Contains(msg, bad) {
					t.Errorf("error %q unexpectedly contains %q", msg, bad)
				}
			}
		})
	}
}

func TestClientWithNilHTTPDoesNotPanic(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"data":[{"id":"gpt-6.1-sol"}]}`))
	}))
	defer srv.Close()

	ms, err := gateway.Client{BaseURL: srv.URL}.Models(t.Context(), "sk")
	if err != nil {
		t.Fatalf("Models() with nil HTTP error = %v", err)
	}
	if len(ms) != 1 || ms[0].Alias != "gpt-6.1-sol" {
		t.Fatalf("Models() = %+v, want [gpt-6.1-sol]", ms)
	}
}
