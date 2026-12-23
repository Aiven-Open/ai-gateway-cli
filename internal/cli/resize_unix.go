// Copyright (c) 2026 Aiven, Helsinki, Finland. https://aiven.io/

//go:build darwin || linux

package cli

import (
	"os"
	"os/signal"
	"syscall"
)

// resizes sends on events once the window has kept its size resizeSettle after a resize, SIGWINCH here, until stop,
// which closes it.
func resizes(func() (int, int)) (events <-chan struct{}, stop func()) {
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGWINCH)
	return debounced(sig, nil, func() { signal.Stop(sig) })
}
