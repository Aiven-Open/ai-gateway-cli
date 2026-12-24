// Copyright (c) 2026 Aiven, Helsinki, Finland. https://aiven.io/

// Package redact holds the patterns that recognise credentials in text the user sees, so the configuration preview and
// gateway error messages hide the same names and shapes.
package redact

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// otherWords are the credential words besides token, which a token count also contains.
const otherWords = `key|secret|passw|credential|bearer|auth|cookie|session|header`

// words are the parts of a name that mark it as holding a credential. A header field carries auth headers, as in
// ANTHROPIC_CUSTOM_HEADERS.
const words = `token|` + otherWords

// sizing are the words a token count's name is made of.
// vendor are the words that lead a token count's name in the settings the tools read.
const vendor = `claude|code|anthropic|openai|model|default`

const sizing = `max|min|context|window|input|output|budget|completion|thinking|reasoning|prompt`

var (
	// tokenCount is a name that sizes something in tokens: after known vendor words every part is a sizing word, and
	// tokens ends it. Any other word, as in INPUT_ACCESS_TOKENS or GITHUB_OUTPUT_TOKENS, may name a credential.
	tokenCount = regexp.MustCompile(
		`(?i)^(?:(?:` + vendor + `)[_.-])*(?:` + sizing + `)(?:[_.-]?(?:` + sizing + `))*[_.-]?tokens$`,
	)
	otherWord = regexp.MustCompile(`(?i)` + otherWords + `|(?:^|[_.-])pat(?:$|[_.-])`)
	integer   = regexp.MustCompile(`^[0-9]+$`)
)

// CountName reports whether name, a field name Name matches, counts tokens rather than holding one. A name that also
// holds another credential word is not a count.
func CountName(name string) bool {
	return tokenCount.MatchString(name) && !otherWord.MatchString(name)
}

// Count reports whether a field called name holds a token count: the name counts tokens and value is a plain
// non-negative integer. Any other value under such a name may be a credential.
func Count(name, value string) bool {
	return CountName(name) && integer.MatchString(value)
}

// Name matches a field or variable name that may hold a credential: one containing a credential word, or pat as a
// whole part, as in GITHUB_PAT, so that path and pattern do not count. Use it case-insensitively.
const Name = `(?:[\w.-]*(?:` + words + `)[\w.-]*|(?:\b|[\w.-]*[_.-])pat(?:\b|[_.-][\w.-]*))`

// Word matches a credential word in prose, such as a comment. Use it case-insensitively.
const Word = `(?:` + words + `|\bpat\b|_pat\b)`

// Token matches a value shaped like a known credential, whatever holds it: a gateway key in the characters
// creds.ValidKey allows, an sk- key, a GitHub token, an AWS access key ID or a JWT, such as a sign-in token: a JWT's
// header is a JSON object, so its base64url starts eyJ. It stays case-sensitive inside a case-insensitive pattern.
const Token = `(?-i:AVNS_[A-Za-z0-9._-]+|\bsk-[A-Za-z0-9._-]{8,}|\bghp_[A-Za-z0-9]{20,}|` +
	`\bgithub_pat_[A-Za-z0-9_]{20,}|\bAKIA[0-9A-Z]{16}\b|` +
	`\beyJ[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]*)`

var (
	// dotted is a run of base64url text and dots, within which JWS looks for a compact JWS or JWE.
	dotted = regexp.MustCompile(`[A-Za-z0-9_-]+(?:\.[A-Za-z0-9_-]*)+`)
	// compactJWS is the alphabet of a compact JWS. base64 decoding skips line breaks, so it is checked first.
	compactJWS = regexp.MustCompile(`^[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+$`)
	// csi is an ECMA-48 control sequence, such as a terminal color: ESC [, parameter and intermediate bytes, a final byte.
	csi            = regexp.MustCompile(`\x1b\[[0-?]*[ -/]*[@-~]`)
	tokenRe        = regexp.MustCompile(Token)
	credentialText = regexp.MustCompile(
		`(?i)(\b(?:bearer|aivenv1)\s+)\S+|` + Token + `|(["']?` + Name +
			`["']?\s*[:=]\s*)(?:"(?:[^"\\]|\\.)*"|'[^']*'|(?:(?:bearer|aivenv1)\s+)?[^\s,;}]+)`,
	)
)

// JWS replaces with mask every compact JWS or JWE in s: base64url parts joined by dots whose first part decodes to a
// JSON object, the protected header, followed by at least two more parts. Token only recognises the usual header
// encoding, which starts eyJ; a header with whitespace after its brace, or other first members, encodes differently.
// From the header on, the rest of the dotted run is masked, so a signature or a following JWE part never shows.
func JWS(s string, mask func(string) string) string {
	return dotted.ReplaceAllStringFunc(s, func(run string) string {
		parts := strings.Split(run, ".")
		at := 0
		for i, p := range parts {
			if i+2 < len(parts) && header(p) {
				// Dots ending the run, such as a full stop, are not part of the token.
				token := strings.TrimRight(run[at:], ".")
				return run[:at] + mask(token) + run[at+len(token):]
			}
			at += len(p) + 1
		}
		return run
	})
}

// JWSShaped reports whether s is exactly one compact JWT as the gateway accepts one: three nonempty base64url parts,
// the protected header and the claims each a JSON object, then the signature.
func JWSShaped(s string) bool {
	parts := strings.Split(s, ".")
	if !compactJWS.MatchString(s) || !header(parts[0]) || !header(parts[1]) {
		return false
	}
	_, err := base64.RawURLEncoding.DecodeString(parts[2])
	return err == nil
}

// StripCSI removes terminal control sequences from s. Run before JWS on text a program wrote: removing only the ESC
// would leave a color's parameters joined to the token's first part, which then no longer decodes as a header.
func StripCSI(s string) string { return csi.ReplaceAllString(s, "") }

// Display normalizes s for terminal display by removing CSI sequences, control characters,
// bidirectional overrides and invalid UTF-8 bytes.
func Display(s string) string { return normalize(s, false) }

// DisplayLine is Display while keeping horizontal tabs, for indented lines such as config diffs.
func DisplayLine(s string) string { return normalize(s, true) }

// MaskTokens replaces every compact JWS/JWE and every Token-shaped credential in s using mask.
func MaskTokens(s string, mask func(string) string) string {
	s = JWS(s, mask)
	return tokenRe.ReplaceAllStringFunc(s, mask)
}

// MaskCredentialText masks credential values in error text, including opaque values after an auth scheme
// or in a credential-named field. The scheme or field name stays. Normalize the text before calling it.
func MaskCredentialText(s, replacement string) string {
	s = JWS(s, func(string) string { return replacement })
	return credentialText.ReplaceAllStringFunc(s, func(match string) string {
		parts := credentialText.FindStringSubmatch(match)
		return parts[1] + parts[2] + replacement
	})
}

// Sanitize normalizes s for terminal display (stripping CSI sequences, control characters,
// bidirectional overrides and invalid UTF-8) before masking every compact JWS/JWE and
// Token-shaped credential with replacement.
func Sanitize(s, replacement string) string {
	return MaskTokens(Display(s), func(string) string { return replacement })
}

// SanitizeLine is Sanitize while keeping horizontal tabs, for indented lines such as config diffs.
func SanitizeLine(s, replacement string) string {
	return MaskTokens(DisplayLine(s), func(string) string { return replacement })
}

func normalize(s string, keepTabs bool) string {
	clean := true
	for _, r := range s {
		if keepTabs && r == '\t' {
			continue
		}
		if unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r) || r == utf8.RuneError {
			clean = false
			break
		}
	}
	if clean {
		return s
	}
	// Strip non-ESC control chars, bidi overrides and invalid UTF-8 first so an embedded control
	// byte cannot split a CSI sequence, then strip CSI sequences whole and drop any leftover ESC.
	s = strings.Map(func(r rune) rune {
		if r == '\x1b' || (keepTabs && r == '\t') {
			return r
		}
		if unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r) || r == utf8.RuneError {
			return -1
		}
		return r
	}, s)
	if strings.ContainsRune(s, '\x1b') {
		s = strings.ReplaceAll(StripCSI(s), "\x1b", "")
	}
	return s
}

// header reports whether p is base64url of a JSON object, as a JOSE protected header and a JWT claims set are.
func header(p string) bool {
	if len(p) < 3 {
		return false
	}
	data, err := base64.RawURLEncoding.DecodeString(p)
	if err != nil {
		return false
	}
	trimmed := bytes.TrimLeft(data, " \t\r\n")
	return len(trimmed) > 0 && trimmed[0] == '{' && json.Valid(trimmed)
}
