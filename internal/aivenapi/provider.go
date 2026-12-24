// Copyright (c) 2026 Aiven, Helsinki, Finland. https://aiven.io/

package aivenapi

import (
	"errors"
	"regexp"
	"slices"
	"strings"

	"github.com/aiven-open/ai-gateway-cli/internal/config"
)

// Provider is a vendor whose API key an organization may store.
type Provider string

// The vendors the gateway accepts customer keys for.
const (
	Anthropic Provider = "anthropic"
	OpenAI    Provider = "openai"
)

// hosts are each vendor's canonical API hosts, default first. The API refuses any other.
var hosts = map[Provider][]string{
	Anthropic: {"api.anthropic.com"},
	OpenAI:    {"api.openai.com", "eu.api.openai.com"},
}

// ParseProvider accepts a vendor name exactly as the API spells it.
func ParseProvider(s string) (Provider, bool) {
	p := Provider(s)
	_, ok := hosts[p]
	return p, ok
}

// Hosts lists the canonical hosts p accepts, default first.
func Hosts(p Provider) []string { return slices.Clone(hosts[p]) }

// ValidHost reports whether host is one of p's canonical hosts.
func ValidHost(p Provider, host string) bool { return slices.Contains(hosts[p], host) }

// Outcome is the vendor-verification result returned by the test endpoint.
type Outcome string

// Supported vendor-verification test outcomes.
const (
	OutcomeVerified              Outcome = "verified"
	OutcomeInferenceVerified     Outcome = "inference_verified"
	OutcomeModelsScopeRestricted Outcome = "models_scope_restricted"
	OutcomeAuthRejected          Outcome = "auth_rejected"
	OutcomeQuotaExceeded         Outcome = "quota_exceeded"
	OutcomeUnreachable           Outcome = "unreachable"
	OutcomeInconclusive          Outcome = "inconclusive"
)

// Outcomes lists every valid test outcome.
var Outcomes = []Outcome{
	OutcomeVerified,
	OutcomeInferenceVerified,
	OutcomeModelsScopeRestricted,
	OutcomeAuthRejected,
	OutcomeQuotaExceeded,
	OutcomeUnreachable,
	OutcomeInconclusive,
}

// ParseOutcome accepts a test outcome name exactly as the API spells it.
func ParseOutcome(s string) (Outcome, bool) {
	o := Outcome(s)
	return o, slices.Contains(Outcomes, o)
}

// ValidKeySuffix reports whether s matches the key_suffix contract: 1 to 4 printable non-space
// ASCII bytes.
func ValidKeySuffix(s string) bool {
	if len(s) < 1 || len(s) > 4 {
		return false
	}
	for i := range len(s) {
		if b := s[i]; b < 0x21 || b > 0x7e {
			return false
		}
	}
	return true
}

// ValidOrganizationID reports whether s can be an organization id: org then letters and digits, at most 64 in all.
// Nothing else passes, so a key pasted in its place is refused rather than sent in a URL.
func ValidOrganizationID(s string) bool { return config.ValidOrganizationID(s) }

var credentialIDPattern = regexp.MustCompile(`^aigc[0-9a-z]{11}$`)

// ParseCredentialID accepts a canonical Aiven provider credential id (aigc followed by 11
// lowercase ASCII letters or digits, such as aigc01ab23cd45e).
func ParseCredentialID(s string) (string, bool) {
	if !credentialIDPattern.MatchString(s) {
		return "", false
	}
	return s, true
}

const (
	minSecret = 16
	maxSecret = 512
)

// ValidateSecret checks secret offline as the API does before storing it, so a malformed key is refused before it is
// sent. Errors never contain the secret.
func ValidateSecret(p Provider, secret string) error {
	if len(secret) < minSecret || len(secret) > maxSecret {
		return errors.New("the key must be 16 to 512 characters long")
	}
	for i := range len(secret) {
		if b := secret[i]; b < 0x21 || b > 0x7e {
			return errors.New("the key must be printable ASCII without spaces, tabs or control characters")
		}
	}
	switch p {
	case Anthropic:
		if strings.HasPrefix(secret, "sk-ant-admin") {
			return errors.New("an Anthropic admin key is refused; use an Anthropic API key (sk-ant-…)")
		}
		if !strings.HasPrefix(secret, "sk-ant-") {
			return errors.New("an Anthropic API key starts with sk-ant-")
		}
	case OpenAI:
		switch {
		case strings.HasPrefix(secret, "sk-ant-"):
			return errors.New("that is an Anthropic key; an OpenAI key does not start with sk-ant-")
		case strings.HasPrefix(secret, "sk-admin"):
			return errors.New("an OpenAI admin key is refused; use a project or service account key")
		case strings.HasPrefix(secret, "sk-aig"):
			return errors.New("keys starting with sk-aig are not OpenAI API keys")
		case !strings.HasPrefix(secret, "sk-"):
			return errors.New("an OpenAI API key starts with sk-")
		}
	default:
		return errors.New("unknown provider")
	}
	return nil
}
