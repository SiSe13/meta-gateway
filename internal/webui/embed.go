// Package webui serves the embedded Balbo Admin application.
package webui

import (
	"embed"
	"io/fs"
	"net/http"

	"github.com/lan/balbo/internal/spa"
)

//go:embed dist
var assets embed.FS

// Handler returns a handler for files beneath /console/ with SPA fallback.
func Handler() http.Handler {
	dist, err := fs.Sub(assets, "dist")
	if err != nil {
		panic("webui: embedded distribution unavailable")
	}
	return spa.Handler(dist, "/console/", "index.html")
}
