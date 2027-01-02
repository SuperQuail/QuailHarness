//go:build !desktop_embed

package main

import "io/fs"

// embeddedAssets is empty without the desktop_embed tag: the in-process host
// serves the trusted React build from -dist instead.
func embeddedAssets() (fs.FS, error) { return nil, nil }

func embeddedRunners() (fs.FS, error) { return nil, nil }
