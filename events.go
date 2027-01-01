package main

// Webhook events: the outbox and the pull feed. Each change that the design
// lists writes one row to repo_events inside the transaction of that change.
// The envelope and data shapes are in docs/webhooks/README.md and
// docs/webhooks/schemas. Delivery to hooks is a separate step (not in this file).

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

const (
	eventSchemaVersion = 1
	eventRetention     = 30 * 24 * time.Hour
	eventPageDefault   = 100
	eventPageMax       = 500
	eventWaitMax       = 30 * time.Second
	maxEventText       = 500
)

// feedEventTypes are the types a feed or a hook can carry. ping is sent to one
// hook only and is never stored.
var feedEventTypes = map[string]bool{
	"push": true, "branch.created": true, "branch.deleted": true, "branch.merged": true,
	"tag.created": true, "tag.deleted": true, "repo.created": true, "repo.updated": true,
	"repo.deleted": true, "member.added": true, "member.removed": true,
	"pull_request.opened": true, "pull_request.updated": true, "pull_request.closed": true,
	"pull_request.merged": true, "issue.opened": true, "issue.closed": true,
	"secret.updated": true, "secret.deleted": true,
	"status.success": true, "status.failure": true, "card.due_soon": true, "card.overdue": true,
}

type repoRef struct {
	Name          string `json:"name"`
	Private       bool   `json:"private"`
	DefaultBranch string `json:"default_branch"`
	URL           string `json:"url"`
}

type actorRef struct {
	Name string `json:"name"`
}

// eventEnvelope is the object every feed item, hook delivery and CLI line is.
type eventEnvelope struct {
	SchemaVersion int             `json:"schema_version"`
	ID            string          `json:"id"`
	Type          string          `json:"type"`
	CreatedAt     time.Time       `json:"created_at"`
	Seq           int64           `json:"seq"`
	Repo          repoRef         `json:"repo"`
	Actor         actorRef        `json:"actor"`
	Text          string          `json:"text"`
	Data          json.RawMessage `json:"data"`
}

// pendingEvent is one event to write. Data is marshaled when it is stored.
type pendingEvent struct {
	Type string
	Text string
	Data any
	// Branch is the branch the event is about, for the branches filter ("" for
	// tags and for events without a branch). Paths lists every changed path,
	// for the paths filter.
	Branch string
	Paths  []string
}

// repoURL is the clone URL of a repo. Without FORGE_PUBLIC_HOSTNAME it uses
// localhost, so a deployment must set the hostname for consumers to get a
// usable URL.
func (s *server) repoURL(name string) string {
	host := s.publicHostname
	if host == "" {
		host = "localhost"
	}
	return "https://" + host + "/git/" + name + ".git"
}

// newEventID returns a random version 4 UUID.
func newEventID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	h := hex.EncodeToString(b[:])
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32], nil
}

// writeEvents stores events for repo inside tx, in order. The seq comes from
// the repo's counter row, which the UPDATE locks until tx commits, so seq stays
// gap-free and ordered per repo. dir is the bare repository path.
func (s *server) writeEvents(tx *gorm.DB, repo Repo, dir, actor string, evs []pendingEvent) error {
	if len(evs) == 0 {
		return nil
	}
	def := defaultBranch(dir)
	for _, ev := range evs {
		if !feedEventTypes[ev.Type] {
			return fmt.Errorf("unknown event type %q", ev.Type)
		}
		var seq int64
		if err := tx.Raw("UPDATE repos SET event_seq = event_seq + 1 WHERE id = ? RETURNING event_seq", repo.ID).Scan(&seq).Error; err != nil {
			return err
		}
		data, err := json.Marshal(ev.Data)
		if err != nil {
			return err
		}
		id, err := newEventID()
		if err != nil {
			return err
		}
		env := eventEnvelope{
			SchemaVersion: eventSchemaVersion,
			ID:            id,
			Type:          ev.Type,
			CreatedAt:     time.Now().UTC(),
			Seq:           seq,
			Repo:          repoRef{Name: repo.Name, Private: repo.Private, DefaultBranch: def, URL: s.repoURL(repo.Name)},
			Actor:         actorRef{Name: actor},
			Text:          truncateRunes(ev.Text, maxEventText),
			Data:          data,
		}
		payload, err := json.Marshal(env)
		if err != nil {
			return err
		}
		if err := tx.Exec(
			"INSERT INTO repo_events (id, repo_id, seq, type, payload, created_at) VALUES (?, ?, ?, ?, ?, ?)",
			id, repo.ID, seq, ev.Type, string(payload), env.CreatedAt,
		).Error; err != nil {
			return err
		}
		if err := s.queueDeliveries(tx, repo.ID, ev, env, id); err != nil {
			return err
		}
		if err := s.queueNotifications(tx, repo, ev, env); err != nil {
			return err
		}
	}
	return nil
}

func truncateRunes(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max])
}

// feedPage returns up to limit stored events of a repo with seq > after, in
// seq order, optionally only of the given types. oldest is the lowest seq still
// stored (or the next seq if none are stored).
func (s *server) feedPage(repoID uint, after int64, limit int, types []string) (payloads []string, oldest int64, err error) {
	q := s.db.Table("repo_events").Select("payload").Where("repo_id = ? AND seq > ?", repoID, after)
	if len(types) > 0 {
		q = q.Where("type IN ?", types)
	}
	if err := q.Order("seq").Limit(limit).Pluck("payload", &payloads).Error; err != nil {
		return nil, 0, err
	}
	var minSeq sql.NullInt64
	if err := s.db.Raw("SELECT MIN(seq) FROM repo_events WHERE repo_id = ?", repoID).Row().Scan(&minSeq); err != nil {
		return nil, 0, err
	}
	if minSeq.Valid {
		return payloads, minSeq.Int64, nil
	}
	var next int64
	if err := s.db.Raw("SELECT event_seq FROM repos WHERE id = ?", repoID).Row().Scan(&next); err != nil {
		return nil, 0, err
	}
	return payloads, next + 1, nil
}

// eventFeed serves GET /api/repos/:name/events. Query: after (seq cursor),
// limit, type (comma list), wait (seconds to long-poll, at most 30).
func (s *server) eventFeed(c *gin.Context) {
	repo, ok := s.readableRepo(c)
	if !ok {
		return
	}
	after, okAfter := parseQueryInt(c.Query("after"), 0, 1<<62)
	limit, okLimit := parseQueryInt(c.Query("limit"), eventPageDefault, eventPageMax)
	wait, okWait := parseQueryInt(c.Query("wait"), 0, int(eventWaitMax/time.Second))
	if !okAfter || !okLimit || !okWait || limit < 1 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid after, limit or wait"})
		return
	}
	var types []string
	if t := strings.TrimSpace(c.Query("type")); t != "" {
		for _, one := range strings.Split(t, ",") {
			if !feedEventTypes[one] {
				c.JSON(http.StatusBadRequest, gin.H{"error": "unknown event type"})
				return
			}
			types = append(types, one)
		}
	}
	deadline := time.Now().Add(time.Duration(wait) * time.Second)
	for {
		payloads, oldest, err := s.feedPage(repo.ID, int64(after), limit, types)
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "could not read events"})
			return
		}
		if len(payloads) > 0 || !time.Now().Before(deadline) {
			next := int64(after)
			if len(payloads) > 0 {
				var last eventEnvelope
				if err := json.Unmarshal([]byte(payloads[len(payloads)-1]), &last); err != nil {
					c.JSON(http.StatusInternalServerError, gin.H{"error": "could not read events"})
					return
				}
				next = last.Seq
			}
			events := make([]json.RawMessage, 0, len(payloads))
			for _, p := range payloads {
				events = append(events, json.RawMessage(p))
			}
			c.JSON(http.StatusOK, gin.H{"events": events, "next_after": next, "oldest_seq": oldest})
			return
		}
		select {
		case <-c.Request.Context().Done():
			return
		case <-time.After(time.Second):
		}
	}
}

// parseQueryInt parses an optional non-negative integer query value in [0, max].
// An empty value gives def.
func parseQueryInt(v string, def, max int) (int, bool) {
	if v == "" {
		return def, true
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 0 || n > max {
		return 0, false
	}
	return n, true
}

// pruneEvents deletes events older than eventRetention.
func (s *server) pruneEvents(now time.Time) error {
	return s.db.Where("created_at < ?", now.Add(-eventRetention)).Delete(&storedEvent{}).Error
}

// storedEvent maps repo_events for pruning.
type storedEvent struct {
	ID string `gorm:"primaryKey"`
}

func (storedEvent) TableName() string { return "repo_events" }

// eventRetentionLoop prunes events once at start and then daily.
func (s *server) eventRetentionLoop() {
	for {
		if err := s.pruneEvents(time.Now()); err != nil {
			slog.Warn("event prune failed", "error", err)
		}
		if err := s.pruneDeliveries(time.Now()); err != nil {
			slog.Warn("delivery prune failed", "error", err)
		}
		time.Sleep(24 * time.Hour)
	}
}

// repoEventData is the data of repo.created and repo.updated events.
type repoEventData struct {
	Description string   `json:"description"`
	Changes     []string `json:"changes,omitempty"`
}

// memberEventData is the data of member.added and member.removed events.
// secretEventData is the data of secret.updated and secret.deleted. It names
// the secret and nothing else: never the value.
type secretEventData struct {
	Name string `json:"name"`
}

type memberEventData struct {
	User string `json:"user"`
}
