// Copyright (c) 2026 Aiven, Helsinki, Finland. https://aiven.io/

package cli_test

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/aiven-open/ai-gateway-cli/internal/creds"
)

func opencodeConfig(t *testing.T, s *session) map[string]any {
	t.Helper()
	return readJSON(t, opencodePath(s))
}

func TestOpencodeLaunchesWithGatewayProviderConfig(t *testing.T) {
	g := newGatewayDouble(t)
	s := newSession(t, g).loggedIn(keyValid)
	r := s.setupAndLaunch("opencode")
	wantStderr := fmt.Sprintf(
		"Gateway: %s\n  Retrieving available models…\n  OK 5 models available\n"+
			"  note: interactive opencode uses its own configured model rather than -m aiven/claude-sonnet; run 'aiven-ai-gateway opencode run <message>' or set Aiven as default in setup\n"+
			"  Starting OpenCode; the session now owns this terminal.\n",
		s.env.BaseURL,
	)
	if r.code != 0 || r.stderr != wantStderr {
		t.Fatalf("exit %d, stderr %q", r.code, r.stderr)
	}
	c := s.launched()
	if c.name != "opencode" || !slices.Equal(c.argv, []string{"opencode"}) {
		t.Fatalf("exec %q %q", c.name, c.argv)
	}
	assertUnset(t, c, "OPENCODE_CONFIG", "AIVEN_AI_GATEWAY_KEY")
	cfg := opencodeConfig(t, s)
	provider := cfg["provider"].(map[string]any)["aiven"].(map[string]any)
	options, got := provider["options"].(map[string]any), provider["models"].(map[string]any)
	want := map[string]any{
		"aiven-model": map[string]any{
			"name":  "aiven-model",
			"limit": map[string]any{"context": 1e6, "output": 32000.0},
		},
		"claude-opus": map[string]any{
			"name":     "Claude Opus",
			"limit":    map[string]any{"context": 1e6, "output": 32000.0},
			"provider": map[string]any{"npm": "@ai-sdk/anthropic"},
		},
		"claude-sonnet": map[string]any{
			"name":     "claude-sonnet",
			"limit":    map[string]any{"context": 1e6, "output": 64000.0},
			"provider": map[string]any{"npm": "@ai-sdk/anthropic"},
		},
		"glm": map[string]any{
			"name":  "glm",
			"limit": map[string]any{"context": 1310720.0, "output": 32000.0},
		},
		"gpt-sol": map[string]any{"name": "gpt-sol"},
	}
	if cfg["$schema"] != "https://opencode.ai/config.json" || cfg["model"] != nil ||
		provider["npm"] != "@ai-sdk/openai-compatible" ||
		provider["name"] != "Aiven AI Gateway" ||
		options["baseURL"] != g.URL+"/v1" ||
		options["apiKey"] != "{file:~/.config/aiven/ai-gateway-keys/"+creds.Name(g.URL)+"}" ||
		!reflect.DeepEqual(got, want) {
		t.Errorf("cfg = %v, provider = %v, models = %v", cfg, provider, got)
	}
}

func TestOpencodeDefaultsToFirstAliasWithoutSonnet(t *testing.T) {
	s := newSession(t, newGatewayDouble(t)).loggedIn(keyFlash)
	s.setupAndLaunch("opencode", "run", "hi")
	if got := s.launched().argv; !slices.Equal(
		got,
		[]string{"opencode", "run", "-m", "aiven/claude-opus", "hi"},
	) {
		t.Errorf("argv = %q", got)
	}
}

func TestOpencodeDefaultsToProductionSonnet(t *testing.T) {
	s := newSession(t, newGatewayDouble(t)).loggedIn(keyProduction)
	s.setupAndLaunch("opencode", "run", "hi")
	if got := s.launched().argv; !slices.Equal(
		got,
		[]string{"opencode", "run", "-m", "aiven/claude-sonnet-5-5", "hi"},
	) {
		t.Errorf("argv = %q", got)
	}
}

func TestOpencodeForwardsArgs(t *testing.T) {
	s := newSession(t, newGatewayDouble(t)).loggedIn(keyValid)
	s.setupAndLaunch("opencode", "run", "hi")
	if want := []string{"opencode", "run", "-m", "aiven/claude-sonnet", "hi"}; !slices.Equal(
		s.launched().argv,
		want,
	) {
		t.Errorf("argv = %q, want %q", s.launched().argv, want)
	}
	r := s.run("launch", "opencode", "mini", "--continue")
	if r.code != 0 || len(s.runner.calls) < 2 {
		t.Fatalf("mini launch: exit %d, calls %d, stderr %q", r.code, len(s.runner.calls), r.stderr)
	}
	if want := []string{"opencode", "mini", "-m", "aiven/claude-sonnet", "--continue"}; !slices.Equal(
		s.runner.calls[1].argv,
		want,
	) {
		t.Errorf("mini argv = %q, want %q", s.runner.calls[1].argv, want)
	}
}

func opencodePath(s *session) string {
	return filepath.Join(s.fakeHome, ".config/opencode/opencode.json")
}

func TestOpencodeLeavesTheUsersDefaultAndModelChoiceAlone(t *testing.T) {
	for _, tc := range []struct {
		args     []string
		want     []string
		wantWarn bool
	}{
		{nil, []string{"opencode"}, true},
		{[]string{"-m", "anthropic/claude"}, []string{"opencode", "-m", "anthropic/claude"}, false},
		{[]string{"run", "hi"}, []string{"opencode", "run", "-m", "aiven/claude-sonnet", "hi"}, false},
		{[]string{"models"}, []string{"opencode", "models"}, false},
	} {
		s := newSession(t, newGatewayDouble(t)).loggedIn(keyValid)
		writeFile(t, opencodePath(s), `{"$schema":"./local.json","model":"anthropic/claude"}`)
		r := s.setupAndLaunch("opencode", tc.args...)
		if r.code != 0 {
			t.Fatalf("exit %d, stderr %q", r.code, r.stderr)
		}
		if got := s.launched().argv; !slices.Equal(got, tc.want) {
			t.Errorf("argv = %q, want %q", got, tc.want)
		}
		if hasWarn := strings.Contains(
			r.stderr,
			"note: interactive opencode uses your global opencode.json model (anthropic/claude)",
		); hasWarn != tc.wantWarn {
			t.Errorf("args %q: hasWarn = %v, want %v; stderr:\n%s", tc.args, hasWarn, tc.wantWarn, r.stderr)
		}
		if cfg := opencodeConfig(
			t,
			s,
		); cfg["model"] != "anthropic/claude" ||
			cfg["$schema"] != "./local.json" {
			t.Errorf("model %v, $schema %v", cfg["model"], cfg["$schema"])
		}
	}
}

func TestOpencodeRootLaunchSilentWithAivenNativeDefaultAndUsesInvokedCommand(t *testing.T) {
	t.Parallel()
	for _, model := range []string{"aiven/claude-sonnet", "aiven/claude-sonnet#high"} {
		s := newSession(t, newGatewayDouble(t)).loggedIn(keyValid).configured("opencode")
		cfg := opencodeConfig(t, s)
		cfg["model"] = model
		raw, err := json.Marshal(cfg)
		if err != nil {
			t.Fatal(err)
		}
		writeFile(t, opencodePath(s), string(raw))
		r := s.run("launch", "opencode")
		if r.code != 0 || r.stderr != launched(s.env.BaseURL, 5, "OpenCode") {
			t.Fatalf("%s: exit %d, stderr %q", model, r.code, r.stderr)
		}
	}
	s := newSession(t, newGatewayDouble(t)).loggedIn(keyValid).configured("opencode")
	s.deps.Command = "avn-aig"
	r := s.run("launch", "opencode")
	if r.code != 0 || !strings.Contains(r.stderr, "'avn-aig opencode run <message>'") {
		t.Fatalf("short cmd warning: exit %d, stderr %q", r.code, r.stderr)
	}
}
