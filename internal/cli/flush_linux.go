// Copyright (c) 2026 Aiven, Helsinki, Finland. https://aiven.io/

//go:build linux

package cli

import "golang.org/x/sys/unix"

// flushInput discards input the terminal has received but nobody has read, such as a late reply to a query.
func flushInput(fd int) { _ = unix.IoctlSetInt(fd, unix.TCFLSH, unix.TCIFLUSH) }
