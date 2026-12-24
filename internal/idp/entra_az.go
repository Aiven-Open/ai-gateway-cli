// Copyright (c) 2026 Aiven, Helsinki, Finland. https://aiven.io/

package idp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/aiven-open/ai-gateway-cli/internal/execx"
)

// EntraAzSource gets the token from Azure CLI, which can sign in through the Windows or macOS broker when Intune
// Conditional Access requires a compliant device.
type EntraAzSource struct {
	Tenant   string
	Resource string
	// Program defaults to az on PATH.
	Program string
	// Environ is az's environment; nil means the process environment.
	Environ []string
}

// Token asks az for a token, as Source; az keeps its own refresh token, so prev is not needed.
func (s EntraAzSource) Token(ctx context.Context, _ TokenSet) (TokenSet, error) {
	if !argText.MatchString(s.Tenant) || !argText.MatchString(s.Resource) {
		return TokenSet{}, errors.New("entra-az tenant and resource must be GUIDs, domains or URIs")
	}
	program, args, env := s.command()
	out, err := runCommand(ctx, program, args, env)
	if errors.Is(err, exec.ErrNotFound) {
		return TokenSet{}, errors.New("az is not installed; install Azure CLI or use provider oidc-pkce")
	}
	if err != nil && strings.Contains(err.Error(), "az login") {
		return TokenSet{}, azLoginError{tenant: s.Tenant, err: err}
	}
	if err != nil {
		return TokenSet{}, fmt.Errorf("az account get-access-token: %w", err)
	}
	var resp struct {
		AccessToken string `json:"accessToken"`
		// ExpiresOn is POSIX seconds; the older expiresOn holds local time without a zone and is not read.
		ExpiresOn int64 `json:"expires_on"`
	}
	if err := json.Unmarshal(out, &resp); err != nil || !validAccessToken(resp.AccessToken) {
		return TokenSet{}, errors.New("az account get-access-token printed no usable accessToken")
	}
	at, _ := jwtExpiry(resp.AccessToken)
	if resp.ExpiresOn > 0 && (at.IsZero() || time.Unix(resp.ExpiresOn, 0).Before(at)) {
		at = time.Unix(resp.ExpiresOn, 0)
	}
	return TokenSet{AccessToken: resp.AccessToken, ExpiresAt: at}, nil
}

// command is the az invocation. --tenant keeps a laptop in several tenants on the configured one, and
// AZURE_IDENTITY_DISABLE_CP1 keeps az from claiming the CP1 Continuous Access Evaluation capability, whose claims
// challenges this client does not handle. get-access-token takes no --allow-no-subscriptions, which only az login
// accepts; azLoginError names it.
func (s EntraAzSource) command() (string, []string, []string) {
	program := s.Program
	if program == "" {
		program = "az"
	}
	environ := s.Environ
	if environ == nil {
		environ = os.Environ()
	}
	return program, []string{
		"account", "get-access-token",
		"--resource", s.Resource,
		"--tenant", s.Tenant,
		"--output", "json",
	}, execx.Merge(environ, []string{"AZURE_IDENTITY_DISABLE_CP1=1"})
}

// azLoginError is az reporting that it has no usable sign-in for the tenant. It is ErrLoginRequired, but the sign-in
// it needs is az's own, which --allow-no-subscriptions lets a developer without an Azure subscription complete.
type azLoginError struct {
	tenant string
	err    error
}

func (e azLoginError) Error() string {
	return fmt.Sprintf(
		"az has no usable sign-in; run az login --allow-no-subscriptions --tenant %s, then retry (%v)",
		e.tenant, e.err,
	)
}

func (e azLoginError) Unwrap() []error { return []error{ErrLoginRequired, e.err} }
