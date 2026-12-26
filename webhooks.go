package main

// Webhook management: the owner of a repo creates, lists, changes, rotates and
// deletes its webhooks. Every route is also a forge CLI command (client_webhook.go).
// Delivery of events to a webhook is a separate step.
//
//	GET    /api/repos/:name/webhooks
//	POST   /api/repos/:name/webhooks                    (secret shown once)
//	GET    /api/repos/:name/webhooks/:id
//	PATCH  /api/repos/:name/webhooks/:id
//	DELETE /api/repos/:name/webhooks/:id
//	POST   /api/repos/:name/webhooks/:id/rotate-secret  (new secret shown once)

import (
	"errors"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

// Webhook is one outbound hook of a repo. Its secret is sealed (webhook_secret.go).
type Webhook struct {
	ID                  uint   `gorm:"primaryKey"`
	RepoID              uint   `gorm:"column:repo_id;not null"`
	URL                 string `gorm:"not null"`
	Events              string `gorm:"not null"`
	Branches            string `gorm:"not null"`
	Paths               string `gorm:"not null"`
	Active              bool   `gorm:"not null"`
	SecretEnc           string `gorm:"column:secret_enc;not null"`
	PreviousSecretEnc   *string
	PreviousSecretUntil *time.Time
	CreatedByID         uint `gorm:"column:created_by_id;not null"`
	CreatedAt           time.Time
	UpdatedAt           time.Time
	ConsecutiveFailures int        `gorm:"column:consecutive_failures;not null"`
	FailingSince        *time.Time `gorm:"column:failing_since"`
	LastSuccessAt       *time.Time `gorm:"column:last_success_at"`
	DisabledAt          *time.Time `gorm:"column:disabled_at"`
	DisabledReason      *string    `gorm:"column:disabled_reason"`
}

// webhookJSON is the API shape. It never carries a secret.
type webhookJSON struct {
	ID        uint      `json:"id"`
	URL       string    `json:"url"`
	Events    []string  `json:"events"`
	Branches  []string  `json:"branches"`
	Paths     []string  `json:"paths"`
	Active    bool      `json:"active"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

func webhookView(h Webhook) webhookJSON {
	return webhookJSON{
		ID: h.ID, URL: h.URL, Events: splitList(h.Events), Branches: splitList(h.Branches),
		Paths: splitList(h.Paths), Active: h.Active, CreatedAt: h.CreatedAt, UpdatedAt: h.UpdatedAt,
	}
}

// webhookFor loads the hook named by :id in the repo. Other repos' hooks are not found.
func (s *server) webhookFor(c *gin.Context, repo Repo) (Webhook, bool) {
	id, err := strconv.ParseUint(c.Param("id"), 10, 63)
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "webhook not found"})
		return Webhook{}, false
	}
	var h Webhook
	if err := s.db.Where("id = ? AND repo_id = ?", id, repo.ID).First(&h).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "webhook not found"})
		return Webhook{}, false
	}
	return h, true
}

func (s *server) listWebhooks(c *gin.Context) {
	repo, ok := s.ownedRepo(c)
	if !ok {
		return
	}
	var hooks []Webhook
	if err := s.db.Where("repo_id = ?", repo.ID).Order("id").Find(&hooks).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not list webhooks"})
		return
	}
	out := make([]webhookJSON, 0, len(hooks))
	for _, h := range hooks {
		out = append(out, webhookView(h))
	}
	c.JSON(http.StatusOK, out)
}

func (s *server) showWebhook(c *gin.Context) {
	repo, ok := s.ownedRepo(c)
	if !ok {
		return
	}
	h, ok := s.webhookFor(c, repo)
	if !ok {
		return
	}
	c.JSON(http.StatusOK, webhookView(h))
}

// checkSettings validates the settings in a create or update body. A nil
// result means the field was not given.
func checkSettings(in webhookInput, nets []*net.IPNet) (url, events, branches, paths *string, err error) {
	if in.URL != nil {
		if err := checkHookURL(*in.URL, nets); err != nil {
			return nil, nil, nil, nil, err
		}
		url = in.URL
	}
	if in.Events != nil {
		ev, err := normalizeEvents(*in.Events)
		if err != nil {
			return nil, nil, nil, nil, err
		}
		v := strings.Join(ev, ",")
		events = &v
	}
	if in.Branches != nil {
		g, err := normalizeGlobs(*in.Branches)
		if err != nil {
			return nil, nil, nil, nil, err
		}
		v := strings.Join(g, ",")
		branches = &v
	}
	if in.Paths != nil {
		g, err := normalizeGlobs(*in.Paths)
		if err != nil {
			return nil, nil, nil, nil, err
		}
		v := strings.Join(g, ",")
		paths = &v
	}
	return url, events, branches, paths, nil
}

func (s *server) createWebhook(c *gin.Context) {
	repo, ok := s.ownedRepo(c)
	if !ok {
		return
	}
	if s.webhookBox == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "webhook secrets are not configured on this server"})
		return
	}
	var in webhookInput
	if err := c.ShouldBindJSON(&in); err != nil || in.URL == nil || in.Events == nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "url and events are required"})
		return
	}
	u, ev, br, pa, err := checkSettings(in, s.webhookNets)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	emptyList := ""
	if br == nil {
		br = &emptyList
	}
	if pa == nil {
		pa = &emptyList
	}
	active := true
	if in.Active != nil {
		active = *in.Active
	}
	secret, err := newWebhookSecret()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not create webhook"})
		return
	}
	sealed, err := s.webhookBox.seal(secret)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not create webhook"})
		return
	}
	u0 := c.MustGet("user").(User)
	var hook Webhook
	err = s.db.Transaction(func(tx *gorm.DB) error {
		// Lock the repo row so the per-repo limit holds under concurrent creates.
		if err := tx.Exec("SELECT id FROM repos WHERE id = ? FOR UPDATE", repo.ID).Error; err != nil {
			return err
		}
		var n int64
		if err := tx.Model(&Webhook{}).Where("repo_id = ?", repo.ID).Count(&n).Error; err != nil {
			return err
		}
		if n >= maxHooksPerRepo {
			return errHookLimit
		}
		now := time.Now()
		hook = Webhook{RepoID: repo.ID, URL: *u, Events: *ev, Branches: *br, Paths: *pa, Active: active,
			SecretEnc: sealed, CreatedByID: u0.ID, CreatedAt: now, UpdatedAt: now}
		return tx.Create(&hook).Error
	})
	if errors.Is(err, errHookLimit) {
		c.JSON(http.StatusConflict, gin.H{"error": "a repo can have at most 20 webhooks"})
		return
	}
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not create webhook"})
		return
	}
	s.audit(AuditEvent{Event: "webhook.create", Actor: u0.Name, Repo: repo.Name, Status: http.StatusCreated, IP: clientAddr(c.Request)})
	view := webhookView(hook)
	c.JSON(http.StatusCreated, gin.H{
		"id": view.ID, "url": view.URL, "events": view.Events, "branches": view.Branches,
		"paths": view.Paths, "active": view.Active, "created_at": view.CreatedAt, "updated_at": view.UpdatedAt,
		"secret": secret,
	})
}

var errHookLimit = errors.New("hook limit reached")

func (s *server) updateWebhook(c *gin.Context) {
	repo, ok := s.ownedRepo(c)
	if !ok {
		return
	}
	hook, ok := s.webhookFor(c, repo)
	if !ok {
		return
	}
	var in webhookInput
	if err := c.ShouldBindJSON(&in); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request body"})
		return
	}
	u, ev, br, pa, err := checkSettings(in, s.webhookNets)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	updates := map[string]any{"updated_at": time.Now()}
	if u != nil {
		updates["url"] = *u
	}
	if ev != nil {
		updates["events"] = *ev
	}
	if br != nil {
		updates["branches"] = *br
	}
	if pa != nil {
		updates["paths"] = *pa
	}
	if in.Active != nil {
		updates["active"] = *in.Active
	}
	if err := s.db.Model(&Webhook{}).Where("id = ?", hook.ID).Updates(updates).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not update webhook"})
		return
	}
	actor := c.MustGet("user").(User).Name
	s.audit(AuditEvent{Event: "webhook.update", Actor: actor, Repo: repo.Name, Status: http.StatusOK, IP: clientAddr(c.Request)})
	if err := s.db.First(&hook, hook.ID).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not load webhook"})
		return
	}
	c.JSON(http.StatusOK, webhookView(hook))
}

func (s *server) deleteWebhook(c *gin.Context) {
	repo, ok := s.ownedRepo(c)
	if !ok {
		return
	}
	hook, ok := s.webhookFor(c, repo)
	if !ok {
		return
	}
	if err := s.db.Delete(&Webhook{}, hook.ID).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not delete webhook"})
		return
	}
	s.audit(AuditEvent{Event: "webhook.delete", Actor: c.MustGet("user").(User).Name, Repo: repo.Name, Status: http.StatusNoContent, IP: clientAddr(c.Request)})
	c.Status(http.StatusNoContent)
}

// rotateWebhookSecret issues a new secret. The old one keeps working for 24
// hours (delivery signs with both during that time).
func (s *server) rotateWebhookSecret(c *gin.Context) {
	repo, ok := s.ownedRepo(c)
	if !ok {
		return
	}
	if s.webhookBox == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "webhook secrets are not configured on this server"})
		return
	}
	hook, ok := s.webhookFor(c, repo)
	if !ok {
		return
	}
	secret, err := newWebhookSecret()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not rotate secret"})
		return
	}
	sealed, err := s.webhookBox.seal(secret)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not rotate secret"})
		return
	}
	until := time.Now().Add(24 * time.Hour)
	prev := hook.SecretEnc
	if err := s.db.Model(&Webhook{}).Where("id = ?", hook.ID).Updates(map[string]any{
		"secret_enc": sealed, "previous_secret_enc": prev, "previous_secret_until": until, "updated_at": time.Now(),
	}).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not rotate secret"})
		return
	}
	s.audit(AuditEvent{Event: "webhook.rotate", Actor: c.MustGet("user").(User).Name, Repo: repo.Name, Status: http.StatusOK, IP: clientAddr(c.Request)})
	c.JSON(http.StatusOK, gin.H{"id": hook.ID, "secret": secret, "previous_secret_valid_until": until})
}
