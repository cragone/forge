package main

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

// Issue limits. Bodies are bounded in bytes; titles and labels in runes.
const (
	maxIssueTitleRunes = 256
	maxLabelRunes      = 50
	maxLabelsPerIssue  = 20
	maxAssignees       = 20
	maxBodyBytes       = 64 << 10 // 64 KiB, for issue and comment bodies
	defaultIssuePage   = 30
	maxIssuePage       = 100
)

// Issue is an issue in a repo. Number counts up per repo and is what URLs use.
type Issue struct {
	ID        uint   `gorm:"primaryKey"`
	RepoID    uint   `gorm:"not null"`
	Number    uint   `gorm:"not null"`
	Title     string `gorm:"not null"`
	Body      string `gorm:"not null"`
	State     string `gorm:"not null"`
	AuthorID  uint   `gorm:"not null"`
	CreatedAt time.Time
	UpdatedAt time.Time
	ClosedAt  *time.Time
}

// IssueLabel is one label on an issue. Labels are free text, per issue.
type IssueLabel struct {
	IssueID uint   `gorm:"primaryKey"`
	Name    string `gorm:"primaryKey"`
}

// IssueAssignee assigns an issue to a user.
type IssueAssignee struct {
	IssueID uint `gorm:"primaryKey"`
	UserID  uint `gorm:"primaryKey"`
}

// IssueComment is a comment on an issue.
type IssueComment struct {
	ID        uint  `gorm:"primaryKey"`
	IssueID   uint  `gorm:"not null"`
	AuthorID  uint  `gorm:"not null"`
	ThreadID  *uint // set on pull request comments only (review.go)
	Body      string
	CreatedAt time.Time
	UpdatedAt time.Time
}

// issueJSON is the API shape of an issue. Names, never IDs, leave the server.
type issueJSON struct {
	Number    uint       `json:"number"`
	Title     string     `json:"title"`
	Body      string     `json:"body"`
	State     string     `json:"state"`
	Author    string     `json:"author"`
	Labels    []string   `json:"labels"`
	Assignees []string   `json:"assignees"`
	CreatedAt time.Time  `json:"created_at"`
	UpdatedAt time.Time  `json:"updated_at"`
	ClosedAt  *time.Time `json:"closed_at"`
}

type commentJSON struct {
	ID        uint      `json:"id"`
	Author    string    `json:"author"`
	Body      string    `json:"body"`
	ThreadID  *uint     `json:"thread_id,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// validText reports whether s is non-empty after trimming, within maxRunes,
// and free of control characters. Newlines are allowed only when multiline.
func validText(s string, maxRunes int, multiline bool) bool {
	if strings.TrimSpace(s) == "" || utf8.RuneCountInString(s) > maxRunes {
		return false
	}
	for _, r := range s {
		if unicode.IsControl(r) && !(multiline && (r == '\n' || r == '\r' || r == '\t')) {
			return false
		}
	}
	return true
}

// validBody accepts an optional body up to maxBodyBytes, newlines included.
func validBody(s string, allowEmpty bool) bool {
	if len(s) > maxBodyBytes || (!allowEmpty && strings.TrimSpace(s) == "") {
		return false
	}
	for _, r := range s {
		if unicode.IsControl(r) && r != '\n' && r != '\r' && r != '\t' {
			return false
		}
	}
	return utf8.ValidString(s)
}

// readableRepo loads the :name repo and requires the caller to be able to read
// it. A private repo the caller cannot read answers 404, as in repoDir.
func (s *server) readableRepo(c *gin.Context) (Repo, bool) {
	repo, ok := s.repoByName(c)
	if !ok {
		return Repo{}, false
	}
	readable, err := s.canRead(c.Request, repo)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "access check failed"})
		return Repo{}, false
	}
	// A signed-in browser that writes is already on the context (requireUser);
	// canRead only looks at its cookie for reads.
	if u, signedIn := c.Get("user"); signedIn && !readable {
		if readable, err = s.canPush(repo, u.(User).ID); err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "access check failed"})
			return Repo{}, false
		}
	}
	if !readable {
		c.JSON(http.StatusNotFound, gin.H{"error": "repo not found"})
		return Repo{}, false
	}
	return repo, true
}

// issueFor loads an issue by the :number route parameter within repo.
func (s *server) issueFor(c *gin.Context, repo Repo) (Issue, bool) {
	n, err := strconv.ParseUint(c.Param("number"), 10, 63)
	if err != nil || n == 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid issue number"})
		return Issue{}, false
	}
	var issue Issue
	if err := s.db.Where("repo_id = ? AND number = ?", repo.ID, n).First(&issue).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "issue not found"})
		return Issue{}, false
	}
	return issue, true
}

// issueViews builds the API shape for many issues with a fixed number of
// queries.
func (s *server) issueViews(issues []Issue) ([]issueJSON, error) {
	if len(issues) == 0 {
		return []issueJSON{}, nil
	}
	ids := make([]uint, 0, len(issues))
	userIDs := make([]uint, 0, len(issues))
	for _, is := range issues {
		ids = append(ids, is.ID)
		userIDs = append(userIDs, is.AuthorID)
	}
	var labels []IssueLabel
	if err := s.db.Where("issue_id IN ?", ids).Order("name").Find(&labels).Error; err != nil {
		return nil, err
	}
	type assigneeRow struct {
		IssueID uint
		UserID  uint
	}
	var assignees []assigneeRow
	if err := s.db.Model(&IssueAssignee{}).Select("issue_id, user_id").Where("issue_id IN ?", ids).Scan(&assignees).Error; err != nil {
		return nil, err
	}
	for _, a := range assignees {
		userIDs = append(userIDs, a.UserID)
	}
	names, err := s.userNames(userIDs)
	if err != nil {
		return nil, err
	}
	labelsBy := map[uint][]string{}
	for _, l := range labels {
		labelsBy[l.IssueID] = append(labelsBy[l.IssueID], l.Name)
	}
	assigneesBy := map[uint][]string{}
	for _, a := range assignees {
		assigneesBy[a.IssueID] = append(assigneesBy[a.IssueID], names[a.UserID])
	}
	out := make([]issueJSON, 0, len(issues))
	for _, is := range issues {
		out = append(out, issueJSON{
			Number:    is.Number,
			Title:     is.Title,
			Body:      is.Body,
			State:     is.State,
			Author:    names[is.AuthorID],
			Labels:    nonNil(labelsBy[is.ID]),
			Assignees: nonNil(assigneesBy[is.ID]),
			CreatedAt: is.CreatedAt,
			UpdatedAt: is.UpdatedAt,
			ClosedAt:  is.ClosedAt,
		})
	}
	return out, nil
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// userNames maps user IDs to names.
func (s *server) userNames(ids []uint) (map[uint]string, error) {
	names := map[uint]string{}
	if len(ids) == 0 {
		return names, nil
	}
	var users []User
	if err := s.db.Select("id, name").Where("id IN ?", ids).Find(&users).Error; err != nil {
		return nil, err
	}
	for _, u := range users {
		names[u.ID] = u.Name
	}
	return names, nil
}

// assigneeIDs resolves assignee names to enabled users. Any unknown or
// disabled name fails the whole list.
func (s *server) assigneeIDs(names []string) ([]uint, bool, error) {
	if len(names) > maxAssignees {
		return nil, false, nil
	}
	if len(names) == 0 {
		return nil, true, nil
	}
	var users []User
	if err := s.db.Select("id, name").Where("name IN ? AND disabled_at IS NULL", names).Find(&users).Error; err != nil {
		return nil, false, err
	}
	seen := map[string]bool{}
	ids := make([]uint, 0, len(users))
	for _, u := range users {
		seen[u.Name] = true
		ids = append(ids, u.ID)
	}
	for _, n := range names {
		if !seen[n] {
			return nil, false, nil
		}
	}
	return ids, true, nil
}

// validLabels checks a label list. Labels are trimmed by the caller first.
func validLabels(labels []string) bool {
	if len(labels) > maxLabelsPerIssue {
		return false
	}
	for _, l := range labels {
		if !validText(l, maxLabelRunes, false) {
			return false
		}
	}
	return true
}

// setLabels replaces an issue's labels, dropping duplicates.
func setLabels(tx *gorm.DB, issueID uint, labels []string) error {
	if err := tx.Where("issue_id = ?", issueID).Delete(&IssueLabel{}).Error; err != nil {
		return err
	}
	seen := map[string]bool{}
	for _, l := range labels {
		if seen[l] {
			continue
		}
		seen[l] = true
		if err := tx.Create(&IssueLabel{IssueID: issueID, Name: l}).Error; err != nil {
			return err
		}
	}
	return nil
}

// setAssignees replaces an issue's assignees.
func setAssignees(tx *gorm.DB, issueID uint, userIDs []uint) error {
	if err := tx.Where("issue_id = ?", issueID).Delete(&IssueAssignee{}).Error; err != nil {
		return err
	}
	for _, id := range userIDs {
		if err := tx.Create(&IssueAssignee{IssueID: issueID, UserID: id}).Error; err != nil {
			return err
		}
	}
	return nil
}

// listIssues returns a repo's issues, newest first, one page at a time.
//
// Query: state=open (default), closed or all; limit=1..100 (default 30);
// after=<number> returns only issues with a smaller number, so pass the
// "next" value from the previous page. The response is
// {"issues": [...], "next": <number or null>}. next is null on the last page.
func (s *server) listIssues(c *gin.Context) {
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
	// Pull requests share the number space but are listed under /pulls.
	q := s.db.Where("repo_id = ? AND NOT EXISTS (SELECT 1 FROM pull_requests p WHERE p.issue_id = issues.id)", repo.ID).Order("number DESC").Limit(limit)
	if raw := c.Query("after"); raw != "" {
		n, err := strconv.ParseUint(raw, 10, 63)
		if err != nil || n == 0 {
			c.JSON(http.StatusBadRequest, gin.H{"error": "after must be an issue number"})
			return
		}
		q = q.Where("number < ?", n)
	}
	switch state := c.DefaultQuery("state", "open"); state {
	case "open", "closed":
		q = q.Where("state = ?", state)
	case "all":
	default:
		c.JSON(http.StatusBadRequest, gin.H{"error": "state must be open, closed or all"})
		return
	}
	var issues []Issue
	if err := q.Find(&issues).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not list issues"})
		return
	}
	views, err := s.issueViews(issues)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not list issues"})
		return
	}
	var next any
	if len(issues) == limit {
		next = issues[len(issues)-1].Number
	}
	c.JSON(http.StatusOK, gin.H{"issues": views, "next": next})
}

// getIssue returns one issue.
func (s *server) getIssue(c *gin.Context) {
	repo, ok := s.readableRepo(c)
	if !ok {
		return
	}
	issue, ok := s.issueFor(c, repo)
	if !ok {
		return
	}
	views, err := s.issueViews([]Issue{issue})
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not load issue"})
		return
	}
	c.JSON(http.StatusOK, views[0])
}

// createIssue opens an issue. Any user who can read the repo may open one.
func (s *server) createIssue(c *gin.Context) {
	repo, ok := s.readableRepo(c)
	if !ok {
		return
	}
	var in struct {
		Title     string   `json:"title"`
		Body      string   `json:"body"`
		Labels    []string `json:"labels"`
		Assignees []string `json:"assignees"`
	}
	if err := c.ShouldBindJSON(&in); err != nil || !validText(in.Title, maxIssueTitleRunes, false) || !validBody(in.Body, true) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid title or body"})
		return
	}
	labels := trimAll(in.Labels)
	if !validLabels(labels) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid labels"})
		return
	}
	assigneeIDs, ok, err := s.assigneeIDs(in.Assignees)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not create issue"})
		return
	}
	if !ok {
		c.JSON(http.StatusBadRequest, gin.H{"error": "unknown assignee"})
		return
	}
	u := c.MustGet("user").(User)
	var issue Issue
	err = s.db.Transaction(func(tx *gorm.DB) error {
		// Lock the repo row so two issues cannot take the same number.
		if err := tx.Exec("SELECT id FROM repos WHERE id = ? FOR UPDATE", repo.ID).Error; err != nil {
			return err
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
		if err := setLabels(tx, issue.ID, labels); err != nil {
			return err
		}
		if err := setAssignees(tx, issue.ID, assigneeIDs); err != nil {
			return err
		}
		if err := placeNewCard(tx, repo.ID, issue.ID); err != nil {
			return err
		}
		ev, err := s.issueEvent(tx, issue, "issue.opened", fmt.Sprintf("%s opened issue #%d in %s", u.Name, issue.Number, repo.Name))
		if err != nil {
			return err
		}
		return s.writeEvents(tx, repo, s.repoPath(repo.Name), u.Name, []pendingEvent{ev})
	})
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not create issue"})
		return
	}
	s.audit(AuditEvent{Event: "issue.create", Actor: u.Name, Repo: repo.Name, Status: http.StatusCreated, IP: clientAddr(c.Request)})
	views, err := s.issueViews([]Issue{issue})
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not load issue"})
		return
	}
	c.JSON(http.StatusCreated, views[0])
}

// canEditIssue: the issue's author, or anyone with push access to the repo.
func (s *server) canEditIssue(repo Repo, issue Issue, u User) (bool, error) {
	if issue.AuthorID == u.ID {
		return true, nil
	}
	return s.canPush(repo, u.ID)
}

// updateIssue changes title, body, state, labels or assignees. Omitted fields
// stay. Setting state to closed records closed_at; reopening clears it.
func (s *server) updateIssue(c *gin.Context) {
	repo, ok := s.readableRepo(c)
	if !ok {
		return
	}
	issue, ok := s.issueFor(c, repo)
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
		c.JSON(http.StatusForbidden, gin.H{"error": "only the author or a repo member can change this issue"})
		return
	}
	var in struct {
		Title     *string   `json:"title"`
		Body      *string   `json:"body"`
		State     *string   `json:"state"`
		Labels    *[]string `json:"labels"`
		Assignees *[]string `json:"assignees"`
	}
	if err := c.ShouldBindJSON(&in); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request"})
		return
	}
	if in.Title != nil && !validText(*in.Title, maxIssueTitleRunes, false) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid title"})
		return
	}
	if in.Body != nil && !validBody(*in.Body, true) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid body"})
		return
	}
	if in.State != nil && *in.State != "open" && *in.State != "closed" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "state must be open or closed"})
		return
	}
	if in.State != nil {
		isPR, err := s.isPull(issue.ID)
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "could not update issue"})
			return
		}
		if isPR {
			c.JSON(http.StatusBadRequest, gin.H{"error": "use the close or reopen action for a pull request"})
			return
		}
	}
	var labels []string
	if in.Labels != nil {
		labels = trimAll(*in.Labels)
		if !validLabels(labels) {
			c.JSON(http.StatusBadRequest, gin.H{"error": "invalid labels"})
			return
		}
	}
	var assigneeIDs []uint
	if in.Assignees != nil {
		var ok bool
		assigneeIDs, ok, err = s.assigneeIDs(*in.Assignees)
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "could not update issue"})
			return
		}
		if !ok {
			c.JSON(http.StatusBadRequest, gin.H{"error": "unknown assignee"})
			return
		}
	}
	err = s.db.Transaction(func(tx *gorm.DB) error {
		updates := map[string]any{"updated_at": time.Now()}
		if in.Title != nil {
			updates["title"] = *in.Title
		}
		if in.Body != nil {
			updates["body"] = *in.Body
		}
		if in.State != nil {
			updates["state"] = *in.State
			if *in.State == "closed" && issue.State != "closed" {
				updates["closed_at"] = time.Now()
			}
			if *in.State == "open" {
				updates["closed_at"] = nil
			}
		}
		if err := tx.Model(&Issue{}).Where("id = ?", issue.ID).Updates(updates).Error; err != nil {
			return err
		}
		if in.Labels != nil {
			if err := setLabels(tx, issue.ID, labels); err != nil {
				return err
			}
		}
		if in.State != nil && *in.State != issue.State {
			if err := syncIssueCard(tx, issue.ID, *in.State); err != nil {
				return err
			}
		}
		if in.Assignees != nil {
			if err := setAssignees(tx, issue.ID, assigneeIDs); err != nil {
				return err
			}
		}
		if in.State == nil || *in.State != "closed" || issue.State == "closed" {
			return nil
		}
		return s.closedEvent(tx, repo, issue.ID, u.Name)
	})
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not update issue"})
		return
	}
	s.audit(AuditEvent{Event: "issue.update", Actor: u.Name, Repo: repo.Name, Status: http.StatusOK, IP: clientAddr(c.Request)})
	if err := s.db.First(&issue, issue.ID).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not load issue"})
		return
	}
	views, err := s.issueViews([]Issue{issue})
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not load issue"})
		return
	}
	c.JSON(http.StatusOK, views[0])
}

func trimAll(in []string) []string {
	out := make([]string, 0, len(in))
	for _, s := range in {
		out = append(out, strings.TrimSpace(s))
	}
	return out
}

// commentViews maps comments to the API shape.
func (s *server) commentViews(comments []IssueComment) ([]commentJSON, error) {
	ids := make([]uint, 0, len(comments))
	for _, cm := range comments {
		ids = append(ids, cm.AuthorID)
	}
	names, err := s.userNames(ids)
	if err != nil {
		return nil, err
	}
	out := make([]commentJSON, 0, len(comments))
	for _, cm := range comments {
		out = append(out, commentJSON{ID: cm.ID, Author: names[cm.AuthorID], Body: cm.Body, ThreadID: cm.ThreadID, CreatedAt: cm.CreatedAt, UpdatedAt: cm.UpdatedAt})
	}
	return out, nil
}

// listComments returns an issue's comments, oldest first.
func (s *server) listComments(c *gin.Context) {
	repo, ok := s.readableRepo(c)
	if !ok {
		return
	}
	issue, ok := s.issueFor(c, repo)
	if !ok {
		return
	}
	var comments []IssueComment
	if err := s.db.Where("issue_id = ?", issue.ID).Order("id").Find(&comments).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not list comments"})
		return
	}
	views, err := s.commentViews(comments)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not list comments"})
		return
	}
	c.JSON(http.StatusOK, views)
}

// commentFor loads a comment by :id under the issue in the route.
func (s *server) commentFor(c *gin.Context, issue Issue) (IssueComment, bool) {
	id, err := strconv.ParseUint(c.Param("id"), 10, 63)
	if err != nil || id == 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid comment id"})
		return IssueComment{}, false
	}
	var cm IssueComment
	if err := s.db.Where("issue_id = ? AND id = ?", issue.ID, id).First(&cm).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			c.JSON(http.StatusNotFound, gin.H{"error": "comment not found"})
			return IssueComment{}, false
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not load comment"})
		return IssueComment{}, false
	}
	return cm, true
}

// createComment adds a comment. Any user who can read the repo may comment.
func (s *server) createComment(c *gin.Context) {
	repo, ok := s.readableRepo(c)
	if !ok {
		return
	}
	issue, ok := s.issueFor(c, repo)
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
	cm := IssueComment{IssueID: issue.ID, AuthorID: u.ID, Body: in.Body, CreatedAt: now, UpdatedAt: now}
	isPR, err := s.isPull(issue.ID)
	if err == nil {
		err = s.db.Transaction(func(tx *gorm.DB) error {
			if !isPR {
				return tx.Create(&cm).Error
			}
			// A new pull request comment starts a general thread.
			var err error
			cm, err = addThread(tx, &ReviewThread{IssueID: issue.ID, AuthorID: u.ID, CreatedAt: now}, in.Body)
			return err
		})
	}
	if err != nil {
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

// editableComment loads a comment the caller may change: its author, or anyone
// with push access to the repo.
func (s *server) editableComment(c *gin.Context) (Repo, IssueComment, User, bool) {
	repo, ok := s.readableRepo(c)
	if !ok {
		return Repo{}, IssueComment{}, User{}, false
	}
	issue, ok := s.issueFor(c, repo)
	if !ok {
		return Repo{}, IssueComment{}, User{}, false
	}
	cm, ok := s.commentFor(c, issue)
	if !ok {
		return Repo{}, IssueComment{}, User{}, false
	}
	u := c.MustGet("user").(User)
	allowed := cm.AuthorID == u.ID
	if !allowed {
		var err error
		allowed, err = s.canPush(repo, u.ID)
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "access check failed"})
			return Repo{}, IssueComment{}, User{}, false
		}
	}
	if !allowed {
		c.JSON(http.StatusForbidden, gin.H{"error": "only the author or a repo member can change this comment"})
		return Repo{}, IssueComment{}, User{}, false
	}
	return repo, cm, u, true
}

// updateComment changes a comment's body.
func (s *server) updateComment(c *gin.Context) {
	repo, cm, u, ok := s.editableComment(c)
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
	if err := s.db.Model(&IssueComment{}).Where("id = ?", cm.ID).Updates(map[string]any{"body": in.Body, "updated_at": time.Now()}).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not update comment"})
		return
	}
	s.audit(AuditEvent{Event: "comment.update", Actor: u.Name, Repo: repo.Name, Status: http.StatusOK, IP: clientAddr(c.Request)})
	if err := s.db.First(&cm, cm.ID).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not load comment"})
		return
	}
	views, err := s.commentViews([]IssueComment{cm})
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not load comment"})
		return
	}
	c.JSON(http.StatusOK, views[0])
}

// deleteComment removes a comment.
func (s *server) deleteComment(c *gin.Context) {
	repo, cm, u, ok := s.editableComment(c)
	if !ok {
		return
	}
	err := s.db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Delete(&IssueComment{}, cm.ID).Error; err != nil || cm.ThreadID == nil {
			return err
		}
		// A thread goes with its last comment.
		return tx.Exec(`DELETE FROM review_threads t WHERE t.id = ?
			AND NOT EXISTS (SELECT 1 FROM issue_comments c WHERE c.thread_id = t.id)`, *cm.ThreadID).Error
	})
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not delete comment"})
		return
	}
	s.audit(AuditEvent{Event: "comment.delete", Actor: u.Name, Repo: repo.Name, Status: http.StatusNoContent, IP: clientAddr(c.Request)})
	c.Status(http.StatusNoContent)
}
