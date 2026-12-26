package main

// Delivery API: ping a hook, read its delivery log, and redeliver an event.
//
//	POST /api/repos/:name/webhooks/:id/ping                      202
//	GET  /api/repos/:name/webhooks/:id/deliveries?status=&limit= newest first
//	POST /api/repos/:name/webhooks/:id/deliveries/:did/redeliver 202

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

type attemptJSON struct {
	Attempt    int       `json:"attempt"`
	At         time.Time `json:"at"`
	Status     int       `json:"status"`
	DurationMS int       `json:"duration_ms"`
	Error      string    `json:"error"`
	Response   string    `json:"response_body"`
}

type deliveryJSON struct {
	ID            uint          `json:"id"`
	EventID       string        `json:"event_id"`
	EventType     string        `json:"event_type"`
	Seq           int64         `json:"seq"`
	State         string        `json:"state"`
	Attempts      int           `json:"attempt_count"`
	NextAttemptAt time.Time     `json:"next_attempt_at"`
	LastStatus    *int          `json:"last_status"`
	LastError     *string       `json:"last_error"`
	CreatedAt     time.Time     `json:"created_at"`
	Log           []attemptJSON `json:"attempts"`
}

// pingWebhook queues a ping to one hook. The worker sends it like any delivery.
func (s *server) pingWebhook(c *gin.Context) {
	repo, ok := s.ownedRepo(c)
	if !ok {
		return
	}
	h, ok := s.webhookFor(c, repo)
	if !ok {
		return
	}
	if !h.Active {
		c.JSON(http.StatusConflict, gin.H{"error": "webhook is disabled"})
		return
	}
	actor := c.MustGet("user").(User).Name
	body, err := s.pingBody(repo, actor, h.ID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not queue ping"})
		return
	}
	var env eventEnvelope
	if err := json.Unmarshal(body, &env); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not queue ping"})
		return
	}
	text := string(body)
	now := s.clockNow()
	d := webhookDelivery{WebhookID: h.ID, EventID: env.ID, EventType: "ping", Seq: env.Seq, Body: &text,
		State: "pending", NextAttemptAt: now, CreatedAt: now, UpdatedAt: now}
	if err := s.db.Create(&d).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not queue ping"})
		return
	}
	c.JSON(http.StatusAccepted, gin.H{"delivery_id": d.ID, "event_id": env.ID})
}

// listDeliveries returns a hook's delivery log, newest first, with each attempt.
func (s *server) listDeliveries(c *gin.Context) {
	repo, ok := s.ownedRepo(c)
	if !ok {
		return
	}
	h, ok := s.webhookFor(c, repo)
	if !ok {
		return
	}
	limit, okLimit := parseQueryInt(c.Query("limit"), 100, 500)
	status := c.Query("status")
	if !okLimit || limit < 1 || (status != "" && status != "pending" && status != "delivered" && status != "failed") {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid limit or status"})
		return
	}
	q := s.db.Where("webhook_id = ?", h.ID)
	if status != "" {
		q = q.Where("state = ?", status)
	}
	var rows []webhookDelivery
	if err := q.Order("id DESC").Limit(limit).Find(&rows).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not read deliveries"})
		return
	}
	ids := make([]uint, 0, len(rows))
	for _, r := range rows {
		ids = append(ids, r.ID)
	}
	var attempts []webhookAttempt
	if len(ids) > 0 {
		if err := s.db.Where("delivery_id IN ?", ids).Order("id").Find(&attempts).Error; err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "could not read deliveries"})
			return
		}
	}
	byDelivery := map[uint][]attemptJSON{}
	for _, a := range attempts {
		byDelivery[a.DeliveryID] = append(byDelivery[a.DeliveryID], attemptJSON{Attempt: a.Attempt, At: a.At,
			Status: a.Status, DurationMS: a.DurationMS, Error: a.Error, Response: a.ResponseBody})
	}
	out := make([]deliveryJSON, 0, len(rows))
	for _, r := range rows {
		log := byDelivery[r.ID]
		if log == nil {
			log = []attemptJSON{}
		}
		out = append(out, deliveryJSON{ID: r.ID, EventID: r.EventID, EventType: r.EventType, Seq: r.Seq,
			State: r.State, Attempts: r.Attempts, NextAttemptAt: r.NextAttemptAt, LastStatus: r.LastStatus,
			LastError: r.LastError, CreatedAt: r.CreatedAt, Log: log})
	}
	c.JSON(http.StatusOK, out)
}

// redeliver sends the same event (same event id) to the hook again. The
// delivery goes back to the queue with a fresh attempt count.
func (s *server) redeliver(c *gin.Context) {
	repo, ok := s.ownedRepo(c)
	if !ok {
		return
	}
	h, ok := s.webhookFor(c, repo)
	if !ok {
		return
	}
	if !h.Active {
		c.JSON(http.StatusConflict, gin.H{"error": "webhook is disabled"})
		return
	}
	did, err := strconv.ParseUint(c.Param("did"), 10, 63)
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "delivery not found"})
		return
	}
	var d webhookDelivery
	if err := s.db.Where("id = ? AND webhook_id = ?", did, h.ID).First(&d).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			c.JSON(http.StatusNotFound, gin.H{"error": "delivery not found"})
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not redeliver"})
		return
	}
	now := s.clockNow()
	if err := s.db.Model(&webhookDelivery{}).Where("id = ?", d.ID).Updates(map[string]any{
		"state": "pending", "attempts": 0, "next_attempt_at": now, "last_error": nil, "updated_at": now,
	}).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not redeliver"})
		return
	}
	c.JSON(http.StatusAccepted, gin.H{"delivery_id": d.ID, "event_id": d.EventID})
}
