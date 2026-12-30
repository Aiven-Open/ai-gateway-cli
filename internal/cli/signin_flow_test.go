// Copyright (c) 2026 Aiven, Helsinki, Finland. https://aiven.io/

package cli_test

import (
	"runtime"
	"strings"
	"testing"

	"github.com/aiven-open/ai-gateway-cli/internal/idp"
)

// The token command prints only a JWT: an opaque bearer value from a helper fails, leaving stdout empty.
func TestTokenRefusesAnAccessTokenThatIsNotAJWT(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("the token helper is a POSIX shell script")
	}
	s := newSession(t, newGatewayDouble(t))
	helper := helperScript(t, `echo '{"access_token":"opaque-value-123","expires_in":3600}'`)
	if err := idp.SaveProfile(
		t.Context(),
		s.fakeHome,
		"work",
		execProfile(s.env.BaseURL, helper),
	); err != nil {
		t.Fatal(err)
	}
	r := s.run("token", "--profile", "work")
	if r.code != 1 || r.stdout != "" || !strings.Contains(r.stderr, "not a JWT") ||
		strings.Contains(r.stderr, "opaque-value-123") {
		t.Errorf("exit %d, stdout %q, stderr %q", r.code, r.stdout, r.stderr)
	}
}
