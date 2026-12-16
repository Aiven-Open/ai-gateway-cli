// Copyright (c) 2026 Aiven, Helsinki, Finland. https://aiven.io/

package hermes

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"

	"github.com/aiven-open/ai-gateway-cli/internal/config"
	"github.com/aiven-open/ai-gateway-cli/internal/fsutil"
)

// maxStore bounds the read of Hermes's auth.json, which holds a few credentials.
const maxStore = 4 << 20

// inheritedPool refuses a credential the root store holds for the aiven provider: a named profile reads the root
// auth.json when its own store has none, and Hermes sends that credential before key_cmd.
func inheritedPool(n native, home, name string) error {
	root, err := hermesRoot(home)
	if err != nil {
		return err
	}
	path := filepath.Join(root, "auth.json")
	// The store beside the config is the root's own file when the profile is not under a named profile directory.
	if samePath(path, filepath.Join(filepath.Dir(n.path), "auth.json")) {
		return nil
	}
	return pooled(path, name)
}

// pooled refuses a credential stored with hermes auth add for the aiven provider, under its key or the display name
// it has or setup gives it: Hermes sends it before key_cmd.
func pooled(path, name string) error {
	data, err := fsutil.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	var store struct {
		Pool map[string][]any `json:"credential_pool"`
	}
	// Hermes reads the store as UTF-8 with an optional byte order mark.
	data = bytes.TrimPrefix(data, []byte("\ufeff"))
	if err != nil || len(data) > maxStore || json.Unmarshal(data, &store) != nil {
		return fmt.Errorf(
			"%s cannot be read, so the key Hermes would send is unknown; fix or move it, then retry",
			path,
		)
	}
	for _, key := range slices.Sorted(maps.Keys(store.Pool)) {
		rows := store.Pool[key]
		key = slug(key)
		if len(rows) > 0 &&
			slices.Contains(
				[]string{"aiven", Provider, "custom:" + slug(displayName), "custom:" + slug(name)},
				key,
			) {
			return fmt.Errorf(
				"%s holds a stored credential for %s, which Hermes would send in place of "+
					"the gateway key; remove it with hermes auth remove, then retry",
				path,
				key,
			)
		}
	}
	return nil
}

// hermesRoot is the root whose auth.json Hermes falls back to at v1.0.0 (hermes_constants.py:317-329): the
// platform default, or HERMES_HOME when that points outside it. A custom profiles/<name> home uses the root
// above it (hermes_constants.py:114-123).
func hermesRoot(home string) (string, error) {
	native, err := platformRoot(home)
	if err != nil {
		return "", err
	}
	env := strings.TrimSpace(os.Getenv("HERMES_HOME"))
	if env == "" {
		return native, nil
	}
	custom := filepath.Clean(expandPath(env, home))
	if !filepath.IsAbs(custom) {
		return "", fmt.Errorf(
			"HERMES_HOME %s is not an absolute path, so the root Hermes reads credentials from is unknown; "+
				"set an absolute path, then retry",
			env,
		)
	}
	if within(custom, native) {
		return native, nil
	}
	if filepath.Base(filepath.Dir(custom)) == "profiles" {
		return filepath.Dir(filepath.Dir(custom)), nil
	}
	return custom, nil
}

// platformRoot is the platform default with the literal data directory suffix (hermes_constants.py:72-85).
func platformRoot(home string) (string, error) {
	if home == "" {
		return "", config.ErrNoHome
	}
	suffix := os.Getenv("HERMES_DATA_DIR_SUFFIX")
	if runtime.GOOS != "windows" {
		return filepath.Join(home, ".hermes"+suffix), nil
	}
	base := strings.TrimSpace(os.Getenv("LOCALAPPDATA"))
	if base == "" {
		base = filepath.Join(home, "AppData", "Local")
	}
	if !filepath.IsAbs(base) {
		return "", fmt.Errorf(
			"LOCALAPPDATA %s is not an absolute path, so the root Hermes reads credentials from "+
				"is unknown; set an absolute path or clear it, then retry",
			base,
		)
	}
	return filepath.Join(base, "hermes"+suffix), nil
}

// envReference is how Hermes expands a path before it selects its root (hermes_constants.py:125).
var envReference = regexp.MustCompile(`%([^%]+)%|\$\{([^}]+)\}|\$([A-Za-z0-9_-]+)`)

// expandPath expands ~ and environment references as Hermes does; a name it cannot resolve stays as written.
func expandPath(path, home string) string {
	path = envReference.ReplaceAllStringFunc(path, func(ref string) string {
		m := envReference.FindStringSubmatch(ref)
		for _, name := range m[1:] {
			if value, set := os.LookupEnv(name); set && name != "" {
				return value
			}
		}
		return ref
	})
	if path != "~" && !strings.HasPrefix(path, "~/") && !strings.HasPrefix(path, `~\`) {
		return path
	}
	if home == "" {
		return path
	}
	return filepath.Join(home, path[1:])
}

// samePath reports whether two paths name the same file, as Hermes compares its stores.
func samePath(left, right string) bool { return pathKey(left) == pathKey(right) }

// pathKey is path with symlinks resolved, made absolute and case folded on Windows. A path that does not exist
// yet resolves through its deepest existing ancestor, so two spellings of one missing leaf still compare equal.
func pathKey(path string) string {
	resolved, err := filepath.Abs(path)
	if err != nil {
		resolved = path
	}
	resolved = resolveExisting(resolved)
	if runtime.GOOS == "windows" {
		resolved = strings.ToLower(resolved)
	}
	return filepath.Clean(resolved)
}

// resolveExisting resolves the symlinks of the deepest ancestor of path that exists and re-joins the missing tail.
func resolveExisting(path string) string {
	tail := ""
	for rest := path; ; {
		if resolved, err := filepath.EvalSymlinks(rest); err == nil {
			return filepath.Join(resolved, tail)
		}
		parent := filepath.Dir(rest)
		if parent == rest {
			return path
		}
		tail = filepath.Join(filepath.Base(rest), tail)
		rest = parent
	}
}

// within reports whether path is root or lies under it (hermes_constants.py:118-122).
func within(path, root string) bool {
	rel, err := filepath.Rel(pathKey(root), pathKey(path))
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// displayName is the name setup gives a provider entry that has none.
const displayName = "Aiven AI Gateway"

// slug is how Hermes compares names: lower case, trimmed, spaces as hyphens.
func slug(name string) string {
	return strings.ReplaceAll(strings.ToLower(strings.TrimSpace(name)), " ", "-")
}

// names reports whether Hermes would resolve --provider custom:aiven to an entry with this key or display name.
func names(value any) bool {
	s, _ := value.(string)
	return slug(s) == "aiven" || slug(s) == Provider
}

// disabled is Hermes's reading of enabled as off: false, 0, no or off, as a value or as text.
func disabled(entry map[string]any) bool {
	return slices.Contains([]string{"false", "0", "no", "off"}, slug(fmt.Sprint(entry["enabled"])))
}
