// Copyright (c) 2026 Aiven, Helsinki, Finland. https://aiven.io/

package harness_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aiven-open/ai-gateway-cli/internal/harness"
)

func TestReadYAMLDocumentCounting(t *testing.T) {
	accepted := map[string]string{
		"leading directive":    "%YAML 1.2\n---\nmodelRoles:\n  default: other/model\n",
		"document markers":     "---\nmodelRoles:\n  default: other/model\n...\n",
		"trailing end marker":  "modelRoles:\n  default: other/model\n...\n",
		"comment before start": "# header\n---\nmodelRoles:\n  default: other/model\n",
		"directive empty doc":  "%YAML 1.2\n---\n",
		"quoted separator":     "---\nmodelRoles:\n  default: \"---\"\n",
	}
	for name, body := range accepted {
		t.Run("accepts "+name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.yml")
			if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			raw, cfg, err := harness.ReadYAML(path)
			if err != nil {
				t.Fatalf("ReadYAML: %v", err)
			}
			if strings.Contains(body, "other/model") {
				roles, _ := cfg["modelRoles"].(map[string]any)
				if roles["default"] != "other/model" {
					t.Fatalf("cfg = %#v", cfg)
				}
			}
			merged, err := harness.MergeYAML(path, raw, "modelRoles", "default", "aiven/claude")
			if err != nil {
				t.Fatalf("MergeYAML: %v", err)
			}
			if !strings.Contains(string(merged), "aiven/claude") {
				t.Fatalf("merged = %q", merged)
			}
			if strings.Contains(body, "# header") && !strings.Contains(string(merged), "# header") {
				t.Fatalf("MergeYAML dropped header comment: %q", merged)
			}
		})
	}

	refused := map[string]string{
		"two mappings":              "a: 1\n---\nb: 2\n",
		"directive two docs":        "%YAML 1.2\n---\na: 1\n---\nb: 2\n",
		"explicit null doc":         "a: 1\n---\nnull\n",
		"leading empty doc":         "---\n---\n# keep\nmodelRoles:\n  default: other/model\n",
		"trailing separator":        "modelRoles:\n  default: other/model\n---\n",
		"trailing sep comment":      "modelRoles:\n  default: other/model\n---\n# trailing note\n",
		"doc after end marker":      "a: 1\n...\nb: 2\n",
		"bare end marker":           "...\n",
		"comment before end marker": "# header\n...\n",
	}
	for name, body := range refused {
		t.Run("refuses "+name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.yml")
			if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, _, err := harness.ReadYAML(path); err == nil ||
				!strings.Contains(err.Error(), "must contain one YAML mapping") {
				t.Fatalf("ReadYAML err = %v, want multi-document refusal", err)
			}
			if _, err := harness.MergeYAML(
				path,
				[]byte(body),
				"modelRoles",
				"default",
				"aiven/claude",
			); err == nil ||
				!strings.Contains(err.Error(), "must contain one YAML mapping") {
				t.Fatalf("MergeYAML err = %v, want multi-document refusal", err)
			}
		})
	}
}
