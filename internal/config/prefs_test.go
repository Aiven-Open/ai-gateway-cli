// Copyright (c) 2026 Aiven, Helsinki, Finland. https://aiven.io/

package config_test

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/aiven-open/ai-gateway-cli/internal/config"
)

func TestModelPrefsRoundTripAndPerGatewayIsolation(t *testing.T) {
	t.Parallel()
	home := t.TempDir()

	// Missing file returns empty cleanly.
	got, err := config.LoadModelPref(home, config.DefaultBaseURL, "pi")
	if err != nil || got != "" {
		t.Fatalf("LoadModelPref(missing) = %q, %v; want empty, nil", got, err)
	}

	// Empty updates do not create the file.
	if err := config.SaveModelPrefs(home, config.DefaultBaseURL, nil, nil); err != nil {
		t.Fatalf("SaveModelPrefs(empty) = %v", err)
	}
	if _, err := os.Stat(config.ModelPrefsPath(home)); !os.IsNotExist(err) {
		t.Fatalf("empty SaveModelPrefs created file: %v", err)
	}

	// Save for two gateways and verify permissions and isolation.
	otherGW := "https://gw.example:8443"
	if err := config.SaveModelPrefs(
		home,
		config.DefaultBaseURL,
		map[string]string{"pi": "glm-5", "opencode": "deepseek-v3.2"},
		nil,
	); err != nil {
		t.Fatalf("SaveModelPrefs(default) = %v", err)
	}
	if err := config.SaveModelPrefs(
		home,
		otherGW,
		map[string]string{"pi": "claude-sonnet-5-5"},
		nil,
	); err != nil {
		t.Fatalf("SaveModelPrefs(other) = %v", err)
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(config.ModelPrefsPath(home))
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Errorf("mode = %o, want 0600", info.Mode().Perm())
		}
	}
	for _, tc := range []struct{ origin, tool, want string }{
		{config.DefaultBaseURL, "pi", "glm-5"},
		{config.DefaultBaseURL, "opencode", "deepseek-v3.2"},
		{config.DefaultBaseURL, "omp", ""},
		{otherGW, "pi", "claude-sonnet-5-5"},
		{otherGW, "opencode", ""},
	} {
		if got, err := config.LoadModelPref(home, tc.origin, tc.tool); err != nil || got != tc.want {
			t.Errorf("LoadModelPref(%s, %s) = %q, %v; want %q", tc.origin, tc.tool, got, err, tc.want)
		}
	}

	// Clearing an entry deletes only that tool, preserving others.
	if err := config.SaveModelPrefs(
		home,
		config.DefaultBaseURL,
		map[string]string{"pi": ""},
		nil,
	); err != nil {
		t.Fatalf("SaveModelPrefs(clear) = %v", err)
	}
	if got, err := config.LoadModelPref(home, config.DefaultBaseURL, "pi"); err != nil || got != "" {
		t.Errorf("cleared pi = %q, %v; want empty", got, err)
	}
	if got, err := config.LoadModelPref(
		home,
		config.DefaultBaseURL,
		"opencode",
	); err != nil ||
		got != "deepseek-v3.2" {
		t.Errorf("opencode after clear = %q, %v; want deepseek-v3.2", got, err)
	}
}

func TestModelPrefsErrors(t *testing.T) {
	t.Parallel()
	if _, err := config.LoadModelPrefs(""); !errors.Is(err, config.ErrNoHome) {
		t.Errorf("LoadModelPrefs('') = %v, want ErrNoHome", err)
	}
	home := t.TempDir()
	path := config.ModelPrefsPath(home)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("{bad"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := config.LoadModelPrefs(home); err == nil {
		t.Error("LoadModelPrefs(invalid JSON) succeeded, want error")
	}

	// Symlinked parent directory (.config/aiven) must be refused on both load and save.
	symHome := t.TempDir()
	outside := t.TempDir()
	if err := os.MkdirAll(filepath.Join(symHome, ".config"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(symHome, ".config", "aiven")); err != nil {
		t.Fatal(err)
	}
	if _, err := config.LoadModelPrefs(symHome); err == nil {
		t.Error("LoadModelPrefs followed symlinked .config/aiven directory")
	}
	if err := config.SaveModelPrefs(
		symHome,
		config.DefaultBaseURL,
		map[string]string{"pi": "glm-5"},
		nil,
	); err == nil {
		t.Error("SaveModelPrefs wrote through symlinked .config/aiven directory")
	}
	if entries, _ := os.ReadDir(outside); len(entries) != 0 {
		t.Errorf("SaveModelPrefs created files outside home: %v", entries)
	}

	// Symlinked ~/.config directory is accepted (matching creds.Load/Write) while ~/.config/aiven
	// symlinks and dangling ~/.config symlinks remain refused.
	t.Run("symlinked .config directory", func(t *testing.T) {
		cfgHome := t.TempDir()
		realConfig := t.TempDir()
		if err := os.Symlink(realConfig, filepath.Join(cfgHome, ".config")); err != nil {
			t.Fatal(err)
		}
		if got, err := config.LoadModelPref(cfgHome, config.DefaultBaseURL, "pi"); err != nil ||
			got != "" {
			t.Fatalf("LoadModelPref(symlinked .config, missing) = %q, %v; want empty, nil", got, err)
		}
		if err := config.SaveModelPrefs(
			cfgHome,
			config.DefaultBaseURL,
			map[string]string{"pi": "glm-5"},
			nil,
		); err != nil {
			t.Fatalf("SaveModelPrefs(symlinked .config) = %v", err)
		}
		if got, err := config.LoadModelPref(cfgHome, config.DefaultBaseURL, "pi"); err != nil ||
			got != "glm-5" {
			t.Fatalf("LoadModelPref(symlinked .config) = %q, %v; want glm-5", got, err)
		}
		if _, err := os.Stat(filepath.Join(realConfig, "aiven", "ai-gateway-models.json")); err != nil {
			t.Errorf("expected prefs under symlink target: %v", err)
		}
	})

	t.Run("symlinked .config with symlinked aiven is refused", func(t *testing.T) {
		cfgHome := t.TempDir()
		realConfig := t.TempDir()
		target := t.TempDir()
		if err := os.Symlink(realConfig, filepath.Join(cfgHome, ".config")); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, filepath.Join(realConfig, "aiven")); err != nil {
			t.Fatal(err)
		}
		if _, err := config.LoadModelPrefs(cfgHome); err == nil {
			t.Error("LoadModelPrefs followed symlinked aiven under symlinked .config")
		}
		if err := config.SaveModelPrefs(
			cfgHome,
			config.DefaultBaseURL,
			map[string]string{"pi": "glm-5"},
			nil,
		); err == nil {
			t.Error("SaveModelPrefs wrote through symlinked aiven under symlinked .config")
		}
		if entries, _ := os.ReadDir(target); len(entries) != 0 {
			t.Errorf("SaveModelPrefs created files in symlinked aiven target: %v", entries)
		}
	})

	t.Run("dangling .config symlink is refused", func(t *testing.T) {
		cfgHome := t.TempDir()
		if err := os.Symlink(
			filepath.Join(t.TempDir(), "missing"),
			filepath.Join(cfgHome, ".config"),
		); err != nil {
			t.Fatal(err)
		}
		if _, err := config.LoadModelPrefs(cfgHome); err == nil {
			t.Error("LoadModelPrefs accepted dangling .config symlink")
		}
		if err := config.SaveModelPrefs(
			cfgHome,
			config.DefaultBaseURL,
			map[string]string{"pi": "glm-5"},
			nil,
		); err == nil {
			t.Error("SaveModelPrefs accepted dangling .config symlink")
		}
	})
}

// Only a missing file means no preferences; anything present that is not a map of non-empty aliases
// is refused. Mutant: drop the raw == nil or alias == nil check in decodePrefs.
func TestMalformedPreferencesAreRefused(t *testing.T) {
	for name, data := range map[string]string{
		"empty file":     "",
		"blank file":     " \n",
		"null":           "null",
		"null gateway":   `{"https://gw.example": null}`,
		"null tool":      `{"https://gw.example": {"pi": null}}`,
		"empty alias":    `{"https://gw.example": {"pi": ""}}`,
		"number alias":   `{"https://gw.example": {"pi": 7}}`,
		"trailing value": `{} {}`,
		"empty array":    `[]`,
		"array gateway":  `{"gw": []}`,
	} {
		t.Run(name, func(t *testing.T) {
			home := t.TempDir()
			path := config.ModelPrefsPath(home)
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
				t.Fatal(err)
			}
			_, err := config.LoadModelPrefs(home)
			if err == nil || !strings.Contains(err.Error(), path) ||
				!strings.Contains(err.Error(), "is not a valid model preference file") {
				t.Fatalf("LoadModelPrefs(%q) = %v, want it to name %s and refuse it", data, err, path)
			}
		})
	}
}
