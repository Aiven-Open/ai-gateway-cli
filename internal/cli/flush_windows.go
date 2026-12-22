// Copyright (c) 2026 Aiven, Helsinki, Finland. https://aiven.io/

//go:build windows

package cli

import "golang.org/x/sys/windows"

// flushInput discards input the console has received but nobody has read, such as a late reply to a query.
func flushInput(fd int) { _ = windows.FlushConsoleInputBuffer(windows.Handle(fd)) }
