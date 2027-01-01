package main

// Notifications. Three things feed the same event pipeline as webhooks:
//
//   - runners report results with a per-repo report key (status.success and
//     status.failure);
//   - the reminder loop watches card dates (card.due_soon and card.overdue);
//   - everything forge already records (push, pull requests, issues, ...).
//
// A user's rules pick which events become notifications for them. A
// notification shows in their list and is pushed to their browsers (push.go).
// Webhooks and the event feed carry the same events.

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	_ "time/tzdata" // reminder time zones work without a system database

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

const (
	maxRulesPerUser     = 100
	maxReportKeys       = 20
	maxReportsPerMinute = 60
	maxReminderDays     = 10
	maxReminderDay      = 365
	notificationKeep    = 30 * 24 * time.Hour
)

type reportKey struct {
	ID         uint       `gorm:"primaryKey" json:"id"`
	RepoID     uint       `json:"-"`
	Name       string     `json:"name"`
	KeyHash    string     `json:"-"`
	CreatedAt  time.Time  `json:"created_at"`
	LastUsedAt *time.Time `json:"last_used_at"`
}

type reminderSettings struct {
	RepoID   uint `gorm:"primaryKey"`
	Days     string
	Overdue  bool
	Hour     int
	Timezone string
}

func (reminderSettings) TableName() string { return "repo_reminders" }

// defaultReminders apply to a repo that has not set its own.
func defaultReminders(repoID uint) reminderSettings {
	return reminderSettings{RepoID: repoID, Days: "1,0", Overdue: true, Hour: 9, Timezone: "UTC"}
}

type notifyRule struct {
	ID        uint `gorm:"primaryKey"`
	UserID    uint
	RepoID    uint
	Events    string
	Context   string
	CreatedAt time.Time
}

type notification struct {
	ID            uint       `gorm:"primaryKey" json:"id"`
	UserID        uint       `json:"-"`
	RepoID        uint       `json:"-"`
	Type          string     `json:"type"`
	Title         string     `json:"title"`
	Body          string     `json:"body"`
	URL           string     `gorm:"column:url" json:"url"`
	CreatedAt     time.Time  `json:"created_at"`
	ReadAt        *time.Time `json:"read_at"`
	Pushed        bool       `json:"-"`
	Attempts      int        `json:"-"`
	NextAttemptAt time.Time  `json:"-"`
}

// statusEventData is the data of status.success and status.failure.
type statusEventData struct {
	Context     string `json:"context"`
	State       string `json:"state"`
	Description string `json:"description"`
	URL         string `json:"url"`
	SHA         string `json:"sha"`
}

// cardEventData is the data of card.due_soon and card.overdue. DaysLeft is
// negative once the date has passed.
type cardEventData struct {
	Number   uint   `json:"number"`
	Title    string `json:"title"`
	Due      string `json:"due"`
	DaysLeft int    `json:"days_left"`
	Column   string `json:"column"`
}

// notificationFor builds the title, body and link of an event's notification.
func notificationFor(repo string, env eventEnvelope, data any) (title, body, link string) {
	link = "/r/" + url.PathEscape(repo)
	title, body = repo+": "+env.Type, env.Text
	switch d := data.(type) {
	case statusEventData:
		word := "succeeded"
		if d.State == "failure" {
			word = "failed"
		}
		title = repo + ": " + d.Context + " " + word
		if d.Description != "" {
			body = d.Description
		}
		if d.URL != "" {
			link = d.URL
		}
	case cardEventData:
		title = repo + ": #" + strconv.FormatUint(uint64(d.Number), 10) + " " + dueWords(d.DaysLeft)
		body = d.Title + " (" + d.Due + ")"
		link += "/board"
	}
	return truncateRunes(title, 120), truncateRunes(body, 300), link
}

func dueWords(daysLeft int) string {
	switch {
	case daysLeft < 0:
		return "is overdue"
	case daysLeft == 0:
		return "is due today"
	case daysLeft == 1:
		return "is due tomorrow"
	}
	return "is due in " + strconv.Itoa(daysLeft) + " days"
}

// queueNotifications adds a notification for each user with a rule that wants
// the event. It runs in the event's transaction. Access is checked here, so a
// removed member of a private repo hears nothing more, and a user with several
// matching rules is told once.
func (s *server) queueNotifications(tx *gorm.DB, repo Repo, ev pendingEvent, env eventEnvelope) error {
	var rules []notifyRule
	err := tx.Raw(`SELECT r.* FROM notify_rules r
		JOIN users u ON u.id = r.user_id AND u.disabled_at IS NULL
		JOIN repos p ON p.id = r.repo_id
		WHERE r.repo_id = ? AND (p.is_private = false OR p.owner_id = r.user_id
			OR EXISTS (SELECT 1 FROM repo_members m WHERE m.repo_id = p.id AND m.user_id = r.user_id))
		ORDER BY r.id`, repo.ID).Scan(&rules).Error
	if err != nil || len(rules) == 0 {
		return err
	}
	title, body, link := notificationFor(repo.Name, env, ev.Data)
	now := s.clockNow()
	told := map[uint]bool{}
	for _, r := range rules {
		if told[r.UserID] || !ruleMatches(r, ev) {
			continue
		}
		told[r.UserID] = true
		n := notification{UserID: r.UserID, RepoID: repo.ID, Type: env.Type, Title: title, Body: body,
			URL: link, CreatedAt: now, NextAttemptAt: now}
		if err := tx.Create(&n).Error; err != nil {
			return err
		}
	}
	return nil
}

// ruleMatches reports whether a rule wants an event. The context pattern
// narrows only status events.
func ruleMatches(r notifyRule, ev pendingEvent) bool {
	if !slices.Contains(splitList(r.Events), ev.Type) {
		return false
	}
	if d, ok := ev.Data.(statusEventData); ok && r.Context != "" {
		match, err := path.Match(r.Context, d.Context)
		return err == nil && match
	}
	return true
}

// ---- Rules and the notification list ----

type ruleJSON struct {
	ID      uint     `json:"id"`
	Repo    string   `json:"repo"`
	Events  []string `json:"events"`
	Context string   `json:"context"`
}

func (s *server) listRules(c *gin.Context) {
	u := c.MustGet("user").(User)
	var rows []struct {
		ID      uint
		Events  string
		Context string
		Repo    string
	}
	err := s.db.Raw(`SELECT r.id, r.events, r.context, p.name AS repo FROM notify_rules r JOIN repos p ON p.id = r.repo_id
		WHERE r.user_id = ? ORDER BY p.name, r.id`, u.ID).Scan(&rows).Error
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not list rules"})
		return
	}
	out := []ruleJSON{}
	for _, r := range rows {
		out = append(out, ruleJSON{ID: r.ID, Repo: r.Repo, Events: splitList(r.Events), Context: r.Context})
	}
	c.JSON(http.StatusOK, out)
}

func (s *server) createRule(c *gin.Context) {
	u := c.MustGet("user").(User)
	var in struct {
		Repo    string   `json:"repo"`
		Events  []string `json:"events"`
		Context string   `json:"context"`
	}
	if err := c.ShouldBindJSON(&in); err != nil || !nameRe.MatchString(in.Repo) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "repo and events are required"})
		return
	}
	events, err := normalizeEvents(in.Events)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	if in.Context != "" {
		if _, err := path.Match(in.Context, ""); err != nil || len(in.Context) > 100 {
			c.JSON(http.StatusBadRequest, gin.H{"error": "invalid context pattern"})
			return
		}
	}
	var repo Repo
	if err := s.db.Where("name = ?", in.Repo).First(&repo).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "repo not found"})
		return
	}
	if repo.Private && repo.OwnerID != u.ID {
		member, err := s.canPush(repo, u.ID)
		if err != nil || !member {
			c.JSON(http.StatusNotFound, gin.H{"error": "repo not found"})
			return
		}
	}
	var n int64
	if err := s.db.Model(&notifyRule{}).Where("user_id = ?", u.ID).Count(&n).Error; err != nil || n >= maxRulesPerUser {
		c.JSON(http.StatusConflict, gin.H{"error": "too many rules"})
		return
	}
	r := notifyRule{UserID: u.ID, RepoID: repo.ID, Events: strings.Join(events, ","), Context: in.Context, CreatedAt: time.Now()}
	if err := s.db.Create(&r).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not create rule"})
		return
	}
	c.JSON(http.StatusCreated, ruleJSON{ID: r.ID, Repo: repo.Name, Events: events, Context: r.Context})
}

func (s *server) deleteRule(c *gin.Context) {
	s.deleteOwn(c, &notifyRule{}, "rule")
}

// deleteOwn deletes the row :id of model if it belongs to the caller.
func (s *server) deleteOwn(c *gin.Context, model any, what string) {
	u := c.MustGet("user").(User)
	id, ok := pathID(c, "id")
	if !ok {
		return
	}
	res := s.db.Where("id = ? AND user_id = ?", id, u.ID).Delete(model)
	if res.Error != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not delete " + what})
		return
	}
	if res.RowsAffected == 0 {
		c.JSON(http.StatusNotFound, gin.H{"error": what + " not found"})
		return
	}
	c.Status(http.StatusNoContent)
}

// visibleNotifications limits a query to the user's notifications for repos
// they can still read.
func (s *server) visibleNotifications(userID uint) *gorm.DB {
	return s.db.Model(&notification{}).Where(`user_id = ? AND repo_id IN (SELECT id FROM repos p
		WHERE p.is_private = false OR p.owner_id = ? OR EXISTS
		(SELECT 1 FROM repo_members m WHERE m.repo_id = p.id AND m.user_id = ?))`, userID, userID, userID)
}

func (s *server) listNotifications(c *gin.Context) {
	u := c.MustGet("user").(User)
	list := []notification{}
	var unread int64
	if err := s.visibleNotifications(u.ID).Order("id DESC").Limit(100).Find(&list).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not list notifications"})
		return
	}
	if err := s.visibleNotifications(u.ID).Where("read_at IS NULL").Count(&unread).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not list notifications"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"notifications": list, "unread": unread})
}

func (s *server) readNotifications(c *gin.Context) {
	u := c.MustGet("user").(User)
	if err := s.db.Model(&notification{}).Where("user_id = ? AND read_at IS NULL", u.ID).
		Update("read_at", s.clockNow()).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not mark as read"})
		return
	}
	c.Status(http.StatusNoContent)
}

// ---- Report keys and runner reports ----

func (s *server) listReportKeys(c *gin.Context) {
	repo, ok := s.ownedRepo(c)
	if !ok {
		return
	}
	keys := []reportKey{}
	if err := s.db.Where("repo_id = ?", repo.ID).Order("id").Find(&keys).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not list report keys"})
		return
	}
	c.JSON(http.StatusOK, keys)
}

// createReportKey makes a key that can only post reports to this repo. The
// plain key is returned once.
func (s *server) createReportKey(c *gin.Context) {
	repo, ok := s.ownedRepo(c)
	if !ok {
		return
	}
	var in struct {
		Name string `json:"name"`
	}
	if err := c.ShouldBindJSON(&in); err != nil || !nameRe.MatchString(in.Name) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid key name"})
		return
	}
	var n int64
	if err := s.db.Model(&reportKey{}).Where("repo_id = ?", repo.ID).Count(&n).Error; err != nil || n >= maxReportKeys {
		c.JSON(http.StatusConflict, gin.H{"error": "too many report keys"})
		return
	}
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not create key"})
		return
	}
	plain := "frk_" + hex.EncodeToString(buf)
	k := reportKey{RepoID: repo.ID, Name: in.Name, KeyHash: hashToken(plain), CreatedAt: time.Now()}
	if err := s.db.Create(&k).Error; err != nil {
		c.JSON(http.StatusConflict, gin.H{"error": "a key with this name already exists"})
		return
	}
	u := c.MustGet("user").(User)
	s.audit(AuditEvent{Event: "report_key.create", Actor: u.Name, Repo: repo.Name, Subject: k.Name, Status: http.StatusCreated, IP: clientAddr(c.Request)})
	c.JSON(http.StatusCreated, gin.H{"id": k.ID, "name": k.Name, "key": plain})
}

func (s *server) deleteReportKey(c *gin.Context) {
	repo, ok := s.ownedRepo(c)
	if !ok {
		return
	}
	id, ok := pathID(c, "id")
	if !ok {
		return
	}
	res := s.db.Where("id = ? AND repo_id = ?", id, repo.ID).Delete(&reportKey{})
	if res.Error != nil || res.RowsAffected == 0 {
		c.JSON(http.StatusNotFound, gin.H{"error": "report key not found"})
		return
	}
	u := c.MustGet("user").(User)
	s.audit(AuditEvent{Event: "report_key.delete", Actor: u.Name, Repo: repo.Name, Status: http.StatusNoContent, IP: clientAddr(c.Request)})
	c.Status(http.StatusNoContent)
}

// report records a runner result. It is outside the login gate (auth.go), so it
// checks its own key, which is good for this one repo and nothing else.
func (s *server) report(c *gin.Context) {
	ip := clientAddr(c.Request)
	if s.tokenFails.locked(ip) {
		c.JSON(http.StatusTooManyRequests, gin.H{"error": "too many failed attempts, try later"})
		return
	}
	var row struct {
		Name   string
		ID     uint
		RepoID uint
		Repo   string
	}
	key := requestToken(c.Request)
	err := s.db.Raw(`SELECT k.id, k.repo_id, k.name, p.name AS repo FROM report_keys k JOIN repos p ON p.id = k.repo_id
		WHERE k.key_hash = ? AND p.name = ?`, hashToken(key), c.Param("name")).Scan(&row).Error
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not check key"})
		return
	}
	if key == "" || row.ID == 0 {
		s.tokenFails.fail(ip)
		c.JSON(http.StatusUnauthorized, gin.H{"error": "invalid report key"})
		return
	}
	if !s.reports.allow(row.ID, s.clockNow()) {
		c.JSON(http.StatusTooManyRequests, gin.H{"error": "too many reports, slow down"})
		return
	}
	var in statusEventData
	if err := c.ShouldBindJSON(&in); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request"})
		return
	}
	if err := checkReport(&in); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	var repo Repo
	if err := s.db.First(&repo, row.RepoID).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "repo not found"})
		return
	}
	err = s.db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Model(&reportKey{}).Where("id = ?", row.ID).Update("last_used_at", s.clockNow()).Error; err != nil {
			return err
		}
		word := "succeeded"
		if in.State == "failure" {
			word = "failed"
		}
		return s.writeEvents(tx, repo, s.repoPath(repo.Name), row.Name, []pendingEvent{{
			Type: "status." + in.State, Text: in.Context + " " + word + " in " + repo.Name, Data: in,
		}})
	})
	if err != nil {
		slog.Error("report failed", "repo", repo.Name, "error", err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not record report"})
		return
	}
	c.JSON(http.StatusAccepted, gin.H{"status": "accepted"})
}

// checkReport validates a report body and fills in the default context.
func checkReport(in *statusEventData) error {
	if in.State != "success" && in.State != "failure" {
		return errors.New("state must be success or failure")
	}
	if in.Context == "" {
		in.Context = "build"
	}
	if len(in.Context) > 100 || strings.ContainsAny(in.Context, "\r\n\x00") {
		return errors.New("invalid context")
	}
	if len([]rune(in.Description)) > 300 || strings.ContainsRune(in.Description, 0) {
		return errors.New("description is longer than 300 characters")
	}
	if in.SHA != "" && !sha40Re.MatchString(in.SHA) {
		return errors.New("sha must be a commit id")
	}
	if in.URL != "" {
		u, err := url.Parse(in.URL)
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil || len(in.URL) > 2048 {
			return errors.New("url must be an http or https URL")
		}
	}
	return nil
}

// ---- Card reminders ----

type reminderJSON struct {
	Days     []int  `json:"days"`
	Overdue  bool   `json:"overdue"`
	Hour     int    `json:"hour"`
	Timezone string `json:"timezone"`
}

func (r reminderSettings) dayList() []int {
	out := []int{}
	for _, f := range splitList(r.Days) {
		if n, err := strconv.Atoi(f); err == nil {
			out = append(out, n)
		}
	}
	return out
}

func (r reminderSettings) view() reminderJSON {
	return reminderJSON{Days: r.dayList(), Overdue: r.Overdue, Hour: r.Hour, Timezone: r.Timezone}
}

func (s *server) reminderSettingsFor(repoID uint) (reminderSettings, error) {
	var rows []reminderSettings
	if err := s.db.Where("repo_id = ?", repoID).Limit(1).Find(&rows).Error; err != nil {
		return reminderSettings{}, err
	}
	if len(rows) == 0 {
		return defaultReminders(repoID), nil
	}
	return rows[0], nil
}

func (s *server) getReminders(c *gin.Context) {
	repo, ok := s.readableRepo(c)
	if !ok {
		return
	}
	r, err := s.reminderSettingsFor(repo.ID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not load reminders"})
		return
	}
	c.JSON(http.StatusOK, r.view())
}

func (s *server) setReminders(c *gin.Context) {
	repo, ok := s.ownedRepo(c)
	if !ok {
		return
	}
	var in reminderJSON
	if err := c.ShouldBindJSON(&in); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request"})
		return
	}
	slices.Sort(in.Days)
	in.Days = slices.Compact(in.Days)
	slices.Reverse(in.Days)
	days := []string{}
	for _, d := range in.Days {
		if d < 0 || d > maxReminderDay {
			c.JSON(http.StatusBadRequest, gin.H{"error": "days must be 0 to 365"})
			return
		}
		days = append(days, strconv.Itoa(d))
	}
	if len(days) > maxReminderDays {
		c.JSON(http.StatusBadRequest, gin.H{"error": "at most 10 reminder days"})
		return
	}
	if in.Hour < 0 || in.Hour > 23 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "hour must be 0 to 23"})
		return
	}
	if _, err := time.LoadLocation(in.Timezone); err != nil || in.Timezone == "" || in.Timezone == "Local" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "unknown time zone"})
		return
	}
	row := reminderSettings{RepoID: repo.ID, Days: strings.Join(days, ","), Overdue: in.Overdue, Hour: in.Hour, Timezone: in.Timezone}
	if err := s.db.Save(&row).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not save reminders"})
		return
	}
	c.JSON(http.StatusOK, row.view())
}

// sendReminders emits the card reminders that are due at now. A card counts
// while its issue is open and it is not in the done column. Each reminder is
// recorded with its event, so it fires once per card and date.
func (s *server) sendReminders(now time.Time) error {
	var cards []struct {
		CardID       uint
		RepoID       uint
		Number       uint
		Title        string
		ColumnName   string
		ScheduledFor time.Time
	}
	// The date limit covers the longest lead time, with a day for time zones.
	err := s.db.Raw(`SELECT c.id AS card_id, i.repo_id, i.number, i.title, col.name AS column_name, c.scheduled_for
		FROM board_cards c
		JOIN issues i ON i.id = c.issue_id AND i.state = 'open'
		JOIN board_columns col ON col.id = c.column_id AND NOT col.is_done
		WHERE c.scheduled_for IS NOT NULL AND c.scheduled_for <= ?
		ORDER BY c.scheduled_for, c.id`, now.AddDate(0, 0, maxReminderDay+1)).Scan(&cards).Error
	if err != nil {
		return err
	}
	settings := map[uint]reminderSettings{}
	for _, cd := range cards {
		set, ok := settings[cd.RepoID]
		if !ok {
			if set, err = s.reminderSettingsFor(cd.RepoID); err != nil {
				return err
			}
			settings[cd.RepoID] = set
		}
		loc, err := time.LoadLocation(set.Timezone)
		if err != nil {
			loc = time.UTC
		}
		local := now.In(loc)
		if local.Hour() < set.Hour {
			continue
		}
		y, m, d := local.Date()
		left := int(cd.ScheduledFor.Sub(time.Date(y, m, d, 0, 0, 0, 0, time.UTC)).Hours() / 24)
		typ, kind := "card.due_soon", "due:"+strconv.Itoa(left)
		switch {
		case left < 0:
			if !set.Overdue {
				continue
			}
			typ, kind = "card.overdue", "overdue"
		case !slices.Contains(set.dayList(), left):
			continue
		}
		due := cd.ScheduledFor.Format("2006-01-02")
		err = s.db.Transaction(func(tx *gorm.DB) error {
			res := tx.Exec("INSERT INTO card_reminders_sent (card_id, due, kind) VALUES (?, ?, ?) ON CONFLICT DO NOTHING", cd.CardID, due, kind)
			if res.Error != nil || res.RowsAffected == 0 {
				return res.Error
			}
			var repo Repo
			if err := tx.First(&repo, cd.RepoID).Error; err != nil {
				return err
			}
			return s.writeEvents(tx, repo, s.repoPath(repo.Name), "forge", []pendingEvent{{
				Type: typ,
				Text: "#" + strconv.FormatUint(uint64(cd.Number), 10) + " " + cd.Title + " " + dueWords(left) + " in " + repo.Name,
				Data: cardEventData{Number: cd.Number, Title: cd.Title, Due: due, DaysLeft: left, Column: cd.ColumnName},
			}})
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// reminderLoop checks card dates every minute.
func (s *server) reminderLoop() {
	for {
		if err := s.sendReminders(s.clockNow()); err != nil {
			slog.Warn("card reminders failed", "error", err)
		}
		time.Sleep(time.Minute)
	}
}

// reportLimiter counts the reports of each key in the current minute. The zero
// value is ready to use.
type reportLimiter struct {
	mu     sync.Mutex
	minute int64
	counts map[uint]int
}

func (l *reportLimiter) allow(key uint, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if m := now.Unix() / 60; m != l.minute || l.counts == nil {
		l.minute, l.counts = m, map[uint]int{}
	}
	l.counts[key]++
	return l.counts[key] <= maxReportsPerMinute
}

// notifyRoutes adds the notification endpoints to the API group.
func (s *server) notifyRoutes(api *gin.RouterGroup) {
	api.POST("/repos/:name/report", s.report)
	api.GET("/repos/:name/report-keys", s.requireUser(), s.listReportKeys)
	api.POST("/repos/:name/report-keys", s.requireUser(), s.createReportKey)
	api.DELETE("/repos/:name/report-keys/:id", s.requireUser(), s.deleteReportKey)
	api.GET("/repos/:name/reminders", s.getReminders)
	api.PUT("/repos/:name/reminders", s.requireUser(), s.setReminders)
	api.GET("/notify/rules", s.requireUser(), s.listRules)
	api.POST("/notify/rules", s.requireUser(), s.createRule)
	api.DELETE("/notify/rules/:id", s.requireUser(), s.deleteRule)
	api.GET("/notifications", s.requireUser(), s.listNotifications)
	api.POST("/notifications/read", s.requireUser(), s.readNotifications)
	api.GET("/push/key", s.requireUser(), s.getPushKey)
	api.GET("/push/subscriptions", s.requireUser(), s.listSubscriptions)
	api.POST("/push/subscriptions", s.requireUser(), s.addSubscription)
	api.DELETE("/push/subscriptions/:id", s.requireUser(), s.deleteSubscription)
	api.POST("/push/test", s.requireUser(), s.testPush)
}
