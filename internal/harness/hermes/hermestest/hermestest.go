// Copyright (c) 2026 Aiven, Helsinki, Finland. https://aiven.io/

// Package hermestest stands in for the hermes binary in tests.
package hermestest

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"

	"github.com/goccy/go-yaml"

	"github.com/aiven-open/ai-gateway-cli/internal/harness/hermes"
)

// Path is where a Hermes with no profile or relocated data directory keeps config.yaml under home.
func Path(home string) string {
	if runtime.GOOS == "windows" {
		return filepath.Join(home, "AppData", "Local", "hermes", "config.yaml")
	}
	return filepath.Join(home, ".hermes", "config.yaml")
}

// Query answers hermes --version, hermes config path and hermes config get <key> --json from the config.yaml under
// home, as a Hermes with no profile, managed settings or environment references resolves it. A section the file leaves
// out answers as Hermes does: providers and model have defaults, and model_aliases and custom_providers report the key
// unset.
func Query(home string, args ...string) ([]byte, error) {
	if len(args) == 1 && args[0] == "--version" {
		return []byte("Hermes Agent v1.0.0 (2026.9.24)\n"), nil
	}
	if len(args) == 2 && args[1] == "path" {
		return []byte(Path(home) + "\n"), nil
	}
	data, err := os.ReadFile(Path(home))
	var cfg map[string]any
	switch {
	case errors.Is(err, os.ErrNotExist):
		err = nil
	case err == nil:
		err = yaml.Unmarshal(data, &cfg)
	}
	if err != nil {
		return nil, err
	}
	key := args[2]
	value, set := cfg[key]
	switch {
	case (key == "model_aliases" || key == "custom_providers") && !set:
		return nil, hermes.KeyNotSet{Key: key}
	case key == "providers" && !set:
		return []byte("{}\n"), nil
	case key == "model" && !set:
		return []byte("\"\"\n"), nil
	}
	return json.Marshal(value)
}
