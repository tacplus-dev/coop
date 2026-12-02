// Copyright (c) 2026 Jody Scott
// SPDX-License-Identifier: Apache-2.0

// Package bootstrap reads the coop's bootstrap config from where its chassis
// reads it (Path), confined to the directory it is in.
package bootstrap

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// Path is where the chassis reads its bootstrap config from (tacplus 2.8,
// tacplus#262; no environment variable names it): the file a -c/--config
// argument in args (os.Args) names, else fixed, the platform's fixed path
// (grpcconfig BootstrapConfigPath).
func Path(args []string, fixed string) string {
	for i := 1; i < len(args)-1; i++ {
		if args[i] == "-c" || args[i] == "--config" {
			return args[i+1]
		}
	}
	return fixed
}

// Read reads the file at path, which must be absolute. It is cleaned and
// read through an os.Root on its directory, so neither the path nor a
// symlink in it reaches outside that directory.
func Read(path string) ([]byte, error) {
	clean := filepath.Clean(path)
	if !filepath.IsAbs(clean) {
		return nil, fmt.Errorf("bootstrap config %q: not an absolute path", path)
	}
	root, err := os.OpenRoot(filepath.Dir(clean))
	if err != nil {
		return nil, fmt.Errorf("bootstrap config %q: %w", path, err)
	}
	defer root.Close()
	data, err := fs.ReadFile(root.FS(), filepath.Base(clean))
	if err != nil {
		return nil, fmt.Errorf("bootstrap config %q: %w", path, err)
	}
	return data, nil
}
