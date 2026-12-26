package main

import (
	"embed"
	"io/fs"
	"net/http"
	"path"
	"strings"

	"github.com/gin-gonic/gin"
)

// webDist holds the production UI build. web/dist/.gitkeep keeps the embed
// pattern valid before the UI is built; nix/package.nix builds it first.
//
//go:embed all:web/dist
var webDist embed.FS

// uiSecurityHeaders apply to every UI response. The UI loads only its own
// scripts and styles, and no page may be framed.
const uiCSP = "default-src 'self'; img-src 'self' data:; frame-ancestors 'none'; base-uri 'none'; form-action 'self'"

// serveUI serves the built UI for paths that no API or git route claims.
// Existing files are served as they are. Any other path gets index.html, so
// the client-side router can handle it. Unknown /api and /git paths get JSON
// 404s, never the UI.
func (s *server) serveUI() gin.HandlerFunc {
	sub, err := fs.Sub(webDist, "web/dist")
	if err != nil {
		panic(err)
	}
	return func(c *gin.Context) {
		p := c.Request.URL.Path
		if strings.HasPrefix(p, "/api/") || strings.HasPrefix(p, "/git/") || p == "/api" || p == "/git" {
			c.JSON(http.StatusNotFound, gin.H{"error": "not found"})
			return
		}
		if c.Request.Method != http.MethodGet && c.Request.Method != http.MethodHead {
			c.Status(http.StatusMethodNotAllowed)
			return
		}
		if _, err := fs.Stat(sub, "index.html"); err != nil {
			c.JSON(http.StatusNotFound, gin.H{"error": "ui not built"})
			return
		}
		name := strings.TrimPrefix(path.Clean("/"+p), "/")
		if name == "" || !isFile(sub, name) {
			name = "index.html"
		}
		h := c.Writer.Header()
		h.Set("Content-Security-Policy", uiCSP)
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "same-origin")
		http.ServeFileFS(c.Writer, c.Request, sub, name)
	}
}

// isFile reports whether name is a regular file in fsys.
func isFile(fsys fs.FS, name string) bool {
	info, err := fs.Stat(fsys, name)
	return err == nil && !info.IsDir()
}
