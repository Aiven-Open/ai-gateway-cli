// Copyright (c) 2026 Aiven, Helsinki, Finland. https://aiven.io/

package cli_test

import (
	"os"
	"strings"
	"testing"
)

// A setup naming a profile that does not exist fails before any prompt and creates nothing, not even ~/.config.
func TestSetupWithAnUnknownProfileCreatesNothing(t *testing.T) {
	t.Parallel()
	s := newSession(t, newGatewayDouble(t))
	r := s.run("setup", "codex", "--idp", "--profile", "work")
	if r.code != 1 || !strings.Contains(r.stderr, `no sign-in profile "work"`) {
		t.Fatalf("exit %d, stderr %q", r.code, r.stderr)
	}
	if entries, err := os.ReadDir(s.fakeHome); err != nil || len(entries) != 0 {
		t.Errorf("home after the refused setup: %v, %v; want it empty", entries, err)
	}
}
