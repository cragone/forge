package main

// The changed files of a pull request, one file's diff at a time. The list and
// the diffs are between the merge base and the head.

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"path"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
)

const (
	maxReviewFiles  = 3000
	maxRepoPathLen  = 4096
	defaultContext  = 3
	maxContextLines = 100000
)

// reviewFile is one changed file. Blob is the file's blob at head, and OldBlob
// at the merge base. Either is "" when the file does not exist there.
type reviewFile struct {
	Path      string `json:"path"`
	OldPath   string `json:"old_path,omitempty"`
	Status    string `json:"status"`
	Additions int    `json:"additions"`
	Deletions int    `json:"deletions"`
	Binary    bool   `json:"binary"`
	Blob      string `json:"blob"`
	OldBlob   string `json:"old_blob"`
	Viewed    bool   `json:"viewed"`
}

// viewedKey is what a viewed mark remembers: the blob the reader saw.
func (f reviewFile) viewedKey() string {
	if f.Blob != "" {
		return f.Blob
	}
	return f.OldBlob
}

type diffLine struct {
	Type      string `json:"t"` // " ", "+" or "-"
	Old       int    `json:"old,omitempty"`
	New       int    `json:"new,omitempty"`
	Text      string `json:"text"`
	NoNewline bool   `json:"no_newline,omitempty"`
}

type diffHunk struct {
	OldStart int        `json:"old_start"`
	OldLines int        `json:"old_lines"`
	NewStart int        `json:"new_start"`
	NewLines int        `json:"new_lines"`
	Header   string     `json:"header"`
	Lines    []diffLine `json:"lines"`
}

// validTreePath reports whether p is a clean path inside a tree. It allows any
// file name git allows, and nothing that git would read as relative.
func validTreePath(p string) bool {
	return p != "" && len(p) <= maxRepoPathLen && !strings.ContainsRune(p, 0) &&
		!strings.HasPrefix(p, "/") && path.Clean(p) == p && p != "." && p != ".." && !strings.HasPrefix(p, "../")
}

var changeNames = map[byte]string{'A': "added", 'M': "modified", 'D': "removed", 'T': "type_changed", 'R': "renamed", 'C': "copied"}

// rawChanges lists the files that differ between two commits, with their blobs
// and line counts. Output is NUL separated, so no file name needs quoting.
func rawChanges(dir, from, to string) ([]reviewFile, error) {
	out, err := gitRun(dir, nil, "diff", "--raw", "--numstat", "-z", "-M", "--no-abbrev", gitDiffFlags, "--no-textconv", from, to, "--")
	if err != nil {
		return nil, err
	}
	fields := strings.Split(string(out), "\x00")
	var files []reviewFile
	index := map[string]int{}
	bad := errors.New("unexpected diff output")
	for i := 0; i < len(fields); i++ {
		f := fields[i]
		switch {
		case f == "":
		case strings.HasPrefix(f, ":"):
			// ":oldmode newmode oldsha newsha status" then one or two paths.
			meta := strings.Fields(f[1:])
			if len(meta) != 5 || i+1 >= len(fields) {
				return nil, bad
			}
			file := reviewFile{Status: changeNames[meta[4][0]]}
			if file.Status == "" {
				return nil, bad
			}
			if meta[2] != zeroSHA {
				file.OldBlob = meta[2]
			}
			if meta[3] != zeroSHA {
				file.Blob = meta[3]
			}
			i++
			file.Path = fields[i]
			if file.Status == "renamed" || file.Status == "copied" {
				if i+1 >= len(fields) {
					return nil, bad
				}
				file.OldPath = file.Path
				i++
				file.Path = fields[i]
			}
			index[file.Path] = len(files)
			files = append(files, file)
		default:
			// "added\tdeleted\tpath", or "added\tdeleted\t" then two paths.
			n := strings.SplitN(f, "\t", 3)
			if len(n) != 3 {
				return nil, bad
			}
			name := n[2]
			if name == "" {
				if i+2 >= len(fields) {
					return nil, bad
				}
				name = fields[i+2]
				i += 2
			}
			at, ok := index[name]
			if !ok {
				return nil, bad
			}
			if n[0] == "-" {
				files[at].Binary = true
			} else {
				files[at].Additions, _ = strconv.Atoi(n[0])
				files[at].Deletions, _ = strconv.Atoi(n[1])
			}
		}
	}
	return files, nil
}

// pullRevs are the commits a pull request's review is between. A merged pull
// request keeps the ones it merged. A missing branch leaves its fields "".
type pullRevs struct {
	Base, Head, MergeBase string
}

func (s *server) revsFor(dir string, pr PullRequest) pullRevs {
	var r pullRevs
	if pr.MergedAt != nil {
		r.Base, r.Head = derefString(pr.MergedBaseSHA), derefString(pr.MergedHeadSHA)
	} else {
		r.Base, _ = branchSHA(dir, pr.BaseRef)
		r.Head, _ = branchSHA(dir, pr.HeadRef)
	}
	if r.Base != "" && r.Head != "" {
		r.MergeBase, _ = mergeBaseOf(dir, r.Base, r.Head)
	}
	return r
}

// isCommit reports whether sha names a commit in the repo.
func isCommit(dir, sha string) bool {
	if !shaRe.MatchString(sha) {
		return false
	}
	kind, err := gitRun(dir, nil, "cat-file", "-t", sha)
	return err == nil && strings.TrimSpace(string(kind)) == "commit"
}

// reviewScope loads the repo, pull request and commits a review request is
// about. The query may pin base (the merge base) and head, so that one page
// view stays consistent while the branch moves.
func (s *server) reviewScope(c *gin.Context) (string, Issue, pullRevs, bool) {
	repo, ok := s.readableRepo(c)
	if !ok {
		return "", Issue{}, pullRevs{}, false
	}
	issue, pr, ok := s.pullFor(c, repo)
	if !ok {
		return "", Issue{}, pullRevs{}, false
	}
	dir := s.repoPath(repo.Name)
	revs := s.revsFor(dir, pr)
	if base, head := c.Query("base"), c.Query("head"); base != "" || head != "" {
		if !isCommit(dir, base) || !isCommit(dir, head) {
			c.JSON(http.StatusBadRequest, gin.H{"error": "base and head must both be commits"})
			return "", Issue{}, pullRevs{}, false
		}
		revs.MergeBase, revs.Head = base, head
	}
	if revs.MergeBase == "" || revs.Head == "" {
		c.JSON(http.StatusConflict, gin.H{"error": errBranchMissing.Error()})
		return "", Issue{}, pullRevs{}, false
	}
	return dir, issue, revs, true
}

// pullFileList returns the changed files, marked with what the caller viewed.
func (s *server) pullFileList(c *gin.Context) {
	dir, issue, revs, ok := s.reviewScope(c)
	if !ok {
		return
	}
	files, err := rawChanges(dir, revs.MergeBase, revs.Head)
	if err != nil {
		slog.Error("list changed files failed", "error", err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not list files"})
		return
	}
	truncated := len(files) > maxReviewFiles
	if truncated {
		files = files[:maxReviewFiles]
	}
	if files == nil {
		files = []reviewFile{}
	}
	if u, ok := s.reader(c); ok {
		var marks []reviewViewed
		if err := s.db.Where("issue_id = ? AND user_id = ?", issue.ID, u.ID).Find(&marks).Error; err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "could not list files"})
			return
		}
		seen := map[string]string{}
		for _, m := range marks {
			seen[m.Path] = m.BlobSHA
		}
		for i := range files {
			files[i].Viewed = seen[files[i].Path] == files[i].viewedKey()
		}
	}
	c.JSON(http.StatusOK, gin.H{
		"base_sha": revs.Base, "head_sha": revs.Head, "merge_base": revs.MergeBase,
		"files": files, "truncated": truncated,
	})
}

// reader is the signed-in user of a read request, if any.
func (s *server) reader(c *gin.Context) (User, bool) {
	if u, ok := c.Get("user"); ok {
		return u.(User), true
	}
	return s.viewer(c.Request)
}

// findReviewFile returns the changed file with this path.
func findReviewFile(dir string, revs pullRevs, p string) (reviewFile, bool, error) {
	files, err := rawChanges(dir, revs.MergeBase, revs.Head)
	if err != nil {
		return reviewFile{}, false, err
	}
	for _, f := range files {
		if f.Path == p {
			return f, true, nil
		}
	}
	return reviewFile{}, false, nil
}

// pullFileDiff returns one changed file as hunks of numbered lines.
//
// Query: path (required); context=N lines around each change (default 3);
// w=1 ignores whitespace changes; base and head pin the commits.
func (s *server) pullFileDiff(c *gin.Context) {
	dir, _, revs, ok := s.reviewScope(c)
	if !ok {
		return
	}
	p := c.Query("path")
	if !validTreePath(p) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid path"})
		return
	}
	context := defaultContext
	if raw := c.Query("context"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 0 || n > maxContextLines {
			c.JSON(http.StatusBadRequest, gin.H{"error": fmt.Sprintf("context must be 0 to %d", maxContextLines)})
			return
		}
		context = n
	}
	// Only a path git listed as changed is diffed.
	file, found, err := findReviewFile(dir, revs, p)
	if err != nil {
		slog.Error("list changed files failed", "error", err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not build diff"})
		return
	}
	if !found {
		c.JSON(http.StatusNotFound, gin.H{"error": "file is not changed by this pull request"})
		return
	}
	out := gin.H{"path": file.Path, "old_path": file.OldPath, "binary": file.Binary, "too_large": false, "hunks": []diffHunk{}}
	if file.Binary {
		c.JSON(http.StatusOK, out)
		return
	}
	args := []string{"--literal-pathspecs", "diff", "--no-color", gitDiffFlags, "--no-textconv", "-M", "-U" + strconv.Itoa(context)}
	if c.Query("w") == "1" {
		args = append(args, "-w")
	}
	args = append(args, revs.MergeBase, revs.Head, "--", file.Path)
	if file.OldPath != "" {
		args = append(args, file.OldPath)
	}
	patch, tooLarge, err := gitLimited(dir, maxDiffBytes, args...)
	if err != nil {
		slog.Error("file diff failed", "error", err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not build diff"})
		return
	}
	if tooLarge {
		out["too_large"] = true
	} else {
		out["hunks"] = parsePatch(string(patch))
	}
	c.JSON(http.StatusOK, out)
}

// parsePatch reads the hunks of a single file's patch and numbers each line.
func parsePatch(patch string) []diffHunk {
	hunks := []diffHunk{}
	var old, new, oldLeft, newLeft int
	for _, line := range strings.Split(patch, "\n") {
		if h, ok := parseHunkHeader(line); ok && oldLeft == 0 && newLeft == 0 {
			hunks = append(hunks, diffHunk{OldStart: h.oldStart, OldLines: h.oldLines, NewStart: h.newStart, NewLines: h.newLines, Header: line, Lines: []diffLine{}})
			old, new, oldLeft, newLeft = h.oldStart, h.newStart, h.oldLines, h.newLines
			continue
		}
		if len(hunks) == 0 || line == "" {
			continue
		}
		h := &hunks[len(hunks)-1]
		switch line[0] {
		case '\\': // "\ No newline at end of file" belongs to the line above.
			if n := len(h.Lines); n > 0 {
				h.Lines[n-1].NoNewline = true
			}
		case ' ':
			h.Lines = append(h.Lines, diffLine{Type: " ", Old: old, New: new, Text: line[1:]})
			old, new, oldLeft, newLeft = old+1, new+1, oldLeft-1, newLeft-1
		case '-':
			h.Lines = append(h.Lines, diffLine{Type: "-", Old: old, Text: line[1:]})
			old, oldLeft = old+1, oldLeft-1
		case '+':
			h.Lines = append(h.Lines, diffLine{Type: "+", New: new, Text: line[1:]})
			new, newLeft = new+1, newLeft-1
		}
	}
	return hunks
}
