package main

import (
	_ "embed"
	"net/http"

	"github.com/gin-gonic/gin"
)

// faviconSVG is the hand-drawn favicon (assets/favicon.svg), embedded in the
// binary so the server needs no files beside it.
//
//go:embed assets/favicon.svg
var faviconSVG []byte

// favicon serves the SVG mark for /favicon.svg and /favicon.ico. Browsers ask
// for /favicon.ico by default, and modern ones accept an SVG under that name.
func favicon(c *gin.Context) {
	h := c.Writer.Header()
	h.Set("Content-Type", "image/svg+xml")
	h.Set("Cache-Control", "public, max-age=86400")
	h.Set("X-Content-Type-Options", "nosniff")
	c.Status(http.StatusOK)
	c.Writer.Write(faviconSVG)
}
