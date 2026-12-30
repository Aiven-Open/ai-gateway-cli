// Copyright (c) 2026 Aiven, Helsinki, Finland. https://aiven.io/

package redact_test

import (
	"encoding/base64"
	"strings"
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

func TestJWSShapedAcceptsOnlyOneCompactJWS(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]bool{
		compact(`{"alg":"RS256"}`):            true,
		compact(`{ "alg": "RS256" }`):         true,
		"opaque-123":                          false,
		"e30.e30.":                            false,
		compact(`{"alg":"RS256"}`) + ".extra": false,
		enc([]byte("plain")) + "." + enc([]byte("x")) + ".sig": false,
		compact(`{"alg":"RS256"}`) + "\n":                      false,
		enc([]byte(`{}`)) + ".e30.si+g":                        false,
		// A JWT's claims are a JSON object too; an array, a string or malformed JSON is not a JWT.
		enc([]byte(`{"alg":"RS256"}`)) + "." + enc([]byte(`[]`)) + ".sig":      false,
		enc([]byte(`{"alg":"RS256"}`)) + "." + enc([]byte(`"sub"`)) + ".sig":   false,
		enc([]byte(`{"alg":"RS256"}`)) + "." + enc([]byte(`{"sub":`)) + ".sig": false,
	} {
		if got := redact.JWSShaped(in); got != want {
			t.Errorf("JWSShaped(%q) = %v, want %v", in, got, want)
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

// Sanitize and SanitizeLine strip CSI, control and bidi characters before masking JWS and Token
// shapes, so split secrets cannot be reconstructed on display.
func TestSanitizeNormalizesBeforeMasking(t *testing.T) {
	t.Parallel()
	tok := compact(`{ "alg": "RS256" }`)
	for _, tc := range []struct {
		name      string
		in        string
		forbidden string
		want      string
	}{
		{
			name:      "nul inside sk key",
			in:        "key sk-1234\x00567890abcd",
			forbidden: "sk-1234567890abcd",
			want:      "key [redacted]",
		},
		{
			name:      "bidi override inside AVNS key",
			in:        "key AVNS_\u202eabcd1234",
			forbidden: "AVNS_abcd1234",
			want:      "key [redacted]",
		},
		{
			name:      "cr and csi with embedded nul inside non-eyJ JWS",
			in:        "jwt \x1b[\x0031m" + tok[:4] + "\r" + tok[4:] + "\x1b[0m",
			forbidden: tok,
			want:      "jwt [redacted]",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := redact.Sanitize(tc.in, "[redacted]"); got != tc.want ||
				strings.Contains(got, tc.forbidden) {
				t.Errorf("Sanitize(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
	if got := redact.SanitizeLine("\tsk-1234\x00567890abcd", "<redacted>"); got != "\t<redacted>" {
		t.Errorf("SanitizeLine did not preserve tab or mask key: %q", got)
	}
	if got := redact.Sanitize("\tsk-1234\x00567890abcd", "[redacted]"); got != "[redacted]" {
		t.Errorf("Sanitize did not drop tab or mask key: %q", got)
	}
}
