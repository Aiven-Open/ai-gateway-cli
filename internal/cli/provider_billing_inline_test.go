// Copyright (c) 2026 Aiven, Helsinki, Finland. https://aiven.io/

package cli

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/aiven-open/ai-gateway-cli/internal/aivenapi"
	"github.com/aiven-open/ai-gateway-cli/internal/gateway"
)

func TestInlineModelPickerSurfacesBillingLabels(t *testing.T) {
	t.Parallel()

	const cat = `[` +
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
		`]`

	assertInlineRow := func(t *testing.T, c choice, alias, want string, forbid ...string) {
		t.Helper()
		for _, opt := range c.options {
			if opt.label == alias {
				if !strings.Contains(opt.detail, want) {
					t.Errorf("option %q detail = %q, want %q", alias, opt.detail, want)
				}
				for _, bad := range forbid {
					if strings.Contains(opt.detail, bad) {
						t.Errorf("option %q detail = %q, unexpectedly contains %q",
							alias, opt.detail, bad)
					}
				}
				return
			}
		}
		t.Errorf("option %q missing from choice %q (%+v)", alias, c.title, c.options)
	}

	t.Run("claude Choose models inline details", func(t *testing.T) {
		t.Parallel()
		srv, _ := inlineGateway(t, cat)
		env, _ := inlineSetupEnv(t, srv.URL)
		p := &inlineSetupPrompter{
			secret: "synthetic-key",
			scriptedSelector: scriptedSelector{
				answers: []selectAnswer{
					{picked: []int{1}}, // Choose models
					{err: errCancelled},
				},
			},
		}
		var stderr strings.Builder
		deps := inlineDeps(p, &stderr)
		deps.HTTP = srv.Client()

		code := Run(t.Context(), []string{"setup", "claude"}, env, deps)
		if code != 1 {
			t.Fatalf("exit %d, stderr:\n%s", code, stderr.String())
		}
		if len(p.asked) < 2 {
			t.Fatalf("asked %d menus, want >= 2", len(p.asked))
		}
		list := p.asked[1]
		assertInlineRow(t, list, "claude-sonnet-5-5", "Billed by Anthropic", "Free")
		assertInlineRow(t, list, "gpt-6.1-sol", "Billed by OpenAI", "Free")
		assertInlineRow(t, list, "aiven-model", "Aiven", "Free")
		assertInlineRow(t, list, "unknown-source", "Aiven", "Free", "Billed by")
		assertInlineRow(t, list, "deepseek-v3.2", "$0.15 / M in · $0.6 / M out")
		for _, w := range []int{60, 80} {
			rendered := strings.Join(newSelectState(list).render(w, 20), "\n")
			if !strings.Contains(rendered, "Billed by Anthropic") {
				t.Errorf("width %d clipped Billed by Anthropic:\n%s", w, rendered)
			}
		}
	})

	t.Run("pi Custom model inline details", func(t *testing.T) {
		t.Parallel()
		srv, _ := inlineGateway(t, cat)
		env, _ := inlineSetupEnv(t, srv.URL)
		p := &inlineSetupPrompter{
			secret: "synthetic-key",
			scriptedSelector: scriptedSelector{
				answers: []selectAnswer{
					{picked: []int{3}}, // Custom model…
					{err: errCancelled},
				},
			},
		}
		var stderr strings.Builder
		deps := inlineDeps(p, &stderr)
		deps.HTTP = srv.Client()

		code := Run(t.Context(), []string{"setup", "pi"}, env, deps)
		if code != 1 {
			t.Fatalf("exit %d, stderr:\n%s", code, stderr.String())
		}
		if len(p.asked) < 2 {
			t.Fatalf("asked %d menus, want >= 2", len(p.asked))
		}
		list := p.asked[1]
		assertInlineRow(t, list, "claude-sonnet-5-5", "Billed by Anthropic", "Free")
		assertInlineRow(t, list, "gpt-6.1-sol", "Billed by OpenAI", "Free")
		assertInlineRow(t, list, "unknown-source", "Aiven", "Free", "Billed by")
		assertInlineRow(t, list, "deepseek-v3.2", "$0.15 / M in · $0.6 / M out")
	})
}

func TestInlineNavigationDoesNotReplayTerminalQuotaFailure(t *testing.T) {
	t.Parallel()

	var messagesPosts atomic.Int32
	var responsesPosts atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/v1/models" {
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
	}))
	defer srv.Close()

	env, home := inlineSetupEnv(t, srv.URL)
	p := &inlineSetupPrompter{
		secret: "synthetic-key",
		scriptedSelector: scriptedSelector{
			answers: []selectAnswer{
				{picked: []int{2, 3}}, // Beat 1: codex(2), claude(3)
				{picked: []int{0}},    // Beat 2: Recommended defaults
				{picked: []int{0}},    // Beat 3: Yes — all 2 tools
				{err: errBack},        // Review: Back -> Beat 3
				{picked: []int{1}},    // Beat 3: No — launch only
				{picked: []int{0}},    // Review: Apply
			},
		},
	}
	var stderr strings.Builder
	deps := inlineDeps(p, &stderr)
	deps.HTTP = srv.Client()

	code := Run(t.Context(), []string{"setup"}, env, deps)
	if code != 1 {
		t.Fatalf("exit %d, want 1; stderr:\n%s", code, stderr.String())
	}
	if got := messagesPosts.Load(); got != 1 {
		t.Errorf("/v1/messages POST count = %d, want 1 (terminal 429 must not replay)", got)
	}
	if got := responsesPosts.Load(); got != 1 {
		t.Errorf("/v1/responses POST count = %d, want 1", got)
	}
	if _, err := os.Stat(filepath.Join(home, ".codex", "aiven.config.toml")); err != nil {
		t.Errorf("healthy codex should have been configured: %v", err)
	}
	if _, err := os.Stat(
		filepath.Join(home, ".claude", "aiven.settings.json"),
	); !os.IsNotExist(err) {
		t.Errorf("failing claude settings should not be written")
	}

	// Verify transient retryable 429 is NOT retained in cache and still retries after Back.
	var retryPosts atomic.Int32
	cache := map[probeKey]probeResult{}
	for round, wantErr := range []bool{true, false} {
		checks := basicChecks(t, 1, cache, func(w http.ResponseWriter, _ *http.Request) {
			if retryPosts.Add(1) == 1 {
				w.Header().Set("Retry-After", "1")
				w.WriteHeader(http.StatusTooManyRequests)
				_, _ = w.Write([]byte(`{"error":{"code":"rate_limit_exceeded","message":"Slow"}}`))
				return
			}
			_, _ = w.Write([]byte(`{"id":"synthetic","type":"message","content":[]}`))
		})
		if (checks[0].err != nil) != wantErr {
			t.Fatalf("transient 429 round %d: err = %v", round, checks[0].err)
		}
	}
	if got := retryPosts.Load(); got != 2 {
		t.Errorf("transient 429 posts = %d, want 2", got)
	}
}

func TestResumeCredentialHintMatchesParserAndBinaryName(t *testing.T) {
	t.Parallel()
	const (
		customBin = "my-aig"
		credID    = "aigc01ab23cd45e"
	)
	checkHint := func(t *testing.T, rendered, wantCmd, wantOrg, wantCred string, wantProv aivenapi.Provider) {
		t.Helper()
		const marker = "Resume it in Aiven Console or run: "
		_, after, ok := strings.Cut(rendered, marker)
		if !ok {
			t.Fatalf("missing hint marker in %q", rendered)
		}
		if cut, _, found := strings.Cut(after, " (if paused)"); found {
			after = cut
		}
		after = strings.TrimSpace(after)
		if after != wantCmd {
			t.Fatalf("hint command = %q, want %q", after, wantCmd)
		}
		prefix := customBin + " " + providerCredentialsCommand + " "
		argLine, ok := strings.CutPrefix(after, prefix)
		if !ok {
			t.Fatalf("hint command %q does not start with %q", after, prefix)
		}
		fields := strings.Fields(argLine)
		for i, f := range fields {
			switch f {
			case "<organization-id>":
				fields[i] = "org1a2b3c"
			case "<provider>":
				fields[i] = "openai"
			}
		}
		parsed, err := parseProviderCredentials(fields, customBin)
		if err != nil {
			t.Fatalf("parseProviderCredentials(%q) failed: %v", fields, err)
		}
		if parsed.sub != "resume" || parsed.org != wantOrg ||
			parsed.credentialID != wantCred || parsed.provider != wantProv {
			t.Errorf("parsed = %+v, want sub=resume org=%q cred=%q provider=%q",
				parsed, wantOrg, wantCred, wantProv)
		}
	}

	t.Run("gateway unknown selectors use placeholders", func(t *testing.T) {
		t.Parallel()
		got := gatewayErrorText(customBin, gateway.ErrProviderCredentialDisabled)
		checkHint(
			t,
			got,
			customBin+" provider-credentials resume --org <organization-id> --provider <provider>",
			"org1a2b3c",
			"",
			aivenapi.OpenAI,
		)
	})

	t.Run("gateway with known org preserves org", func(t *testing.T) {
		t.Parallel()
		got := gatewayErrorTextFor(customBin, "org999", gateway.ErrProviderCredentialDisabled)
		checkHint(
			t,
			got,
			customBin+" provider-credentials resume --org org999 --provider <provider>",
			"org999",
			"",
			aivenapi.OpenAI,
		)
	})

	t.Run("failAPI stored test 409 conflict includes resume and list hints", func(t *testing.T) {
		t.Parallel()
		var errb bytes.Buffer
		deps := Deps{Stderr: &errb, Command: customBin}
		code := failAPI(
			deps,
			providerCredentialsOptions{
				sub:          "test",
				stored:       true,
				org:          "org42",
				provider:     aivenapi.OpenAI,
				credentialID: credID,
			},
			&aivenapi.HTTPError{
				Status:  http.StatusConflict,
				Code:    aivenapi.CodeConflict,
				Message: "Provider credential is paused or no longer active",
			},
		)
		if code != 1 {
			t.Fatalf("failAPI exit = %d, want 1", code)
		}
		checkHint(
			t,
			errb.String(),
			customBin+" provider-credentials resume --org org42 --credential-id "+credID,
			"org42",
			credID,
			"",
		)
		if !strings.Contains(
			errb.String(),
			customBin+" provider-credentials list --org org42",
		) {
			t.Errorf("missing list hint in %q", errb.String())
		}
	})
}
