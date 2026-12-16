// Copyright (c) 2026 Aiven, Helsinki, Finland. https://aiven.io/

package hermes_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/goccy/go-yaml"

	"github.com/aiven-open/ai-gateway-cli/internal/harness"
	"github.com/aiven-open/ai-gateway-cli/internal/harness/hermes"
	"github.com/aiven-open/ai-gateway-cli/internal/harness/hermes/hermestest"
)

// rootSecret stands in for a credential row, which no error may echo.
const rootSecret = "sk-root-sentinel"

// hermesEnv isolates the variables that select the Hermes root; a name the case omits is empty.
func hermesEnv(t *testing.T, env map[string]string) {
	t.Helper()
	for _, name := range []string{"HERMES_HOME", "HERMES_DATA_DIR_SUFFIX", "LOCALAPPDATA"} {
		t.Setenv(name, env[name])
	}
}

// poolJSON stores one matching or unrelated credential under key, as `hermes auth add` does.
func poolJSON(key string) string {
	return `{"credential_pool":{"` + key + `":[{"id":"a","access_token":"` + rootSecret + `"}]}}`
}

// unrelatedPool is a credential Hermes would not send for custom:aiven.
const unrelatedPool = `{"credential_pool":{"custom:aiven-research":[{"id":"a"}]}}`

// nativeRoot is where a Hermes with no HERMES_HOME keeps its data under home.
func nativeRoot(home string) string { return filepath.Dir(hermestest.Path(home)) }

// suffixedRoot is the platform default with a data directory suffix, which LOCALAPPDATA blanks on Windows.
func suffixedRoot(home, suffix string) string {
	if runtime.GOOS == "windows" {
		return filepath.Join(home, "AppData", "Local", "hermes"+suffix)
	}
	return filepath.Join(home, ".hermes"+suffix)
}

// resolvedSections answers from what setup wrote, so a second read resolves the entry it planned.
func resolvedSections(t *testing.T, plan harness.Plan) map[string]string {
	t.Helper()
	if len(plan.Files) != 1 {
		t.Fatalf("setup wrote %d files", len(plan.Files))
	}
	var raw map[string]any
	if err := yaml.Unmarshal(plan.Files[0].Data, &raw); err != nil {
		t.Fatal(err)
	}
	sections := map[string]string{}
	if providers, present := raw["providers"]; present {
		value, err := json.Marshal(providers)
		if err != nil {
			t.Fatal(err)
		}
		sections["providers"] = string(value)
	}
	return sections
}

// inheritedCase writes a working profile at path, adds the stores the case names, and asserts Setup and Ready
// either both refuse with want naming wantPath or both accept. An empty want asks for the control.
func inheritedCase(t *testing.T, in harness.Input, path, want, wantPath string, stores func()) {
	t.Helper()
	answer(t, path, nil)
	answer(t, path, resolvedSections(t, setUp(t, in)))
	stores()
	got, setupErr := hermes.Setup(in)
	_, readyErr := hermes.Ready(in.UserHome, baseURL)
	if want == "" {
		if setupErr != nil || readyErr != nil || len(got.Files) != 1 {
			t.Fatalf("plan = %+v, setup err = %v, ready err = %v", got, setupErr, readyErr)
		}
		return
	}
	for _, err := range []error{setupErr, readyErr} {
		if err == nil || !strings.Contains(err.Error(), want) ||
			!strings.Contains(err.Error(), wantPath) {
			t.Errorf("err = %v, want %q naming %s", err, want, wantPath)
		} else if strings.Contains(err.Error(), rootSecret) {
			t.Errorf("err = %v echoes a stored credential", err)
		}
	}
	if len(got.Files) != 0 {
		t.Errorf("setup planned %d files on refusal", len(got.Files))
	}
}

// A named profile reads the root auth.json before it runs key_cmd, even when its own store is empty or unrelated.
func TestHermesInheritedPool(t *testing.T) {
	stored := "stored credential for custom:aiven-ai-gateway"

	t.Run("named profile inherits root pool", func(t *testing.T) {
		in := input(t)
		root := nativeRoot(in.UserHome)
		hermesEnv(t, nil)
		path := filepath.Join(root, "profiles", "work", "config.yaml")
		inheritedCase(t, in, path, stored, filepath.Join(root, "auth.json"), func() {
			write(t, filepath.Join(root, "auth.json"), poolJSON("custom:aiven-ai-gateway"))
		})
	})

	t.Run("named profile inherits past empty local store", func(t *testing.T) {
		in := input(t)
		root := nativeRoot(in.UserHome)
		hermesEnv(t, nil)
		profile := filepath.Join(root, "profiles", "work")
		inheritedCase(t, in, filepath.Join(profile, "config.yaml"), stored,
			filepath.Join(root, "auth.json"), func() {
				write(t, filepath.Join(profile, "auth.json"), "{}")
				write(t, filepath.Join(root, "auth.json"), poolJSON("custom:aiven-ai-gateway"))
			})
	})

	t.Run("named profile inherits past unrelated local store", func(t *testing.T) {
		in := input(t)
		root := nativeRoot(in.UserHome)
		hermesEnv(t, nil)
		profile := filepath.Join(root, "profiles", "work")
		inheritedCase(t, in, filepath.Join(profile, "config.yaml"), stored,
			filepath.Join(root, "auth.json"), func() {
				write(t, filepath.Join(profile, "auth.json"), unrelatedPool)
				write(t, filepath.Join(root, "auth.json"), poolJSON("custom:aiven-ai-gateway"))
			})
	})

	t.Run("named profile refuses malformed root store", func(t *testing.T) {
		in := input(t)
		root := nativeRoot(in.UserHome)
		hermesEnv(t, nil)
		path := filepath.Join(root, "profiles", "work", "config.yaml")
		inheritedCase(t, in, path, "cannot be read", filepath.Join(root, "auth.json"), func() {
			write(t, filepath.Join(root, "auth.json"), "{")
		})
	})

	t.Run("named profile refuses unreadable root store", func(t *testing.T) {
		in := input(t)
		root := nativeRoot(in.UserHome)
		hermesEnv(t, nil)
		path := filepath.Join(root, "profiles", "work", "config.yaml")
		inheritedCase(t, in, path, "cannot be read", filepath.Join(root, "auth.json"), func() {
			if err := os.MkdirAll(filepath.Join(root, "auth.json"), 0o700); err != nil {
				t.Fatal(err)
			}
		})
	})

	t.Run("named profile refuses local pool", func(t *testing.T) {
		in := input(t)
		root := nativeRoot(in.UserHome)
		hermesEnv(t, nil)
		profile := filepath.Join(root, "profiles", "work")
		inheritedCase(t, in, filepath.Join(profile, "config.yaml"), stored,
			filepath.Join(profile, "auth.json"), func() {
				write(t, filepath.Join(profile, "auth.json"), poolJSON("custom:aiven-ai-gateway"))
			})
	})

	t.Run("unrelated root pool is no conflict", func(t *testing.T) {
		in := input(t)
		root := nativeRoot(in.UserHome)
		hermesEnv(t, nil)
		path := filepath.Join(root, "profiles", "work", "config.yaml")
		inheritedCase(t, in, path, "", "", func() {
			write(t, filepath.Join(root, "auth.json"), unrelatedPool)
		})
	})

	t.Run("home reference expands under input home", func(t *testing.T) {
		processHome := t.TempDir()
		t.Setenv("HOME", processHome)
		t.Setenv("USERPROFILE", processHome)
		in := input(t)
		hermesEnv(t, map[string]string{"HERMES_HOME": "~/p1-expand-home/profiles/work"})
		root := filepath.Join(in.UserHome, "p1-expand-home")
		inheritedCase(t, in, filepath.Join(root, "profiles", "work", "config.yaml"), stored,
			filepath.Join(root, "auth.json"), func() {
				write(t, filepath.Join(root, "auth.json"), poolJSON("custom:aiven-ai-gateway"))
			})
	})

	t.Run("missing leaf under symlinked home uses native root", func(t *testing.T) {
		base := t.TempDir()
		real := filepath.Join(base, "real")
		if err := os.MkdirAll(real, 0o700); err != nil {
			t.Fatal(err)
		}
		link := filepath.Join(base, "link")
		if err := os.Symlink(real, link); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
		home := filepath.Join(link, "home")
		root := nativeRoot(home)
		if err := os.MkdirAll(root, 0o700); err != nil {
			t.Fatal(err)
		}
		hermesEnv(t, map[string]string{"HERMES_HOME": filepath.Join(root, "custom")})
		in := input(t)
		in.UserHome = home
		inheritedCase(t, in, filepath.Join(t.TempDir(), "config.yaml"), stored,
			filepath.Join(root, "auth.json"), func() {
				write(t, filepath.Join(root, "auth.json"), poolJSON("custom:aiven-ai-gateway"))
			})
	})

	t.Run("default home checks own pool once", func(t *testing.T) {
		in := input(t)
		root := nativeRoot(in.UserHome)
		hermesEnv(t, nil)
		inheritedCase(t, in, filepath.Join(root, "config.yaml"), stored,
			filepath.Join(root, "auth.json"), func() {
				write(t, filepath.Join(root, "auth.json"), poolJSON("custom:aiven-ai-gateway"))
			})
	})

	t.Run("native descendant home uses root", func(t *testing.T) {
		probe := t.TempDir()
		root := nativeRoot(probe)
		home := filepath.Join(root, "profiles", "work")
		hermesEnv(t, map[string]string{"HERMES_HOME": home})
		in := input(t)
		in.UserHome = probe
		inheritedCase(t, in, filepath.Join(home, "config.yaml"), stored,
			filepath.Join(root, "auth.json"), func() {
				write(t, filepath.Join(root, "auth.json"), poolJSON("custom:aiven-ai-gateway"))
			})
	})

	t.Run("data directory suffix moves root", func(t *testing.T) {
		hermesEnv(t, map[string]string{"HERMES_DATA_DIR_SUFFIX": "-test"})
		in := input(t)
		root := suffixedRoot(in.UserHome, "-test")
		path := filepath.Join(root, "profiles", "work", "config.yaml")
		inheritedCase(t, in, path, stored, filepath.Join(root, "auth.json"), func() {
			write(t, filepath.Join(root, "auth.json"), poolJSON("custom:aiven-ai-gateway"))
		})
	})

	t.Run("external profile home uses its root", func(t *testing.T) {
		custom := t.TempDir()
		home := filepath.Join(custom, "profiles", "work")
		hermesEnv(t, map[string]string{"HERMES_HOME": home})
		in := input(t)
		inheritedCase(t, in, filepath.Join(home, "config.yaml"), stored,
			filepath.Join(custom, "auth.json"), func() {
				write(t, filepath.Join(custom, "auth.json"), poolJSON("custom:aiven-ai-gateway"))
			})
	})

	t.Run("bare custom home is its own root", func(t *testing.T) {
		custom := t.TempDir()
		hermesEnv(t, map[string]string{"HERMES_HOME": custom})
		in := input(t)
		inheritedCase(t, in, filepath.Join(custom, "config.yaml"), stored,
			filepath.Join(custom, "auth.json"), func() {
				write(t, filepath.Join(custom, "auth.json"), poolJSON("custom:aiven-ai-gateway"))
			})
	})

	t.Run("relative custom home is refused", func(t *testing.T) {
		hermesEnv(t, nil)
		in := input(t)
		answer(t, configPath(in.UserHome), nil)
		answer(t, configPath(in.UserHome), resolvedSections(t, setUp(t, in)))
		hermesEnv(t, map[string]string{"HERMES_HOME": filepath.Join("relative", "root")})
		got, setupErr := hermes.Setup(in)
		_, readyErr := hermes.Ready(in.UserHome, baseURL)
		for _, err := range []error{setupErr, readyErr} {
			if err == nil || !strings.Contains(err.Error(), "HERMES_HOME") ||
				!strings.Contains(err.Error(), filepath.Join("relative", "root")) {
				t.Errorf("err = %v", err)
			}
		}
		if len(got.Files) != 0 {
			t.Errorf("setup planned %d files", len(got.Files))
		}
	})

	t.Run("posix ignores local app data", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("POSIX root selection")
		}
		hermesEnv(t, map[string]string{"LOCALAPPDATA": t.TempDir()})
		in := input(t)
		root := nativeRoot(in.UserHome)
		path := filepath.Join(root, "profiles", "work", "config.yaml")
		inheritedCase(t, in, path, stored, filepath.Join(root, "auth.json"), func() {
			write(t, filepath.Join(root, "auth.json"), poolJSON("custom:aiven-ai-gateway"))
		})
	})

	t.Run("windows local app data names root", func(t *testing.T) {
		if runtime.GOOS != "windows" {
			t.Skip("Windows root selection")
		}
		appData := t.TempDir()
		hermesEnv(t, map[string]string{"LOCALAPPDATA": appData})
		in := input(t)
		root := filepath.Join(appData, "hermes")
		path := filepath.Join(root, "profiles", "work", "config.yaml")
		inheritedCase(t, in, path, stored, filepath.Join(root, "auth.json"), func() {
			write(t, filepath.Join(root, "auth.json"), poolJSON("custom:aiven-ai-gateway"))
		})
	})

	t.Run("windows blank local app data falls back to home", func(t *testing.T) {
		if runtime.GOOS != "windows" {
			t.Skip("Windows root selection")
		}
		in := input(t)
		root := nativeRoot(in.UserHome)
		hermesEnv(t, nil)
		path := filepath.Join(root, "profiles", "work", "config.yaml")
		inheritedCase(t, in, path, stored, filepath.Join(root, "auth.json"), func() {
			write(t, filepath.Join(root, "auth.json"), poolJSON("custom:aiven-ai-gateway"))
		})
	})
}
