// Copyright (c) 2026 Aiven, Helsinki, Finland. https://aiven.io/

package config_test

import (
	"strings"
	"testing"

	"github.com/aiven-open/ai-gateway-cli/internal/config"
)

func TestValidUUID(t *testing.T) {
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
}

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
