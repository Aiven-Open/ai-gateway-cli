// Copyright (c) 2026 Aiven, Helsinki, Finland. https://aiven.io/

package cli_test

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/aiven-open/ai-gateway-cli/internal/cli"
	"github.com/aiven-open/ai-gateway-cli/internal/config"
)

var (
	apiToken     = "aiven-api-token-" + strings.Repeat("a", 12)
	anthropicKey = "sk-" + "ant-api03-" + strings.Repeat("a", 16) + "WXYZ"
	openAIKey    = "sk-" + "proj-" + strings.Repeat("a", 16) + "WXYZ"
)

const (
	credID        = "aigc01ab23cd45e"
	euCredID      = "aigc02cd45ef67a"
	rotatedCredID = "aigc03ef67ab89c"
	pcBase        = "/v1/organization/org1/ai-gateway/provider-credentials"
	pcItemBase    = "/v1/organization/org1/ai-gateway/provider-credential"
)

const listing = `{"providers":[` +
	`{"provider":"anthropic",` +
	`"credential":{"credential_id":"` + credID + `","provider":"anthropic","canonical_host":"api.anthropic.com",` +
	`"key_suffix":"9xQz","disabled":false,"disable_time":null,` +
	`"created_by_user_id":"u123","create_time":"2026-12-07T03:00:00Z",` +
	`"update_time":"2026-12-07T03:05:00Z"}},` +
	`{"provider":"openai","credential":null}]}`

const euOpenAIListing = `{"providers":[` +
	`{"provider":"anthropic","credential":null},` +
	`{"provider":"openai",` +
	`"credential":{"credential_id":"` + euCredID + `","provider":"openai","canonical_host":"eu.api.openai.com",` +
	`"key_suffix":"9xQz","disabled":false,"disable_time":null,` +
	`"created_by_user_id":"u123","create_time":"2026-12-07T03:00:00Z",` +
	`"update_time":"2026-12-07T03:05:00Z"}}]}`

const pausedListing = `{"providers":[` +
	`{"provider":"anthropic",` +
	`"credential":{"credential_id":"` + credID + `","provider":"anthropic","canonical_host":"api.anthropic.com",` +
	`"key_suffix":"9xQz","disabled":true,"disable_time":"2026-12-17T00:00:00+00:00",` +
	`"created_by_user_id":"u123","create_time":"2026-12-07T03:00:00Z",` +
	`"update_time":"2026-12-17T00:00:00+00:00"}},` +
	`{"provider":"openai","credential":null}]}`

type apiRequest struct {
	method, path, auth string
	body               map[string]any
}

// aivenAPIDouble answers the locked provider-credentials REST routes, journalling requests.
type aivenAPIDouble struct {
	*httptest.Server
	mu   sync.Mutex
	reqs []apiRequest
	// listBody overrides the GET /provider-credentials payload when non-empty.
	listBody string
	// outcome is what a credential test reports.
	outcome string
	// failStatus, when set, answers matching requests with failBody and optional Location header.
	failStatus   int
	failBody     string
	failLocation string
	// failMethod, when non-empty, restricts failStatus to requests with that HTTP method.
	failMethod string
	// testBody, when non-empty, overrides the JSON payload for POST /test.
	testBody string
	// replacePaused, when true, makes PUT /{id} preserve disabled=true on the rotated credential.
	replacePaused bool
}

func newAivenAPIDouble(t *testing.T) *aivenAPIDouble {
	t.Helper()
	d := &aivenAPIDouble{outcome: "verified", listBody: listing}
	d.Server = httptest.NewTLSServer(http.HandlerFunc(d.serve))
	t.Cleanup(d.Close)
	return d
}

func (d *aivenAPIDouble) serve(w http.ResponseWriter, r *http.Request) {
	req := apiRequest{method: r.Method, path: r.URL.EscapedPath(), auth: r.Header.Get("Authorization")}
	if data, _ := io.ReadAll(r.Body); len(data) > 0 {
		_ = json.Unmarshal(data, &req.body)
	}
	d.mu.Lock()
	d.reqs = append(d.reqs, req)
	listBody := d.listBody
	outcome := d.outcome
	failStatus, failBody, failLocation, failMethod := d.failStatus, d.failBody, d.failLocation, d.failMethod
	testBody := d.testBody
	replacePaused := d.replacePaused
	d.mu.Unlock()
	if failStatus != 0 && (failMethod == "" || failMethod == r.Method) {
		if failLocation != "" {
			w.Header().Set("Location", failLocation)
		}
		w.WriteHeader(failStatus)
		_, _ = w.Write([]byte(failBody))
		return
	}
	switch {
	case r.Method == http.MethodGet && req.path == pcBase:
		_, _ = w.Write([]byte(listBody))
	case r.Method == http.MethodPost && req.path == pcBase+"/test":
		if testBody != "" {
			_, _ = w.Write([]byte(testBody))
			return
		}
		_, _ = w.Write([]byte(`{"outcome":"` + outcome + `","status_code":200,"message":null}`))
	case r.Method == http.MethodPost && req.path == pcBase:
		apiKey, _ := req.body["api_key"].(string)
		provider, _ := req.body["provider"].(string)
		host, _ := req.body["canonical_host"].(string)
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"credential":{"credential_id":"` + rotatedCredID + `",` +
			`"provider":"` + provider + `","canonical_host":"` + host + `",` +
			`"key_suffix":"` + apiKey[len(apiKey)-4:] + `","disabled":false,"disable_time":null,` +
			`"created_by_user_id":"u123","create_time":"2026-12-07T03:00:00Z",` +
			`"update_time":"2026-12-07T03:05:00Z"}}`))
	case r.Method == http.MethodPut && strings.HasPrefix(req.path, pcItemBase+"/"):
		apiKey, _ := req.body["api_key"].(string)
		host, _ := req.body["canonical_host"].(string)
		provider := "openai"
		if strings.HasPrefix(apiKey, "sk-ant-") {
			provider = "anthropic"
		}
		disabledJSON := `"disabled":false,"disable_time":null`
		if replacePaused {
			disabledJSON = `"disabled":true,"disable_time":"2026-12-17T00:00:00+00:00"`
		}
		_, _ = w.Write([]byte(`{"credential":{"credential_id":"` + rotatedCredID + `",` +
			`"provider":"` + provider + `","canonical_host":"` + host + `",` +
			`"key_suffix":"` + apiKey[len(apiKey)-4:] + `",` + disabledJSON + `,` +
			`"created_by_user_id":"u123","create_time":"2026-12-07T03:00:00Z",` +
			`"update_time":"2026-12-07T03:05:00Z"}}`))
	case r.Method == http.MethodPatch && strings.HasPrefix(req.path, pcItemBase+"/"):
		id := strings.TrimPrefix(req.path, pcItemBase+"/")
		disabled, _ := req.body["disabled"].(bool)
		disabledJSON := `"disabled":false,"disable_time":null`
		if disabled {
			disabledJSON = `"disabled":true,"disable_time":"2026-12-17T00:00:00+00:00"`
		}
		_, _ = w.Write([]byte(`{"credential":{"credential_id":"` + id + `",` +
			`"provider":"anthropic","canonical_host":"api.anthropic.com",` +
			`"key_suffix":"9xQz",` + disabledJSON + `,` +
			`"created_by_user_id":"u123","create_time":"2026-12-07T03:00:00Z",` +
			`"update_time":"2026-12-07T03:05:00Z"}}`))
	case r.Method == http.MethodDelete && strings.HasPrefix(req.path, pcItemBase+"/"):
		w.WriteHeader(http.StatusNoContent)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

// answer sets what later requests receive.
func (d *aivenAPIDouble) answer(outcome string, failStatus int, failBody string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.outcome, d.failStatus, d.failBody, d.failLocation, d.failMethod, d.testBody = outcome, failStatus, failBody, "", "", ""
}

func (d *aivenAPIDouble) answerMethodFailure(method string, failStatus int, failBody string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.failMethod, d.failStatus, d.failBody, d.failLocation = method, failStatus, failBody, ""
}

func (d *aivenAPIDouble) setListBody(body string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.listBody = body
}

func (d *aivenAPIDouble) setReplacePaused(paused bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.replacePaused = paused
}

func (d *aivenAPIDouble) answerRedirect(status int, location string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.failMethod, d.failStatus, d.failLocation, d.failBody = "", status, location, ""
}

func (d *aivenAPIDouble) answerTestBody(body string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.failMethod, d.failStatus, d.testBody = "", 0, body
}

func (d *aivenAPIDouble) journal() []apiRequest {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]apiRequest(nil), d.reqs...)
}

// pcPrompter answers hidden prompts with secrets and line prompts with lines, in order.
type pcPrompter struct {
	secrets, lines []string
	prompts        []string
}

func (p *pcPrompter) ReadSecret(prompt string) (string, error) {
	p.prompts = append(p.prompts, prompt)
	if len(p.secrets) == 0 {
		return "", io.EOF
	}
	s := p.secrets[0]
	p.secrets = p.secrets[1:]
	return s, nil
}

func (p *pcPrompter) ReadLine(prompt string) (string, error) {
	p.prompts = append(p.prompts, prompt)
	if len(p.lines) == 0 {
		return "", io.EOF
	}
	s := p.lines[0]
	p.lines = p.lines[1:]
	return s, nil
}

type pcRun struct {
	stdin    string
	prompter cli.Prompter
	term     cli.Terminal
	// environ replaces the double's AIVEN_WEB_URL and AIVEN_TOKEN when not nil.
	environ []string
}

// run checks args as main does, then runs them against d.
func (p pcRun) run(t *testing.T, d *aivenAPIDouble, args ...string) result {
	t.Helper()
	environ := p.environ
	if environ == nil {
		environ = []string{"AIVEN_WEB_URL=" + d.URL, "AIVEN_TOKEN=" + apiToken}
	}
	var out, errb bytes.Buffer
	deps := cli.Deps{
		Stdin: strings.NewReader(
			p.stdin,
		),
		Stdout:   &out,
		Stderr:   &errb,
		HTTP:     d.Client(),
		Prompter: p.prompter,
		Term:     p.term,
	}
	full := append([]string{"provider-credentials"}, args...)
	if handled, code := cli.Informational(full, environ, deps); handled {
		return result{code, out.String(), errb.String()}
	}
	code := cli.Run(t.Context(), full, config.Env{Environ: environ}, deps)
	return result{code, out.String(), errb.String()}
}

func origin(d *aivenAPIDouble) string { return "Aiven API: " + d.URL + ", organization org1\n" }

func TestProviderCredentialsListShowsStatusAndCredentials(t *testing.T) {
	t.Parallel()
	d := newAivenAPIDouble(t)
	r := pcRun{}.run(t, d, "list", "--org", "org1")
	want := "anthropic:\n" +
		"  Status: Active\n" +
		"  credential " + credID + ", api.anthropic.com, key ending 9xQz\n" +
		"  created 2026-12-07T03:00:00Z by u123, updated 2026-12-07T03:05:00Z\n" +
		"openai:\n" +
		"  no credential stored\n"
	if r.code != 0 || r.stdout != want || r.stderr != origin(d) {
		t.Fatalf("exit %d\nstdout %q\nstderr %q", r.code, r.stdout, r.stderr)
	}
	reqs := d.journal()
	if len(reqs) != 1 || reqs[0].method != http.MethodGet || reqs[0].path != pcBase ||
		reqs[0].auth != "Bearer "+apiToken {
		t.Fatalf("requests = %+v", reqs)
	}
}

func TestProviderCredentialsListShowsPausedStatus(t *testing.T) {
	t.Parallel()
	d := newAivenAPIDouble(t)
	d.setListBody(pausedListing)
	r := pcRun{}.run(t, d, "list", "--org", "org1")
	want := "anthropic:\n" +
		"  Status: Paused (since 2026-12-17T00:00:00+00:00)\n" +
		"  credential " + credID + ", api.anthropic.com, key ending 9xQz\n" +
		"  created 2026-12-07T03:00:00Z by u123, updated 2026-12-17T00:00:00+00:00\n" +
		"openai:\n" +
		"  no credential stored\n"
	if r.code != 0 || r.stdout != want {
		t.Fatalf("exit %d\nstdout %q\nstderr %q", r.code, r.stdout, r.stderr)
	}
}

func TestProviderCredentialsListJSONKeepsTheContractShape(t *testing.T) {
	t.Parallel()
	d := newAivenAPIDouble(t)
	r := pcRun{}.run(t, d, "list", "--json", "--org=org1")
	if r.code != 0 {
		t.Fatalf("exit %d: %s", r.code, r.stderr)
	}
	var got, want any
	if err := json.Unmarshal([]byte(r.stdout), &got); err != nil {
		t.Fatalf("stdout is not JSON: %v\n%s", err, r.stdout)
	}
	_ = json.Unmarshal([]byte(listing), &want)
	gotText, _ := json.Marshal(got)
	wantText, _ := json.Marshal(want)
	if !bytes.Equal(gotText, wantText) {
		t.Fatalf("stdout = %s\nwant %s", gotText, wantText)
	}
}

func TestProviderCredentialsSetCreatesViaPOSTWhenNoneStored(t *testing.T) {
	t.Parallel()
	d := newAivenAPIDouble(t)
	r := pcRun{stdin: openAIKey + "\r\n"}.run(t, d,
		"set", "openai", "--org", "org1", "--host", "eu.api.openai.com", "--secret-stdin")
	if r.code != 0 ||
		r.stdout != "openai credential "+rotatedCredID+" saved: "+
			"eu.api.openai.com, key ending WXYZ\n" {
		t.Fatalf("exit %d\nstdout %q\nstderr %q", r.code, r.stdout, r.stderr)
	}
	reqs := d.journal()
	if len(reqs) != 2 ||
		reqs[0].method != http.MethodGet || reqs[0].path != pcBase ||
		reqs[1].method != http.MethodPost || reqs[1].path != pcBase ||
		reqs[1].body["provider"] != "openai" ||
		reqs[1].body["api_key"] != openAIKey ||
		reqs[1].body["canonical_host"] != "eu.api.openai.com" ||
		len(reqs[1].body) != 3 {
		t.Fatalf("requests = %+v", reqs)
	}
	if strings.Contains(r.stdout+r.stderr, openAIKey) {
		t.Fatal("output repeats the key")
	}
}

func TestProviderCredentialsSetRotatesExistingViaPUTAndPrompts(t *testing.T) {
	t.Parallel()
	d := newAivenAPIDouble(t)
	p := &pcPrompter{secrets: []string{anthropicKey}}
	r := pcRun{prompter: p}.run(t, d, "set", "anthropic", "--org", "org1")
	if r.code != 0 ||
		r.stdout != "anthropic credential "+rotatedCredID+" saved: api.anthropic.com, key ending WXYZ\n" {
		t.Fatalf("exit %d\nstdout %q\nstderr %q", r.code, r.stdout, r.stderr)
	}
	if len(p.prompts) != 1 || p.prompts[0] != "Paste the Anthropic API key: " {
		t.Fatalf("prompts = %q; the token comes from AIVEN_TOKEN", p.prompts)
	}
	reqs := d.journal()
	if len(reqs) != 2 ||
		reqs[0].method != http.MethodGet || reqs[0].path != pcBase ||
		reqs[1].method != http.MethodPut || reqs[1].path != pcItemBase+"/"+credID ||
		reqs[1].body["canonical_host"] != "api.anthropic.com" ||
		reqs[1].body["api_key"] != anthropicKey ||
		len(reqs[1].body) != 2 {
		t.Fatalf("requests = %+v", reqs)
	}
}

func TestProviderCredentialsSetExplicitCredentialIDAndHostSkipsListAndPreservesPaused(
	t *testing.T,
) {
	t.Parallel()
	d := newAivenAPIDouble(t)
	d.setReplacePaused(true)
	r := pcRun{stdin: anthropicKey}.run(
		t, d, "set", "anthropic", "--org", "org1",
		"--credential-id", credID, "--host", "api.anthropic.com", "--secret-stdin",
	)
	if r.code != 0 ||
		r.stdout != "anthropic credential "+rotatedCredID+" saved (paused): api.anthropic.com, key ending WXYZ\n" {
		t.Fatalf("exit %d\nstdout %q\nstderr %q", r.code, r.stdout, r.stderr)
	}
	reqs := d.journal()
	if len(reqs) != 1 || reqs[0].method != http.MethodPut || reqs[0].path != pcItemBase+"/"+credID {
		t.Fatalf("requests = %+v", reqs)
	}
}

func TestProviderCredentialsSetRotationPreservesEUResidencyUnlessHostExplicit(t *testing.T) {
	t.Parallel()

	t.Run("omitted host preserves eu.api.openai.com", func(t *testing.T) {
		t.Parallel()
		d := newAivenAPIDouble(t)
		d.setListBody(euOpenAIListing)
		r := pcRun{stdin: openAIKey}.run(t, d, "set", "openai", "--org", "org1", "--secret-stdin")
		if r.code != 0 ||
			r.stdout != "openai credential "+rotatedCredID+" saved: eu.api.openai.com, key ending WXYZ\n" {
			t.Fatalf("exit %d\nstdout %q\nstderr %q", r.code, r.stdout, r.stderr)
		}
		reqs := d.journal()
		if len(reqs) != 2 ||
			reqs[0].method != http.MethodGet ||
			reqs[1].method != http.MethodPut || reqs[1].path != pcItemBase+"/"+euCredID ||
			reqs[1].body["canonical_host"] != "eu.api.openai.com" {
			t.Fatalf("requests = %+v", reqs)
		}
	})

	t.Run(
		"omitted host with --test-first lists first and tests against eu.api.openai.com",
		func(t *testing.T) {
			t.Parallel()
			d := newAivenAPIDouble(t)
			d.setListBody(euOpenAIListing)
			r := pcRun{stdin: openAIKey}.run(
				t, d, "set", "openai", "--org", "org1", "--secret-stdin", "--test-first",
			)
			if r.code != 0 ||
				r.stdout != "openai credential "+rotatedCredID+" saved: eu.api.openai.com, key ending WXYZ\n" {
				t.Fatalf("exit %d\nstdout %q\nstderr %q", r.code, r.stdout, r.stderr)
			}
			reqs := d.journal()
			if len(reqs) != 3 ||
				reqs[0].method != http.MethodGet ||
				reqs[1].method != http.MethodPost || reqs[1].path != pcBase+"/test" ||
				reqs[1].body["canonical_host"] != "eu.api.openai.com" ||
				reqs[2].method != http.MethodPut || reqs[2].path != pcItemBase+"/"+euCredID ||
				reqs[2].body["canonical_host"] != "eu.api.openai.com" {
				t.Fatalf("requests = %+v", reqs)
			}
		},
	)

	t.Run(
		"explicit --credential-id with omitted host still preserves eu.api.openai.com",
		func(t *testing.T) {
			t.Parallel()
			d := newAivenAPIDouble(t)
			d.setListBody(euOpenAIListing)
			r := pcRun{stdin: openAIKey}.run(
				t, d, "set", "openai", "--org", "org1", "--credential-id", euCredID, "--secret-stdin",
			)
			if r.code != 0 ||
				r.stdout != "openai credential "+rotatedCredID+" saved: eu.api.openai.com, key ending WXYZ\n" {
				t.Fatalf("exit %d\nstdout %q\nstderr %q", r.code, r.stdout, r.stderr)
			}
			reqs := d.journal()
			if len(reqs) != 2 ||
				reqs[0].method != http.MethodGet ||
				reqs[1].method != http.MethodPut || reqs[1].path != pcItemBase+"/"+euCredID ||
				reqs[1].body["canonical_host"] != "eu.api.openai.com" {
				t.Fatalf("requests = %+v", reqs)
			}
		},
	)

	t.Run("explicit --host changes host on rotation", func(t *testing.T) {
		t.Parallel()
		d := newAivenAPIDouble(t)
		d.setListBody(euOpenAIListing)
		r := pcRun{stdin: openAIKey}.run(
			t, d, "set", "openai", "--org", "org1", "--host", "api.openai.com", "--secret-stdin",
		)
		if r.code != 0 ||
			r.stdout != "openai credential "+rotatedCredID+" saved: api.openai.com, key ending WXYZ\n" {
			t.Fatalf("exit %d\nstdout %q\nstderr %q", r.code, r.stdout, r.stderr)
		}
		reqs := d.journal()
		if len(reqs) != 2 ||
			reqs[0].method != http.MethodGet ||
			reqs[1].method != http.MethodPut || reqs[1].path != pcItemBase+"/"+euCredID ||
			reqs[1].body["canonical_host"] != "api.openai.com" {
			t.Fatalf("requests = %+v", reqs)
		}
	})
}

func TestProviderCredentialsSetSurfaces422ValidationFailureWithoutSuccess(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		provider string
		key      string
		method   string
		body     string
		want     string
	}{
		{
			name:     "create acorn 422 with probe_result",
			provider: "openai",
			key:      openAIKey,
			method:   http.MethodPost,
			body: `{"message":"The provider rejected the API key","errors":[` +
				`{"message":"The provider rejected the API key","status":422,` +
				`"error_code":"ai_gateway_provider_credential_validation_failed"}],` +
				`"probe_result":{"outcome":"auth_rejected","status_code":401,"message":"Invalid API key"}}`,
			want: "provider-credentials set: provider credential validation failed (422); " +
				"the key was not saved: The provider rejected the API key; " +
				"auth_rejected (provider HTTP 401): Invalid API key\n",
		},
		{
			name:     "rotate acorn 422 envelope",
			provider: "anthropic",
			key:      anthropicKey,
			method:   http.MethodPut,
			body: `{"message":"Pre-swap probe failed: auth_rejected","errors":[` +
				`{"message":"Pre-swap probe failed: auth_rejected","status":422,` +
				`"error_code":"ai_gateway_provider_credential_validation_failed"}]}`,
			want: "provider-credentials set: provider credential validation failed (422); " +
				"the key was not saved: Pre-swap probe failed: auth_rejected\n",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d := newAivenAPIDouble(t)
			d.answerMethodFailure(tc.method, http.StatusUnprocessableEntity, tc.body)
			r := pcRun{stdin: tc.key}.run(
				t, d, "set", tc.provider, "--org", "org1", "--secret-stdin",
			)
			if r.code != 1 || r.stdout != "" || !strings.HasSuffix(r.stderr, tc.want) {
				t.Fatalf("exit %d\nstdout %q\nstderr %q\nwant suffix %q", r.code, r.stdout, r.stderr, tc.want)
			}
			if strings.Contains(r.stderr, tc.key) {
				t.Fatal("stderr leaked the key")
			}
		})
	}
}

func TestProviderCredentialsTestFirstGatesTheWrite(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		outcome string
		saved   bool
	}{
		{"verified", true},
		{"inference_verified", true},
		{"models_scope_restricted", false},
		{"auth_rejected", false},
		{"inconclusive", false},
	} {
		t.Run(tc.outcome, func(t *testing.T) {
			t.Parallel()
			d := newAivenAPIDouble(t)
			d.answer(tc.outcome, 0, "")
			r := pcRun{
				stdin: openAIKey,
			}.run(
				t,
				d,
				"set",
				"openai",
				"--org",
				"org1",
				"--secret-stdin",
				"--test-first",
			)
			reqs := d.journal()
			if len(reqs) < 2 ||
				reqs[0].method != http.MethodGet || reqs[0].path != pcBase ||
				reqs[1].method != http.MethodPost || reqs[1].path != pcBase+"/test" ||
				reqs[1].body["mode"] != "candidate" || reqs[1].body["api_key"] != openAIKey ||
				reqs[1].body["canonical_host"] != "api.openai.com" || reqs[1].body["provider"] != "openai" {
				t.Fatalf("requests = %+v", reqs)
			}
			if !tc.saved {
				want := "aiven-ai-gateway: provider-credentials set: the test found " + tc.outcome +
					" (provider HTTP 200); the key was not saved\n"
				if r.code != 1 || len(reqs) != 2 || !strings.HasSuffix(r.stderr, want) || r.stdout != "" {
					t.Fatalf("exit %d, %d requests\nstderr %q", r.code, len(reqs), r.stderr)
				}
				return
			}
			if r.code != 0 || len(reqs) != 3 ||
				reqs[2].method != http.MethodPost || reqs[2].path != pcBase {
				t.Fatalf("exit %d, requests %+v\nstderr %q", r.code, reqs, r.stderr)
			}
		})
	}
}

// Secrets never come from argv and arguments are never echoed: a pasted key may be a positional argument too.
func TestProviderCredentialsRefuseSecretsOnTheCommandLine(t *testing.T) {
	t.Parallel()
	d := newAivenAPIDouble(t)
	for _, args := range [][]string{
		{"set", "openai", "--org", "org1", "--secret", openAIKey},
		{"set", "openai", "--org", "org1", "--secret=" + openAIKey},
		{"test", "openai", "--org", "org1", "--secret", openAIKey},
		{"list", "--org", "org1", "--token=" + apiToken},
		{"set", "anthropic", "--org", "org1", "--api-key", anthropicKey},
		{"set", "anthropic", anthropicKey, "--org", "org1"},
		{"set", anthropicKey, "--org", "org1"},
		{"set", "openai", "--org", "org1", "--host", openAIKey},
		{"delete", openAIKey, "--org", "org1", "--yes"},
		{"set", "openai", "--org", openAIKey, "--secret-stdin"},
		{"set", "openai", "--org", "org1", "--secret-stdin", "--" + openAIKey},
	} {
		r := pcRun{stdin: openAIKey}.run(t, d, args...)
		if r.code != 1 || r.stdout != "" ||
			!strings.HasPrefix(r.stderr, "aiven-ai-gateway: provider-credentials ") ||
			strings.Contains(r.stderr, "candidate") ||
			strings.Contains(r.stderr, apiToken) {
			t.Errorf("%q: exit %d, stdout %q, stderr %q", args, r.code, r.stdout, r.stderr)
		}
	}
	for _, flag := range []string{"--secret", "--secret=x", "--token", "--key=x", "--api-key", "--password"} {
		r := pcRun{}.run(t, d, "set", "openai", "--org", "org1", flag)
		if !strings.HasSuffix(
			r.stderr,
			"provider-credentials set: do not pass secrets or tokens on the command "+
				"line; use --secret-stdin, --token-stdin, AIVEN_TOKEN or the terminal prompt\n",
		) {
			t.Errorf("%s: stderr %q", flag, r.stderr)
		}
	}
	if reqs := d.journal(); len(reqs) != 0 {
		t.Fatalf("refused invocations sent %d requests", len(reqs))
	}
}

func TestProviderCredentialsRefuseBadInputBeforeAnyRequest(t *testing.T) {
	t.Parallel()
	d := newAivenAPIDouble(t)
	for _, tc := range []struct {
		name  string
		run   pcRun
		args  []string
		error string
	}{
		{"no subcommand", pcRun{}, nil,
			"provider-credentials: name a subcommand: list, set, pause, resume, delete or test. Run: aiven-ai-gateway provider-credentials --help"},
		{"unknown subcommand", pcRun{}, []string{"rotate"},
			"provider-credentials: name a subcommand: list, set, pause, resume, delete or test. Run: aiven-ai-gateway provider-credentials --help"},
		{"removed policy subcommand", pcRun{}, []string{"policy", "openai", "aiven_only", "--org", "org1"},
			"provider-credentials: name a subcommand: list, set, pause, resume, delete or test. Run: aiven-ai-gateway provider-credentials --help"},
		{"missing org", pcRun{}, []string{"list"},
			"provider-credentials list: --org <organization_id> is required. Run: aiven-ai-gateway provider-credentials --help"},
		{"bad org", pcRun{}, []string{"list", "--org", "../x"},
			"provider-credentials list: --org must be an organization id, such as org1a2b3c4d5e6"},
		{"flag of another subcommand", pcRun{}, []string{"list", "--org", "org1", "--yes"},
			"provider-credentials list: unknown flag. Run: aiven-ai-gateway provider-credentials --help"},
		{"repeated flag", pcRun{}, []string{"list", "--org", "org1", "--org", "org2"},
			"provider-credentials list: --org is given more than once. Run: aiven-ai-gateway provider-credentials --help"},
		{"value on a switch", pcRun{}, []string{"list", "--org", "org1", "--json=yes"},
			"provider-credentials list: --json takes no value. Run: aiven-ai-gateway provider-credentials --help"},
		{"missing value", pcRun{}, []string{"list", "--org"},
			"provider-credentials list: --org needs a value. Run: aiven-ai-gateway provider-credentials --help"},
		{"empty inline value", pcRun{}, []string{"list", "--org="},
			"provider-credentials list: --org needs a value. Run: aiven-ai-gateway provider-credentials --help"},
		{"flag as value", pcRun{}, []string{"list", "--org", "--json"},
			"provider-credentials list: --org needs a value. Run: aiven-ai-gateway provider-credentials --help"},
		{"unknown provider", pcRun{}, []string{"set", "gemini", "--org", "org1", "--secret-stdin"},
			"provider-credentials set: the provider must be anthropic or openai"},
		{"host of another provider", pcRun{stdin: anthropicKey},
			[]string{"set", "anthropic", "--org", "org1", "--host", "eu.api.openai.com", "--secret-stdin"},
			"provider-credentials set: --host must be one of api.anthropic.com"},
		{"secret without a terminal", pcRun{}, []string{"set", "openai", "--org", "org1"},
			"provider-credentials set: pass the key with --secret-stdin without a terminal"},
		{"malformed key", pcRun{stdin: "sk-" + "ant-admin01-" + strings.Repeat("a", 16) + "\n"},
			[]string{"set", "anthropic", "--org", "org1", "--secret-stdin"},
			"provider-credentials set: key not sent: an Anthropic admin key is refused; use an Anthropic API key (sk-ant-…)"},
		{"key with trailing bare CR at EOF", pcRun{stdin: openAIKey + "\r"},
			[]string{"set", "openai", "--org", "org1", "--secret-stdin"},
			"provider-credentials set: key not sent: the key must be printable ASCII without spaces, tabs or control characters"},
		{"key with extra CR before CRLF", pcRun{stdin: openAIKey + "\r\r\n"},
			[]string{"set", "openai", "--org", "org1", "--secret-stdin"},
			"provider-credentials set: key not sent: the key must be printable ASCII without spaces, tabs or control characters"},
		{"key with surrounding space", pcRun{stdin: " " + openAIKey + "\n"},
			[]string{"set", "openai", "--org", "org1", "--secret-stdin"},
			"provider-credentials set: key not sent: the key must be printable ASCII without spaces, tabs or control characters"},
		{"empty key", pcRun{stdin: "\n"}, []string{"set", "openai", "--org", "org1", "--secret-stdin"},
			"provider-credentials set: empty key"},
		{"token-stdin on terminal", pcRun{term: cli.Terminal{StdinTTY: true}},
			[]string{"list", "--org", "org1", "--token-stdin"},
			"provider-credentials list: --token-stdin reads from piped or redirected stdin, not a terminal; " +
				"pipe the token or set AIVEN_TOKEN"},
		{"secret-stdin on terminal", pcRun{term: cli.Terminal{StdinTTY: true}},
			[]string{"set", "openai", "--org", "org1", "--secret-stdin"},
			"provider-credentials set: --secret-stdin reads from piped or redirected stdin, not a terminal; " +
				"pipe the key or omit --secret-stdin for a hidden prompt"},
		{"secret-stdin with prompter", pcRun{prompter: &pcPrompter{}},
			[]string{"test", "openai", "--org", "org1", "--secret-stdin"},
			"provider-credentials test: --secret-stdin reads from piped or redirected stdin, not a terminal; " +
				"pipe the key or omit --secret-stdin for a hidden prompt"},
		{"both stdin flags", pcRun{},
			[]string{"set", "openai", "--org", "org1", "--secret-stdin", "--token-stdin"},
			"provider-credentials set: --token-stdin and --secret-stdin cannot share stdin; set AIVEN_TOKEN instead"},
		{"delete without confirmation", pcRun{}, []string{"delete", credID, "--org", "org1"},
			"provider-credentials delete: pass --yes to delete without a terminal"},
		{"delete a non-credential-id", pcRun{}, []string{"delete", "openai", "--org", "org1", "--yes"},
			"provider-credentials delete: the credential id must be a provider credential id (such as aigc01ab23cd45e), as list shows it"},
		{"delete a legacy uuid", pcRun{}, []string{"delete", "0195f3e0-0000-7000-8000-00000000abcd", "--org", "org1", "--yes"},
			"provider-credentials delete: the credential id must be a provider credential id (such as aigc01ab23cd45e), as list shows it"},
		{"pause with uppercase credential id", pcRun{}, []string{"pause", "--org", "org1", "--credential-id", "AIGC01ab23cd45e"},
			"provider-credentials pause: --credential-id must be a provider credential id, such as aigc01ab23cd45e"},
		{"pause missing selector", pcRun{}, []string{"pause", "--org", "org1"},
			"provider-credentials pause: pass --credential-id <id> or --provider <provider>. Run: aiven-ai-gateway provider-credentials --help"},
		{"pause both selectors", pcRun{}, []string{"pause", "--org", "org1", "--credential-id", credID, "--provider", "anthropic"},
			"provider-credentials pause: pass either --credential-id or --provider, not both. Run: aiven-ai-gateway provider-credentials --help"},
		{"resume bad provider", pcRun{}, []string{"resume", "--org", "org1", "--provider", "gemini"},
			"provider-credentials resume: --provider must be anthropic or openai"},
		{"resume unexpected positional", pcRun{}, []string{"resume", credID, "--org", "org1"},
			"provider-credentials resume: unexpected argument. Run: aiven-ai-gateway provider-credentials --help"},
		{"stored without credential id", pcRun{},
			[]string{"test", "openai", "--org", "org1", "--stored"},
			"provider-credentials test: --stored needs --credential-id. Run: aiven-ai-gateway provider-credentials --help"},
		{"stored with a new key", pcRun{},
			[]string{"test", "openai", "--org", "org1", "--stored", "--credential-id", credID, "--secret-stdin"},
			"provider-credentials test: --stored tests the saved key; --secret-stdin and --host test a new one. " +
				"Run: aiven-ai-gateway provider-credentials --help"},
		{"credential id without stored", pcRun{},
			[]string{"test", "openai", "--org", "org1", "--credential-id", credID},
			"provider-credentials test: --credential-id needs --stored. Run: aiven-ai-gateway provider-credentials --help"},
		{"removed revision flag", pcRun{},
			[]string{"test", "openai", "--org", "org1", "--stored", "--credential-id", credID, "--revision", "2"},
			"provider-credentials test: unknown flag. Run: aiven-ai-gateway provider-credentials --help"},
		{"no token", pcRun{environ: []string{"AIVEN_WEB_URL=" + "https://127.0.0.1:1"}},
			[]string{"list", "--org", "org1"},
			"provider-credentials list: an Aiven API token is required: set AIVEN_TOKEN or pass --token-stdin"},
		{"plain HTTP API", pcRun{environ: []string{"AIVEN_WEB_URL=http://127.0.0.1:1", "AIVEN_TOKEN=" + apiToken}},
			[]string{"list", "--org", "org1"},
			"invalid AIVEN_WEB_URL: HTTPS is required because HTTP exposes bearer credentials"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := tc.run.run(t, d, tc.args...)
			if r.code != 1 || r.stdout != "" ||
				!strings.HasSuffix(r.stderr, "aiven-ai-gateway: "+tc.error+"\n") {
				t.Fatalf("exit %d\nstdout %q\nstderr %q\nwant   %q", r.code, r.stdout, r.stderr, tc.error)
			}
		})
	}
	if reqs := d.journal(); len(reqs) != 0 {
		t.Fatalf("refused invocations sent %d requests", len(reqs))
	}
}

func TestProviderCredentialsTokenSources(t *testing.T) {
	t.Parallel()
	d := newAivenAPIDouble(t)
	noToken := []string{"AIVEN_WEB_URL=" + d.URL}
	r := pcRun{
		stdin:   "stdin-token-0123\n",
		environ: append(noToken, "AIVEN_TOKEN=env-token"),
	}.run(
		t,
		d,
		"list",
		"--org",
		"org1",
		"--token-stdin",
	)
	if r.code != 0 {
		t.Fatalf("--token-stdin: exit %d: %s", r.code, r.stderr)
	}
	// Missing token is never read from an interactive terminal prompt.
	p := &pcPrompter{secrets: []string{"unused-prompt-token"}}
	if r := (pcRun{prompter: p, term: cli.Terminal{StdinTTY: true}, environ: noToken}).run(
		t, d, "list", "--org", "org1",
	); r.code != 1 || len(p.prompts) != 0 ||
		!strings.HasSuffix(
			r.stderr,
			"an Aiven API token is required: set AIVEN_TOKEN or pass --token-stdin\n",
		) {
		t.Fatalf(
			"missing token with terminal: exit %d, prompts %q, stderr %q",
			r.code,
			p.prompts,
			r.stderr,
		)
	}
	if r := (pcRun{environ: append(noToken, "AIVEN_TOKEN=aivenv1 explicit-v1-token")}).run(
		t, d, "list", "--org", "org1",
	); r.code != 0 {
		t.Fatalf("explicit aivenv1 prefix: exit %d: %s", r.code, r.stderr)
	}
	if r := (pcRun{environ: append(noToken, "AIVEN_TOKEN=bearer explicit-bearer-token")}).run(
		t, d, "list", "--org", "org1",
	); r.code != 0 {
		t.Fatalf("explicit bearer prefix: exit %d: %s", r.code, r.stderr)
	}
	if r := (pcRun{stdin: "has space\n", environ: noToken}).run(
		t,
		d,
		"list",
		"--org",
		"org1",
		"--token-stdin",
	); r.code != 1 ||
		!strings.HasSuffix(r.stderr, "the Aiven API token must be printable ASCII without spaces\n") {
		t.Fatalf("bad token: exit %d: %s", r.code, r.stderr)
	}
	if r := (pcRun{environ: append(noToken, "AIVEN_TOKEN=Bearer ")}).run(
		t, d, "list", "--org", "org1",
	); r.code != 1 || !strings.HasSuffix(r.stderr, "empty Aiven API token\n") {
		t.Fatalf("empty Bearer token: exit %d: %s", r.code, r.stderr)
	}
	reqs := d.journal()
	if len(reqs) != 3 ||
		reqs[0].auth != "Bearer stdin-token-0123" ||
		reqs[1].auth != "aivenv1 explicit-v1-token" ||
		reqs[2].auth != "Bearer explicit-bearer-token" {
		t.Fatalf("requests = %+v", reqs)
	}
}

func TestProviderCredentialsDelete(t *testing.T) {
	t.Parallel()
	d := newAivenAPIDouble(t)
	r := pcRun{}.run(t, d, "delete", credID, "--org", "org1", "-y")
	if r.code != 0 || r.stdout != "provider credential "+credID+" deleted\n" {
		t.Fatalf("exit %d\nstdout %q\nstderr %q", r.code, r.stdout, r.stderr)
	}
	declined := &pcPrompter{lines: []string{"n"}}
	if r := (pcRun{prompter: declined}).run(t, d, "delete", credID, "--org", "org1"); r.code != 1 ||
		!strings.HasSuffix(
			r.stderr,
			"provider-credentials delete: not confirmed; nothing was deleted\n",
		) ||
		len(declined.prompts) != 1 ||
		declined.prompts[0] != "Delete provider credential "+credID+" from organization org1? [y/N] " {
		t.Fatalf("declined: exit %d, prompts %q: %s", r.code, declined.prompts, r.stderr)
	}
	if r := (pcRun{prompter: &pcPrompter{}}).run(
		t,
		d,
		"delete",
		credID,
		"--org",
		"org1",
	); r.code != 1 {
		t.Fatalf("end of input confirmed the delete: %s", r.stderr)
	}
	if r := (pcRun{prompter: &pcPrompter{lines: []string{"yes"}}}).run(
		t,
		d,
		"delete",
		credID,
		"--org",
		"org1",
	); r.code != 0 {
		t.Fatalf("confirmed: exit %d: %s", r.code, r.stderr)
	}
	reqs := d.journal()
	if len(reqs) != 2 {
		t.Fatalf("requests = %+v, want one per confirmed delete", reqs)
	}
	for _, req := range reqs {
		if req.method != http.MethodDelete || req.path != pcItemBase+"/"+credID || req.body != nil {
			t.Errorf("request = %+v", req)
		}
	}
}

func TestProviderCredentialsPauseAndResume(t *testing.T) {
	t.Parallel()
	d := newAivenAPIDouble(t)
	r := pcRun{}.run(t, d, "pause", "--org", "org1", "--credential-id", credID)
	if r.code != 0 ||
		r.stdout != "anthropic credential "+credID+" paused: api.anthropic.com, key ending 9xQz\n" {
		t.Fatalf("pause by id: exit %d\nstdout %q\nstderr %q", r.code, r.stdout, r.stderr)
	}
	r = pcRun{}.run(t, d, "resume", "--org", "org1", "--provider", "anthropic")
	if r.code != 0 ||
		r.stdout != "anthropic credential "+credID+" resumed: api.anthropic.com, key ending 9xQz\n" {
		t.Fatalf("resume by provider: exit %d\nstdout %q\nstderr %q", r.code, r.stdout, r.stderr)
	}
	r = pcRun{}.run(t, d, "pause", "--org", "org1", "--provider", "openai")
	if r.code != 1 || r.stdout != "" ||
		!strings.HasSuffix(r.stderr, "provider-credentials pause: no stored credential for openai\n") {
		t.Fatalf("pause missing provider: exit %d\nstdout %q\nstderr %q", r.code, r.stdout, r.stderr)
	}
	reqs := d.journal()
	if len(reqs) != 4 ||
		reqs[0].method != http.MethodPatch || reqs[0].path != pcItemBase+"/"+credID || reqs[0].body["disabled"] != true ||
		reqs[1].method != http.MethodGet || reqs[1].path != pcBase ||
		reqs[2].method != http.MethodPatch || reqs[2].path != pcItemBase+"/"+credID || reqs[2].body["disabled"] != false ||
		reqs[3].method != http.MethodGet || reqs[3].path != pcBase {
		t.Fatalf("requests = %+v", reqs)
	}
}

func TestProviderCredentialsTest(t *testing.T) {
	t.Parallel()
	d := newAivenAPIDouble(t)
	r := pcRun{}.run(t, d, "test", "anthropic", "--org", "org1", "--stored", "--credential-id", credID)
	if r.code != 0 || r.stdout != "anthropic: verified (provider HTTP 200)\n" {
		t.Fatalf("stored: exit %d\nstdout %q\nstderr %q", r.code, r.stdout, r.stderr)
	}
	d.answer("models_scope_restricted", 0, "")
	r = pcRun{
		stdin: openAIKey,
	}.run(
		t,
		d,
		"test",
		"openai",
		"--org",
		"org1",
		"--secret-stdin",
		"--host",
		"eu.api.openai.com",
	)
	if r.code != 1 || r.stdout != "openai: models_scope_restricted (provider HTTP 200)\n" {
		t.Fatalf("candidate: exit %d\nstdout %q\nstderr %q", r.code, r.stdout, r.stderr)
	}
	reqs := d.journal()
	wantStored := map[string]any{
		"mode":          "stored",
		"provider":      "anthropic",
		"credential_id": credID,
	}
	wantCandidate := map[string]any{
		"mode":           "candidate",
		"provider":       "openai",
		"canonical_host": "eu.api.openai.com",
		"api_key":        openAIKey,
	}
	if len(reqs) != 2 || !sameBody(reqs[0].body, wantStored) ||
		!sameBody(reqs[1].body, wantCandidate) {
		t.Fatalf("requests = %+v", reqs)
	}
}

func sameBody(got, want map[string]any) bool {
	g, _ := json.Marshal(got)
	w, _ := json.Marshal(want)
	return bytes.Equal(g, w)
}

func TestProviderCredentialsAPIErrorsAreRedacted(t *testing.T) {
	t.Parallel()
	d := newAivenAPIDouble(t)
	d.answer(
		"verified",
		http.StatusBadRequest,
		`{"message":"rejected `+openAIKey+` for aivenv1 `+apiToken+`"}`,
	)
	r := pcRun{stdin: openAIKey}.run(t, d, "set", "openai", "--org", "org1", "--secret-stdin")
	want := "aiven-ai-gateway: provider-credentials set: the Aiven API returned HTTP 400: " +
		"rejected [redacted] for aivenv1 [redacted]\n"
	if r.code != 1 || !strings.HasSuffix(r.stderr, want) {
		t.Fatalf("exit %d\nstderr %q", r.code, r.stderr)
	}
	d.answer("verified", http.StatusUnauthorized, `{"message":"Invalid token"}`)
	r = pcRun{}.run(t, d, "list", "--org", "org1")
	if r.code != 1 ||
		!strings.HasSuffix(r.stderr, "provider-credentials list: the Aiven API rejected the token "+
			"(401): Invalid token; check AIVEN_TOKEN or --token-stdin\n") {
		t.Fatalf("exit %d\nstderr %q", r.code, r.stderr)
	}
	d.answer(
		"verified",
		http.StatusConflict,
		`{"message":"Provider credential is paused or no longer active","errors":[`+
			`{"message":"Provider credential is paused or no longer active","status":409,`+
			`"error_code":"ai_gateway_provider_credential_conflict"}]}`,
	)
	r = pcRun{}.run(t, d, "test", "anthropic", "--org", "org1", "--stored", "--credential-id", credID)
	if r.code != 1 ||
		!strings.Contains(r.stderr, "provider credential conflict (409)") ||
		!strings.Contains(
			r.stderr,
			"aiven-ai-gateway provider-credentials resume --org org1 --credential-id "+credID,
		) ||
		!strings.Contains(r.stderr, "aiven-ai-gateway provider-credentials list --org org1") {
		t.Fatalf("stored test 409 conflict: exit %d\nstderr %q", r.code, r.stderr)
	}
}

func TestProviderCredentialsRejectsEchoedSecretOutcomesAndMalformedRedirects(t *testing.T) {
	t.Parallel()
	d := newAivenAPIDouble(t)

	// Echoed credentials in test outcomes must stay out of stdout and stderr.
	marker := "sk-" + "proj-echoed-marker-" + strings.Repeat("a", 8)
	d.answerTestBody(`{"outcome":"` + marker + `","status_code":200}`)
	r := pcRun{stdin: openAIKey}.run(t, d, "test", "openai", "--org", "org1", "--secret-stdin")
	if r.code != 1 || r.stdout != "" || strings.Contains(r.stdout+r.stderr, marker) ||
		!strings.Contains(r.stderr, "unexpected response from the Aiven API") {
		t.Fatalf("test with echoed outcome: exit %d, stdout %q, stderr %q", r.code, r.stdout, r.stderr)
	}
	r = pcRun{stdin: openAIKey}.run(
		t, d, "set", "openai", "--org", "org1", "--secret-stdin", "--test-first",
	)
	if r.code != 1 || r.stdout != "" || strings.Contains(r.stdout+r.stderr, marker) ||
		!strings.Contains(r.stderr, "unexpected response from the Aiven API") {
		t.Fatalf(
			"set --test-first with echoed outcome: exit %d, stdout %q, stderr %q",
			r.code,
			r.stdout,
			r.stderr,
		)
	}

	// A malformed redirect Location may carry credentials.
	d.answerRedirect(
		http.StatusTemporaryRedirect,
		"https://evil.example/%ZZ?token="+apiToken+"&secret="+openAIKey,
	)
	r = pcRun{stdin: openAIKey}.run(t, d, "set", "openai", "--org", "org1", "--secret-stdin")
	if r.code != 1 || r.stdout != "" ||
		!strings.Contains(r.stderr, "cannot reach the Aiven API at "+d.URL+": transport failure") {
		t.Fatalf("malformed redirect: exit %d, stdout %q, stderr %q", r.code, r.stdout, r.stderr)
	}
	for _, leaked := range []string{"evil.example", "%ZZ", apiToken, openAIKey, "Location"} {
		if strings.Contains(r.stderr, leaked) {
			t.Fatalf("stderr leaked %q in %q", leaked, r.stderr)
		}
	}
}

// plainProviderCredentialsHelp is the provider-credentials help as a pipe, a file or a plain terminal receives it.
const plainProviderCredentialsHelp = `usage: aiven-ai-gateway provider-credentials <subcommand> --org <id> [--token-stdin] [args]

Organization admins: manage the organization's own Anthropic and OpenAI
keys in the Aiven API, which the gateway sends instead of Aiven's.

Subcommands
  list [--json]
      Each provider's stored credential status (Active or Paused), id, host
      and last four key characters. --json prints the API's providers document.
  set <provider> [--host <host>] [--credential-id <id>] [--secret-stdin] [--test-first]
      Store or rotate the organization's key for the provider. The API verifies
      the key before saving it; --test-first runs an explicit pre-check first.
  pause --credential-id <id> | --provider <provider>
      Pause a stored credential without deleting it.
  resume --credential-id <id> | --provider <provider>
      Resume a paused credential.
  delete <credential-id> [-y|--yes]
      Delete a stored credential.
      Without --yes it asks on a terminal and refuses without one.
  test <provider> --stored --credential-id <id>
      Test the stored credential with the given id.
  test <provider> [--secret-stdin] [--host <host>]
      Test a key with the provider without storing it.

Arguments
  --org <id>
      Required. An Aiven organization id, such as org1a2b3c4d5e6.
  --token-stdin
      Read the Aiven API token from piped or redirected stdin instead of AIVEN_TOKEN.
  <provider>
      anthropic | openai
  --provider <provider>
      Resolve the stored credential id for anthropic or openai (pause/resume).
  <credential-id>
      A provider credential id (such as aigc01ab23cd45e), as list shows it.
  --host <host>
      api.anthropic.com for anthropic; api.openai.com (default on create) or
      eu.api.openai.com for openai. Omitting --host on rotation keeps the existing host.

Credentials
  The Aiven API token comes from AIVEN_TOKEN, or with --token-stdin from the
  first line of piped or redirected stdin; there is no token prompt. A provider
  key comes from --secret-stdin or a hidden terminal prompt, never from
  arguments; without a terminal, --secret-stdin is required. --token-stdin
  cannot be combined with set or candidate test; set AIVEN_TOKEN instead.
  AIVEN_WEB_URL overrides the Aiven API origin, https://api.aiven.io.
  No gateway key or configuration is read.

Output
  Results go to stdout. The API origin, progress and errors go to stderr.
  test exits non-zero unless the provider verified the key.
`

// Every help form for provider-credentials prints its own help, not the launcher's, to stdout and exits zero before
// any credential, configuration or argument check; the help holds no styling off a terminal.
func TestProviderCredentialsHelpIsFocusedAndNeedsNoCredentials(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{
		{"provider-credentials", "--help"},
		{"provider-credentials", "-h"},
		{"help", "provider-credentials"},
		{"provider-credentials", "set", "--help"},
		{"provider-credentials", "test", "anthropic", "--stored", "-h"},
		{"provider-credentials", "--plain", "--help"},
	} {
		var out, errb bytes.Buffer
		handled, code := cli.Informational(args, nil, cli.Deps{Stdout: &out, Stderr: &errb})
		if !handled || code != 0 || errb.Len() != 0 {
			t.Fatalf("%q: handled %v, exit %d, stderr %q", args, handled, code, errb.String())
		}
		if got := out.String(); got != plainProviderCredentialsHelp {
			t.Errorf("%q: help differs:\n%s", args, got)
		}
	}
}

// The provider-credentials help is styled on a terminal stdout with the same words as the plain help.
func TestProviderCredentialsHelpIsStyledOnlyOnAStdoutTerminal(t *testing.T) {
	t.Parallel()
	var out, errb bytes.Buffer
	handled, code := cli.Informational(
		[]string{"provider-credentials", "--help"},
		nil,
		cli.Deps{Stdout: &out, Stderr: &errb, Term: cli.Terminal{StdoutTTY: true}},
	)
	got := out.String()
	if !handled || code != 0 || errb.Len() != 0 ||
		!strings.Contains(got, "\x1b[1mSubcommands\x1b[0m") {
		t.Fatalf("handled %v, exit %d, stderr %q, stdout %q", handled, code, errb.String(), got)
	}
	if plain := escapes.ReplaceAllString(got, ""); plain != plainProviderCredentialsHelp {
		t.Errorf("words differ from the plain help:\n%s", plain)
	}
}
