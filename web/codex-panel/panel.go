// Package codexpanel makes the verified management build optional for Go-only builds.
package codexpanel

import (
	"embed"
	"io/fs"
	"net/http"
)

// The tracked upstream license keeps this directory present before the first UI build.
//
//go:embed dist
var assets embed.FS

// Files returns nil when the operator has not built the local UI.
func Files() http.FileSystem {
	dir, err := fs.Sub(assets, "dist")
	if err != nil {
		return nil
	}
	if _, err := fs.Stat(dir, "management.html"); err != nil {
		return nil
	}
	return http.FS(dir)
}
