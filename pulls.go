package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

// Pull requests are native to forge. Each one is also a row in issues, so it
// shares the repo's number space, its comments and its author. Its state is the
// issue's state, and merged_at marks a merge. A pull request has no kanban card.
//
// Git work runs in the bare repo with fixed argument lists. Branch names are
// checked before they reach git, and no shell is involved.

const (
	// mergeStrategyDefault is used when a merge request names no strategy.
	mergeStrategyDefault = "merge"
)

var (
	errNothingToMerge    = errors.New("nothing to merge: the head branch is already in the base branch")
	errCannotFastForward = errors.New("cannot fast-forward: the base branch has commits the head does not")
	errMergeConflicts    = errors.New("merge conflicts: resolve them on the head branch first")
	errDuplicatePull     = errors.New("an open pull request already merges this head into this base")
	errBranchMissing     = errors.New("branch does not exist")
	errNotMergeable      = errors.New("pull request is not open")
	mergeStrategyChoices = map[string]bool{"merge": true, "squash": true, "ff-only": true}
)

// PullRequest holds what a pull request adds to its issue row.
type PullRequest struct {
	IssueID       uint       `gorm:"primaryKey"`
	RepoID        uint       `gorm:"not null"`
	HeadRef       string     `gorm:"column:head_ref;not null"`
	BaseRef       string     `gorm:"column:base_ref;not null"`
	MergedAt      *time.Time `gorm:"column:merged_at"`
	MergedByID    *uint      `gorm:"column:merged_by_id"`
	MergeStrategy *string    `gorm:"column:merge_strategy"`
	MergeCommit   *string    `gorm:"column:merge_commit"`
	MergedBaseSHA *string    `gorm:"column:merged_base_sha"`
	MergedHeadSHA *string    `gorm:"column:merged_head_sha"`
}

// pullJSON is the API shape of a pull request. Names, never IDs, leave the server.
// head_sha and base_sha are the branch tips now, or, once merged, the tips that
// were merged. They are "" when the branch is gone.
type pullJSON struct {
	Number        uint       `json:"number"`
	Title         string     `json:"title"`
	Body          string     `json:"body"`
	State         string     `json:"state"`
	Author        string     `json:"author"`
	Head          string     `json:"head"`
	Base          string     `json:"base"`
	HeadSHA       string     `json:"head_sha"`
	BaseSHA       string     `json:"base_sha"`
	MergeStrategy *string    `json:"merge_strategy"`
	MergeCommit   *string    `json:"merge_commit"`
	MergedBy      *string    `json:"merged_by"`
	CreatedAt     time.Time  `json:"created_at"`
	UpdatedAt     time.Time  `json:"updated_at"`
	ClosedAt      *time.Time `json:"closed_at"`
	MergedAt      *time.Time `json:"merged_at"`
	// CanMerge is set by getPull when the pull request is open and the caller
	// has push access.
	CanMerge bool `json:"can_merge,omitempty"`
}

// validBranch reports whether name is a branch name git accepts. Only the
// name is checked. It is never passed through a shell.
func validBranch(name string) bool {
	if !refRe.MatchString(name) {
		return false
	}
	return exec.Command("git", "check-ref-format", "refs/heads/"+name).Run() == nil
}

// gitRun runs git in dir with a fixed argument list and optional extra
// environment, and returns stdout. Errors carry git's stderr for the log only.
func gitRun(dir string, env []string, args ...string) ([]byte, error) {
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), env...)
	var out, errOut bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errOut
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("git %s: %w: %s", args[0], err, strings.TrimSpace(errOut.String()))
	}
	return out.Bytes(), nil
}

// branchSHA returns the commit a branch points to, or false if it does not exist.
func branchSHA(dir, branch string) (string, bool) {
	out, err := gitRun(dir, nil, "rev-parse", "--verify", "-q", "refs/heads/"+branch)
	if err != nil {
		return "", false
	}
	return strings.TrimSpace(string(out)), true
}

// isAncestor reports whether commit a is an ancestor of commit b (or equal).
// Exit code 1 from git means no; any other failure is an error.
func isAncestor(dir, a, b string) (bool, error) {
	err := exec.Command("git", "-C", dir, "merge-base", "--is-ancestor", a, b).Run()
	if err == nil {
		return true, nil
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) && ee.ExitCode() == 1 {
		return false, nil
	}
	return false, err
}

// identityEnv names the commit author after the forge user. The address is a
// placeholder under forge's own domain, not anyone's real address.
func identityEnv(actor string) []string {
	return []string{
		"GIT_AUTHOR_NAME=" + actor,
		"GIT_AUTHOR_EMAIL=" + actor + "@users.forge.invalid",
		"GIT_COMMITTER_NAME=forge",
		"GIT_COMMITTER_EMAIL=forge@forge.invalid",
	}
}

// mergeCommit builds the commit a merge creates, without touching any ref. It
// returns the new tip for base. merge makes a merge commit with both parents,
// squash makes a single-parent commit, and ff-only returns head itself.
func mergeCommit(dir, strategy, base, head, msg, actor string) (string, error) {
	inBase, err := isAncestor(dir, head, base)
	if err != nil {
		return "", err
	}
	if inBase {
		return "", errNothingToMerge
	}
	if strategy == "ff-only" {
		ff, err := isAncestor(dir, base, head)
		if err != nil {
			return "", err
		}
		if !ff {
			return "", errCannotFastForward
		}
		return head, nil
	}
	cmd := exec.Command("git", "-C", dir, "merge-tree", "--write-tree", base, head)
	out, err := cmd.Output()
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) && ee.ExitCode() == 1 {
			return "", errMergeConflicts
		}
		return "", err
	}
	tree := strings.TrimSpace(strings.SplitN(string(out), "\n", 2)[0])
	args := []string{"commit-tree", tree, "-p", base}
	if strategy == "merge" {
		args = append(args, "-p", head)
	}
	args = append(args, "-m", msg)
	out, err = gitRun(dir, identityEnv(actor), args...)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

// nextIssueNumber returns the next free number in the repo. The caller holds
// the repo row lock (see createIssue and createPull).
func nextIssueNumber(tx *gorm.DB, repoID uint) (uint, error) {
	var next uint
	err := tx.Raw("SELECT COALESCE(MAX(number), 0) + 1 FROM issues WHERE repo_id = ?", repoID).Scan(&next).Error
	return next, err
}

// pullViews builds the API shape for pull requests of one repo, with a fixed
// number of queries. issues and prs must be in the same order.
func (s *server) pullViews(repo Repo, issues []Issue, prs []PullRequest) ([]pullJSON, error) {
	if len(issues) == 0 {
		return []pullJSON{}, nil
	}
	views, err := s.issueViews(issues)
	if err != nil {
		return nil, err
	}
	byIssue := map[uint]PullRequest{}
	var mergers []uint
	for _, pr := range prs {
		byIssue[pr.IssueID] = pr
		if pr.MergedByID != nil {
			mergers = append(mergers, *pr.MergedByID)
		}
	}
	names, err := s.userNames(mergers)
	if err != nil {
		return nil, err
	}
	dir := s.repoPath(repo.Name)
	out := make([]pullJSON, 0, len(issues))
	for i, is := range issues {
		pr := byIssue[is.ID]
		state := is.State
		if pr.MergedAt != nil {
			state = "merged"
		}
		v := pullJSON{
			Number:        is.Number,
			Title:         is.Title,
			Body:          is.Body,
			State:         state,
			Author:        views[i].Author,
			Head:          pr.HeadRef,
			Base:          pr.BaseRef,
			MergeStrategy: pr.MergeStrategy,
			MergeCommit:   pr.MergeCommit,
			CreatedAt:     is.CreatedAt,
			UpdatedAt:     is.UpdatedAt,
			ClosedAt:      is.ClosedAt,
			MergedAt:      pr.MergedAt,
		}
		if pr.MergedByID != nil {
			m := names[*pr.MergedByID]
			v.MergedBy = &m
		}
		if pr.MergedAt != nil {
			v.HeadSHA = derefString(pr.MergedHeadSHA)
			v.BaseSHA = derefString(pr.MergedBaseSHA)
		} else {
			v.HeadSHA, _ = branchSHA(dir, pr.HeadRef)
			v.BaseSHA, _ = branchSHA(dir, pr.BaseRef)
		}
		out = append(out, v)
	}
	return out, nil
}

func derefString(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

// pullRows loads the issue and pull request rows for a list of issues.
func (s *server) pullRows(issues []Issue) ([]PullRequest, error) {
	ids := make([]uint, 0, len(issues))
	for _, is := range issues {
		ids = append(ids, is.ID)
	}
	var prs []PullRequest
	if len(ids) == 0 {
		return prs, nil
	}
	err := s.db.Where("issue_id IN ?", ids).Find(&prs).Error
	return prs, err
}

// pullFor loads a pull request by the :number route parameter within repo.
func (s *server) pullFor(c *gin.Context, repo Repo) (Issue, PullRequest, bool) {
	n, err := strconv.ParseUint(c.Param("number"), 10, 63)
	if err != nil || n == 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid pull request number"})
		return Issue{}, PullRequest{}, false
	}
	var pr PullRequest
	err = s.db.Where("repo_id = ? AND issue_id = (SELECT id FROM issues WHERE repo_id = ? AND number = ?)", repo.ID, repo.ID, n).First(&pr).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			c.JSON(http.StatusNotFound, gin.H{"error": "pull request not found"})
			return Issue{}, PullRequest{}, false
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not load pull request"})
		return Issue{}, PullRequest{}, false
	}
	var issue Issue
	if err := s.db.First(&issue, pr.IssueID).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not load pull request"})
		return Issue{}, PullRequest{}, false
	}
	return issue, pr, true
}

// isPull reports whether an issue row is a pull request.
func (s *server) isPull(issueID uint) (bool, error) {
	var n int64
	err := s.db.Model(&PullRequest{}).Where("issue_id = ?", issueID).Count(&n).Error
	return n > 0, err
}

// listPulls returns a repo's pull requests, newest first, one page at a time.
//
// Query: state=open (default), closed, merged or all; limit=1..100 (default 30);
// after=<number> returns only pull requests with a smaller number. The response
// is {"pulls": [...], "next": <number or null>}.
func (s *server) listPulls(c *gin.Context) {
	repo, ok := s.readableRepo(c)
	if !ok {
		return
	}
	limit := defaultIssuePage
	if raw := c.Query("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > maxIssuePage {
			c.JSON(http.StatusBadRequest, gin.H{"error": "limit must be 1 to 100"})
			return
		}
		limit = n
	}
	q := s.db.Table("issues").Select("issues.*").
		Joins("JOIN pull_requests ON pull_requests.issue_id = issues.id").
		Where("issues.repo_id = ?", repo.ID).
		Order("issues.number DESC").Limit(limit)
	if raw := c.Query("after"); raw != "" {
		n, err := strconv.ParseUint(raw, 10, 63)
		if err != nil || n == 0 {
			c.JSON(http.StatusBadRequest, gin.H{"error": "after must be a pull request number"})
			return
		}
		q = q.Where("issues.number < ?", n)
	}
	switch state := c.DefaultQuery("state", "open"); state {
	case "open":
		q = q.Where("issues.state = 'open' AND pull_requests.merged_at IS NULL")
	case "closed":
		q = q.Where("issues.state = 'closed' AND pull_requests.merged_at IS NULL")
	case "merged":
		q = q.Where("pull_requests.merged_at IS NOT NULL")
	case "all":
	default:
		c.JSON(http.StatusBadRequest, gin.H{"error": "state must be open, closed, merged or all"})
		return
	}
	var issues []Issue
	if err := q.Find(&issues).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not list pull requests"})
		return
	}
	prs, err := s.pullRows(issues)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not list pull requests"})
		return
	}
	views, err := s.pullViews(repo, issues, prs)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not list pull requests"})
		return
	}
	var next any
	if len(issues) == limit {
		next = issues[len(issues)-1].Number
	}
	c.JSON(http.StatusOK, gin.H{"pulls": views, "next": next})
}

// getPull returns one pull request.
func (s *server) getPull(c *gin.Context) {
	repo, ok := s.readableRepo(c)
	if !ok {
		return
	}
	issue, pr, ok := s.pullFor(c, repo)
	if !ok {
		return
	}
	views, err := s.pullViews(repo, []Issue{issue}, []PullRequest{pr})
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not load pull request"})
		return
	}
	if u, ok := s.reader(c); ok && views[0].State == "open" {
		if views[0].CanMerge, err = s.canPush(repo, u.ID); err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "access check failed"})
			return
		}
	}
	c.JSON(http.StatusOK, views[0])
}

// createPull opens a pull request from head into base. Any user who can read
// the repo may open one, as with issues.
func (s *server) createPull(c *gin.Context) {
	repo, ok := s.readableRepo(c)
	if !ok {
		return
	}
	var in struct {
		Title string `json:"title"`
		Body  string `json:"body"`
		Head  string `json:"head"`
		Base  string `json:"base"`
	}
	if err := c.ShouldBindJSON(&in); err != nil || !validText(in.Title, maxIssueTitleRunes, false) || !validBody(in.Body, true) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid title or body"})
		return
	}
	if !validBranch(in.Head) || !validBranch(in.Base) || in.Head == in.Base {
		c.JSON(http.StatusBadRequest, gin.H{"error": "head and base must be different branch names"})
		return
	}
	dir := s.repoPath(repo.Name)
	headSHA, okH := branchSHA(dir, in.Head)
	baseSHA, okB := branchSHA(dir, in.Base)
	if !okH || !okB {
		c.JSON(http.StatusBadRequest, gin.H{"error": "unknown head or base branch"})
		return
	}
	inBase, err := isAncestor(dir, headSHA, baseSHA)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not compare branches"})
		return
	}
	if inBase {
		c.JSON(http.StatusConflict, gin.H{"error": errNothingToMerge.Error()})
		return
	}
	u := c.MustGet("user").(User)
	var issue Issue
	var pr PullRequest
	err = s.db.Transaction(func(tx *gorm.DB) error {
		// Lock the repo row, as createIssue does, so numbers and the duplicate check are race-free.
		if err := tx.Exec("SELECT id FROM repos WHERE id = ? FOR UPDATE", repo.ID).Error; err != nil {
			return err
		}
		var dup int64
		if err := tx.Raw(`SELECT COUNT(*) FROM pull_requests p JOIN issues i ON i.id = p.issue_id
			WHERE p.repo_id = ? AND p.head_ref = ? AND p.base_ref = ? AND i.state = 'open' AND p.merged_at IS NULL`,
			repo.ID, in.Head, in.Base).Scan(&dup).Error; err != nil {
			return err
		}
		if dup > 0 {
			return errDuplicatePull
		}
		next, err := nextIssueNumber(tx, repo.ID)
		if err != nil {
			return err
		}
		now := time.Now()
		issue = Issue{RepoID: repo.ID, Number: next, Title: in.Title, Body: in.Body, State: "open", AuthorID: u.ID, CreatedAt: now, UpdatedAt: now}
		if err := tx.Create(&issue).Error; err != nil {
			return err
		}
		// A pull request gets no kanban card.
		pr = PullRequest{IssueID: issue.ID, RepoID: repo.ID, HeadRef: in.Head, BaseRef: in.Base}
		if err := tx.Create(&pr).Error; err != nil {
			return err
		}
		ev, err := s.pullEvent(tx, s.repoPath(repo.Name), issue.ID, "pull_request.opened",
			fmt.Sprintf("%s opened pull request #%d in %s", u.Name, issue.Number, repo.Name), nil)
		if err != nil {
			return err
		}
		return s.writeEvents(tx, repo, s.repoPath(repo.Name), u.Name, []pendingEvent{ev})
	})
	if errors.Is(err, errDuplicatePull) {
		c.JSON(http.StatusConflict, gin.H{"error": err.Error()})
		return
	}
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not create pull request"})
		return
	}
	s.audit(AuditEvent{Event: "pull.create", Actor: u.Name, Repo: repo.Name, Status: http.StatusCreated, IP: clientAddr(c.Request)})
	views, err := s.pullViews(repo, []Issue{issue}, []PullRequest{pr})
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not load pull request"})
		return
	}
	c.JSON(http.StatusCreated, views[0])
}

// setPullOpen closes or reopens a pull request. Only the author or a repo
// member may do it, as for issues. A merged pull request stays merged.
func (s *server) setPullOpen(c *gin.Context, open bool) {
	repo, ok := s.readableRepo(c)
	if !ok {
		return
	}
	issue, pr, ok := s.pullFor(c, repo)
	if !ok {
		return
	}
	u := c.MustGet("user").(User)
	allowed, err := s.canEditIssue(repo, issue, u)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "access check failed"})
		return
	}
	if !allowed {
		c.JSON(http.StatusForbidden, gin.H{"error": "only the author or a repo member can change this pull request"})
		return
	}
	switch {
	case pr.MergedAt != nil && open:
		c.JSON(http.StatusConflict, gin.H{"error": "a merged pull request cannot be reopened"})
		return
	case pr.MergedAt != nil:
		c.JSON(http.StatusConflict, gin.H{"error": "pull request is already merged"})
		return
	case open && issue.State == "open", !open && issue.State == "closed":
		c.JSON(http.StatusConflict, gin.H{"error": "pull request is already " + issue.State})
		return
	}
	now := time.Now()
	updates := map[string]any{"state": "closed", "closed_at": now, "updated_at": now}
	action := "pull.close"
	if open {
		updates = map[string]any{"state": "open", "closed_at": nil, "updated_at": now}
		action = "pull.reopen"
	}
	err = s.db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Model(&Issue{}).Where("id = ?", issue.ID).Updates(updates).Error; err != nil {
			return err
		}
		if open {
			return nil
		}
		return s.closedEvent(tx, repo, issue.ID, u.Name)
	})
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not update pull request"})
		return
	}
	s.audit(AuditEvent{Event: action, Actor: u.Name, Repo: repo.Name, Status: http.StatusOK, IP: clientAddr(c.Request)})
	if err := s.db.First(&issue, issue.ID).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not load pull request"})
		return
	}
	views, err := s.pullViews(repo, []Issue{issue}, []PullRequest{pr})
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not load pull request"})
		return
	}
	c.JSON(http.StatusOK, views[0])
}

func (s *server) closePull(c *gin.Context)  { s.setPullOpen(c, false) }
func (s *server) reopenPull(c *gin.Context) { s.setPullOpen(c, true) }

// mergePull merges a pull request into its base branch. Only the repo owner
// or a member may merge. Body: {"strategy": "merge" | "squash" | "ff-only"},
// and optionally "head_sha", the commit the caller reviewed: if the head branch
// has moved from it, nothing is merged. The base branch moves only if it still points where the merge started.
func (s *server) mergePull(c *gin.Context) {
	repo, ok := s.readableRepo(c)
	if !ok {
		return
	}
	issue, pr, ok := s.pullFor(c, repo)
	if !ok {
		return
	}
	u := c.MustGet("user").(User)
	allowed, err := s.canPush(repo, u.ID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "access check failed"})
		return
	}
	if !allowed {
		c.JSON(http.StatusForbidden, gin.H{"error": "only the repo owner or a member can merge"})
		return
	}
	var in struct {
		Strategy string `json:"strategy"`
		HeadSHA  string `json:"head_sha"`
	}
	if err := c.ShouldBindJSON(&in); err != nil && !errors.Is(err, io.EOF) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request"})
		return
	}
	strategy := in.Strategy
	if strategy == "" {
		strategy = mergeStrategyDefault
	}
	if !mergeStrategyChoices[strategy] {
		c.JSON(http.StatusBadRequest, gin.H{"error": "strategy must be merge, squash or ff-only"})
		return
	}
	if pr.MergedAt != nil || issue.State != "open" {
		c.JSON(http.StatusConflict, gin.H{"error": errNotMergeable.Error()})
		return
	}
	dir := s.repoPath(repo.Name)
	baseSHA, okB := branchSHA(dir, pr.BaseRef)
	headSHA, okH := branchSHA(dir, pr.HeadRef)
	if !okB || !okH {
		c.JSON(http.StatusConflict, gin.H{"error": errBranchMissing.Error()})
		return
	}
	if in.HeadSHA != "" && in.HeadSHA != headSHA {
		c.JSON(http.StatusConflict, gin.H{"error": "the head branch has new commits: review them before merging"})
		return
	}
	msg := fmt.Sprintf("Merge pull request #%d from %s\n\n%s", issue.Number, pr.HeadRef, issue.Title)
	if strategy == "squash" {
		msg = fmt.Sprintf("%s (#%d)", issue.Title, issue.Number)
	}
	newSHA, err := mergeCommit(dir, strategy, baseSHA, headSHA, msg, u.Name)
	switch {
	case errors.Is(err, errNothingToMerge), errors.Is(err, errCannotFastForward), errors.Is(err, errMergeConflicts):
		c.JSON(http.StatusConflict, gin.H{"error": err.Error()})
		return
	case err != nil:
		slog.Error("merge commit failed", "error", err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not merge"})
		return
	}
	// Move the base only from the tip the merge was built on.
	if _, err := gitRun(dir, nil, "update-ref", "-m", "forge: merge pull request", "refs/heads/"+pr.BaseRef, newSHA, baseSHA); err != nil {
		slog.Error("update-ref failed", "error", err)
		c.JSON(http.StatusConflict, gin.H{"error": "base branch changed while merging, try again"})
		return
	}
	// The base moved by git, not by a push, so its ref events are written here.
	if err := s.recordRefUpdates(repo, dir, u.Name, []refUpdate{{Ref: "refs/heads/" + pr.BaseRef, Old: baseSHA, New: newSHA}}); err != nil {
		slog.Error("could not record ref events for merge", "error", err)
	}
	now := time.Now()
	err = s.db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Model(&PullRequest{}).Where("issue_id = ?", issue.ID).Updates(map[string]any{
			"merged_at":       now,
			"merged_by_id":    u.ID,
			"merge_strategy":  strategy,
			"merge_commit":    newSHA,
			"merged_base_sha": baseSHA,
			"merged_head_sha": headSHA,
		}).Error; err != nil {
			return err
		}
		if err := tx.Model(&Issue{}).Where("id = ?", issue.ID).Updates(map[string]any{
			"state": "closed", "closed_at": now, "updated_at": now,
		}).Error; err != nil {
			return err
		}
		ev, err := s.pullEvent(tx, dir, issue.ID, "pull_request.merged",
			fmt.Sprintf("%s merged pull request #%d in %s", u.Name, issue.Number, repo.Name), nil)
		if err != nil {
			return err
		}
		return s.writeEvents(tx, repo, dir, u.Name, []pendingEvent{ev})
	})
	if err != nil {
		// The base already moved. The record is behind git, so say so in the log.
		slog.Error("merge recorded after git update failed", "error", err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "merged, but could not record it"})
		return
	}
	s.audit(AuditEvent{Event: "pull.merge", Actor: u.Name, Repo: repo.Name, Status: http.StatusOK, IP: clientAddr(c.Request)})
	if err := s.db.First(&issue, issue.ID).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not load pull request"})
		return
	}
	if err := s.db.First(&pr, pr.IssueID).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not load pull request"})
		return
	}
	views, err := s.pullViews(repo, []Issue{issue}, []PullRequest{pr})
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not load pull request"})
		return
	}
	c.JSON(http.StatusOK, views[0])
}

// pullDiff returns the diff a pull request proposes: from the merge base of
// base and head to head. A merged pull request shows the tips it merged. The
// diff is capped at maxDiffBytes.
func (s *server) pullDiff(c *gin.Context) {
	repo, ok := s.readableRepo(c)
	if !ok {
		return
	}
	_, pr, ok := s.pullFor(c, repo)
	if !ok {
		return
	}
	dir := s.repoPath(repo.Name)
	var baseSHA, headSHA string
	if pr.MergedAt != nil {
		baseSHA, headSHA = derefString(pr.MergedBaseSHA), derefString(pr.MergedHeadSHA)
	} else {
		var okB, okH bool
		baseSHA, okB = branchSHA(dir, pr.BaseRef)
		headSHA, okH = branchSHA(dir, pr.HeadRef)
		if !okB || !okH {
			c.JSON(http.StatusConflict, gin.H{"error": errBranchMissing.Error()})
			return
		}
	}
	diff, tooLarge, err := gitLimited(dir, maxDiffBytes, "diff", "--no-color", "--no-ext-diff", baseSHA+"..."+headSHA)
	if err != nil {
		slog.Error("diff failed", "error", err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not build diff"})
		return
	}
	if tooLarge {
		c.JSON(http.StatusRequestEntityTooLarge, gin.H{"error": "diff is larger than 1 MiB"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"diff": string(diff), "base_sha": baseSHA, "head_sha": headSHA})
}
