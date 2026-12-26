package main

import (
	"bytes"
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/microcosm-cc/bluemonday"
	"github.com/yuin/goldmark"
)

// readmeNames are tried in order at the root of the tree.
var readmeNames = []string{"README.md", "README.markdown", "README"}

// renderReadme turns Markdown into HTML and sanitizes the result. Raw HTML in
// the Markdown is not passed through, and the sanitizer then removes script,
// event handlers and unsafe links from whatever remains.
func renderReadme(src []byte) (string, error) {
	var buf bytes.Buffer
	if err := goldmark.Convert(src, &buf); err != nil {
		return "", err
	}
	return string(bluemonday.UGCPolicy().SanitizeBytes(buf.Bytes())), nil
}

// readme returns the root README of a ref as sanitized HTML. It is 404 when
// the repo has no README, and 413 when the README is over maxBlobBytes.
func (s *server) readme(c *gin.Context) {
	dir, ok := s.repoDir(c)
	if !ok {
		return
	}
	r, ok := ref(c)
	if !ok {
		return
	}
	name := ""
	for _, candidate := range readmeNames {
		kind, err := gitIn(dir, "cat-file", "-t", r+":"+candidate)
		if err == nil && string(bytes.TrimSpace(kind)) == "blob" {
			name = candidate
			break
		}
	}
	if name == "" {
		c.JSON(http.StatusNotFound, gin.H{"error": "no README"})
		return
	}
	size, err := gitIn(dir, "cat-file", "-s", r+":"+name)
	if err != nil || atoi64(string(bytes.TrimSpace(size))) > maxBlobBytes {
		c.JSON(http.StatusRequestEntityTooLarge, gin.H{"error": "README too large to display"})
		return
	}
	data, err := gitIn(dir, "cat-file", "blob", r+":"+name)
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "no README"})
		return
	}
	html, err := renderReadme(data)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not render README"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"name": name, "html": html})
}
