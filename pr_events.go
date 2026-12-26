package main

// Events for pull requests and issues, and the compare endpoint. Pull requests
// are issue rows (see pulls.go), so their payloads are built from the same rows.

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

// pullEventData is the data of pull_request.* events (schemas/pull-request.schema.json).
type pullEventData struct {
	Number          uint      `json:"number"`
	Title           string    `json:"title"`
	Body            string    `json:"body"`
	State           string    `json:"state"`
	Author          string    `json:"author"`
	Head            string    `json:"head"`
	Base            string    `json:"base"`
	HeadSHA         string    `json:"head_sha"`
	BaseSHA         string    `json:"base_sha"`
	PreviousHeadSHA *string   `json:"previous_head_sha,omitempty"`
	MergeStrategy   *string   `json:"merge_strategy,omitempty"`
	MergeCommit     *string   `json:"merge_commit,omitempty"`
	MergedBy        *string   `json:"merged_by,omitempty"`
	UpdatedAt       time.Time `json:"updated_at"`
}

// issueEventData is the data of issue.* events (schemas/issue.schema.json).
type issueEventData struct {
	Number    uint       `json:"number"`
	Title     string     `json:"title"`
	Body      string     `json:"body"`
	State     string     `json:"state"`
	Author    string     `json:"author"`
	Labels    []string   `json:"labels"`
	Assignees []string   `json:"assignees"`
	ClosedAt  *time.Time `json:"closed_at"`
}

// compareURL is the API address of a compare between two revisions.
func (s *server) compareURL(name, base, head string) string {
	host := s.publicHostname
	if host == "" {
		host = "localhost"
	}
	return "https://" + host + "/api/repos/" + name + "/compare?base=" + url.QueryEscape(base) + "&head=" + url.QueryEscape(head)
}

// pullData builds the payload of a pull request from its rows and the current
// branch tips. A merged pull request reports the tips it merged.
func (s *server) pullData(tx *gorm.DB, dir string, issue Issue, pr PullRequest) (pullEventData, error) {
	var author User
	if err := tx.First(&author, issue.AuthorID).Error; err != nil {
		return pullEventData{}, err
	}
	d := pullEventData{
		Number: issue.Number, Title: issue.Title, Body: issue.Body, State: issue.State,
		Author: author.Name, Head: pr.HeadRef, Base: pr.BaseRef, UpdatedAt: issue.UpdatedAt,
	}
	d.HeadSHA, _ = branchSHA(dir, pr.HeadRef)
	d.BaseSHA, _ = branchSHA(dir, pr.BaseRef)
	if pr.MergedAt != nil {
		d.State = "merged"
		d.HeadSHA = derefString(pr.MergedHeadSHA)
		d.BaseSHA = derefString(pr.MergedBaseSHA)
		d.MergeStrategy = pr.MergeStrategy
		d.MergeCommit = pr.MergeCommit
		if pr.MergedByID != nil {
			var by User
			if err := tx.First(&by, *pr.MergedByID).Error; err != nil {
				return pullEventData{}, err
			}
			name := by.Name
			d.MergedBy = &name
		}
	}
	return d, nil
}

// pullEvent returns one pull_request event for an issue row, read inside tx.
func (s *server) pullEvent(tx *gorm.DB, dir string, issueID uint, typ, text string, previous *string) (pendingEvent, error) {
	var issue Issue
	if err := tx.First(&issue, issueID).Error; err != nil {
		return pendingEvent{}, err
	}
	var pr PullRequest
	if err := tx.First(&pr, "issue_id = ?", issueID).Error; err != nil {
		return pendingEvent{}, err
	}
	d, err := s.pullData(tx, dir, issue, pr)
	if err != nil {
		return pendingEvent{}, err
	}
	d.PreviousHeadSHA = previous
	return pendingEvent{Type: typ, Text: text, Data: d}, nil
}

// pullUpdatedEvents returns pull_request.updated for every open pull request
// whose head branch just moved from oldSHA to a new tip. Callers check that the
// head commit changed. Pull requests are not updated by other changes.
func (s *server) pullUpdatedEvents(tx *gorm.DB, repo Repo, dir, branch, oldSHA string) ([]pendingEvent, error) {
	var issueIDs []uint
	if err := tx.Table("pull_requests p").
		Joins("JOIN issues i ON i.id = p.issue_id").
		Where("p.repo_id = ? AND p.head_ref = ? AND i.state = 'open' AND p.merged_at IS NULL", repo.ID, branch).
		Order("i.number").Pluck("p.issue_id", &issueIDs).Error; err != nil {
		return nil, err
	}
	var evs []pendingEvent
	for _, id := range issueIDs {
		prev := oldSHA
		ev, err := s.pullEvent(tx, dir, id, "pull_request.updated", "updated pull request in "+repo.Name, &prev)
		if err != nil {
			return nil, err
		}
		evs = append(evs, ev)
	}
	return evs, nil
}

// issueEvent returns one issue event for an issue row, read inside tx.
func (s *server) issueEvent(tx *gorm.DB, issue Issue, typ, text string) (pendingEvent, error) {
	var author User
	if err := tx.First(&author, issue.AuthorID).Error; err != nil {
		return pendingEvent{}, err
	}
	labels := []string{}
	if err := tx.Model(&IssueLabel{}).Where("issue_id = ?", issue.ID).Order("name").Pluck("name", &labels).Error; err != nil {
		return pendingEvent{}, err
	}
	assignees := []string{}
	if err := tx.Model(&IssueAssignee{}).Joins("JOIN users ON users.id = issue_assignees.user_id").
		Where("issue_assignees.issue_id = ?", issue.ID).Order("users.name").Pluck("users.name", &assignees).Error; err != nil {
		return pendingEvent{}, err
	}
	d := issueEventData{Number: issue.Number, Title: issue.Title, Body: issue.Body, State: issue.State,
		Author: author.Name, Labels: labels, Assignees: assignees, ClosedAt: issue.ClosedAt}
	return pendingEvent{Type: typ, Text: text, Data: d}, nil
}

// compareRefs serves GET /api/repos/:name/compare?base=&head=: the commits
// and files from base to head (the files since their merge base).
func (s *server) compareRefs(c *gin.Context) {
	repo, ok := s.readableRepo(c)
	if !ok {
		return
	}
	base, head := c.Query("base"), c.Query("head")
	if !refRe.MatchString(base) || !refRe.MatchString(head) || strings.Contains(base, "..") || strings.Contains(head, "..") {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid base or head"})
		return
	}
	dir := s.repoPath(repo.Name)
	if _, ok := mergeBaseOf(dir, base, head); !ok {
		c.JSON(http.StatusNotFound, gin.H{"error": "ref not found"})
		return
	}
	files, err := changedFiles(dir, base+"..."+head)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not compare"})
		return
	}
	commits, count, trunc, err := commitsIn(dir, base+".."+head)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not compare"})
		return
	}
	capped, ftrunc := capFiles(files)
	c.JSON(http.StatusOK, gin.H{
		"base": base, "head": head,
		"commit_count": count, "commits": commits, "commits_truncated": trunc,
		"files": capped, "files_truncated": ftrunc, "directories": directoriesOf(files),
	})
}

// closedEvent records that an issue or pull request was closed. A pull request
// closed through the issue endpoint reports pull_request.closed.
func (s *server) closedEvent(tx *gorm.DB, repo Repo, issueID uint, actor string) error {
	var issue Issue
	if err := tx.First(&issue, issueID).Error; err != nil {
		return err
	}
	var prCount int64
	if err := tx.Model(&PullRequest{}).Where("issue_id = ?", issueID).Count(&prCount).Error; err != nil {
		return err
	}
	dir := s.repoPath(repo.Name)
	if prCount > 0 {
		ev, err := s.pullEvent(tx, dir, issueID, "pull_request.closed", fmt.Sprintf("%s closed pull request #%d in %s", actor, issue.Number, repo.Name), nil)
		if err != nil {
			return err
		}
		return s.writeEvents(tx, repo, dir, actor, []pendingEvent{ev})
	}
	ev, err := s.issueEvent(tx, issue, "issue.closed", fmt.Sprintf("%s closed issue #%d in %s", actor, issue.Number, repo.Name))
	if err != nil {
		return err
	}
	return s.writeEvents(tx, repo, dir, actor, []pendingEvent{ev})
}
