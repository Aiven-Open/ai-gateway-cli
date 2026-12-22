// Copyright (c) 2026 Aiven, Helsinki, Finland. https://aiven.io/

//go:build !linux && !darwin && !freebsd && !netbsd && !openbsd && !dragonfly && !windows

package cli

func flushInput(int) {}
