// Copyright (c) 2026 Aiven, Helsinki, Finland. https://aiven.io/

//go:build darwin || linux || windows

package cli

import "time"

// debounced sends on events once the window has kept its size resizeSettle after a trigger for which changed, if
// set, reports true, until stop, which runs cleanup and waits for the watcher.
func debounced[T any](
	trigger <-chan T,
	changed func() bool,
	cleanup func(),
) (events <-chan struct{}, stop func()) {
	ev, done, finished := make(chan struct{}, 1), make(chan struct{}), make(chan struct{})
	go func() {
		defer close(finished)
		defer close(ev)
		var settled <-chan time.Time
		for {
			select {
			case <-trigger:
				if changed == nil || changed() {
					settled = time.After(resizeSettle)
				}
			case <-settled:
				settled = nil
				select {
				case ev <- struct{}{}:
				default:
				}
			case <-done:
				return
			}
		}
	}()
	return ev, func() {
		cleanup()
		close(done)
		<-finished
	}
}
