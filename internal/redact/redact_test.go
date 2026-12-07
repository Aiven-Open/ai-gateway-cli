// Copyright (c) 2026 Aiven, Helsinki, Finland. https://aiven.io/

package redact_test

import (
	"encoding/base64"
	"testing"

	"github.com/aiven-open/ai-gateway-cli/internal/redact"
)

var enc = base64.RawURLEncoding.EncodeToString

func compact(header string) string {
	return enc([]byte(header)) + "." + enc([]byte(`{"sub":"user"}`)) + "." + enc([]byte("signature"))
}

func mask(string) string { return "[redacted]" }

func TestJWSMasksCompactTokensWhateverTheirHeaderEncoding(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		compact(`{"alg":"RS256"}`):                          "[redacted]",
		"x " + compact(`{ "alg": "RS256" }`) + ".":          "x [redacted].",
		"x " + compact("{\n\"alg\":\"RS256\"\n}") + " y":    "x [redacted] y",
		"api." + compact(` {"alg":"RS256"}`):                "api.[redacted]",
		compact(`{"alg":"RS256"}`) + "." + enc([]byte("x")): "[redacted]",
		"https://api.example.com/v1.2.3":                    "https://api.example.com/v1.2.3",
		"e30.e30":                                           "e30.e30",
		"not." + enc([]byte(`["array"]`)) + ".x.y":          "not." + enc([]byte(`["array"]`)) + ".x.y",
	} {
		if got := redact.JWS(in, mask); got != want {
			t.Errorf("JWS(%q) = %q, want %q", in, got, want)
		}
	}
}

// A terminal color around a token is removed whole, so JWS then sees the token's own first part.
func TestStripCSILetsJWSMaskColoredToken(t *testing.T) {
	t.Parallel()
	tok := compact(`{ "alg":"RS256" }`)
	for _, in := range []string{
		"detail: \x1b[31m" + tok + "\x1b[0m",
		"detail: \x1b[1;38;5;196m" + tok + "\x1b[m",
		"detail: \x1b[?25l" + tok,
	} {
		if got := redact.JWS(redact.StripCSI(in), mask); got != "detail: [redacted]" {
			t.Errorf("JWS(StripCSI(%q)) = %q, want the token masked", in, got)
		}
	}
	if got := redact.StripCSI("plain [31m text"); got != "plain [31m text" {
		t.Errorf("StripCSI changed text without ESC: %q", got)
	}
}

// Display cleans text before anything looks for a credential in it, so a control byte cannot split one.
func TestDisplayJoinsTextSplitByControlCharacters(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"key sk-1234\x00567890abcd":         "key sk-1234567890abcd",
		"key AVNS_\u202eabcd1234":           "key AVNS_abcd1234",
		"jwt \x1b[\x0031meyJ\rhbGci\x1b[0m": "jwt eyJhbGci",
		"\tplain":                           "plain",
	} {
		if got := redact.Display(in); got != want {
			t.Errorf("Display(%q) = %q, want %q", in, got, want)
		}
	}
}
