// Copyright (c) 2026 Aiven, Helsinki, Finland. https://aiven.io/

package idp_test

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aiven-open/ai-gateway-cli/internal/idp"
)

// childEnv is the environment of the test binary run as a command: its mode, where it records what it saw, what it
// prints, and whatever else the test adds.
func childEnv(t *testing.T, mode, output string, extra ...string) ([]string, string) {
	t.Helper()
	record := filepath.Join(t.TempDir(), "record.json")
	env := []string{raceExit, modeVar + "=" + mode, recordVar + "=" + record, outputVar + "=" + output}
	if root := os.Getenv("SYSTEMROOT"); root != "" {
		env = append(env, "SYSTEMROOT="+root)
	}
	return append(env, extra...), record
}

func readRecord(t *testing.T, path string) commandRecord {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var rec commandRecord
	if err := json.Unmarshal(data, &rec); err != nil {
		t.Fatal(err)
	}
	return rec
}

func TestEntraAzRunsAzWithTenantResourceAndCP1DisabledWithoutStdin(t *testing.T) {
	t.Parallel()
	exp := time.Now().Add(50 * time.Minute).Truncate(time.Second)
	access := jwt(exp.Add(10 * time.Minute))
	out := fmt.Sprintf(
		`{"accessToken":%q,"expiresOn":"2026-12-07 06:00:00.000000","expires_on":%d,"tokenType":"Bearer"}`,
		access,
		exp.Unix(),
	)
	env, record := childEnv(t, "az", out, "AZURE_IDENTITY_DISABLE_CP1=0")
	src := idp.EntraAzSource{
		Tenant: "11111111-2222-3333-4444-555555555555", Resource: "api://gateway",
		Program: os.Args[0], Environ: env,
	}
	got, err := src.Token(t.Context(), idp.TokenSet{})
	if err != nil {
		t.Fatal(err)
	}
	if got.AccessToken != access || !got.ExpiresAt.Equal(exp) {
		t.Errorf("token set = %+v, want expiry %v from expires_on, the earlier", got, exp)
	}
	rec := readRecord(t, record)
	want := []string{
		"account", "get-access-token", "--resource", "api://gateway",
		"--tenant", "11111111-2222-3333-4444-555555555555", "--output", "json",
	}
	if !slices.Equal(rec.Args, want) {
		t.Errorf("argv = %q, want %q", rec.Args, want)
	}
	var cp1 []string
	for _, kv := range rec.Env {
		if name, v, _ := strings.Cut(kv, "="); strings.EqualFold(name, "AZURE_IDENTITY_DISABLE_CP1") {
			cp1 = append(cp1, v)
		}
	}
	if !slices.Equal(cp1, []string{"1"}) {
		t.Errorf("AZURE_IDENTITY_DISABLE_CP1 = %q, want one value 1", cp1)
	}
	if rec.Stdin != "" || rec.StdinErr {
		t.Errorf("stdin = %q (error %v), want the null device", rec.Stdin, rec.StdinErr)
	}
}

func TestEntraAzReportsAFailureWithoutTheCredentialsItPrinted(t *testing.T) {
	t.Parallel()
	leaked := jwt(time.Now().Add(time.Hour))
	env, _ := childEnv(t, "az", "fail:ERROR: AADSTS50076 multi-factor needed; got "+leaked)
	src := idp.EntraAzSource{Tenant: "t", Resource: "api://gateway", Program: os.Args[0], Environ: env}
	_, err := src.Token(t.Context(), idp.TokenSet{})
	if err == nil || !strings.Contains(err.Error(), "AADSTS50076") ||
		strings.Contains(err.Error(), leaked) || errors.Is(err, idp.ErrLoginRequired) {
		t.Fatalf("got %v, want the last stderr line with the token masked", err)
	}
}

// get-access-token rejects --allow-no-subscriptions; a developer without a subscription needs it on az login, so the
// guidance for a missing az sign-in names it with the tenant.
func TestEntraAzNamesTheAzLoginAMissingSignInNeeds(t *testing.T) {
	t.Parallel()
	leaked := jwt(time.Now().Add(time.Hour))
	for _, stderr := range []string{
		"ERROR: Please run 'az login' to setup account.",
		"ERROR: AADSTS70043 expired " + leaked + "; to re-authenticate, run az login --scope api://gateway/.default",
	} {
		env, _ := childEnv(t, "az", "fail:"+stderr)
		src := idp.EntraAzSource{
			Tenant:   "contoso.example",
			Resource: "api://gateway",
			Program:  os.Args[0],
			Environ:  env,
		}
		_, err := src.Token(t.Context(), idp.TokenSet{})
		if !errors.Is(err, idp.ErrLoginRequired) ||
			!strings.Contains(err.Error(), "az login --allow-no-subscriptions --tenant contoso.example") ||
			strings.Contains(err.Error(), leaked) {
			t.Errorf("%q: got %v, want ErrLoginRequired naming the az login", stderr, err)
		}
	}
}

func TestEntraAzRefusesArgumentsCmdWouldInterpret(t *testing.T) {
	t.Parallel()
	for _, tenant := range []string{"t & calc", "t\"", "%PATH%", ""} {
		src := idp.EntraAzSource{Tenant: tenant, Resource: "api://gateway", Program: "/nonexistent"}
		if _, err := src.Token(t.Context(), idp.TokenSet{}); err == nil ||
			!strings.Contains(err.Error(), "GUIDs") {
			t.Errorf("tenant %q: %v", tenant, err)
		}
	}
}

func TestExecReadsARawJWTOrAJSONAccessToken(t *testing.T) {
	t.Parallel()
	now := time.Unix(1_800_000_000, 0)
	raw := jwt(now.Add(time.Hour))
	for name, tc := range map[string]struct {
		output string
		token  string
		expiry time.Time
	}{
		"raw JWT":              {raw + "\n", raw, now.Add(time.Hour)},
		"JSON with expires_in": {`{"access_token":"` + raw + `","expires_in":600}`, raw, now.Add(10 * time.Minute)},
		"JSON opaque token":    {`{"access_token":"opaque-123","expires_in":600}`, "opaque-123", now.Add(10 * time.Minute)},
		"JSON oversized expires_in": {
			`{"access_token":"opaque-123","expires_in":9223372036854775807}`, "opaque-123", now.Add(24 * time.Hour),
		},
	} {
		env, record := childEnv(t, "helper", tc.output)
		src := idp.ExecSource{
			Command: os.Args[0], Args: []string{"--profile", "x"}, Environ: env,
			Now: func() time.Time { return now },
		}
		got, err := src.Token(t.Context(), idp.TokenSet{})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got.AccessToken != tc.token || !got.ExpiresAt.Equal(tc.expiry) {
			t.Errorf("%s: %+v, want expiry %v", name, got, tc.expiry)
		}
		if rec := readRecord(
			t,
			record,
		); !slices.Equal(rec.Args, []string{"--profile", "x"}) ||
			rec.Stdin != "" {
			t.Errorf("%s: helper saw %+v", name, rec)
		}
	}
}

func TestExecRefusesUnusableOutput(t *testing.T) {
	t.Parallel()
	for name, output := range map[string]string{
		"not a JWT":        "hello",
		"JWT without exp":  "e30.e30.sig",
		"two tokens":       jwt(time.Now().Add(time.Hour)) + " extra",
		"JSON without one": `{"token":"x"}`,
		"oversized":        "repeat:70000",
		"failing":          "fail:boom",
	} {
		env, _ := childEnv(t, "helper", output)
		src := idp.ExecSource{Command: os.Args[0], Environ: env}
		if _, err := src.Token(t.Context(), idp.TokenSet{}); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestExecMasksOpaqueCredentialsInStderr(t *testing.T) {
	t.Parallel()
	const bearer, client = "opaque-secret-token-value", "opaque-client-secret-value"
	env, _ := childEnv(t, "helper", "fail:request refused: Authorization: Bearer "+bearer+
		" client_secret="+client)
	src := idp.ExecSource{Command: os.Args[0], Environ: env}
	_, err := src.Token(t.Context(), idp.TokenSet{})
	if err == nil || !strings.Contains(err.Error(), "request refused") ||
		strings.Contains(err.Error(), bearer) || strings.Contains(err.Error(), client) ||
		strings.Count(err.Error(), "[redacted]") != 2 {
		t.Fatalf("helper error = %v, want both credentials masked", err)
	}
}

// A helper's error line is masked before it is shortened: a long JWT, whose header need not start eyJ, is hidden
// whole, colored or not, and a line too long to keep from its start is left out rather than shown from the middle of
// a token.
func TestExecMasksAFailingHelpersStderrBeforeShorteningIt(t *testing.T) {
	t.Parallel()
	enc := base64.RawURLEncoding.EncodeToString
	payload := enc([]byte(`{"sub":"user","pad":"` + strings.Repeat("a", 6000) + `"}`))
	signature := enc([]byte("signature"))
	long := enc([]byte(`{ "alg": "RS256" }`)) + "." + payload + "." + signature
	for name, tc := range map[string]struct {
		stderr string
		want   string
	}{
		"long JWT on the last line": {"refused " + long, "refused [redacted]"},
		"colored JWT":               {"refused \x1b[31m" + long + "\x1b[0m", "refused [redacted]"},
		"after a long line":         {strings.Repeat("y", 70000) + "\nrefused " + long, "refused [redacted]"},
		"line longer than kept":     {long + strings.Repeat("z", 70000), ""},
	} {
		env, _ := childEnv(t, "helper", "fail:"+tc.stderr)
		src := idp.ExecSource{Command: os.Args[0], Environ: env}
		_, err := src.Token(t.Context(), idp.TokenSet{})
		if err == nil {
			t.Fatalf("%s: accepted", name)
		}
		msg := err.Error()
		for _, part := range []string{payload[len(payload)-40:], signature, "zzzz"} {
			if strings.Contains(msg, part) {
				t.Errorf("%s: error shows part of the token or the cut line: %.200q", name, msg)
			}
		}
		if tc.want != "" && !strings.HasSuffix(msg, ": "+tc.want) {
			t.Errorf("%s: error %.300q, want it to end %q", name, msg, tc.want)
		}
	}
}
