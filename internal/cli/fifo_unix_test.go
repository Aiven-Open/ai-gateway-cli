// Copyright (c) 2026 Aiven, Helsinki, Finland. https://aiven.io/

//go:build unix

package cli_test

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// A configuration file that is a FIFO, or a symlink to one, is refused without blocking setup or
// launch on a read that waits for a writer. The refusal comes before the gateway is contacted,
// except in setup hermes, which lists the models first.
func TestSetupAndLaunchRefuseAFIFOWithoutBlocking(t *testing.T) {
	t.Parallel()
	for tool, file := range toolFiles {
		for _, kind := range []string{"fifo", "symlink"} {
			for _, command := range []string{"setup", "launch"} {
				t.Run(tool+" "+kind+" "+command, func(t *testing.T) {
					t.Parallel()
					g := newGatewayDouble(t)
					s := newSession(t, g).stdin(keyValid)
					path := filepath.Join(s.fakeHome, file)
					if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
						t.Fatal(err)
					}
					fifo, want := path, "not a regular file"
					if kind == "symlink" {
						fifo, want = filepath.Join(t.TempDir(), "fifo"), "is a symlink"
						if err := os.Symlink(fifo, path); err != nil {
							t.Fatal(err)
						}
					}
					if err := syscall.Mkfifo(fifo, 0o600); err != nil {
						t.Fatal(err)
					}
					args := []string{"setup", tool, "--key-stdin", "--yes"}
					if command == "launch" {
						args = []string{"launch", tool}
						if tool == "hermes" {
							// Hermes checks its stored key before reading a config, so give it one to refuse the file.
							s.loggedIn(keyValid)
						}
					}
					done := make(chan result, 1)
					go func() { done <- s.run(args...) }()
					select {
					case r := <-done:
						requests := len(g.journal())
						if tool == "hermes" && command == "setup" {
							// The key is checked before Hermes is inspected, so only the listing precedes the refusal.
							requests = 0
							if journal := g.journal(); len(journal) != 1 ||
								journal[0].Method != http.MethodGet ||
								journal[0].URL.Path != "/v1/models" ||
								journal[0].URL.RawQuery != "" {
								t.Errorf("hermes setup requests = %v", journal)
							}
						}
						if r.code != 1 || !strings.Contains(r.stderr, want) || requests != 0 {
							t.Errorf("exit %d, requests %d, want %q: %s", r.code, len(g.journal()), want, r.stderr)
						}
					case <-time.After(10 * time.Second):
						t.Fatal("blocked on the FIFO")
					}
				})
			}
		}
	}
}
