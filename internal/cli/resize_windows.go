// Copyright (c) 2026 Aiven, Helsinki, Finland. https://aiven.io/

//go:build windows

package cli

import "time"

// resizes sends on events once the window has kept its size resizeSettle after a resize, until stop, which closes it.
// Consoles send no signal, so it checks size every 250 ms.
func resizes(size func() (int, int)) (events <-chan struct{}, stop func()) {
	w, h := size()
	tick := time.NewTicker(250 * time.Millisecond)
	return debounced(tick.C, func() bool {
		nw, nh := size()
		changed := nw != w || nh != h
		w, h = nw, nh
		return changed
	}, tick.Stop)
}
