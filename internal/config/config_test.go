// Copyright (c) 2026 Aiven, Helsinki, Finland. https://aiven.io/

package config_test

import (
	"strings"
	"testing"

	"github.com/aiven-open/ai-gateway-cli/internal/config"
)

func load(t *testing.T, environ []string) config.Env {
	t.Helper()
	env, err := config.Load(environ)
	if err != nil {
		t.Fatal(err)
	}
	return env
}

func TestBaseURLDefaultsToAivenGateway(t *testing.T) {
	env := load(t, []string{"PATH=/bin"})
	if env.BaseURL != "https://ai.aiven.io" {
		t.Fatalf("BaseURL = %q, want https://ai.aiven.io", env.BaseURL)
	}
}

func TestHTTPGatewayIsRejectedBecauseItExposesBearerCredentials(t *testing.T) {
	for _, raw := range []string{"http://127.0.0.1:4000", "http://gateway.example:8443", "HTTP://[::1]"} {
		t.Run(raw, func(t *testing.T) {
			_, err := config.Load([]string{"AIVEN_AI_GATEWAY_BASE_URL=" + raw})
			if err == nil || !strings.Contains(err.Error(), "HTTPS") ||
				!strings.Contains(err.Error(), "bearer") {
				t.Fatalf("Load(%q) error = %v; want an HTTPS and bearer credential explanation", raw, err)
			}
		})
	}
}

func TestBaseURLOverriddenByEnvironment(t *testing.T) {
	env := load(t, []string{"AIVEN_AI_GATEWAY_BASE_URL=https://127.0.0.1:4000"})
	if env.BaseURL != "https://127.0.0.1:4000" {
		t.Fatalf("BaseURL = %q, want the override", env.BaseURL)
	}
}

func TestConfigHomeIsXDGConfigHome(t *testing.T) {
	if env := load(t, []string{"XDG_CONFIG_HOME=/home/ada/xdg"}); env.ConfigHome != "/home/ada/xdg" {
		t.Errorf("ConfigHome = %q, want /home/ada/xdg", env.ConfigHome)
	}
	if env := load(t, []string{"HOME=/home/ada"}); env.ConfigHome != "" {
		t.Errorf("ConfigHome = %q without XDG_CONFIG_HOME", env.ConfigHome)
	}
}

func TestUserHomeIsHomeVar(t *testing.T) {
	env := load(t, []string{config.HomeVar + "=/home/ada"})
	if env.UserHome != "/home/ada" {
		t.Errorf("UserHome = %q, want /home/ada", env.UserHome)
	}
}

// The other platform's variable is not a home: on Windows, Git Bash sets a HOME the Node tools do not read.
func TestUserHomeIgnoresOtherPlatformsVar(t *testing.T) {
	other := map[string]string{"HOME": "USERPROFILE", "USERPROFILE": "HOME"}[config.HomeVar]
	if env := load(t, []string{other + "=/home/ada"}); env.UserHome != "" {
		t.Errorf("UserHome = %q from %s, want none", env.UserHome, other)
	}
	if !strings.Contains(config.ErrNoHome.Error(), "Set "+config.HomeVar) {
		t.Errorf("ErrNoHome = %q, want it to name %s", config.ErrNoHome, config.HomeVar)
	}
}

func TestBaseURLIsNormalised(t *testing.T) {
	for raw, want := range map[string]string{
		"https://ai.aiven.io/":     "https://ai.aiven.io",
		"  HTTPS://AI.Aiven.IO  ":  "https://ai.aiven.io",
		"https://127.0.0.1:4000/":  "https://127.0.0.1:4000",
		"https://ai.aiven.io:8443": "https://ai.aiven.io:8443",
		"https://ai.aiven.io:443":  "https://ai.aiven.io",
		"HTTPS://AI.AIVEN.IO:443/": "https://ai.aiven.io",
		"https://[::1]:443":        "https://[::1]",
		"https://ai.aiven.io:80":   "https://ai.aiven.io:80",
	} {
		if got := load(t, []string{"AIVEN_AI_GATEWAY_BASE_URL=" + raw}).BaseURL; got != want {
			t.Errorf("BaseURL(%q) = %q, want %q", raw, got, want)
		}
	}
}

func TestInvalidBaseURLIsRejected(t *testing.T) {
	for _, raw := range []string{
		"https://ai.aiven.io/v1", "https://ai.aiven.io/x/", "https://ai.aiven.io?a=b", "https://ai.aiven.io/?a=b",
		"https://ai.aiven.io#frag", "https://user:s3cret@ai.aiven.io", "ftp://ai.aiven.io", "ai.aiven.io", "https://",
	} {
		_, err := config.Load([]string{"AIVEN_AI_GATEWAY_BASE_URL=" + raw})
		if err == nil || !strings.Contains(err.Error(), "AIVEN_AI_GATEWAY_BASE_URL") ||
			strings.Contains(err.Error(), raw) ||
			strings.Contains(err.Error(), "s3cret") {
			t.Errorf(
				"Load(%q) err = %v, want an AIVEN_AI_GATEWAY_BASE_URL error without the value",
				raw,
				err,
			)
		}
	}
}

func TestValidUUIDAndOrganizationID(t *testing.T) {
	t.Parallel()
	for _, good := range []string{
		"7c9e6679-7425-40de-944b-e07fc1f90ae7",
		"7C9E6679-7425-40DE-944B-E07FC1F90AE7",
	} {
		if !config.ValidUUID(good) {
			t.Errorf("ValidUUID(%q) = false, want true", good)
		}
	}
	for _, bad := range []string{
		"",
		"not-a-uuid",
		"7c9e6679-7425-40de-944b-e07fc1f90ae7x",
		"7c9e6679742540de944be07fc1f90ae7",
	} {
		if config.ValidUUID(bad) {
			t.Errorf("ValidUUID(%q) = true, want false", bad)
		}
	}
	for _, good := range []string{
		"org1",
		"org1a2b3c4d5e6",
		"org" + strings.Repeat("a", 61),
	} {
		if !config.ValidOrganizationID(good) {
			t.Errorf("ValidOrganizationID(%q) = false, want true", good)
		}
	}
	for _, bad := range []string{
		"",
		"org",
		"org-1",
		"org_1",
		"org.1",
		"tenant123",
		"org" + strings.Repeat("a", 62),
		"sk-ant-api03-secret",
	} {
		if config.ValidOrganizationID(bad) {
			t.Errorf("ValidOrganizationID(%q) = true, want false", bad)
		}
	}
}

func TestAPIOriginDefaultsToAivenAPI(t *testing.T) {
	got, err := config.APIOrigin([]string{"AIVEN_AI_GATEWAY_BASE_URL=https://gw.example"})
	if err != nil || got != "https://api.aiven.io" {
		t.Fatalf("APIOrigin = %q, %v; want https://api.aiven.io", got, err)
	}
}

func TestAPIOriginFollowsAivenWebURL(t *testing.T) {
	got, err := config.APIOrigin([]string{"AIVEN_WEB_URL=HTTPS://API.Example:443/"})
	if err != nil || got != "https://api.example" {
		t.Fatalf("APIOrigin = %q, %v; want https://api.example", got, err)
	}
}

// The API origin is checked as the gateway's is, and only when asked for, so Load ignores it.
func TestInvalidAPIOriginIsRejectedOnlyByAPIOrigin(t *testing.T) {
	for _, raw := range []string{
		"http://127.0.0.1:8000", "https://user:s3cret@api.example", "https://api.example/v1",
	} {
		environ := []string{"AIVEN_WEB_URL=" + raw}
		if _, err := config.Load(environ); err != nil {
			t.Errorf("Load with AIVEN_WEB_URL=%q: %v", raw, err)
		}
		_, err := config.APIOrigin(environ)
		if err == nil || !strings.Contains(err.Error(), "AIVEN_WEB_URL") ||
			strings.Contains(err.Error(), raw) {
			t.Errorf("APIOrigin(%q) err = %v, want an AIVEN_WEB_URL error without the value", raw, err)
		}
	}
}

func TestLookupTakesTheLastValue(t *testing.T) {
	environ := []string{"AIVEN_TOKEN=first", "OTHER=x", "AIVEN_TOKEN=second"}
	if got := config.Lookup(environ, config.TokenVar); got != "second" {
		t.Errorf("Lookup = %q, want second", got)
	}
	if got := config.Lookup(environ, "MISSING"); got != "" {
		t.Errorf("Lookup(MISSING) = %q, want empty", got)
	}
}
