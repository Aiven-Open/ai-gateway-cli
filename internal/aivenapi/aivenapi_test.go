// Copyright (c) 2026 Aiven, Helsinki, Finland. https://aiven.io/

package aivenapi_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aiven-open/ai-gateway-cli/internal/aivenapi"
)

var (
	token        = "aivenv1-token-" + strings.Repeat("a", 16)
	anthropicKey = "sk-" + "ant-api03-" + strings.Repeat("a", 16) + "WXYZ"
	openAIKey    = "sk-" + "proj-" + strings.Repeat("a", 16) + "WXYZ"
)

const validCredID = "aigc01ab23cd45e"

const (
	credentialCreator    = `"created_by_user_id":"u123"`
	credentialCreateTime = `"create_time":"2026-12-07T03:00:00Z"`
	credentialUpdateTime = `"update_time":"2026-12-07T03:05:00Z"`
	credentialMetadata   = credentialCreator + "," + credentialCreateTime + "," + credentialUpdateTime
	credentialPauseTime  = `"2026-12-17T00:00:00+00:00"`
)

func TestValidateSecret(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		provider aivenapi.Provider
		secret   string
		wantErr  string
	}{
		{"anthropic api key", aivenapi.Anthropic, anthropicKey, ""},
		{"openai project key", aivenapi.OpenAI, openAIKey, ""},
		{"openai service account key", aivenapi.OpenAI, "sk-" + "svcacct-" + strings.Repeat("a", 16), ""},
		{"openai legacy key", aivenapi.OpenAI, "sk-" + strings.Repeat("a", 20), ""},
		{"shortest", aivenapi.OpenAI, "sk-" + strings.Repeat("a", 13), ""},
		{"longest", aivenapi.OpenAI, "sk-" + strings.Repeat("a", 509), ""},
		{"too short", aivenapi.OpenAI, "sk-" + strings.Repeat("a", 12), "16 to 512"},
		{"too long", aivenapi.OpenAI, "sk-" + strings.Repeat("a", 510), "16 to 512"},
		{"inner space", aivenapi.OpenAI, "sk-" + "proj-" + strings.Repeat("a", 4) + " " + strings.Repeat("a", 12), "printable ASCII"},
		{"trailing space", aivenapi.OpenAI, openAIKey + " ", "printable ASCII"},
		{"leading tab", aivenapi.OpenAI, "\t" + openAIKey, "printable ASCII"},
		{"newline", aivenapi.OpenAI, openAIKey + "\n", "printable ASCII"},
		{"trailing cr", aivenapi.OpenAI, openAIKey + "\r", "printable ASCII"},
		{"escape", aivenapi.OpenAI, "sk-" + "proj-\x1b[2J" + strings.Repeat("a", 10), "printable ASCII"},
		{"non-ascii", aivenapi.OpenAI, "sk-" + "proj-" + strings.Repeat("a", 14) + "é", "printable ASCII"},
		{"anthropic admin key", aivenapi.Anthropic, "sk-" + "ant-admin01-" + strings.Repeat("a", 16), "admin"},
		{"anthropic without prefix", aivenapi.Anthropic, openAIKey, "sk-ant-"},
		{"anthropic key as openai", aivenapi.OpenAI, anthropicKey, "Anthropic key"},
		{"openai admin key", aivenapi.OpenAI, "sk-" + "admin-" + strings.Repeat("a", 16), "admin"},
		{"aiven gateway key as openai", aivenapi.OpenAI, "sk-" + "aig-" + strings.Repeat("a", 16), "sk-aig"},
		{"openai without prefix", aivenapi.OpenAI, "AVNS_" + strings.Repeat("a", 16), "starts with sk-"},
		{"unknown provider", aivenapi.Provider("gemini"), openAIKey, "unknown provider"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := aivenapi.ValidateSecret(tc.provider, tc.secret)
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("ValidateSecret = %v, want nil", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("ValidateSecret = %v, want an error containing %q", err, tc.wantErr)
			}
			if len(tc.secret) >= 8 && strings.Contains(err.Error(), tc.secret) {
				t.Fatalf("error %q repeats the secret", err)
			}
		})
	}
}

func TestHostsAndIdentifiers(t *testing.T) {
	t.Parallel()
	if got := aivenapi.Hosts(aivenapi.OpenAI); len(got) != 2 || got[0] != "api.openai.com" ||
		got[1] != "eu.api.openai.com" {
		t.Errorf("Hosts(openai) = %q", got)
	}
	if aivenapi.ValidHost(aivenapi.Anthropic, "eu.api.openai.com") {
		t.Error("anthropic accepts an OpenAI host")
	}
	if !aivenapi.ValidHost(aivenapi.Anthropic, "api.anthropic.com") {
		t.Error("anthropic refuses its own host")
	}
	if _, ok := aivenapi.ParseProvider("Anthropic"); ok {
		t.Error("provider names are case-sensitive, as the API spells them")
	}
	if id, ok := aivenapi.ParseCredentialID("aigc01ab23cd45e"); !ok || id != "aigc01ab23cd45e" {
		t.Errorf("ParseCredentialID = %q, %v", id, ok)
	}
	for _, bad := range []string{
		"",
		"aigc",
		"aigc01ab23cd45",
		"aigc01ab23cd45ef",
		"AIGC01ab23cd45e",
		"aigc01AB23cd45e",
		"aigc01ab23cd45-",
		"0195f3e0-0000-7000-8000-00000000abcd",
		"../policies/openai",
	} {
		if _, ok := aivenapi.ParseCredentialID(bad); ok {
			t.Errorf("ParseCredentialID(%q) accepted", bad)
		}
	}
}

type recorded struct {
	method, path, auth, contentType string
	body                            map[string]any
}

type requestJournal struct {
	mu   sync.Mutex
	reqs []recorded
}

func (j *requestJournal) append(r recorded) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.reqs = append(j.reqs, r)
}

func (j *requestJournal) snapshot() []recorded {
	j.mu.Lock()
	defer j.mu.Unlock()
	return append([]recorded(nil), j.reqs...)
}

// api serves handler over TLS and records each request.
func api(
	t *testing.T,
	handler func(w http.ResponseWriter, r recorded),
) (aivenapi.Client, *requestJournal) {
	t.Helper()
	var journal requestJournal
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec := recorded{
			method: r.Method, path: r.URL.EscapedPath(), auth: r.Header.Get("Authorization"),
			contentType: r.Header.Get("Content-Type"),
		}
		data, _ := io.ReadAll(r.Body)
		if len(data) > 0 {
			if err := json.Unmarshal(data, &rec.body); err != nil {
				t.Errorf("request body is not JSON: %v", err)
			}
		}
		journal.append(rec)
		handler(w, rec)
	}))
	t.Cleanup(srv.Close)
	return aivenapi.Client{HTTP: srv.Client(), BaseURL: srv.URL, Token: token}, &journal
}

func TestRequestsCarryTheTokenAndContract(t *testing.T) {
	t.Parallel()
	const rotatedID = "aigc02ef45ab67c"
	c, reqs := api(t, func(w http.ResponseWriter, r recorded) {
		switch {
		case r.method == http.MethodGet:
			_, _ = w.Write([]byte(`{"providers":[{"provider":"openai","credential":null}]}`))
		case r.method == http.MethodPost && !strings.HasSuffix(r.path, "/test"):
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"credential":{"credential_id":"` + validCredID + `",` +
				`"provider":"openai","canonical_host":"eu.api.openai.com","key_suffix":"WXYZ",` +
				`"disabled":false,"disable_time":null,` + credentialMetadata + `}}`))
		case r.method == http.MethodPut:
			_, _ = w.Write([]byte(`{"credential":{"credential_id":"` + rotatedID + `",` +
				`"provider":"openai","canonical_host":"api.openai.com","key_suffix":"WXYZ",` +
				`"disabled":false,"disable_time":null,` + credentialMetadata + `}}`))
		case r.method == http.MethodPatch:
			disabled, _ := r.body["disabled"].(bool)
			disableTime := `null`
			if disabled {
				disableTime = credentialPauseTime
			}
			_, _ = w.Write([]byte(`{"credential":{"credential_id":"` + rotatedID + `",` +
				`"provider":"openai","canonical_host":"api.openai.com","key_suffix":"WXYZ",` +
				`"disabled":` + jsonBool(disabled) + `,"disable_time":` + disableTime + `,` + credentialMetadata + `}}`))
		case r.method == http.MethodDelete:
			w.WriteHeader(http.StatusNoContent)
		default:
			_, _ = w.Write([]byte(`{"outcome":"verified","status_code":200,"message":null}`))
		}
	})
	ctx := t.Context()
	l, err := c.List(ctx, "org1")
	if err != nil || len(l.Providers) != 1 || l.Providers[0].Provider != "openai" ||
		l.Providers[0].Credential != nil {
		t.Fatalf("List = %+v, %v", l, err)
	}
	if cred, err := c.Create(
		ctx,
		"org1",
		aivenapi.OpenAI,
		"eu.api.openai.com",
		openAIKey,
	); err != nil ||
		cred.CredentialID != validCredID ||
		cred.Paused() {
		t.Fatalf("Create = %+v, %v", cred, err)
	}
	if cred, err := c.Replace(
		ctx,
		"org1",
		validCredID,
		aivenapi.OpenAI,
		"api.openai.com",
		openAIKey,
	); err != nil || cred.CredentialID != rotatedID || cred.Paused() {
		t.Fatalf("Replace = %+v, %v", cred, err)
	}
	if cred, err := c.SetDisabled(ctx, "org1", rotatedID, true); err != nil ||
		!cred.Disabled || !cred.Paused() || cred.DisableTime == nil {
		t.Fatalf("SetDisabled(true) = %+v, %v", cred, err)
	}
	if cred, err := c.SetDisabled(ctx, "org1", rotatedID, false); err != nil ||
		cred.Disabled || cred.Paused() || cred.DisableTime != nil {
		t.Fatalf("SetDisabled(false) = %+v, %v", cred, err)
	}
	if err := c.Delete(ctx, "org1", rotatedID); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if r, err := c.TestCandidate(
		ctx,
		"org1",
		aivenapi.OpenAI,
		"api.openai.com",
		openAIKey,
	); err != nil ||
		!r.Verified() || r.StatusCode == nil || *r.StatusCode != 200 {
		t.Fatalf("TestCandidate = %+v, %v", r, err)
	}
	if r, err := c.TestStored(ctx, "org1", aivenapi.OpenAI, validCredID); err != nil ||
		!r.Verified() || r.StatusCode == nil || *r.StatusCode != 200 {
		t.Fatalf("TestStored = %+v, %v", r, err)
	}
	base := "/v1/organization/org1/ai-gateway/provider-credentials"
	itemBase := "/v1/organization/org1/ai-gateway/provider-credential"
	want := []struct {
		method, path string
		body         string
	}{
		{http.MethodGet, base, ""},
		{
			http.MethodPost,
			base,
			`{"api_key":"` + openAIKey + `","canonical_host":"eu.api.openai.com","provider":"openai"}`,
		},
		{
			http.MethodPut,
			itemBase + "/" + validCredID,
			`{"api_key":"` + openAIKey + `","canonical_host":"api.openai.com"}`,
		},
		{http.MethodPatch, itemBase + "/" + rotatedID, `{"disabled":true}`},
		{http.MethodPatch, itemBase + "/" + rotatedID, `{"disabled":false}`},
		{http.MethodDelete, itemBase + "/" + rotatedID, ""},
		{
			http.MethodPost,
			base + "/test",
			`{"api_key":"` + openAIKey + `","canonical_host":"api.openai.com","mode":"candidate","provider":"openai"}`,
		},
		{
			http.MethodPost,
			base + "/test",
			`{"credential_id":"` + validCredID + `","mode":"stored","provider":"openai"}`,
		},
	}
	got := reqs.snapshot()
	if len(got) != len(want) {
		t.Fatalf("%d requests, want %d", len(got), len(want))
	}
	for i, w := range want {
		r := got[i]
		body := ""
		if r.body != nil {
			data, _ := json.Marshal(r.body)
			body = string(data)
		}
		if r.method != w.method || r.path != w.path || body != w.body {
			t.Errorf(
				"request %d = %s %s %s, want %s %s %s",
				i,
				r.method,
				r.path,
				body,
				w.method,
				w.path,
				w.body,
			)
		}
		if r.auth != "Bearer "+token {
			t.Errorf("request %d Authorization = %q", i, r.auth)
		}
		if (w.body != "") != (r.contentType == "application/json") {
			t.Errorf("request %d Content-Type = %q", i, r.contentType)
		}
	}
}

func jsonBool(b bool) string {
	if b {
		return "true"
	}
	return "false"
}

func TestAuthorizationSchemePreservedWhenPrefixed(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		clientTok  string
		wantAuth   string
		echoedBody string
		wantErr    string
	}{
		{
			name:       "bare token defaults to Bearer",
			clientTok:  token,
			wantAuth:   "Bearer " + token,
			echoedBody: `{"message":"bad token ` + token + `"}`,
			wantErr:    "the Aiven API returned HTTP 400: bad token [redacted]",
		},
		{
			name:       "explicit Bearer scheme preserved",
			clientTok:  "bearer " + token,
			wantAuth:   "Bearer " + token,
			echoedBody: `{"message":"bad token ` + token + `"}`,
			wantErr:    "the Aiven API returned HTTP 400: bad token [redacted]",
		},
		{
			name:       "explicit aivenv1 scheme preserved",
			clientTok:  "AIVENV1 " + token,
			wantAuth:   "aivenv1 " + token,
			echoedBody: `{"message":"bad aivenv1 ` + token + ` and ` + token + `"}`,
			wantErr:    "the Aiven API returned HTTP 400: bad aivenv1 [redacted] and [redacted]",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c, reqs := api(t, func(w http.ResponseWriter, _ recorded) {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(tc.echoedBody))
			})
			c.Token = tc.clientTok
			_, err := c.List(t.Context(), "org1")
			if err == nil || err.Error() != tc.wantErr {
				t.Fatalf("err = %v, want %q", err, tc.wantErr)
			}
			got := reqs.snapshot()
			if len(got) != 1 || got[0].auth != tc.wantAuth {
				t.Fatalf("requests = %+v, want single Authorization %q", got, tc.wantAuth)
			}
		})
	}
}

// The API may echo what it was sent; neither the token nor the secret reaches an error message or code.
func TestErrorMessagesAreRedactedAndClassified(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		status   int
		body     string
		want     string
		wantCode string
		unauth   bool
	}{
		{
			"echoed secret and token", http.StatusBadRequest,
			`{"message":"bad secret ` + openAIKey + ` for token ` + token + `","errors":[]}`,
			"the Aiven API returned HTTP 400: bad secret [redacted] for token [redacted]", "", false,
		},
		{
			"errors list and control characters", http.StatusConflict,
			`{"errors":[{"message":"lock \u001b[31mtimeout","status":409}]}`,
			"the Aiven API returned HTTP 409: lock timeout", "", false,
		},
		{
			"acorn 404 not found envelope", http.StatusNotFound,
			`{"message":"Provider credential not found","errors":[{"message":"Provider credential not found",` +
				`"status":404,"error_code":"ai_gateway_provider_credential_not_found"}]}`,
			"provider credential not found (404): Provider credential not found",
			aivenapi.CodeNotFound, false,
		},
		{
			"acorn 409 conflict envelope for paused or stale credential", http.StatusConflict,
			`{"message":"Provider credential is paused or no longer active","errors":[` +
				`{"message":"Provider credential is paused or no longer active",` +
				`"status":409,"error_code":"ai_gateway_provider_credential_conflict"}]}`,
			"provider credential conflict (409): Provider credential is paused or no longer active",
			aivenapi.CodeConflict, false,
		},
		{
			"acorn 409 already exists envelope", http.StatusConflict,
			`{"message":"Provider credential already exists","errors":[` +
				`{"message":"Provider credential already exists",` +
				`"status":409,"error_code":"ai_gateway_provider_credential_already_exists"}]}`,
			"provider credential already exists (409): Provider credential already exists",
			aivenapi.CodeAlreadyExists, false,
		},
		{
			"acorn 422 pre-swap validation failure with probe_result", http.StatusUnprocessableEntity,
			`{"message":"The provider rejected the API key","errors":[` +
				`{"message":"The provider rejected the API key","status":422,` +
				`"error_code":"ai_gateway_provider_credential_validation_failed"}],` +
				`"probe_result":{"outcome":"auth_rejected","status_code":401,` +
				`"message":"Provider rejected api_key=` + openAIKey + `"}}`,
			"provider credential validation failed (422); the key was not saved: " +
				"The provider rejected the API key; " +
				"auth_rejected (provider HTTP 401): Provider rejected api_key=[redacted]",
			aivenapi.CodeValidationFailed, false,
		},
		{
			"acorn 422 validation failure without probe_result", http.StatusUnprocessableEntity,
			`{"message":"Provider credential validation failed","errors":[` +
				`{"message":"Provider credential validation failed","status":422,` +
				`"error_code":"ai_gateway_provider_credential_validation_failed"}]}`,
			"provider credential validation failed (422); the key was not saved: " +
				"Provider credential validation failed",
			aivenapi.CodeValidationFailed, false,
		},
		{
			"422 echoed credential in errors[0].error_code is redacted", http.StatusUnprocessableEntity,
			`{"message":"validation failed","errors":[{"message":"validation failed",` +
				`"status":422,"error_code":"rejected ` + openAIKey + `"}]}`,
			"the Aiven API returned HTTP 422: validation failed",
			"rejected [redacted]", false,
		},
		{
			"echoed token in nested error.code is redacted", http.StatusForbidden,
			`{"error":{"code":"token ` + token + ` rejected","message":"denied"}}`,
			"the Aiven API refused the request (403): denied",
			"token [redacted] rejected", false,
		},
		{
			"echoed bearer and unknown key in error_code is redacted", http.StatusBadRequest,
			`{"error_code":"bearer ` + token + ` key ` + anthropicKey + `","message":"bad request"}`,
			"the Aiven API returned HTTP 400: bad request",
			"bearer [redacted] key [redacted]", false,
		},
		{
			"named secret in top-level code is redacted", http.StatusUnprocessableEntity,
			`{"code":"api_key=abc123def","message":"bad input"}`,
			"the Aiven API returned HTTP 422: bad input",
			"api_key=[redacted]", false,
		},
		{
			"unauthorized", http.StatusUnauthorized, `{"message":"Invalid token"}`,
			"the Aiven API rejected the token (401): Invalid token", "", true,
		},
		{
			"forbidden without a body", http.StatusForbidden, `not json`,
			"the Aiven API refused the request (403)", "", false,
		},
		{
			"forbidden for a member", http.StatusForbidden,
			`{"message":"Only organization admins may do this","errors":[{"message":"Only organization ` +
				`admins may do this","status":403,"error_code":"user_not_organization_admin"}]}`,
			"the Aiven API refused the request (403); organization admin permission is required: " +
				"Only organization admins may do this",
			"user_not_organization_admin", false,
		},
		{
			"forbidden while the feature is off", http.StatusForbidden,
			`{"message":"AI Gateway is not enabled for this organization","errors":[{"message":"AI Gateway ` +
				`is not enabled for this organization","status":403,"error_code":"feature_not_enabled"}]}`,
			"the Aiven API refused the request (403): AI Gateway is not enabled for this organization",
			"feature_not_enabled", false,
		},
		{
			"forbidden with an echoed token", http.StatusForbidden,
			`{"error_code":"user_not_organization_admin","message":"token ` + token + ` lacks admin"}`,
			"the Aiven API refused the request (403); organization admin permission is required: " +
				"token [redacted] lacks admin",
			"user_not_organization_admin", false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c, _ := api(t, func(w http.ResponseWriter, _ recorded) {
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			})
			_, err := c.Create(t.Context(), "org1", aivenapi.OpenAI, "api.openai.com", openAIKey)
			var he *aivenapi.HTTPError
			if !errors.As(err, &he) || he.Status != tc.status || err.Error() != tc.want {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
			if he.Code != tc.wantCode {
				t.Fatalf("HTTPError.Code = %q, want %q", he.Code, tc.wantCode)
			}
			for _, leaked := range []string{openAIKey, anthropicKey, token} {
				if strings.Contains(he.Code, leaked) {
					t.Fatalf("HTTPError.Code leaked %q in %q", leaked, he.Code)
				}
				if strings.Contains(err.Error(), leaked) {
					t.Fatalf("err.Error() leaked %q in %q", leaked, err.Error())
				}
			}
			if errors.Is(err, aivenapi.ErrUnauthorized) != tc.unauth {
				t.Fatalf("errors.Is(ErrUnauthorized) = %v", !tc.unauth)
			}
		})
	}
}

func TestCandidateTestMessageIsRedacted(t *testing.T) {
	t.Parallel()
	c, _ := api(t, func(w http.ResponseWriter, _ recorded) {
		_, _ = w.Write([]byte(`{"outcome":"auth_rejected","status_code":401,` +
			`"message":"rejected \u001b[31m` + openAIKey + ` for ` + token + `"}`))
	})
	res, err := c.TestCandidate(t.Context(), "org1", aivenapi.OpenAI, "api.openai.com", openAIKey)
	if err != nil {
		t.Fatalf("TestCandidate: %v", err)
	}
	if res.Message == nil || *res.Message != "rejected [redacted] for [redacted]" {
		t.Fatalf("Message = %v", res.Message)
	}
}

// A redirect would carry the token and secret to another origin, so it is reported instead of followed.
func TestRedirectsAreNotFollowed(t *testing.T) {
	t.Parallel()
	var elsewhere atomic.Int32
	other := httptest.NewTLSServer(
		http.HandlerFunc(func(http.ResponseWriter, *http.Request) { elsewhere.Add(1) }),
	)
	t.Cleanup(other.Close)
	c, _ := api(t, func(w http.ResponseWriter, _ recorded) {
		w.Header().Set("Location", other.URL+"/steal")
		w.WriteHeader(http.StatusTemporaryRedirect)
	})
	c.HTTP = other.Client() // trusts both test certificates' issuer
	_, err := c.Create(t.Context(), "org1", aivenapi.OpenAI, "api.openai.com", openAIKey)
	var he *aivenapi.HTTPError
	if !errors.As(err, &he) || he.Status != http.StatusTemporaryRedirect {
		t.Fatalf("err = %v, want HTTP 307", err)
	}
	if elsewhere.Load() != 0 {
		t.Fatal("the redirect was followed")
	}
}

// A malformed redirect Location fails inside Go's client before CheckRedirect; UnreachableError must emit fixed
// diagnostics rather than unwrapping the raw url.Error and echoing credential-bearing header text.
func TestTransportErrorsEmitFixedDiagnosticsWithoutLeakingLocation(t *testing.T) {
	t.Parallel()
	malformedLoc := "https://evil.example/%ZZ?token=" + token + "&secret=" + openAIKey
	c, _ := api(t, func(w http.ResponseWriter, _ recorded) {
		w.Header().Set("Location", malformedLoc)
		w.WriteHeader(http.StatusTemporaryRedirect)
	})
	_, err := c.Create(t.Context(), "org1", aivenapi.OpenAI, "api.openai.com", openAIKey)
	var ue *aivenapi.UnreachableError
	if !errors.As(err, &ue) {
		t.Fatalf("err = %v, want UnreachableError", err)
	}
	msg := err.Error()
	if msg != "cannot reach the Aiven API at "+c.BaseURL+": transport failure" {
		t.Fatalf("err.Error() = %q", msg)
	}
	for _, leaked := range []string{"evil.example", "%ZZ", token, openAIKey, "Location"} {
		if strings.Contains(msg, leaked) {
			t.Fatalf("UnreachableError leaked %q in %q", leaked, msg)
		}
	}

	// Untrusted TLS certificate also produces a fixed diagnostic.
	untrusted := aivenapi.Client{
		HTTP:    &http.Client{},
		BaseURL: c.BaseURL,
		Token:   token,
	}
	_, err = untrusted.List(t.Context(), "org1")
	if !errors.As(err, &ue) ||
		err.Error() != "cannot reach the Aiven API at "+c.BaseURL+": TLS verification failed" {
		t.Fatalf("untrusted TLS err = %v", err)
	}
}

func TestListSkipsUnknownProvidersForwardCompatibly(t *testing.T) {
	t.Parallel()
	c, _ := api(t, func(w http.ResponseWriter, _ recorded) {
		_, _ = w.Write([]byte(`{"providers":[` +
			`{"provider":"gemini","credential":{"credential_id":"future-id","provider":"gemini"}},` +
			`{"provider":"openai","credential":{"credential_id":"` + validCredID + `",` +
			`"provider":"openai","canonical_host":"eu.api.openai.com","key_suffix":"WXYZ",` +
			`"disabled":false,"disable_time":null,"created_by_user_id":"u123",` +
			`"create_time":"2026-12-07T03:00:00Z","update_time":"2026-12-07T03:05:00Z"}},` +
			`{"provider":"anthropic","credential":null}` +
			`]}`))
	})
	l, err := c.List(t.Context(), "org1")
	if err != nil {
		t.Fatalf("List() with unknown provider error = %v", err)
	}
	if len(l.Providers) != 2 || l.Providers[0].Provider != "openai" ||
		l.Providers[0].Credential == nil || l.Providers[0].Credential.CredentialID != validCredID ||
		l.Providers[1].Provider != "anthropic" || l.Providers[1].Credential != nil {
		t.Fatalf("List() = %+v", l)
	}
}

func TestSetDisabledRefusesIncompleteOrInconsistentMetadata(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		metadata    string
		disableTime string
		disabled    bool
	}{
		{"missing create time", credentialCreator + "," + credentialUpdateTime, "null", false},
		{"missing update time", credentialCreator + "," + credentialCreateTime, "null", false},
		{"missing creator", credentialCreateTime + "," + credentialUpdateTime, "null", false},
		{"resumed with a pause timestamp", credentialMetadata, credentialPauseTime, false},
		{"paused without a pause timestamp", credentialMetadata, "null", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c, _ := api(t, func(w http.ResponseWriter, _ recorded) {
				_, _ = io.WriteString(w, `{"credential":{"credential_id":"`+validCredID+`",`+
					`"provider":"openai","canonical_host":"api.openai.com","key_suffix":"WXYZ",`+
					`"disabled":`+jsonBool(tc.disabled)+`,"disable_time":`+tc.disableTime+`,`+tc.metadata+`}}`)
			})
			cred, err := c.SetDisabled(t.Context(), "org1", validCredID, tc.disabled)
			if !errors.Is(err, aivenapi.ErrUnexpected) {
				t.Fatalf(
					"SetDisabled(%v) returned Paused() = %v, err = %v, want ErrUnexpected",
					tc.disabled,
					cred.Paused(),
					err,
				)
			}
		})
	}
}

func TestIncompleteSuccessIsUnexpected(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		call func(aivenapi.Client) error
		body string
	}{
		{
			name: "list null providers",
			call: func(c aivenapi.Client) error { _, err := c.List(t.Context(), "org1"); return err },
			body: `{"providers":null}`,
		},
		{
			name: "list uuid credential_id rejected",
			call: func(c aivenapi.Client) error { _, err := c.List(t.Context(), "org1"); return err },
			body: `{"providers":[{"provider":"openai",` +
				`"credential":{"credential_id":"0195f3e0-0000-7000-8000-00000000abcd","provider":"openai","canonical_host":"api.openai.com","key_suffix":"WXYZ",` +
				credentialMetadata + `}}]}`,
		},
		{
			name: "list invalid create_time rejected",
			call: func(c aivenapi.Client) error { _, err := c.List(t.Context(), "org1"); return err },
			body: `{"providers":[{"provider":"openai",` +
				`"credential":{"credential_id":"` + validCredID + `","provider":"openai","canonical_host":"api.openai.com","key_suffix":"WXYZ","create_time":"not-a-timestamp",` +
				credentialCreator + "," + credentialUpdateTime + `}}]}`,
		},
		{
			name: "list invalid disable_time rejected",
			call: func(c aivenapi.Client) error { _, err := c.List(t.Context(), "org1"); return err },
			body: `{"providers":[{"provider":"openai",` +
				`"credential":{"credential_id":"` + validCredID + `","provider":"openai","canonical_host":"api.openai.com","key_suffix":"WXYZ","disabled":true,"disable_time":"",` +
				credentialMetadata + `}}]}`,
		},
		{
			name: "list control characters in created_by_user_id rejected",
			call: func(c aivenapi.Client) error { _, err := c.List(t.Context(), "org1"); return err },
			body: `{"providers":[{"provider":"openai",` +
				`"credential":{"credential_id":"` + validCredID + `","provider":"openai","canonical_host":"api.openai.com","key_suffix":"WXYZ","created_by_user_id":"u123\u001b[31m",` +
				credentialCreateTime + "," + credentialUpdateTime + `}}]}`,
		},
		{
			name: "create null credential",
			call: func(c aivenapi.Client) error {
				_, err := c.Create(t.Context(), "org1", aivenapi.OpenAI, "api.openai.com", openAIKey)
				return err
			},
			body: `{"credential":null}`,
		},
		{
			name: "create invalid key suffix",
			call: func(c aivenapi.Client) error {
				_, err := c.Create(t.Context(), "org1", aivenapi.OpenAI, "api.openai.com", openAIKey)
				return err
			},
			body: `{"credential":{"credential_id":"` + validCredID + `","provider":"openai","canonical_host":"api.openai.com","key_suffix":"` + openAIKey + `",` +
				credentialMetadata + `}}`,
		},
		{
			name: "replace mismatched host",
			call: func(c aivenapi.Client) error {
				_, err := c.Replace(t.Context(), "org1", validCredID, aivenapi.OpenAI, "api.openai.com", openAIKey)
				return err
			},
			body: `{"credential":{"credential_id":"` + validCredID + `","provider":"openai","canonical_host":"eu.api.openai.com","key_suffix":"WXYZ",` +
				credentialMetadata + `}}`,
		},
		{
			name: "set disabled mismatched state",
			call: func(c aivenapi.Client) error {
				_, err := c.SetDisabled(t.Context(), "org1", validCredID, true)
				return err
			},
			body: `{"credential":{"credential_id":"` + validCredID + `","provider":"openai","canonical_host":"api.openai.com","key_suffix":"WXYZ","disabled":false,` +
				credentialMetadata + `}}`,
		},
		{
			name: "set disabled mismatched id",
			call: func(c aivenapi.Client) error {
				_, err := c.SetDisabled(t.Context(), "org1", validCredID, true)
				return err
			},
			body: `{"credential":{"credential_id":"aigc99ab88cd77e","provider":"openai","canonical_host":"api.openai.com","key_suffix":"WXYZ","disabled":true,"disable_time":` +
				credentialPauseTime + "," + credentialMetadata + `}}`,
		},
		{
			name: "candidate test empty outcome",
			call: func(c aivenapi.Client) error {
				_, err := c.TestCandidate(t.Context(), "org1", aivenapi.OpenAI, "api.openai.com", openAIKey)
				return err
			},
			body: `{"outcome":""}`,
		},
		{
			name: "candidate test echoed secret outcome",
			call: func(c aivenapi.Client) error {
				_, err := c.TestCandidate(t.Context(), "org1", aivenapi.OpenAI, "api.openai.com", openAIKey)
				return err
			},
			body: `{"outcome":"` + openAIKey + `","status_code":200}`,
		},
		{
			name: "stored test missing outcome",
			call: func(c aivenapi.Client) error {
				_, err := c.TestStored(t.Context(), "org1", aivenapi.OpenAI, validCredID)
				return err
			},
			body: `{"status_code":200}`,
		},
		{
			name: "stored test invalid vendor status",
			call: func(c aivenapi.Client) error {
				_, err := c.TestStored(t.Context(), "org1", aivenapi.OpenAI, validCredID)
				return err
			},
			body: `{"outcome":"verified","status_code":600}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c, _ := api(t, func(w http.ResponseWriter, _ recorded) {
				_, _ = w.Write([]byte(tc.body))
			})
			if err := tc.call(c); !errors.Is(err, aivenapi.ErrUnexpected) {
				t.Errorf("err = %v, want ErrUnexpected", err)
			}
		})
	}
}

func TestVerifiedOutcomes(t *testing.T) {
	t.Parallel()
	for outcome, want := range map[string]bool{
		"verified": true, "inference_verified": true, "models_scope_restricted": false,
		"auth_rejected": false, "quota_exceeded": false, "unreachable": false, "inconclusive": false,
		"something_new": false,
	} {
		if got := (aivenapi.TestResult{Outcome: outcome}).Verified(); got != want {
			t.Errorf("Verified(%s) = %v, want %v", outcome, got, want)
		}
	}
}

func TestClientWithNilHTTPDoesNotPanic(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"providers":[{"provider":"openai","credential":null}]}`))
	}))
	defer srv.Close()

	l, err := aivenapi.Client{BaseURL: srv.URL, Token: token}.List(t.Context(), "org1")
	if err != nil {
		t.Fatalf("List() with nil HTTP error = %v", err)
	}
	if len(l.Providers) != 1 || l.Providers[0].Provider != "openai" {
		t.Fatalf("List() = %+v, want [openai]", l)
	}
}

func TestTimeoutUsesCallerContextDeadline(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		<-release
	}))
	t.Cleanup(func() {
		close(release)
		srv.Close()
	})

	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	_, err := aivenapi.Client{HTTP: srv.Client(), BaseURL: srv.URL, Token: token}.List(ctx, "org1")
	var unreachable *aivenapi.UnreachableError
	if !errors.As(err, &unreachable) || unreachable.Limit <= 0 ||
		unreachable.Limit > 100*time.Millisecond {
		t.Fatalf("err = %v (unreachable=%+v), want context-bounded Limit", err, unreachable)
	}
	if strings.Contains(err.Error(), aivenapi.Timeout.String()) {
		t.Errorf("timeout message used constant Timeout instead of caller limit: %q", err.Error())
	}
}

func TestSanitizeRedactsNonEyJJWSAndSplitSecretsInErrorsAndTestMessages(t *testing.T) {
	t.Parallel()
	// Protected header with leading whitespace does not start with eyJ.
	nonEyJJWS := "eyAiYWxnIjoiUlMyNTYifQ" + "." + "eyJzdWIiOiJ1c2VyIn0" + "." + "signature123456"
	splitSecret := "sk-" + "1234\x1b[31m5678\u202e90abcdef\x1b[0m"
	reassembled := "sk-" + "1234" + "5678" + "90abcdef"

	t.Run("error body preserves known code and masks JWS and CSI-split secrets", func(t *testing.T) {
		t.Parallel()
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusConflict)
			_, _ = w.Write([]byte(
				`{"message":"paused ` + nonEyJJWS + ` ` +
					strings.ReplaceAll(splitSecret, "\x1b", `\u001b`) +
					`","errors":[{"message":"paused","status":409,` +
					`"error_code":"ai_gateway_provider_credential_conflict"}]}`,
			))
		}))
		defer srv.Close()

		_, err := aivenapi.Client{HTTP: srv.Client(), BaseURL: srv.URL, Token: token}.List(
			t.Context(),
			"org1",
		)
		var he *aivenapi.HTTPError
		if !errors.As(err, &he) || he.Code != aivenapi.CodeConflict {
			t.Fatalf("err = %v, want HTTPError with CodeConflict", err)
		}
		if strings.Contains(he.Message, nonEyJJWS) || strings.Contains(he.Message, reassembled) {
			t.Errorf("error message leaked secret: %q", he.Message)
		}
		if strings.Count(he.Message, "[redacted]") < 2 {
			t.Errorf("error message did not redact both credentials: %q", he.Message)
		}
	})

	t.Run("vendor test message masks non-eyJ JWS and CSI-split secrets", func(t *testing.T) {
		t.Parallel()
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(
				`{"outcome":"auth_rejected","status_code":401,"message":"bad ` +
					nonEyJJWS + ` ` + strings.ReplaceAll(splitSecret, "\x1b", `\u001b`) + `"}`,
			))
		}))
		defer srv.Close()

		res, err := aivenapi.Client{HTTP: srv.Client(), BaseURL: srv.URL, Token: token}.TestStored(
			t.Context(),
			"org1",
			aivenapi.OpenAI,
			validCredID,
		)
		if err != nil {
			t.Fatalf("TestStored err = %v", err)
		}
		if res.Message == nil {
			t.Fatal("expected sanitized message")
		}
		msg := *res.Message
		if strings.Contains(msg, nonEyJJWS) || strings.Contains(msg, reassembled) ||
			strings.Count(msg, "[redacted]") < 2 {
			t.Errorf("vendor test message leaked or missed redaction: %q", msg)
		}
	})
}
