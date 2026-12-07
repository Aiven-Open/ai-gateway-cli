// Copyright (c) 2026 Aiven, Helsinki, Finland. https://aiven.io/

package cli_test

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/aiven-open/ai-gateway-cli/internal/creds"
)

func TestSetupSurfacesProviderBillingAndOmitsProviderCostsInPi(t *testing.T) {
	t.Parallel()

	g := newGatewayDouble(t)
	g.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			_, _ = w.Write([]byte(`{"data":[` +
				`{"id":"aiven-model","owned_by":"Aiven","billing_source":"aiven",` +
				`"input_usd_per_million_tokens":0,"output_usd_per_million_tokens":0},` +
				`{"id":"claude-sonnet-5-5","owned_by":"anthropic","billing_source":"provider",` +
				`"input_usd_per_million_tokens":null,"output_usd_per_million_tokens":null},` +
				`{"id":"gpt-6.1-sol","owned_by":"OpenAI","billing_source":"provider",` +
				`"input_usd_per_million_tokens":0,"output_usd_per_million_tokens":0}` +
				`]}`))
			return
		}
		_, _ = w.Write([]byte(`{"choices":[],"content":[],"output":[]}`))
	})

	s := newSession(t, g).loggedIn(keyValid)
	r := s.run("setup", "pi", "--yes")
	if r.code != 0 {
		t.Fatalf("exit %d, stderr %q", r.code, r.stderr)
	}
	for _, want := range []string{"Billed by Anthropic", "Billed by OpenAI"} {
		if !strings.Contains(r.stderr, want) {
			t.Errorf("stderr missing %q:\n%s", want, r.stderr)
		}
	}
	if strings.Contains(r.stderr, "Free") {
		t.Errorf("stderr unexpectedly reported Free for provider-billed models:\n%s", r.stderr)
	}

	// Provider-billed models (even with numeric 0 prices) must not emit Aiven cost entries in Pi.
	for _, m := range piModels(t, s) {
		if _, hasCost := m["cost"]; hasCost {
			t.Errorf("model %v unexpectedly wrote Aiven cost %v", m["id"], m["cost"])
		}
	}
}

func TestSetup403And429DoNotPromptForReloginWhile401Does(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name           string
		status         int
		headers        map[string]string
		body           string
		probeOnly      bool
		wantRelogin    bool
		wantSubstrings []string
		forbidStrings  []string
	}{
		{
			name:        "401 on models triggers key replacement prompt and login hint",
			status:      http.StatusUnauthorized,
			body:        `{"error":{"message":"Authentication Error."}}`,
			wantRelogin: true,
			wantSubstrings: []string{
				"The gateway refused that key; it is not used.",
				"key rejected by gateway (401)",
				"run: aiven-ai-gateway login",
			},
		},
		{
			name:   "403 provider_credential_disabled on models surfaces resume hint without relogin",
			status: http.StatusForbidden,
			body: `{"error":{"code":"provider_credential_disabled",` +
				`"message":"Provider API key for Anthropic is paused. Resume it in Aiven Console to send requests.",` +
				`"type":"permission_error"}}`,
			wantRelogin: false,
			wantSubstrings: []string{
				"the organization's provider API key is paused",
				"provider API key is paused (403)",
				"Resume it in Aiven Console or run: aiven-ai-gateway provider-credentials resume " +
					"--org <organization-id> --provider <provider>",
				"provider_credential_disabled: Provider API key for Anthropic is paused.",
			},
			forbidStrings: []string{
				"The gateway refused that key",
				"aiven-ai-gateway login",
				"Paste your",
				"[redacted]",
				"`avn-aig",
			},
		},
		{
			name:      "403 provider_credential_disabled on probe surfaces resume hint without relogin",
			status:    http.StatusForbidden,
			probeOnly: true,
			body: `{"error":{"code":"provider_credential_disabled",` +
				`"message":"Provider API key for Anthropic is paused. Resume it in Aiven Console to send requests.",` +
				`"type":"permission_error"}}`,
			wantRelogin: false,
			wantSubstrings: []string{
				"provider API key is paused (403)",
				"Resume it in Aiven Console or run: aiven-ai-gateway provider-credentials resume " +
					"--org <organization-id> --provider <provider>",
				"provider_credential_disabled: Provider API key for Anthropic is paused.",
			},
			forbidStrings: []string{
				"Create a key in Aiven Console and run: aiven-ai-gateway login",
				"The gateway refused that key",
				"Paste your",
				"not attempted after authentication failure",
				"[redacted]",
				"`avn-aig",
			},
		},
		{
			name:      "429 budget_exceeded is terminal and never prints retry after 5m0s",
			status:    http.StatusTooManyRequests,
			probeOnly: true,
			headers:   map[string]string{"Retry-After": "2592000"},
			body: `{"error":{"code":"budget_exceeded",` +
				`"message":"Monthly organization budget reached","type":"rate_limit_error"}}`,
			wantRelogin: false,
			wantSubstrings: []string{
				"gateway budget exceeded; do not auto-retry (429)",
				"budget_exceeded: Monthly organization budget reached",
			},
			forbidStrings: []string{
				"Create a key in Aiven Console and run: aiven-ai-gateway login",
				"The gateway refused that key",
				"Paste your",
				"retry after",
				"5m0s",
			},
		},
		{
			name:      "403 upstream_provider_auth_error asks admin to rotate without relogin",
			status:    http.StatusForbidden,
			probeOnly: true,
			body: `{"error":{"code":"upstream_provider_auth_error",` +
				`"message":"Upstream returned 401 for org credential","type":"upstream_auth_error"}}`,
			wantRelogin: false,
			wantSubstrings: []string{
				"ask an organization administrator to test or rotate",
				"upstream_provider_auth_error: Upstream returned 401 for org credential",
			},
			forbidStrings: []string{
				"key rejected by gateway (401)",
				"Create a key in Aiven Console and run: aiven-ai-gateway login",
				"The gateway refused that key",
				"Paste your",
			},
		},
		{
			name:      "429 upstream_quota_exceeded is terminal with zero retries and no relogin",
			status:    http.StatusTooManyRequests,
			probeOnly: true,
			headers:   map[string]string{"X-Should-Retry": "false"},
			body: `{"error":{"code":"upstream_quota_exceeded",` +
				`"message":"Vendor billing quota exhausted","type":"rate_limit_error"}}`,
			wantRelogin: false,
			wantSubstrings: []string{
				"quota or billing exhausted; do not auto-retry (429)",
				"upstream_quota_exceeded: Vendor billing quota exhausted",
			},
			forbidStrings: []string{
				"Create a key in Aiven Console and run: aiven-ai-gateway login",
				"The gateway refused that key",
				"Paste your",
				"retry after",
			},
		},
		{
			name:      "429 transient Retry-After reports bounded delay on probe without relogin",
			status:    http.StatusTooManyRequests,
			probeOnly: true,
			headers: map[string]string{
				"Retry-After": "30",
			},
			body:        `{"error":{"code":"rate_limit_exceeded","message":"Slow down"}}`,
			wantRelogin: false,
			wantSubstrings: []string{
				"gateway returned HTTP 429 (retry after 30s)",
				"rate_limit_exceeded: Slow down",
			},
			forbidStrings: []string{
				"quota or billing exhausted",
				"Create a key in Aiven Console and run: aiven-ai-gateway login",
				"The gateway refused that key",
				"Paste your",
			},
		},
		{
			name:   "429 transient Retry-After reports bounded delay on models without relogin",
			status: http.StatusTooManyRequests,
			headers: map[string]string{
				"Retry-After": "999",
			},
			body:        `{"error":{"code":"rate_limit_exceeded","message":"Try again shortly"}}`,
			wantRelogin: false,
			wantSubstrings: []string{
				"the gateway is rate limiting requests (retry after 5m0s)",
				"retry after 5m0s",
				"rate_limit_exceeded: Try again shortly",
			},
			forbidStrings: []string{
				"quota or billing exhausted",
				"aiven-ai-gateway login",
				"The gateway refused that key",
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			g := newGatewayDouble(t)
			var postCalls atomic.Int32
			var getCalls atomic.Int32
			g.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet {
					getCalls.Add(1)
					if !tc.probeOnly {
						for k, v := range tc.headers {
							w.Header().Set(k, v)
						}
						w.WriteHeader(tc.status)
						_, _ = w.Write([]byte(tc.body))
						return
					}
					_, _ = w.Write(
						[]byte(
							`{"data":[{"id":"claude-sonnet-5-5","owned_by":"anthropic","billing_source":"provider"}]}`,
						),
					)
					return
				}
				postCalls.Add(1)
				for k, v := range tc.headers {
					w.Header().Set(k, v)
				}
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			})

			s := newSession(t, g).loggedIn(keyValid)
			s.env.Environ = append(s.env.Environ, creds.EnvVar+"="+keyFlash)
			p := &answerPrompter{answer: "n", secret: "sk-replacement"}
			s.deps.Prompter = p

			r := s.run("setup", "claude", "--yes")
			if r.code != 1 {
				t.Fatalf("exit %d, want 1; stderr:\n%s", r.code, r.stderr)
			}

			if tc.wantRelogin {
				if len(p.prompts) == 0 {
					t.Errorf("expected key replacement/consent prompt for 401, got none")
				}
			} else {
				if len(p.prompts) != 0 {
					t.Errorf("unexpected prompts %v on non-401 failure", p.prompts)
				}
				if tc.probeOnly && postCalls.Load() != 1 {
					t.Errorf("probe requests = %d, want 1 (must not auto-retry)", postCalls.Load())
				}
				if !tc.probeOnly && getCalls.Load() != 1 {
					t.Errorf(
						"models requests = %d, want 1 (must not retry or fall back to env key)",
						getCalls.Load(),
					)
				}
			}

			for _, want := range tc.wantSubstrings {
				if !strings.Contains(r.stderr, want) {
					t.Errorf("stderr missing %q:\n%s", want, r.stderr)
				}
			}
			for _, bad := range tc.forbidStrings {
				if strings.Contains(r.stderr, bad) {
					t.Errorf("stderr unexpectedly contains %q:\n%s", bad, r.stderr)
				}
			}

			// Saved key must remain untouched on every failure.
			if got := readOrEmpty(t, s.keyPath()); got != keyValid+"\n" {
				t.Errorf("key file = %q, want %q unchanged", got, keyValid+"\n")
			}
			if _, err := os.Stat(
				filepath.Join(s.fakeHome, ".claude", "aiven.settings.json"),
			); !os.IsNotExist(
				err,
			) {
				t.Errorf("unexpectedly wrote claude settings on failure")
			}
		})
	}
}

// A 403 on one vendor's probe must fail only the tools relying on that model and never cancel other
// vendors' probes as an Aiven key authentication failure (unlike 401).
func TestSetup403OnOneVendorDoesNotCancelOtherVendorProbes(t *testing.T) {
	t.Parallel()

	g := newGatewayDouble(t)
	g.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			_, _ = w.Write([]byte(`{"data":[
				{"id":"claude-sonnet-5-5","owned_by":"anthropic","billing_source":"provider"},
				{"id":"gpt-6.1-sol","owned_by":"OpenAI","billing_source":"aiven"}
			]}`))
			return
		}
		var body struct {
			Model string `json:"model"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		if r.URL.Path == "/v1/messages" {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write(
				[]byte(`{"error":{"code":"upstream_provider_auth_error","message":"Anthropic key invalid"}}`),
			)
			return
		}
		_, _ = w.Write([]byte(`{"object":"response","output":[]}`))
	})

	s := newSession(t, g).stdin(keyValid)
	s.deps.Prompter = &scriptedPrompter{answers: []string{"claude,codex"}}
	r := s.run("setup", "--key-stdin", "--yes")
	if r.code != 1 {
		t.Fatalf("expected partial failure exit 1, got %d:\n%s", r.code, r.stderr)
	}
	if !strings.Contains(r.stderr, "OK Responses with gpt-6.1-sol: HTTP 200") {
		t.Errorf("expected codex Responses probe to complete:\n%s", r.stderr)
	}
	if strings.Contains(r.stderr, "not attempted after authentication failure") {
		t.Errorf("403 upstream_provider_auth_error wrongly aborted other probes as 401:\n%s", r.stderr)
	}
	if _, err := os.Stat(filepath.Join(s.fakeHome, ".codex", "aiven.config.toml")); err != nil {
		t.Errorf("healthy codex should have been configured: %v", err)
	}
	if _, err := os.Stat(
		filepath.Join(s.fakeHome, ".claude", "aiven.settings.json"),
	); !os.IsNotExist(
		err,
	) {
		t.Errorf("failing claude should not have been configured")
	}
}

func TestModelsAndLogin403And429DoNotSuggestRelogin(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name           string
		status         int
		headers        map[string]string
		body           string
		wantSubstrings []string
		forbidStrings  []string
	}{
		{
			name:   "403 provider_credential_disabled",
			status: http.StatusForbidden,
			body: `{"error":{"code":"provider_credential_disabled",` +
				`"message":"Provider API key for OpenAI is paused. Resume it in Aiven Console to send requests."}}`,
			wantSubstrings: []string{
				"the organization's provider API key is paused",
				"Resume it in Aiven Console or run: aiven-ai-gateway provider-credentials resume " +
					"--org <organization-id> --provider <provider>",
				"provider_credential_disabled: Provider API key for OpenAI is paused.",
			},
			forbidStrings: []string{"aiven-ai-gateway login", "[redacted]", "`avn-aig"},
		},
		{
			name:    "429 budget_exceeded",
			status:  http.StatusTooManyRequests,
			headers: map[string]string{"Retry-After": "2592000"},
			body:    `{"error":{"code":"budget_exceeded","message":"Budget limit reached"}}`,
			wantSubstrings: []string{
				"the gateway budget is exceeded",
				"do not auto-retry (429)",
			},
			forbidStrings: []string{"aiven-ai-gateway login", "retry after", "5m0s"},
		},
		{
			name:    "429 upstream_quota_exceeded",
			status:  http.StatusTooManyRequests,
			headers: map[string]string{"X-Should-Retry": "false"},
			body:    `{"error":{"code":"upstream_quota_exceeded","message":"Billing exhausted"}}`,
			wantSubstrings: []string{
				"the upstream provider quota is exhausted",
				"do not auto-retry (429)",
			},
			forbidStrings: []string{"aiven-ai-gateway login"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			g := newGatewayDouble(t)
			g.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				for k, v := range tc.headers {
					w.Header().Set(k, v)
				}
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			})

			s := newSession(t, g).loggedIn(keyValid)
			for _, cmd := range []string{"models", "login"} {
				if cmd == "login" {
					s.stdin(keyValid)
				}
				r := s.run(cmd)
				if r.code != 1 {
					t.Fatalf("%s: exit %d, want 1; stderr:\n%s", cmd, r.code, r.stderr)
				}
				for _, want := range tc.wantSubstrings {
					if !strings.Contains(r.stderr, want) {
						t.Errorf("%s: stderr missing %q:\n%s", cmd, want, r.stderr)
					}
				}
				for _, bad := range tc.forbidStrings {
					if strings.Contains(r.stderr, bad) {
						t.Errorf("%s: stderr unexpectedly contains %q:\n%s", cmd, bad, r.stderr)
					}
				}
			}
		})
	}
}

func TestSetup401OnProbeStillAbortsAsAuthFailure(t *testing.T) {
	t.Parallel()

	g := newGatewayDouble(t)
	g.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			_, _ = w.Write([]byte(`{"data":[{"id":"claude-sonnet-5-5","owned_by":"anthropic"}]}`))
			return
		}
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":{"message":"Authentication Error"}}`))
	})

	s := newSession(t, g).stdin(keyValid)
	r := s.run("setup", "claude", "--key-stdin", "--yes")
	if r.code != 1 || !strings.Contains(r.stderr, "key rejected by gateway (401)") {
		t.Fatalf("exit %d, stderr:\n%s", r.code, r.stderr)
	}
	if _, err := os.Stat(s.keyPath()); !os.IsNotExist(err) {
		t.Errorf("key should not be saved after 401 probe: %v", err)
	}
}

func TestPlainModelPickerSurfacesBillingLabels(t *testing.T) {
	t.Parallel()

	g := newGatewayDouble(t)
	g.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			_, _ = w.Write([]byte(`{"data":[` +
				`{"id":"aiven-model","owned_by":"Aiven","billing_source":"aiven",` +
				`"input_usd_per_million_tokens":0,"output_usd_per_million_tokens":0},` +
				`{"id":"unknown-source","owned_by":"Aiven","billing_source":"customer",` +
				`"input_usd_per_million_tokens":0,"output_usd_per_million_tokens":0},` +
				`{"id":"claude-sonnet-5-5","owned_by":"anthropic","billing_source":"provider",` +
				`"input_usd_per_million_tokens":null,"output_usd_per_million_tokens":null},` +
				`{"id":"gpt-6.1-sol","owned_by":"OpenAI","billing_source":"provider",` +
				`"input_usd_per_million_tokens":0,"output_usd_per_million_tokens":0},` +
				`{"id":"deepseek-v3.2","owned_by":"deepseek","billing_source":"aiven",` +
				`"input_usd_per_million_tokens":0.15,"output_usd_per_million_tokens":0.6}` +
				`]}`))
			return
		}
		_, _ = w.Write([]byte(`{"choices":[],"content":[],"output":[]}`))
	})

	assertPickerRow := func(t *testing.T, out, alias, want string, forbid ...string) {
		t.Helper()
		for line := range strings.Lines(out) {
			if strings.Contains(line, ") "+alias) {
				if !strings.Contains(line, want) {
					t.Errorf("picker row %q missing %q", strings.TrimSpace(line), want)
				}
				for _, bad := range forbid {
					if strings.Contains(line, bad) {
						t.Errorf("picker row %q unexpectedly contains %q",
							strings.TrimSpace(line), bad)
					}
				}
				return
			}
		}
		t.Errorf("no picker row found for %q in:\n%s", alias, out)
	}

	t.Run("claude Choose models plain list", func(t *testing.T) {
		t.Parallel()
		s := newSession(t, g).loggedIn(keyValid)
		// 2=Choose models, pick claude-sonnet-5-5, 2=No direct, 1=Apply.
		s.deps.Prompter = &scriptedPrompter{answers: []string{"2", "claude-sonnet-5-5", "2", "1"}}
		r := s.run("setup", "claude", "--plain")
		if r.code != 0 {
			t.Fatalf("exit %d, stderr:\n%s", r.code, r.stderr)
		}
		assertPickerRow(t, r.stderr, "claude-sonnet-5-5", "Billed by Anthropic", "Free")
		assertPickerRow(t, r.stderr, "gpt-6.1-sol", "Billed by OpenAI", "Free")
		assertPickerRow(t, r.stderr, "aiven-model", "aiven-model", "Free")
		assertPickerRow(t, r.stderr, "unknown-source", "unknown-source", "Free", "Billed by")
		assertPickerRow(t, r.stderr, "deepseek-v3.2", "$0.15 / M in · $0.6 / M out")
	})

	t.Run("pi Custom model plain list", func(t *testing.T) {
		t.Parallel()
		s := newSession(t, g).loggedIn(keyValid)
		// 4=Custom model (after Anthropic, OpenAI, Open-weight), pick gpt-6.1-sol, 2=No, 1=Apply.
		s.deps.Prompter = &scriptedPrompter{answers: []string{"4", "gpt-6.1-sol", "2", "1"}}
		r := s.run("setup", "pi", "--plain")
		if r.code != 0 {
			t.Fatalf("exit %d, stderr:\n%s", r.code, r.stderr)
		}
		assertPickerRow(t, r.stderr, "claude-sonnet-5-5", "Billed by Anthropic", "Free")
		assertPickerRow(t, r.stderr, "gpt-6.1-sol", "Billed by OpenAI", "Free")
		assertPickerRow(t, r.stderr, "unknown-source", "unknown-source", "Free", "Billed by")
		assertPickerRow(t, r.stderr, "deepseek-v3.2", "$0.15 / M in · $0.6 / M out")
	})

	t.Run("models command omits prices and billing labels", func(t *testing.T) {
		t.Parallel()
		s := newSession(t, g).loggedIn(keyValid)
		r := s.run("models")
		if r.code != 0 {
			t.Fatalf("exit %d, stderr:\n%s", r.code, r.stderr)
		}
		for _, bad := range []string{"Billed by", "Free", "$0.15"} {
			if strings.Contains(r.stdout, bad) {
				t.Errorf("models stdout unexpectedly contains %q:\n%s", bad, r.stdout)
			}
		}
	})
}

func TestNavigationDoesNotReplayTerminalQuotaFailure(t *testing.T) {
	t.Parallel()

	g := newGatewayDouble(t)
	var messagesPosts atomic.Int32
	var responsesPosts atomic.Int32
	g.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			_, _ = w.Write([]byte(`{"data":[` +
				`{"id":"claude-sonnet-5-5","owned_by":"anthropic","billing_source":"provider"},` +
				`{"id":"gpt-6.1-sol","owned_by":"OpenAI","billing_source":"aiven"}` +
				`]}`))
			return
		}
		switch r.URL.Path {
		case "/v1/messages":
			messagesPosts.Add(1)
			w.Header().Set("X-Should-Retry", "false")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":{"code":"upstream_quota_exceeded",` +
				`"message":"Monthly quota exhausted"}}`))
		case "/v1/responses":
			responsesPosts.Add(1)
			_, _ = w.Write([]byte(`{"object":"response","output":[]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})

	s := newSession(t, g).loggedIn(keyValid)
	// Beat 1: claude,codex; Beat 2: 1=Recommended defaults; Beat 3: 1=Yes for all;
	// Review: b=Back to Beat 3; Beat 3: 2=No (launch only); Review: 1=Apply.
	s.deps.Prompter = &scriptedPrompter{
		answers: []string{"claude,codex", "1", "1", "b", "2", "1"},
	}
	r := s.run("setup", "--plain")
	if r.code != 1 {
		t.Fatalf("exit %d, want 1 (claude failed, codex configured); stderr:\n%s",
			r.code, r.stderr)
	}
	if got := messagesPosts.Load(); got != 1 {
		t.Errorf("/v1/messages POST count = %d, want 1 (terminal 429 must not replay)", got)
	}
	if got := responsesPosts.Load(); got != 1 {
		t.Errorf("/v1/responses POST count = %d, want 1", got)
	}

	var mainCfg codexConfig
	codexFile(t, s, "config.toml", &mainCfg)
	if mainCfg.ModelProvider != "" {
		t.Errorf("codex config.toml model_provider = %q, want empty after Back->No",
			mainCfg.ModelProvider)
	}
	if got := codexConfigOf(t, s).Model; got != "gpt-6.1-sol" {
		t.Errorf("codex aiven.config.toml model = %q, want gpt-6.1-sol", got)
	}
	if _, err := os.Stat(
		filepath.Join(s.fakeHome, ".claude", "aiven.settings.json"),
	); !os.IsNotExist(err) {
		t.Errorf("failing claude settings should not be written")
	}
	for _, want := range []string{
		"upstream_quota_exceeded: Monthly quota exhausted",
		"do not auto-retry (429)",
	} {
		if !strings.Contains(r.stderr, want) {
			t.Errorf("stderr missing %q:\n%s", want, r.stderr)
		}
	}
}
