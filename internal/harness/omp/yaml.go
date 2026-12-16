// Copyright (c) 2026 Aiven, Helsinki, Finland. https://aiven.io/

package omp

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

func nativePath(dir, name string) (string, error) {
	for _, suffix := range []string{".yml", ".yaml"} {
		path := filepath.Join(dir, name+suffix)
		if _, err := os.Lstat(path); err == nil {
			return path, nil
		} else if !errors.Is(err, os.ErrNotExist) {
			return "", fmt.Errorf("inspect %s: %w", path, err)
		}
	}
	return filepath.Join(dir, name+".yml"), nil
}
