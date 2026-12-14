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
				context.Background(),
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
	_, err := c.Models(context.Background(), "sk-secret")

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
				context.Background(),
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
		context.Background(),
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
				Probe(context.Background(), "sk", "model", tc.protocol)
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
		context.Background(),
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
				context.Background(),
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
	_, err := c.Probe(context.Background(), "sk", "m", models.Messages)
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
			ctx, cancel := context.WithTimeout(context.Background(), tc.timeout)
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
	_, err := c.Models(context.Background(), "sk")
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
	list, err := c.Models(context.Background(), "sk")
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
		context.Background(), "sk", "m", models.Messages,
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
		context.Background(), "sk",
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
