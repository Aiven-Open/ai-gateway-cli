// Copyright (c) 2026 Aiven, Helsinki, Finland. https://aiven.io/

//go:build darwin || freebsd || netbsd || openbsd || dragonfly

package cli

import "golang.org/x/sys/unix"

// flushInput discards input the terminal has received but nobody has read, such as a late reply to a query.
func flushInput(fd int) {
	const fread = 1 // FREAD: flush the input queue only
	_ = unix.IoctlSetPointerInt(fd, unix.TIOCFLUSH, fread)
}
