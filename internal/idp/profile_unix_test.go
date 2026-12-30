// Copyright (c) 2026 Aiven, Helsinki, Finland. https://aiven.io/

//go:build unix

package idp_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aiven-open/ai-gateway-cli/internal/idp"
)

// The profiles file names the commands exec profiles run, so another user who can change it, or replace it through
// its directory, could run code as the developer. A readable ~/.config/aiven, which other tools may create with the
// umask, is no such risk.
func TestProfilesRefuseStateOtherUsersCanChange(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		dirMode, fileMode os.FileMode
		refusal           string
	}{
		"readable directory":       {0o755, 0o600, ""},
		"group-writable directory": {0o775, 0o600, "chmod go-w"},
		"world-writable directory": {0o757, 0o600, "chmod go-w"},
		"group-readable file":      {0o700, 0o640, "chmod 600"},
		"world-writable file":      {0o700, 0o602, "chmod 600"},
	} {
		home := t.TempDir()
		if err := idp.SaveProfile(
			t.Context(),
			home,
			"p",
			pkceProfile("https://issuer.example"),
		); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(home, filepath.FromSlash(idp.ProfilesFile))
		if err := os.Chmod(path, tc.fileMode); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(filepath.Dir(path), tc.dirMode); err != nil {
			t.Fatal(err)
		}
		_, loadErr := idp.LoadProfiles(home)
		saveErr := idp.SaveProfile(t.Context(), home, "q", pkceProfile("https://issuer.example"))
		for op, err := range map[string]error{"load": loadErr, "save": saveErr} {
			if tc.refusal == "" && err != nil {
				t.Errorf("%s: %s: %v, want it accepted", name, op, err)
			}
			if tc.refusal != "" && (err == nil || !strings.Contains(err.Error(), tc.refusal)) {
				t.Errorf("%s: %s: %v, want a refusal naming %s", name, op, err, tc.refusal)
			}
		}
	}
}
