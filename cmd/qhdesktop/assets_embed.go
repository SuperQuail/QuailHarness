//go:build desktop_embed

package main

import (
	"embed"
	"io/fs"
)

// distEmbed holds the React build that scripts/build-desktop.sh copies in
// before building with -tags desktop_embed. It is never committed, so a clean
// checkout still builds without this tag.
//
//go:embed dist-embed/index.html dist-embed/app.js dist-embed/app.css
var distEmbed embed.FS

// embeddedAssets returns the built React files as the host serves them. The
// workbench then never touches -dist.
func embeddedAssets() (fs.FS, error) { return fs.Sub(distEmbed, "dist-embed") }
