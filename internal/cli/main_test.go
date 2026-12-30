// Copyright (c) 2026 Aiven, Helsinki, Finland. https://aiven.io/

package cli_test

import (
	"os"
	"testing"

	"github.com/aiven-open/ai-gateway-cli/internal/harness/hermes"
	"github.com/aiven-open/ai-gateway-cli/internal/harness/hermes/hermestest"
)

// TestMain stands a file-backed double in for the hermes binary, which setup and launch ask for its configuration.
func TestMain(m *testing.M) {
	hermes.Query = hermestest.Query
	os.Exit(m.Run())
}
