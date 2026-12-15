// Package web embeds the static assets and houses the compiled templ views.
package web

import (
	"embed"
	"io/fs"
)

//go:embed all:static
var embeddedAssets embed.FS

// StaticFS returns the embedded static assets filesystem rooted at static/.
func StaticFS() (fs.FS, error) {
	return fs.Sub(embeddedAssets, "static")
}
