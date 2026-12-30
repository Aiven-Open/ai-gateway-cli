// Copyright (c) 2026 Aiven, Helsinki, Finland. https://aiven.io/

package idp

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aiven-open/ai-gateway-cli/internal/fsutil"
)

// A profile lookup that keeps meeting concurrent saves gives up with the replacement error and creates nothing, not
// even the save lock, so setup can look a profile up before approval whatever another process is doing.
func TestLoadingProfilesDuringSavesCreatesNoLock(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, ".config", "aiven"), 0o700); err != nil {
		t.Fatal(err)
	}
	d, err := openExisting(home, ".config", "aiven", othersWrite)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	reads := 0
	replaced := func(*fsutil.Dir) (map[string]Profile, error) {
		reads++
		return nil, fmt.Errorf("profiles %w; retry", fsutil.ErrChanged)
	}
	if _, err := loadProfiles(d, replaced); !errors.Is(err, fsutil.ErrChanged) {
		t.Fatalf("loadProfiles = %v, want the replacement error", err)
	}
	if reads != settledReads {
		t.Errorf("%d reads, want %d", reads, settledReads)
	}
	entries, err := os.ReadDir(d.Path)
	if err != nil || len(entries) != 0 {
		t.Errorf("~/.config/aiven holds %v (%v), want nothing", entries, err)
	}
}

// A read that meets a burst of replacements waits it out rather than using up its tries at once.
func TestSettledOutlastsABurstOfReplacements(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		got, err := settled(func() (string, error) {
			if time.Since(start) < 20*time.Millisecond {
				return "", fmt.Errorf("file %w; retry", fsutil.ErrChanged)
			}
			return "content", nil
		})
		if err != nil || got != "content" {
			t.Fatalf("settled = %q, %v, want the content after the burst", got, err)
		}
	})
}
