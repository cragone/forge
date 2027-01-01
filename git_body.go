package main

import (
	"errors"
	"io"
	"log/slog"
	"net/http"
	"os"

	"github.com/gin-gonic/gin"
)

// bufferGitBody gives a body of unknown length a Content-Length. Git sends a
// request larger than http.postBuffer chunked, and net/http/cgi refuses those,
// so the body is spooled to a temporary file first. limitGitBody must run
// before this, so the file cannot grow past the cap.
func bufferGitBody() gin.HandlerFunc {
	return func(c *gin.Context) {
		if c.Request.ContentLength >= 0 {
			c.Next()
			return
		}
		f, err := os.CreateTemp("", "forge-git-body-*")
		if err != nil {
			slog.Error("create git body file", "error", err)
			c.AbortWithStatusJSON(http.StatusInternalServerError, gin.H{"error": "could not buffer the request"})
			return
		}
		defer os.Remove(f.Name())
		defer f.Close()
		n, err := io.Copy(f, c.Request.Body)
		if err == nil {
			_, err = f.Seek(0, io.SeekStart)
		}
		if err != nil {
			var tooBig *http.MaxBytesError
			if errors.As(err, &tooBig) {
				c.AbortWithStatusJSON(http.StatusRequestEntityTooLarge, gin.H{"error": "request body too large"})
				return
			}
			slog.Warn("buffer git body", "error", err)
			c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{"error": "could not read the request"})
			return
		}
		c.Request.Body = f
		c.Request.ContentLength = n
		c.Request.TransferEncoding = nil
		c.Next()
	}
}
