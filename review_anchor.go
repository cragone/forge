package main

// A line thread is pinned to lines of a file at one commit. These functions
// carry those lines to a later commit, so a thread follows its code.

import (
	"regexp"
	"strconv"
	"strings"
)

// hunkRange is one hunk header: oldLines lines from oldStart became newLines
// lines from newStart.
type hunkRange struct {
	oldStart, oldLines, newStart, newLines int
}

var hunkRe = regexp.MustCompile(`^@@ -(\d+)(?:,(\d+))? \+(\d+)(?:,(\d+))? @@`)

// parseHunkHeader reads "@@ -a,b +c,d @@". A missing count means 1.
func parseHunkHeader(line string) (hunkRange, bool) {
	m := hunkRe.FindStringSubmatch(line)
	if m == nil {
		return hunkRange{}, false
	}
	num := func(s string) int {
		if s == "" {
			return 1
		}
		n, _ := strconv.Atoi(s)
		return n
	}
	return hunkRange{num(m[1]), num(m[2]), num(m[3]), num(m[4])}, true
}

// mapLines carries lines start..end across a diff with no context. It reports
// false when any of them was changed or removed, or something was inserted
// between them.
func mapLines(hunks []hunkRange, start, end int) (int, int, bool) {
	offset := 0
	for _, h := range hunks {
		if h.oldLines == 0 {
			// An insertion after old line oldStart.
			switch {
			case h.oldStart < start:
				offset += h.newLines
			case h.oldStart < end:
				return 0, 0, false
			}
			continue
		}
		last := h.oldStart + h.oldLines - 1
		switch {
		case last < start:
			offset += h.newLines - h.oldLines
		case h.oldStart <= end:
			return 0, 0, false
		}
	}
	return start + offset, end + offset, true
}

// anchorMapper resolves threads against the commits of one pull request. It
// remembers what it asked git, so many threads on a file cost one diff.
type anchorMapper struct {
	dir     string
	renames map[string]map[string]string // "from to" -> old path -> new path
	hunks   map[string][]hunkRange       // "blob blob" -> hunks
	blobs   map[string]string            // "commit:path" -> blob, "" if none
}

func newAnchorMapper(dir string) *anchorMapper {
	return &anchorMapper{dir: dir, renames: map[string]map[string]string{}, hunks: map[string][]hunkRange{}, blobs: map[string]string{}}
}

// blobAt returns the blob at commit:path, or false if there is none.
func blobAt(dir, commit, path string) (string, bool) {
	out, err := gitRun(dir, nil, "rev-parse", "--verify", "-q", "--end-of-options", commit+":"+path)
	if err != nil {
		return "", false
	}
	sha := strings.TrimSpace(string(out))
	kind, err := gitRun(dir, nil, "cat-file", "-t", sha)
	if err != nil || strings.TrimSpace(string(kind)) != "blob" {
		return "", false
	}
	return sha, true
}

func (m *anchorMapper) blob(commit, path string) (string, bool) {
	key := commit + ":" + path
	sha, seen := m.blobs[key]
	if !seen {
		sha, _ = blobAt(m.dir, commit, path)
		m.blobs[key] = sha
	}
	return sha, sha != ""
}

// locate finds lines start..end of path at commit from in commit to. It returns
// false when the thread is outdated: the lines changed, the file is gone, or a
// commit was pruned.
func (m *anchorMapper) locate(from, to, path string, start, end int) (string, int, int, bool) {
	if from == "" || to == "" {
		return "", 0, 0, false
	}
	oldBlob, ok := m.blob(from, path)
	if !ok {
		return "", 0, 0, false
	}
	newPath := path
	newBlob, ok := m.blob(to, path)
	if !ok {
		if newPath, ok = m.renamedTo(from, to, path); !ok {
			return "", 0, 0, false
		}
		if newBlob, ok = m.blob(to, newPath); !ok {
			return "", 0, 0, false
		}
	}
	if oldBlob == newBlob {
		return newPath, start, end, true
	}
	key := oldBlob + " " + newBlob
	hunks, seen := m.hunks[key]
	if !seen {
		out, tooLarge, err := gitLimited(m.dir, maxDiffBytes, "diff", "--no-color", gitDiffFlags, "--no-textconv", "-U0", oldBlob, newBlob)
		if err != nil || tooLarge {
			return "", 0, 0, false
		}
		hunks = []hunkRange{}
		for _, line := range strings.Split(string(out), "\n") {
			if h, ok := parseHunkHeader(line); ok {
				hunks = append(hunks, h)
			}
		}
		m.hunks[key] = hunks
	}
	s, e, ok := mapLines(hunks, start, end)
	if !ok {
		return "", 0, 0, false
	}
	return newPath, s, e, true
}

func (m *anchorMapper) renamedTo(from, to, path string) (string, bool) {
	key := from + " " + to
	names, seen := m.renames[key]
	if !seen {
		names = map[string]string{}
		files, err := rawChanges(m.dir, from, to)
		if err == nil {
			for _, f := range files {
				if f.Status == "renamed" {
					names[f.OldPath] = f.Path
				}
			}
		}
		m.renames[key] = names
	}
	p, ok := names[path]
	return p, ok
}
