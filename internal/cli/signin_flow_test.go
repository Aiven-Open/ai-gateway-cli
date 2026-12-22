// Copyright (c) 2026 Aiven, Helsinki, Finland. https://aiven.io/

package cli_test

import (
	"runtime"
	"strings"
	"testing"

	"github.com/aiven-open/ai-gateway-cli/internal/gateway"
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

// The commands setup prints repeat its sign-in profile and --project, and the launch command it prints lists models
// with that profile and project rather than the key file. The profile has no project of its own, so a request
// without --project would be refused.
func TestSetupWithAProfilePrintsCommandsThatKeepTheProfileAndProject(t *testing.T) {
	t.Parallel()
	launchLine := "launch --profile work --project " + signInProject + " codex"
	setupLine := "setup codex --idp --profile work --project " + signInProject
	for _, tc := range []struct {
		answer, want string
	}{
		{answer: "", want: launchLine},
		{answer: "n", want: setupLine},
	} {
		g := newGatewayDouble(t)
		s := newSession(t, g)
		s.signedIn("work", s.pkceProfile(), signInProjects, signInExpiry)
		s.deps.Prompter = &answerPrompter{answer: tc.answer}
		r := s.run("setup", "codex", "--idp", "--profile", "work", "--project", signInProject)
		if r.code != 0 || !strings.Contains(r.stdout+r.stderr, tc.want) {
			t.Fatalf("answer %q: exit %d, want %q in stdout %q, stderr %q",
				tc.answer, r.code, tc.want, r.stdout, r.stderr)
		}
		if tc.answer != "" {
			continue
		}
		r = s.run(strings.Fields(launchLine)...)
		if strings.Contains(r.stderr, "no key stored") || strings.Contains(r.stderr, "HTTP 403") {
			t.Errorf("printed launch: exit %d, stderr %q", r.code, r.stderr)
		}
		journal := g.journal()
		last := journal[len(journal)-1]
		if last.URL.Path != "/v1/models" || last.Header.Get(gateway.ProjectHeader) != signInProject {
			t.Errorf("printed launch requested %s with project %q, want /v1/models with %q",
				last.URL.Path, last.Header.Get(gateway.ProjectHeader), signInProject)
		}
		if r.code != 0 || s.launched().name != "codex" {
			t.Errorf("printed launch: exit %d, stderr %q", r.code, r.stderr)
		}
	}
	s := newSession(t, newGatewayDouble(t))
	for _, args := range [][]string{
		{"launch", "--project", signInProject, "codex"},
		{"launch", "--profile", "work", "--project", "sk-pasted-secret", "codex"},
	} {
		if r := s.run(args...); r.code != 1 || strings.Contains(r.stderr, "sk-pasted-secret") ||
			!strings.Contains(r.stderr, "--project") {
			t.Errorf("%q: exit %d, stderr %q", args, r.code, r.stderr)
		}
	}
}
