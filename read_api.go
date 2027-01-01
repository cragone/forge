package main

import (
	"bufio"
	"context"
	"io"
	"net/http"
	"os/exec"
	"regexp"
	"strings"

	"github.com/gin-gonic/gin"
)

// maxDiffBytes bounds the patch returned for one commit.
const maxDiffBytes = 1 << 20 // 1 MiB

// shaRe accepts a full or abbreviated hex object name. Refs are not accepted
// here, so the value can never be read as a git option.
var shaRe = regexp.MustCompile(`^[0-9a-f]{4,64}$`)

// gitLimited runs git against a bare repo and returns at most limit+1 bytes of
// stdout. The caller treats more than limit bytes as too large.
func gitLimited(dir string, limit int64, args ...string) ([]byte, bool, error) {
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, false, err
	}
	if err := cmd.Start(); err != nil {
		return nil, false, err
	}
	data, readErr := io.ReadAll(io.LimitReader(stdout, limit+1))
	if int64(len(data)) > limit {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return nil, true, nil
	}
	if err := cmd.Wait(); err != nil {
		return nil, false, err
	}
	if readErr != nil {
		return nil, false, readErr
	}
	return data, false, nil
}

// refList lists refs under one namespace (refs/heads or refs/tags).
func (s *server) refList(c *gin.Context, namespace string) {
	dir, ok := s.repoDir(c)
	if !ok {
		return
	}
	out, err := gitIn(dir, "for-each-ref", "--format=%(refname:lstrip=2)\t%(objectname)\t%(*objectname)\t%(creatordate:unix)", namespace)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not list refs"})
		return
	}
	type refEntry struct {
		Name string `json:"name"`
		// Commit is the commit the ref points to. For annotated tags it is
		// the peeled commit, not the tag object.
		Commit string `json:"commit"`
		Time   int64  `json:"time"`
	}
	list := []refEntry{}
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		f := strings.SplitN(line, "\t", 4)
		if len(f) != 4 || f[0] == "" {
			continue
		}
		commit := f[1]
		if f[2] != "" {
			commit = f[2]
		}
		list = append(list, refEntry{Name: f[0], Commit: commit, Time: atoi64(f[3])})
	}
	c.JSON(http.StatusOK, list)
}

func atoi64(s string) int64 {
	var n int64
	for _, ch := range s {
		if ch < '0' || ch > '9' {
			break
		}
		n = n*10 + int64(ch-'0')
	}
	return n
}

func (s *server) branches(c *gin.Context) { s.refList(c, "refs/heads") }

func (s *server) tags(c *gin.Context) { s.refList(c, "refs/tags") }

// commitDetail returns one commit's metadata and its patch against the first
// parent (or the empty tree for a root commit).
func (s *server) commitDetail(c *gin.Context) {
	dir, ok := s.repoDir(c)
	if !ok {
		return
	}
	sha := c.Param("sha")
	if !shaRe.MatchString(sha) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid commit"})
		return
	}
	kind, err := gitIn(dir, "cat-file", "-t", sha)
	if err != nil || strings.TrimSpace(string(kind)) != "commit" {
		c.JSON(http.StatusNotFound, gin.H{"error": "commit not found"})
		return
	}
	meta, err := gitIn(dir, "show", "-s", "--format=%H%x1f%P%x1f%an%x1f%at%x1f%s%x1f%b", sha, "--")
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "commit not found"})
		return
	}
	f := strings.SplitN(strings.TrimRight(string(meta), "\n"), "\x1f", 6)
	if len(f) != 6 {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not read commit"})
		return
	}
	parents := []string{}
	if f[1] != "" {
		parents = strings.Fields(f[1])
	}
	// --first-parent makes a merge diff against its first parent. --root
	// lets a root commit show its files. External diff and textconv are off
	// so repo config cannot run programs.
	diff, tooBig, err := gitLimited(dir, maxDiffBytes,
		"diff-tree", "-p", "--root", "--first-parent", "--no-color", "--no-ext-diff", "--no-textconv", sha, "--")
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not read diff"})
		return
	}
	if tooBig {
		c.JSON(http.StatusRequestEntityTooLarge, gin.H{"error": "diff too large to display"})
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"hash":    f[0],
		"parents": parents,
		"author":  f[2],
		"time":    atoi64(f[3]),
		"subject": f[4],
		"body":    strings.TrimRight(f[5], "\n"),
		"diff":    string(diff),
	})
}

// maxRawBytes caps the file returned by the raw endpoint. Images get the
// larger maxImageBytes, which stays within what the CLI reads from a response.
const (
	maxRawBytes   = 1 << 20 // 1 MiB
	maxImageBytes = 8 << 20 // 8 MiB
)

// imageTypes are the content types raw serves as themselves. None of them can
// run script. SVG can, so it is not here and stays plain text.
var imageTypes = map[string]bool{
	"image/png": true, "image/jpeg": true, "image/gif": true,
	"image/webp": true, "image/bmp": true, "image/x-icon": true,
}

// raw returns a file's bytes. An image in imageTypes, judged by its content and
// not its name, is served with that type. Everything else is text/plain. Both
// carry nosniff, so a browser never renders repo content as HTML. Files over
// the size cap get 413.
func (s *server) raw(c *gin.Context) {
	dir, ok := s.repoDir(c)
	if !ok {
		return
	}
	r, ok := ref(c)
	if !ok {
		return
	}
	p, ok := cleanPath(c)
	if !ok || p == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "path is required"})
		return
	}
	spec := r + ":" + p
	kind, err := gitIn(dir, "cat-file", "-t", spec)
	if err != nil || strings.TrimSpace(string(kind)) != "blob" {
		c.JSON(http.StatusNotFound, gin.H{"error": "file not found"})
		return
	}
	tooLarge := gin.H{"error": "file too large to display"}
	out, err := gitIn(dir, "cat-file", "-s", spec)
	size := atoi64(strings.TrimSpace(string(out)))
	if err != nil || size > maxImageBytes {
		c.JSON(http.StatusRequestEntityTooLarge, tooLarge)
		return
	}
	ctx, cancel := context.WithCancel(c.Request.Context())
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", "-C", dir, "cat-file", "blob", spec)
	stdout, err := cmd.StdoutPipe()
	if err != nil || cmd.Start() != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not read file"})
		return
	}
	body := bufio.NewReader(stdout)
	head, _ := body.Peek(512) // DetectContentType reads no more than this
	contentType := http.DetectContentType(head)
	if !imageTypes[contentType] {
		if size > maxRawBytes {
			cancel()
			_ = cmd.Wait()
			c.JSON(http.StatusRequestEntityTooLarge, tooLarge)
			return
		}
		contentType = "text/plain; charset=utf-8"
	}
	c.Header("Content-Type", contentType)
	c.Header("X-Content-Type-Options", "nosniff")
	c.Status(http.StatusOK)
	_, _ = io.Copy(c.Writer, body)
	_ = cmd.Wait()
}
