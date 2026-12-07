// Copyright (c) 2026 Aiven, Helsinki, Finland. https://aiven.io/

package config_test

import (
	"strings"
	"testing"

	"github.com/aiven-open/ai-gateway-cli/internal/config"
)

func TestValidOrganizationID(t *testing.T) {
	t.Parallel()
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
