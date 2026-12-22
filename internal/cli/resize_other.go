// Copyright (c) 2026 Aiven, Helsinki, Finland. https://aiven.io/

//go:build !darwin && !linux && !windows

package cli

// resizes reports no resizes where pages are unsupported.
func resizes(func() (int, int)) (events <-chan struct{}, stop func()) { return nil, func() {} }
