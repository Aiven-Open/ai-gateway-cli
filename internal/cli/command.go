// Copyright (c) 2026 Aiven, Helsinki, Finland. https://aiven.io/

package cli

import (
	"strings"

	"github.com/aiven-open/ai-gateway-cli/internal/config"
)

const (
	longName  = "aiven-ai-gateway"
	shortName = "avn-aig"
	// npxName names the bin, since the package has two and npx cannot choose between them.
	npxName = "npx -p @aivenio/ai-gateway avn-aig"
	// InvokedAsVar is set by the npm wrapper, which starts the binary by its absolute path and so hides the name typed.
	InvokedAsVar = "AIVEN_AI_GATEWAY_INVOKED_AS"
)

// commandNames are the subcommands of the launcher.
var commandNames = []string{
	"launch",
	"setup",
	"login",
	"logout",
	"models",
	"token",
	"doctor",
	providerCredentialsCommand,
}

// CommandName is the command that reaches this binary again the way the user ran it. Only the wrapper's three values
// of InvokedAsVar count, so the environment cannot put other text into a printed command.
func CommandName(argv0 string, environ []string) string {
	for _, kv := range environ {
		name, value, _ := strings.Cut(kv, "=")
		if !config.SameVar(name, InvokedAsVar) {
			continue
		}
		switch value {
		case "npx":
			return npxName
		case longName, shortName:
			return value
		}
	}
	base := argv0[strings.LastIndexAny(argv0, `/\`)+1:]
	if strings.TrimSuffix(strings.ToLower(base), ".exe") == shortName {
		return shortName
	}
	return longName
}

func (d Deps) command() string {
	if d.Command == "" {
		return longName
	}
	return d.Command
}
