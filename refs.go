package main

// Ref updates become events. Every accepted push (the post-receive hook) and
// every ref move forge makes itself (a pull request merge) goes through
// recordRefUpdates. Git work runs first, outside any transaction, with fixed
// argument lists. The database rows are written in one transaction.

import (
	"errors"
	"fmt"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"gorm.io/gorm"
)

const (
	zeroSHA        = "0000000000000000000000000000000000000000"
	emptyTreeSHA   = "4b825dc642cb6eb9a060e54bf8d69288fbee4904"
	maxEventFiles  = 1000
	maxEventCommit = 50
	maxMergeCheck  = 200
	gitDiffFlags   = "--no-ext-diff"
)

var sha40Re = regexp.MustCompile(`^[0-9a-f]{40}$`)

// refUpdate is one ref moved from Old to New. Zero SHAs mean created or deleted.
type refUpdate struct {
	Ref string
	Old string
	New string
}

// fileChange is one changed path (schema common.fileChange).
type fileChange struct {
	Status  string `json:"status"`
	Path    string `json:"path"`
	OldPath string `json:"old_path,omitempty"`
}

// commitInfo is one commit in a push (schema common.commit).
type commitInfo struct {
	SHA        string    `json:"sha"`
	AuthorName string    `json:"author_name"`
	AuthorTime time.Time `json:"author_time"`
	Subject    string    `json:"subject"`
}

type pushData struct {
	Ref            string       `json:"ref"`
	Before         string       `json:"before"`
	After          string       `json:"after"`
	Created        bool         `json:"created"`
	Deleted        bool         `json:"deleted"`
	Forced         bool         `json:"forced"`
	CommitCount    int          `json:"commit_count"`
	Commits        []commitInfo `json:"commits"`
	CommitsTrunc   bool         `json:"commits_truncated"`
	Files          []fileChange `json:"files"`
	FilesTruncated bool         `json:"files_truncated"`
	Directories    []string     `json:"directories"`
	CompareURL     string       `json:"compare_url"`
}

type refChangeData struct {
	Ref  string `json:"ref"`
	Name string `json:"name"`
	SHA  string `json:"sha"`
}

type branchMergedData struct {
	Branch         string       `json:"branch"`
	BranchTip      string       `json:"branch_tip"`
	Into           string       `json:"into"`
	IntoBefore     string       `json:"into_before"`
	IntoAfter      string       `json:"into_after"`
	MergeType      string       `json:"merge_type"`
	Files          []fileChange `json:"files"`
	FilesTruncated bool         `json:"files_truncated"`
	Directories    []string     `json:"directories"`
}

// defaultBranch is the short name HEAD points to, or "" when unknown.
func defaultBranch(dir string) string {
	out, err := gitRun(dir, nil, "symbolic-ref", "--short", "HEAD")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// mergeBaseOf returns the merge base of a and b, or false when there is none.
func mergeBaseOf(dir, a, b string) (string, bool) {
	out, err := gitRun(dir, nil, "merge-base", a, b)
	if err != nil {
		return "", false
	}
	return strings.TrimSpace(string(out)), true
}

// changedFiles returns every changed path for a diff with the given arguments
// (for example "before", "after"). It is not capped; callers cap it.
func changedFiles(dir string, rev ...string) ([]fileChange, error) {
	args := append([]string{"diff", "--name-status", "-M", gitDiffFlags, "--no-textconv"}, rev...)
	out, err := gitRun(dir, nil, args...)
	if err != nil {
		return nil, err
	}
	var files []fileChange
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if line == "" {
			continue
		}
		f := strings.Split(line, "\t")
		switch {
		case len(f) == 2 && strings.HasPrefix(f[0], "A"):
			files = append(files, fileChange{Status: "added", Path: f[1]})
		case len(f) == 2 && strings.HasPrefix(f[0], "M"):
			files = append(files, fileChange{Status: "modified", Path: f[1]})
		case len(f) == 2 && strings.HasPrefix(f[0], "D"):
			files = append(files, fileChange{Status: "removed", Path: f[1]})
		case len(f) == 2 && strings.HasPrefix(f[0], "T"):
			files = append(files, fileChange{Status: "type_changed", Path: f[1]})
		case len(f) == 3 && strings.HasPrefix(f[0], "R"):
			files = append(files, fileChange{Status: "renamed", Path: f[2], OldPath: f[1]})
		case len(f) == 3 && strings.HasPrefix(f[0], "C"):
			files = append(files, fileChange{Status: "copied", Path: f[2], OldPath: f[1]})
		default:
			return nil, fmt.Errorf("unexpected diff line %q", line)
		}
	}
	return files, nil
}

// capFiles returns at most maxEventFiles files and whether it cut the list.
func capFiles(files []fileChange) ([]fileChange, bool) {
	if files == nil {
		files = []fileChange{}
	}
	if len(files) > maxEventFiles {
		return files[:maxEventFiles], true
	}
	return files, false
}

// directoriesOf lists every directory that holds a changed path, with parents,
// and the root as ".". It is computed from the full list, so it is complete.
func directoriesOf(files []fileChange) []string {
	dirs := []string{}
	if len(files) == 0 {
		return dirs
	}
	set := map[string]bool{".": true}
	add := func(p string) {
		for d := path.Dir(p); d != "." && d != "/" && !set[d]; d = path.Dir(d) {
			set[d] = true
		}
	}
	for _, f := range files {
		add(f.Path)
		if f.OldPath != "" {
			add(f.OldPath)
		}
	}
	for d := range set {
		dirs = append(dirs, d)
	}
	sort.Strings(dirs)
	return dirs
}

// commitsIn lists commits in a range, newest first, capped at maxEventCommit.
func commitsIn(dir, rng string) (commits []commitInfo, count int, truncated bool, err error) {
	out, err := gitRun(dir, nil, "rev-list", "--count", rng)
	if err != nil {
		return nil, 0, false, err
	}
	count, err = strconv.Atoi(strings.TrimSpace(string(out)))
	if err != nil {
		return nil, 0, false, err
	}
	out, err = gitRun(dir, nil, "log", "-n", strconv.Itoa(maxEventCommit), "--format=%H%x1f%an%x1f%aI%x1f%s", rng)
	if err != nil {
		return nil, 0, false, err
	}
	commits = []commitInfo{}
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if line == "" {
			continue
		}
		f := strings.SplitN(line, "\x1f", 4)
		if len(f) != 4 {
			return nil, 0, false, errors.New("unexpected log line")
		}
		at, err := time.Parse(time.RFC3339, f[2])
		if err != nil {
			return nil, 0, false, err
		}
		commits = append(commits, commitInfo{SHA: f[0], AuthorName: f[1], AuthorTime: at, Subject: truncateRunes(f[3], 500)})
	}
	return commits, count, count > maxEventCommit, nil
}

// preparedUpdate is one ref update with its git data, ready for the database.
type preparedUpdate struct {
	kind   string // "heads" or "tags"
	name   string
	update refUpdate
	events []pendingEvent // push, ref-change and branch.merged events
	files  []fileChange   // full list, for directories and branch.merged
}

// prepareUpdate runs the git side of one ref update.
func (s *server) prepareUpdate(repo Repo, dir, def, actor string, u refUpdate) (*preparedUpdate, error) {
	kind, name := "", ""
	switch {
	case strings.HasPrefix(u.Ref, "refs/heads/"):
		kind, name = "heads", strings.TrimPrefix(u.Ref, "refs/heads/")
	case strings.HasPrefix(u.Ref, "refs/tags/"):
		kind, name = "tags", strings.TrimPrefix(u.Ref, "refs/tags/")
	default:
		return nil, fmt.Errorf("unsupported ref %q", u.Ref)
	}
	if !refRe.MatchString(name) || !sha40Re.MatchString(u.New) && u.New != zeroSHA || !sha40Re.MatchString(u.Old) && u.Old != zeroSHA {
		return nil, fmt.Errorf("invalid ref update for %q", u.Ref)
	}
	created := u.Old == zeroSHA
	deleted := u.New == zeroSHA
	if created && deleted {
		return nil, errors.New("ref update with no old or new tip")
	}
	p := &preparedUpdate{kind: kind, name: name, update: u}
	pd := pushData{Ref: u.Ref, Before: u.Old, After: u.New, Created: created, Deleted: deleted,
		Commits: []commitInfo{}, Files: []fileChange{}, Directories: []string{}}
	compareBase, compareHead := u.Old, u.New
	switch {
	case deleted:
		compareHead = u.Old
	case created:
		mb := ""
		if def != "" && kind == "heads" && name != def {
			if m, ok := mergeBaseOf(dir, def, u.New); ok {
				mb = m
			}
		}
		compareBase = emptyTreeSHA
		if mb != "" {
			compareBase = mb
		}
		files, err := changedFiles(dir, compareBase, u.New)
		if err != nil {
			return nil, err
		}
		p.files = files
		rng := u.New // no merge base: every commit reachable from the new tip
		if mb != "" {
			rng = mb + ".." + u.New
		}
		commits, count, trunc, err := commitsIn(dir, rng)
		if err != nil {
			return nil, err
		}
		pd.Commits, pd.CommitCount, pd.CommitsTrunc = commits, count, trunc
	default:
		files, err := changedFiles(dir, u.Old, u.New)
		if err != nil {
			return nil, err
		}
		p.files = files
		commits, count, trunc, err := commitsIn(dir, u.Old+".."+u.New)
		if err != nil {
			return nil, err
		}
		pd.Commits, pd.CommitCount, pd.CommitsTrunc = commits, count, trunc
		ok, err := isAncestor(dir, u.Old, u.New)
		if err != nil {
			return nil, err
		}
		pd.Forced = !ok
	}
	if !deleted {
		capped, trunc := capFiles(p.files)
		pd.Files, pd.FilesTruncated = capped, trunc
	}
	pd.Directories = directoriesOf(p.files)
	if deleted {
		pd.Directories = []string{}
	}
	pd.CompareURL = s.compareURL(repo.Name, compareBase, compareHead)
	p.events = append(p.events, pendingEvent{Type: "push", Text: pushText(actor, kind, name, pd), Data: pd,
		Branch: branchOf(kind, name), Paths: pathsOf(p.files)})

	refType := map[string]string{"heads": "branch", "tags": "tag"}[kind]
	switch {
	case created:
		p.events = append(p.events, pendingEvent{Type: refType + ".created", Text: fmt.Sprintf("%s created %s %s", actor, refType, name),
			Data: refChangeData{Ref: u.Ref, Name: name, SHA: u.New}, Branch: branchOf(kind, name)})
	case deleted:
		p.events = append(p.events, pendingEvent{Type: refType + ".deleted", Text: fmt.Sprintf("%s deleted %s %s", actor, refType, name),
			Data: refChangeData{Ref: u.Ref, Name: name, SHA: u.Old}, Branch: branchOf(kind, name)})
	}
	if kind == "heads" && !created && !deleted && u.Old != u.New {
		merged, err := s.mergedBranches(dir, name, actor, u, p.files)
		if err != nil {
			return nil, err
		}
		p.events = append(p.events, merged...)
	}
	return p, nil
}

// branchOf is the branch name for filters: set for branches, empty for tags.
func branchOf(kind, name string) string {
	if kind == "heads" {
		return name
	}
	return ""
}

// pathsOf lists every changed path, including the old side of renames.
func pathsOf(files []fileChange) []string {
	out := []string{}
	for _, f := range files {
		out = append(out, f.Path)
		if f.OldPath != "" {
			out = append(out, f.OldPath)
		}
	}
	return out
}

func pushText(actor, kind, name string, pd pushData) string {
	noun := map[string]string{"heads": "branch", "tags": "tag"}[kind]
	switch {
	case pd.Deleted:
		return fmt.Sprintf("%s deleted %s %s", actor, noun, name)
	case pd.Created:
		return fmt.Sprintf("%s created %s %s", actor, noun, name)
	}
	return fmt.Sprintf("%s pushed %d commit(s) to %s", actor, pd.CommitCount, name)
}

// mergedBranches finds the branches whose tips this update brought into branch
// into: a tip that is an ancestor of the new tip but was not one of the old.
func (s *server) mergedBranches(dir, into, actor string, u refUpdate, files []fileChange) ([]pendingEvent, error) {
	out, err := gitRun(dir, nil, "for-each-ref", "--format=%(refname:strip=2)%00%(objectname)", "refs/heads/")
	if err != nil {
		return nil, err
	}
	var evs []pendingEvent
	checked := 0
	capped, trunc := capFiles(files)
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		f := strings.SplitN(line, "\x00", 2)
		if len(f) != 2 || f[0] == into {
			continue
		}
		if checked == maxMergeCheck {
			break
		}
		checked++
		tip := f[1]
		inNew, err := isAncestor(dir, tip, u.New)
		if err != nil {
			return nil, err
		}
		if !inNew {
			continue
		}
		wasOld, err := isAncestor(dir, tip, u.Old)
		if err != nil {
			return nil, err
		}
		if wasOld {
			continue
		}
		mt := "merge_commit"
		if tip == u.New {
			mt = "fast_forward"
		}
		evs = append(evs, pendingEvent{
			Type: "branch.merged", Branch: into, Paths: pathsOf(files),
			Text: fmt.Sprintf("%s merged %s into %s", actor, f[0], into),
			Data: branchMergedData{Branch: f[0], BranchTip: tip, Into: into, IntoBefore: u.Old, IntoAfter: u.New,
				MergeType: mt, Files: capped, FilesTruncated: trunc, Directories: directoriesOf(files)},
		})
	}
	return evs, nil
}

// recordRefUpdates writes the events for accepted ref updates of one repo.
// dir is the bare repository. Failures leave no partial events behind.
func (s *server) recordRefUpdates(repo Repo, dir, actor string, updates []refUpdate) error {
	def := defaultBranch(dir)
	prepared := make([]*preparedUpdate, 0, len(updates))
	for _, u := range updates {
		p, err := s.prepareUpdate(repo, dir, def, actor, u)
		if err != nil {
			return err
		}
		prepared = append(prepared, p)
	}
	if len(prepared) == 0 {
		return nil
	}
	return s.db.Transaction(func(tx *gorm.DB) error {
		for _, p := range prepared {
			if err := s.writeEvents(tx, repo, dir, actor, p.events); err != nil {
				return err
			}
			if p.kind == "heads" && p.update.Old != zeroSHA && p.update.New != zeroSHA && p.update.Old != p.update.New {
				evs, err := s.pullUpdatedEvents(tx, repo, dir, p.name, p.update.Old)
				if err != nil {
					return err
				}
				if err := s.writeEvents(tx, repo, dir, actor, evs); err != nil {
					return err
				}
			}
		}
		return nil
	})
}
