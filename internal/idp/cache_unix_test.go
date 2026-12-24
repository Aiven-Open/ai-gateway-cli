// Copyright (c) 2026 Aiven, Helsinki, Finland. https://aiven.io/

//go:build unix

package idp_test

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/aiven-open/ai-gateway-cli/internal/idp"
)

func TestStoreRefusesToReplaceASymlinkOrFIFO(t *testing.T) {
	t.Parallel()
	for name, plant := range map[string]func(path string) error{
		"symlink": func(path string) error { return os.Symlink(filepath.Join(t.TempDir(), "target"), path) },
		"FIFO":    func(path string) error { return syscall.Mkfifo(path, 0o600) },
	} {
		home := t.TempDir()
		dir := filepath.Join(home, filepath.FromSlash(idp.TokensDir))
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(dir, idp.Key{14}.String()+".json")
		if err := plant(path); err != nil {
			t.Fatal(err)
		}
		set := idp.TokenSet{
			AccessToken: jwt(time.Now().Add(time.Hour)),
			ExpiresAt:   time.Now().Add(time.Hour),
		}
		if err := (idp.Cache{UserHome: home}).Store(t.Context(), idp.Key{14}, set); err == nil {
			t.Errorf("%s: replaced", name)
		}
		if info, err := os.Lstat(path); err != nil || info.Mode().IsRegular() {
			t.Errorf("%s: now %v, %v; want it left in place", name, info, err)
		}
	}
}

// A token file or directory other users can open may already have leaked its token, so the cache refuses it rather
// than serving or refreshing it.
func TestCacheRefusesTokenStateOpenToOtherUsers(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		loosen func(dir, file string) error
		chmod  string
	}{
		"directory 0755": {func(dir, _ string) error { return os.Chmod(dir, 0o755) }, "chmod 700"},
		"file 0640":      {func(_, file string) error { return os.Chmod(file, 0o640) }, "chmod 600"},
		"file 0604":      {func(_, file string) error { return os.Chmod(file, 0o604) }, "chmod 600"},
	} {
		home := t.TempDir()
		c := idp.Cache{UserHome: home}
		set := idp.TokenSet{
			AccessToken: jwt(time.Now().Add(time.Hour)),
			ExpiresAt:   time.Now().Add(time.Hour),
		}
		if err := c.Store(t.Context(), idp.Key{15}, set); err != nil {
			t.Fatal(err)
		}
		dir := filepath.Join(home, filepath.FromSlash(idp.TokensDir))
		if err := tc.loosen(dir, filepath.Join(dir, idp.Key{15}.String()+".json")); err != nil {
			t.Fatal(err)
		}
		src := &countingSource{}
		if _, err := c.Token(
			t.Context(),
			idp.Key{15},
			src,
		); err == nil ||
			!strings.Contains(err.Error(), tc.chmod) {
			t.Errorf("%s: %v, want a refusal naming %s", name, err, tc.chmod)
		}
		if src.calls.Load() != 0 {
			t.Errorf("%s: refreshed past the refusal", name)
		}
	}
}

// Reopening an existing lock file that other users can open is refused just like a token or profile file.
func TestCacheRefusesLockFileOpenToOtherUsers(t *testing.T) {
	t.Parallel()
	for name, mode := range map[string]os.FileMode{
		"token lock 0640": 0o640,
		"token lock 0604": 0o604,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			home := t.TempDir()
			dir := filepath.Join(home, filepath.FromSlash(idp.TokensDir))
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			key := idp.Key{18}
			lockPath := filepath.Join(dir, key.String()+".lock")
			if err := os.WriteFile(lockPath, nil, mode); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(lockPath, mode); err != nil {
				t.Fatal(err)
			}
			src := &countingSource{}
			c := idp.Cache{UserHome: home}
			if _, err := c.Token(t.Context(), key, src); err == nil ||
				!strings.Contains(err.Error(), "chmod 600") {
				t.Errorf("Token = %v, want refusal naming chmod 600", err)
			}
			if src.calls.Load() != 0 {
				t.Errorf("refreshed past lock-mode refusal")
			}
		})
	}
	t.Run("profiles lock 0644", func(t *testing.T) {
		t.Parallel()
		home := t.TempDir()
		dir := filepath.Join(home, ".config", "aiven")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		lockPath := filepath.Join(dir, filepath.Base(idp.ProfilesFile)+".lock")
		if err := os.WriteFile(lockPath, nil, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(lockPath, 0o644); err != nil {
			t.Fatal(err)
		}
		p := idp.Profile{
			BaseURL: "https://ai.aiven.io", Mode: idp.ModeOIDC, Provider: idp.Exec,
			Exec: &idp.ExecConfig{Command: filepath.Join(home, "helper")},
		}
		if err := idp.SaveProfile(t.Context(), home, "work", p); err == nil ||
			!strings.Contains(err.Error(), "chmod 600") {
			t.Errorf("SaveProfile = %v, want refusal naming chmod 600", err)
		}
	})
}
