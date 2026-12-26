package main

import (
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
)

const (
	// maxGitBodyBytes caps a request body on the git endpoints. It is also
	// given to git as receive.maxInputSize, so a pack is refused the same way.
	maxGitBodyBytes = 100 << 20 // 100 MiB

	// pushTimeout bounds one push: sending the pack and getting git's answer.
	pushTimeout = 10 * time.Minute

	// auditRetention is how long audit events are kept.
	auditRetention = 90 * 24 * time.Hour

	// maxAuditPage is the most events one audit request returns.
	maxAuditPage = 500
)

// limitGitBody caps request bodies on the git endpoints.
func limitGitBody() gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxGitBodyBytes)
		c.Next()
	}
}

// pruneAudit deletes audit events older than auditRetention.
func (s *server) pruneAudit(now time.Time) error {
	return s.db.Where("at < ?", now.Add(-auditRetention)).Delete(&AuditEvent{}).Error
}

// auditRetentionLoop prunes once at start and then daily, until the process exits.
func (s *server) auditRetentionLoop() {
	for {
		if err := s.pruneAudit(time.Now()); err != nil {
			slog.Warn("audit prune failed", "error", err)
		}
		time.Sleep(24 * time.Hour)
	}
}

// listAudit returns the newest audit events for one repo. Owner only, because
// the events include client addresses.
func (s *server) listAudit(c *gin.Context) {
	repo, ok := s.ownedRepo(c)
	if !ok {
		return
	}
	limit := maxAuditPage
	if raw := c.Query("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 {
			c.JSON(http.StatusBadRequest, gin.H{"error": "invalid limit"})
			return
		}
		if n < limit {
			limit = n
		}
	}
	var events []AuditEvent
	if err := s.db.Where("repo = ?", repo.Name).Order("id DESC").Limit(limit).Find(&events).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not read audit log"})
		return
	}
	if events == nil {
		events = []AuditEvent{}
	}
	c.JSON(http.StatusOK, events)
}

// forwardedFromLocalRelay returns the client address a local relay reports in
// X-Forwarded-For. It is used only when the connection comes from 127.0.0.1,
// the Super Matrix relay on the box. The relay appends the address it saw, so
// the last entry is the one used. Anything else falls back to the peer.
func forwardedFromLocalRelay(r *http.Request, peer string) string {
	if peer != "127.0.0.1" {
		return peer
	}
	xff := r.Header.Get("X-Forwarded-For")
	if xff == "" {
		return peer
	}
	parts := strings.Split(xff, ",")
	last := strings.TrimSpace(parts[len(parts)-1])
	if last == "" {
		return peer
	}
	return last
}
