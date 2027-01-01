package main

// Review threads and viewed marks on pull requests. Every pull request comment
// belongs to a thread. A general thread is about the pull request; a line
// thread is about lines of a file and follows them as the branch moves.

import (
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

const (
	sideOld = "old"
	sideNew = "new"

	maxThreadLines   = 100
	maxSnippetBytes  = 4 << 10
	maxThreadsPerPR  = 1000
	maxAnchoredBytes = maxRawBytes
)

// ReviewThread is one conversation on a pull request. The line fields are all
// nil for a general thread.
type ReviewThread struct {
	ID           uint `gorm:"primaryKey"`
	IssueID      uint `gorm:"not null"`
	AuthorID     uint `gorm:"not null"`
	Path         *string
	Side         *string
	StartLine    *int
	Line         *int
	AnchorSHA    *string `gorm:"column:anchor_sha"`
	Snippet      *string
	ResolvedAt   *time.Time
	ResolvedByID *uint `gorm:"column:resolved_by_id"`
	CreatedAt    time.Time
}

type reviewViewed struct {
	IssueID uint   `gorm:"primaryKey"`
	UserID  uint   `gorm:"primaryKey"`
	Path    string `gorm:"primaryKey"`
	BlobSHA string `gorm:"column:blob_sha;not null"`
}

func (reviewViewed) TableName() string { return "review_viewed" }

// threadPosition is where a line thread's lines are.
type threadPosition struct {
	Path      string `json:"path"`
	StartLine int    `json:"start_line"`
	Line      int    `json:"line"`
}

// threadJSON is the API shape of a thread. For a line thread, path, side and
// the lines are where it was written; current is where those lines are now, and
// is null when outdated.
type threadJSON struct {
	ID         uint            `json:"id"`
	Author     string          `json:"author"`
	Path       string          `json:"path,omitempty"`
	Side       string          `json:"side,omitempty"`
	StartLine  int             `json:"start_line,omitempty"`
	Line       int             `json:"line,omitempty"`
	Commit     string          `json:"commit,omitempty"`
	Snippet    string          `json:"snippet,omitempty"`
	Current    *threadPosition `json:"current"`
	Outdated   bool            `json:"outdated"`
	Resolved   bool            `json:"resolved"`
	ResolvedBy string          `json:"resolved_by,omitempty"`
	ResolvedAt *time.Time      `json:"resolved_at,omitempty"`
	CreatedAt  time.Time       `json:"created_at"`
	Comments   []commentJSON   `json:"comments"`
}

// threadViews builds the API shape of threads, with their comments and where
// their lines are at revs.
func (s *server) threadViews(dir string, revs pullRevs, threads []ReviewThread) ([]threadJSON, error) {
	out := make([]threadJSON, 0, len(threads))
	if len(threads) == 0 {
		return out, nil
	}
	ids := make([]uint, 0, len(threads))
	var userIDs []uint
	for _, t := range threads {
		ids = append(ids, t.ID)
		userIDs = append(userIDs, t.AuthorID)
		if t.ResolvedByID != nil {
			userIDs = append(userIDs, *t.ResolvedByID)
		}
	}
	var comments []IssueComment
	if err := s.db.Where("thread_id IN ?", ids).Order("id").Find(&comments).Error; err != nil {
		return nil, err
	}
	views, err := s.commentViews(comments)
	if err != nil {
		return nil, err
	}
	byThread := map[uint][]commentJSON{}
	for i, cm := range comments {
		byThread[*cm.ThreadID] = append(byThread[*cm.ThreadID], views[i])
	}
	names, err := s.userNames(userIDs)
	if err != nil {
		return nil, err
	}
	anchors := newAnchorMapper(dir)
	for _, t := range threads {
		v := threadJSON{ID: t.ID, Author: names[t.AuthorID], CreatedAt: t.CreatedAt, Comments: byThread[t.ID]}
		if v.Comments == nil {
			v.Comments = []commentJSON{}
		}
		if t.ResolvedAt != nil {
			v.Resolved, v.ResolvedAt = true, t.ResolvedAt
			v.ResolvedBy = names[*t.ResolvedByID]
		}
		if t.Path != nil {
			v.Path, v.Side, v.StartLine, v.Line = *t.Path, *t.Side, *t.StartLine, *t.Line
			v.Commit, v.Snippet = *t.AnchorSHA, *t.Snippet
			target := revs.Head
			if v.Side == sideOld {
				target = revs.MergeBase
			}
			if p, start, end, ok := anchors.locate(v.Commit, target, v.Path, v.StartLine, v.Line); ok {
				v.Current = &threadPosition{Path: p, StartLine: start, Line: end}
			} else {
				v.Outdated = true
			}
		}
		out = append(out, v)
	}
	return out, nil
}

// reviewPull loads the pull request of a thread request. Unlike reviewScope it
// works when a branch is gone.
func (s *server) reviewPull(c *gin.Context) (Repo, Issue, PullRequest, bool) {
	repo, ok := s.readableRepo(c)
	if !ok {
		return Repo{}, Issue{}, PullRequest{}, false
	}
	issue, pr, ok := s.pullFor(c, repo)
	return repo, issue, pr, ok
}

// listThreads returns every thread of a pull request, oldest first. base and
// head, as in the file list, place the threads on the commits a page is showing.
func (s *server) listThreads(c *gin.Context) {
	repo, issue, pr, ok := s.reviewPull(c)
	if !ok {
		return
	}
	var threads []ReviewThread
	if err := s.db.Where("issue_id = ?", issue.ID).Order("id").Find(&threads).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not list threads"})
		return
	}
	dir := s.repoPath(repo.Name)
	revs := s.revsFor(dir, pr)
	if base, head := c.Query("base"), c.Query("head"); base != "" || head != "" {
		if !isCommit(dir, base) || !isCommit(dir, head) {
			c.JSON(http.StatusBadRequest, gin.H{"error": "base and head must both be commits"})
			return
		}
		revs.MergeBase, revs.Head = base, head
	}
	views, err := s.threadViews(dir, revs, threads)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not list threads"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"head_sha": revs.Head, "merge_base": revs.MergeBase, "threads": views})
}

// anchorInput is the line part of a new thread. Commit is the commit the author
// was reading; without it, the current one is used.
type anchorInput struct {
	Path      string `json:"path"`
	Side      string `json:"side"`
	Line      int    `json:"line"`
	StartLine int    `json:"start_line"`
	Commit    string `json:"commit"`
}

// anchorThread checks a line anchor against the repo and fills it into t,
// keeping the text of the lines. The error is safe to show.
func anchorThread(dir string, revs pullRevs, in anchorInput, t *ReviewThread) error {
	if in.Side == "" {
		in.Side = sideNew
	}
	if in.StartLine == 0 {
		in.StartLine = in.Line
	}
	switch {
	case !validTreePath(in.Path):
		return errors.New("invalid path")
	case in.Side != sideOld && in.Side != sideNew:
		return errors.New("side must be old or new")
	case in.StartLine < 1 || in.Line < in.StartLine:
		return errors.New("line must be at least 1 and not before start_line")
	case in.Line-in.StartLine >= maxThreadLines:
		return errors.New("a thread covers at most 100 lines")
	}
	if in.Commit == "" {
		in.Commit = revs.Head
		if in.Side == sideOld {
			in.Commit = revs.MergeBase
		}
	}
	if !isCommit(dir, in.Commit) {
		return errors.New("unknown commit")
	}
	blob, ok := blobAt(dir, in.Commit, in.Path)
	if !ok {
		return errors.New("no such file at that commit")
	}
	data, tooLarge, err := gitLimited(dir, maxAnchoredBytes, "cat-file", "blob", blob)
	if err != nil || tooLarge {
		return errors.New("file is too large to comment on by line")
	}
	lines := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	if len(data) == 0 || in.Line > len(lines) {
		return errors.New("line is past the end of the file")
	}
	snippet := strings.ToValidUTF8(strings.Join(lines[in.StartLine-1:in.Line], "\n"), "�")
	snippet = strings.ReplaceAll(snippet, "\x00", "�")
	if len(snippet) > maxSnippetBytes {
		snippet = snippet[:maxSnippetBytes]
		for !utf8.ValidString(snippet) {
			snippet = snippet[:len(snippet)-1]
		}
	}
	// The commit is stored in full, so a short one stays unambiguous.
	full, err := gitRun(dir, nil, "rev-parse", "--verify", "-q", in.Commit+"^{commit}")
	if err != nil {
		return errors.New("unknown commit")
	}
	commit := strings.TrimSpace(string(full))
	t.Path, t.Side, t.StartLine, t.Line, t.AnchorSHA, t.Snippet = &in.Path, &in.Side, &in.StartLine, &in.Line, &commit, &snippet
	return nil
}

// addThread stores a new thread and its first comment.
func addThread(tx *gorm.DB, t *ReviewThread, body string) (IssueComment, error) {
	if err := tx.Create(t).Error; err != nil {
		return IssueComment{}, err
	}
	cm := IssueComment{IssueID: t.IssueID, AuthorID: t.AuthorID, ThreadID: &t.ID, Body: body, CreatedAt: t.CreatedAt, UpdatedAt: t.CreatedAt}
	return cm, tx.Create(&cm).Error
}

// createThread starts a thread. Any user who can read the repo may comment.
// Body: {"body": "..."} for a general thread, plus path, line and optionally
// side, start_line and commit for a line thread.
func (s *server) createThread(c *gin.Context) {
	repo, issue, pr, ok := s.reviewPull(c)
	if !ok {
		return
	}
	var in struct {
		Body string `json:"body"`
		anchorInput
	}
	if err := c.ShouldBindJSON(&in); err != nil || !validBody(in.Body, false) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid comment body"})
		return
	}
	var count int64
	if err := s.db.Model(&ReviewThread{}).Where("issue_id = ?", issue.ID).Count(&count).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not create thread"})
		return
	}
	if count >= maxThreadsPerPR {
		c.JSON(http.StatusConflict, gin.H{"error": "this pull request has too many threads"})
		return
	}
	u := c.MustGet("user").(User)
	t := ReviewThread{IssueID: issue.ID, AuthorID: u.ID, CreatedAt: time.Now()}
	dir := s.repoPath(repo.Name)
	revs := s.revsFor(dir, pr)
	if in.anchorInput != (anchorInput{}) {
		if err := anchorThread(dir, revs, in.anchorInput, &t); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
	}
	err := s.db.Transaction(func(tx *gorm.DB) error {
		_, err := addThread(tx, &t, in.Body)
		return err
	})
	if err != nil {
		slog.Error("create thread failed", "error", err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not create thread"})
		return
	}
	s.audit(AuditEvent{Event: "comment.create", Actor: u.Name, Repo: repo.Name, Status: http.StatusCreated, IP: clientAddr(c.Request)})
	s.answerThread(c, http.StatusCreated, dir, revs, t)
}

func (s *server) answerThread(c *gin.Context, status int, dir string, revs pullRevs, t ReviewThread) {
	views, err := s.threadViews(dir, revs, []ReviewThread{t})
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not load thread"})
		return
	}
	c.JSON(status, views[0])
}

// threadFor loads a thread by the :thread route parameter within the pull request.
func (s *server) threadFor(c *gin.Context, issue Issue) (ReviewThread, bool) {
	id, err := strconv.ParseUint(c.Param("thread"), 10, 63)
	if err != nil || id == 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid thread id"})
		return ReviewThread{}, false
	}
	var t ReviewThread
	if err := s.db.Where("issue_id = ? AND id = ?", issue.ID, id).First(&t).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			c.JSON(http.StatusNotFound, gin.H{"error": "thread not found"})
			return ReviewThread{}, false
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not load thread"})
		return ReviewThread{}, false
	}
	return t, true
}

// replyThread adds a comment to a thread.
func (s *server) replyThread(c *gin.Context) {
	repo, issue, _, ok := s.reviewPull(c)
	if !ok {
		return
	}
	t, ok := s.threadFor(c, issue)
	if !ok {
		return
	}
	var in struct {
		Body string `json:"body"`
	}
	if err := c.ShouldBindJSON(&in); err != nil || !validBody(in.Body, false) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid comment body"})
		return
	}
	u := c.MustGet("user").(User)
	now := time.Now()
	cm := IssueComment{IssueID: issue.ID, AuthorID: u.ID, ThreadID: &t.ID, Body: in.Body, CreatedAt: now, UpdatedAt: now}
	if err := s.db.Create(&cm).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not create comment"})
		return
	}
	s.audit(AuditEvent{Event: "comment.create", Actor: u.Name, Repo: repo.Name, Status: http.StatusCreated, IP: clientAddr(c.Request)})
	views, err := s.commentViews([]IssueComment{cm})
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not load comment"})
		return
	}
	c.JSON(http.StatusCreated, views[0])
}

// setResolved resolves or reopens a thread. The pull request's author, the
// thread's starter and repo members may.
func (s *server) setResolved(c *gin.Context, resolved bool) {
	repo, issue, pr, ok := s.reviewPull(c)
	if !ok {
		return
	}
	t, ok := s.threadFor(c, issue)
	if !ok {
		return
	}
	u := c.MustGet("user").(User)
	allowed := u.ID == issue.AuthorID || u.ID == t.AuthorID
	if !allowed {
		var err error
		if allowed, err = s.canPush(repo, u.ID); err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "access check failed"})
			return
		}
	}
	if !allowed {
		c.JSON(http.StatusForbidden, gin.H{"error": "only the pull request author, the thread starter or a repo member can resolve this thread"})
		return
	}
	// Doing it twice changes nothing, and keeps who resolved it first.
	q := s.db.Model(&ReviewThread{}).Where("id = ?", t.ID)
	var err error
	action := "thread.unresolve"
	if resolved {
		action = "thread.resolve"
		err = q.Where("resolved_at IS NULL").Updates(map[string]any{"resolved_at": time.Now(), "resolved_by_id": u.ID}).Error
	} else {
		err = q.Updates(map[string]any{"resolved_at": nil, "resolved_by_id": nil}).Error
	}
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not update thread"})
		return
	}
	s.audit(AuditEvent{Event: action, Actor: u.Name, Repo: repo.Name, Status: http.StatusOK, IP: clientAddr(c.Request)})
	var fresh ReviewThread
	if err := s.db.First(&fresh, t.ID).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not load thread"})
		return
	}
	dir := s.repoPath(repo.Name)
	s.answerThread(c, http.StatusOK, dir, s.revsFor(dir, pr), fresh)
}

func (s *server) resolveThread(c *gin.Context)   { s.setResolved(c, true) }
func (s *server) unresolveThread(c *gin.Context) { s.setResolved(c, false) }

// markViewed records that the caller has seen a changed file.
// Body: {"path": "...", "blob": "..."}. blob is the version they saw; without
// it, the current one.
func (s *server) markViewed(c *gin.Context) {
	dir, issue, revs, ok := s.reviewScope(c)
	if !ok {
		return
	}
	var in struct {
		Path string `json:"path"`
		Blob string `json:"blob"`
	}
	if err := c.ShouldBindJSON(&in); err != nil || !validTreePath(in.Path) || (in.Blob != "" && !sha40Re.MatchString(in.Blob)) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid path or blob"})
		return
	}
	file, found, err := findReviewFile(dir, revs, in.Path)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not mark the file"})
		return
	}
	if !found {
		c.JSON(http.StatusNotFound, gin.H{"error": "file is not changed by this pull request"})
		return
	}
	if in.Blob == "" {
		in.Blob = file.viewedKey()
	}
	u := c.MustGet("user").(User)
	err = s.db.Exec(`INSERT INTO review_viewed (issue_id, user_id, path, blob_sha) VALUES (?, ?, ?, ?)
		ON CONFLICT (issue_id, user_id, path) DO UPDATE SET blob_sha = EXCLUDED.blob_sha`,
		issue.ID, u.ID, in.Path, in.Blob).Error
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not mark the file"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"path": in.Path, "viewed": in.Blob == file.viewedKey()})
}

// unmarkViewed removes the caller's viewed mark: ?path=.
func (s *server) unmarkViewed(c *gin.Context) {
	_, issue, _, ok := s.reviewPull(c)
	if !ok {
		return
	}
	p := c.Query("path")
	if !validTreePath(p) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid path"})
		return
	}
	u := c.MustGet("user").(User)
	if err := s.db.Where("issue_id = ? AND user_id = ? AND path = ?", issue.ID, u.ID, p).Delete(&reviewViewed{}).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not unmark the file"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"path": p, "viewed": false})
}
