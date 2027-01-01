//go:build desktop_embed

package main

import (
	"embed"
	"io/fs"
)

// The build overlay supplies these files. Keep the runners out of the web FS.
//
//go:embed dist-embed/index.html dist-embed/app.js dist-embed/app.css
var distEmbed embed.FS

//go:embed dist-embed/runners/linux-amd64/qh-runner dist-embed/runners/linux-arm64/qh-runner
var runnerEmbed embed.FS

func embeddedRunners() (fs.FS, error) { return fs.Sub(runnerEmbed, "dist-embed/runners") }

// embeddedAssets returns the built React files as the host serves them. The
// workbench then never touches -dist.
func embeddedAssets() (fs.FS, error) { return fs.Sub(distEmbed, "dist-embed") }
