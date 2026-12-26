package main

// Webhook delivery: the outbox side (queueDeliveries, run inside the transaction
// that writes each event), and the worker that sends queued deliveries.
//
// Each request is a signed POST (see signDelivery). Retries back off on a fixed
// schedule with jitter; 2xx ends a delivery; 410 disables the hook. Deliveries
// to one hook go one at a time in seq order: a delivery that is still retrying
// holds back the later ones for that hook.

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net"
	"net/http"
	"net/netip"
	"path"
	"strconv"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const (
	deliveryMaxAttempts   = 8
	deliveryTimeout       = 10 * time.Second
	deliveryBodyPreview   = 1024
	deliveryRetryAfterMax = time.Hour
	deliveryDisableAfter  = 50
	deliveryDisableFor    = 7 * 24 * time.Hour
	deliveryKeep          = 30 * 24 * time.Hour
)

// deliveryBackoff is the wait before attempt 2, 3, ... 8.
var deliveryBackoff = []time.Duration{
	10 * time.Second, 30 * time.Second, 2 * time.Minute, 10 * time.Minute,
	30 * time.Minute, time.Hour, 3 * time.Hour, 6 * time.Hour,
}

// webhookDelivery is one event queued for one hook.
type webhookDelivery struct {
	ID            uint    `gorm:"primaryKey"`
	WebhookID     uint    `gorm:"column:webhook_id;not null"`
	RepoEventID   *string `gorm:"column:repo_event_id"`
	EventID       string  `gorm:"column:event_id;not null"`
	EventType     string  `gorm:"column:event_type;not null"`
	Seq           int64   `gorm:"not null"`
	Body          *string
	State         string    `gorm:"not null"`
	Attempts      int       `gorm:"not null"`
	NextAttemptAt time.Time `gorm:"column:next_attempt_at;not null"`
	LastStatus    *int      `gorm:"column:last_status"`
	LastError     *string   `gorm:"column:last_error"`
	CreatedAt     time.Time `gorm:"not null"`
	UpdatedAt     time.Time `gorm:"not null"`
}

func (webhookDelivery) TableName() string { return "webhook_deliveries" }

// webhookAttempt is one request made for a delivery.
type webhookAttempt struct {
	ID           uint      `gorm:"primaryKey"`
	DeliveryID   uint      `gorm:"column:delivery_id;not null"`
	Attempt      int       `gorm:"not null"`
	At           time.Time `gorm:"not null"`
	Status       int       `gorm:"not null"`
	DurationMS   int       `gorm:"column:duration_ms;not null"`
	Error        string    `gorm:"not null"`
	ResponseBody string    `gorm:"column:response_body;not null"`
}

func (webhookAttempt) TableName() string { return "webhook_attempts" }

// clockNow is the server's time. Tests replace s.clock.
func (s *server) clockNow() time.Time {
	if s.clock != nil {
		return s.clock()
	}
	return time.Now()
}

// jitterFor adds up to 20% to a delay, so hooks do not retry in lockstep.
func (s *server) jitterFor(d time.Duration) time.Duration {
	span := int64(d) / 5
	if span <= 0 {
		return d
	}
	if s.jitter != nil {
		return d + time.Duration(s.jitter(span))
	}
	return d + time.Duration(rand.Int64N(span))
}

// branchScoped and pathScoped list the event types the branches and paths
// filters apply to (docs/webhooks/README.md, Filters).
func branchScoped(typ string) bool {
	return typ == "push" || typ == "branch.created" || typ == "branch.deleted" || typ == "branch.merged"
}

func pathScoped(typ string) bool {
	return typ == "push" || typ == "branch.merged"
}

// matchesHook reports whether a hook subscribes to an event and passes its filters.
func matchesHook(h Webhook, ev pendingEvent) bool {
	subscribed := false
	for _, t := range splitList(h.Events) {
		if t == ev.Type {
			subscribed = true
			break
		}
	}
	if !subscribed {
		return false
	}
	if globsSet := splitList(h.Branches); h.Branches != "" && branchScoped(ev.Type) {
		if ev.Branch == "" || !anyGlob(globsSet, ev.Branch) {
			return false
		}
	}
	if h.Paths != "" && pathScoped(ev.Type) {
		if !anyPathGlob(splitList(h.Paths), ev.Paths) {
			return false
		}
	}
	return true
}

func anyGlob(globs []string, name string) bool {
	for _, g := range globs {
		if ok, err := path.Match(g, name); err == nil && ok {
			return true
		}
	}
	return false
}

func anyPathGlob(globs []string, paths []string) bool {
	for _, p := range paths {
		if anyGlob(globs, p) {
			return true
		}
	}
	return false
}

// queueDeliveries inserts one pending delivery per active hook that wants ev.
// It runs in the transaction that wrote the event, so an event is queued
// exactly when it is stored.
func (s *server) queueDeliveries(tx *gorm.DB, repoID uint, ev pendingEvent, env eventEnvelope, repoEventID string) error {
	var hooks []Webhook
	if err := tx.Where("repo_id = ? AND active = true", repoID).Order("id").Find(&hooks).Error; err != nil {
		return err
	}
	now := s.clockNow()
	for _, h := range hooks {
		if !matchesHook(h, ev) {
			continue
		}
		rid := repoEventID
		d := webhookDelivery{WebhookID: h.ID, RepoEventID: &rid, EventID: env.ID, EventType: env.Type,
			Seq: env.Seq, State: "pending", NextAttemptAt: now, CreatedAt: now, UpdatedAt: now}
		if err := tx.Create(&d).Error; err != nil {
			return err
		}
	}
	return nil
}

// deliveryLoop sends queued deliveries until the process exits.
func (s *server) deliveryLoop() {
	for {
		s.deliverDue(s.clockNow())
		time.Sleep(time.Second)
	}
}

// deliverDue sends the due deliveries of every hook that has any. Each hook
// sends in seq order, up to a bounded number of requests per pass.
func (s *server) deliverDue(now time.Time) {
	var ids []uint
	if err := s.db.Model(&webhookDelivery{}).Where("state = 'pending' AND next_attempt_at <= ?", now).
		Distinct().Limit(50).Pluck("webhook_id", &ids).Error; err != nil {
		slog.Error("delivery scan failed", "error", err)
		return
	}
	for _, id := range ids {
		for i := 0; i < 20; i++ {
			progressed, err := s.deliverNext(id, now)
			if err != nil {
				slog.Error("delivery failed", "webhook", id, "error", err)
				break
			}
			if !progressed {
				break
			}
		}
	}
}

// deliverNext sends the earliest pending delivery of one hook if it is due.
// The hook row is locked for the attempt, so two processes never send one
// hook's queue at once.
func (s *server) deliverNext(webhookID uint, now time.Time) (bool, error) {
	progressed := false
	err := s.db.Transaction(func(tx *gorm.DB) error {
		var hooks []Webhook
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE", Options: "SKIP LOCKED"}).
			Where("id = ? AND active = true", webhookID).Limit(1).Find(&hooks).Error; err != nil {
			return err
		}
		if len(hooks) == 0 {
			return nil // inactive, or locked by another process
		}
		var next []webhookDelivery
		if err := tx.Where("webhook_id = ? AND state = 'pending'", webhookID).Order("seq").Limit(1).Find(&next).Error; err != nil {
			return err
		}
		if len(next) == 0 {
			return nil
		}
		d := next[0]
		if d.NextAttemptAt.After(now) {
			return nil // earlier events wait on this one
		}
		progressed = true
		return s.attemptDelivery(tx, hooks[0], d, now)
	})
	return progressed, err
}

// attemptDelivery sends one request for d and records the outcome.
func (s *server) attemptDelivery(tx *gorm.DB, h Webhook, d webhookDelivery, now time.Time) error {
	body, err := s.deliveryBody(tx, d)
	if err != nil {
		return s.finishDelivery(tx, h, d, now, 0, "event body unavailable", 0)
	}
	d.Attempts++
	start := time.Now()
	status, preview, errText, retryAfter := s.postDelivery(h, d, body, now)
	dur := int(time.Since(start) / time.Millisecond)
	if err := tx.Create(&webhookAttempt{DeliveryID: d.ID, Attempt: d.Attempts, At: now, Status: status,
		DurationMS: dur, Error: errText, ResponseBody: preview}).Error; err != nil {
		return err
	}
	return s.finishDelivery(tx, h, d, now, status, errText, retryAfter)
}

// finishDelivery moves a delivery to its next state and updates the hook's
// failure counters. A 2xx ends the delivery, and so does 410 (the hook is
// disabled). Any other outcome is retried until the last attempt.
func (s *server) finishDelivery(tx *gorm.DB, h Webhook, d webhookDelivery, now time.Time, status int, errText string, retryAfter time.Duration) error {
	d.UpdatedAt = now
	st := status
	d.LastStatus = &st
	if errText != "" {
		d.LastError = &errText
	} else {
		d.LastError = nil
	}
	switch {
	case status >= 200 && status < 300:
		d.State = "delivered"
		if err := tx.Model(&Webhook{}).Where("id = ?", h.ID).Updates(map[string]any{
			"consecutive_failures": 0, "failing_since": nil, "last_success_at": now,
		}).Error; err != nil {
			return err
		}
	case status == http.StatusGone:
		d.State = "failed"
		s.disableHook(tx, h, now, "receiver answered 410 Gone")
	default:
		if d.Attempts >= deliveryMaxAttempts {
			d.State = "failed"
		} else {
			d.State = "pending"
			wait := s.jitterFor(deliveryBackoff[d.Attempts-1])
			if retryAfter > 0 {
				wait = retryAfter
			}
			d.NextAttemptAt = now.Add(wait)
		}
		if err := s.countFailure(tx, h, now); err != nil {
			return err
		}
	}
	return tx.Model(&webhookDelivery{}).Where("id = ?", d.ID).Updates(map[string]any{
		"state": d.State, "attempts": d.Attempts, "next_attempt_at": d.NextAttemptAt,
		"last_status": d.LastStatus, "last_error": d.LastError, "updated_at": now,
	}).Error
}

// countFailure adds one failed attempt to the hook's streak. A hook with 50
// failures in a row and none for 7 days is disabled.
func (s *server) countFailure(tx *gorm.DB, h Webhook, now time.Time) error {
	var cur Webhook
	if err := tx.First(&cur, h.ID).Error; err != nil {
		return err
	}
	failing := now
	if cur.FailingSince != nil {
		failing = *cur.FailingSince
	}
	n := cur.ConsecutiveFailures + 1
	if err := tx.Model(&Webhook{}).Where("id = ?", h.ID).Updates(map[string]any{
		"consecutive_failures": n, "failing_since": failing,
	}).Error; err != nil {
		return err
	}
	if n >= deliveryDisableAfter && now.Sub(failing) >= deliveryDisableFor {
		s.disableHook(tx, h, now, "50 failed deliveries in a row for 7 days")
	}
	return nil
}

// disableHook stops deliveries to a hook and writes an audit event.
func (s *server) disableHook(tx *gorm.DB, h Webhook, now time.Time, reason string) {
	if err := tx.Model(&Webhook{}).Where("id = ?", h.ID).Updates(map[string]any{
		"active": false, "disabled_at": now, "disabled_reason": reason,
	}).Error; err != nil {
		slog.Error("could not disable webhook", "webhook", h.ID, "error", err)
		return
	}
	var repo Repo
	if err := tx.First(&repo, h.RepoID).Error; err == nil {
		s.audit(AuditEvent{Event: "webhook.disabled", Actor: "forge", Repo: repo.Name, Status: http.StatusOK, IP: ""})
	}
}

// deliveryBody returns the JSON body for d: the stored body of a ping, or the
// envelope of the event as it is stored in repo_events.
func (s *server) deliveryBody(tx *gorm.DB, d webhookDelivery) ([]byte, error) {
	if d.Body != nil {
		return []byte(*d.Body), nil
	}
	if d.RepoEventID == nil {
		return nil, errors.New("delivery has no body")
	}
	var payload string
	if err := tx.Raw("SELECT payload::text FROM repo_events WHERE id = ?", *d.RepoEventID).Row().Scan(&payload); err != nil {
		return nil, err
	}
	return []byte(payload), nil
}

// signDelivery returns the X-Forge-Signature-256 header for a body at time t.
// With two secrets (during a rotation) it carries both v1 values.
func signDelivery(t int64, body []byte, secrets ...string) string {
	var parts []string
	for _, sec := range secrets {
		mac := hmac.New(sha256.New, []byte(sec))
		fmt.Fprintf(mac, "%d.", t)
		mac.Write(body)
		parts = append(parts, "v1="+hex.EncodeToString(mac.Sum(nil)))
	}
	return "t=" + strconv.FormatInt(t, 10) + "," + strings.Join(parts, ",")
}

// postDelivery makes one request. It returns the status (0 when there was no
// response), the first bytes of the response, a fixed error label (never the
// URL or the secret), and any Retry-After wait.
func (s *server) postDelivery(h Webhook, d webhookDelivery, body []byte, now time.Time) (int, string, string, time.Duration) {
	if err := checkHookURL(h.URL, s.webhookNets); err != nil {
		return 0, "", "url not allowed", 0
	}
	cur, err := s.webhookBox.open(h.SecretEnc)
	if err != nil {
		return 0, "", "secret unavailable", 0
	}
	secrets := []string{cur}
	if h.PreviousSecretEnc != nil && h.PreviousSecretUntil != nil && now.Before(*h.PreviousSecretUntil) {
		if prev, err := s.webhookBox.open(*h.PreviousSecretEnc); err == nil {
			secrets = append(secrets, prev)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), deliveryTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, h.URL, bytes.NewReader(body))
	if err != nil {
		return 0, "", "request could not be built", 0
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "forge-webhooks/1")
	req.Header.Set("X-Forge-Event", d.EventType)
	req.Header.Set("X-Forge-Delivery", strconv.FormatUint(uint64(d.ID), 10))
	req.Header.Set("X-Forge-Event-Id", d.EventID)
	req.Header.Set("Idempotency-Key", d.EventID)
	req.Header.Set("X-Forge-Attempt", strconv.Itoa(d.Attempts)) // already counts this attempt
	req.Header.Set("X-Forge-Signature-256", signDelivery(now.Unix(), body, secrets...))

	resp, err := s.httpClient().Do(req)
	if err != nil {
		return 0, "", deliveryErrorLabel(err), 0
	}
	defer resp.Body.Close()
	buf, _ := io.ReadAll(io.LimitReader(resp.Body, deliveryBodyPreview))
	var retryAfter time.Duration
	if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == http.StatusServiceUnavailable {
		if sec, err := strconv.Atoi(strings.TrimSpace(resp.Header.Get("Retry-After"))); err == nil && sec > 0 {
			retryAfter = min(time.Duration(sec)*time.Second, deliveryRetryAfterMax)
		}
	}
	errText := ""
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		errText = "non-2xx response"
	}
	return resp.StatusCode, string(buf), errText, retryAfter
}

// errAddressNotAllowed is returned by the dialer for a private or reserved address.
var errAddressNotAllowed = errors.New("address not allowed")

// deliveryErrorLabel maps a transport error to a fixed label. Raw errors can
// contain the URL, so they are not stored.
func deliveryErrorLabel(err error) string {
	switch {
	case errors.Is(err, errAddressNotAllowed):
		return "address not allowed"
	case errors.Is(err, context.DeadlineExceeded), isTimeout(err):
		return "timeout"
	}
	return "connection failed"
}

func isTimeout(err error) bool {
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}

// httpClient is the client for deliveries. It never follows redirects, and it
// dials only addresses that addressAllowed accepts.
func (s *server) httpClient() *http.Client {
	s.clientOnce.Do(func() {
		s.client = &http.Client{
			Timeout: deliveryTimeout,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
			Transport: &http.Transport{
				Proxy:             nil,
				DialContext:       s.safeDial,
				DisableKeepAlives: true,
			},
		}
	})
	return s.client
}

// safeDial resolves the host and connects to an allowed address. It checks the
// address it dials, so a second DNS answer cannot redirect the connection.
func (s *server) safeDial(ctx context.Context, network, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	if err != nil {
		return nil, err
	}
	var lastErr error = errAddressNotAllowed
	for _, ip := range ips {
		if !s.addressAllowed(ip) {
			continue
		}
		conn, err := (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
		if err == nil {
			return conn, nil
		}
		lastErr = err
	}
	return nil, lastErr
}

// addressAllowed refuses loopback, private, link-local (including the cloud
// metadata address), multicast and unspecified addresses, unless the address is
// inside FORGE_WEBHOOK_ALLOWED_NETS.
func (s *server) addressAllowed(ip netip.Addr) bool {
	ip = ip.Unmap()
	for _, n := range s.webhookNets {
		if n.Contains(net.IP(ip.AsSlice())) {
			return true
		}
	}
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() ||
		ip.IsMulticast() || ip.IsUnspecified() || !ip.IsValid() {
		return false
	}
	return true
}

// pruneDeliveries deletes deliveries and attempts older than the 30-day window.
func (s *server) pruneDeliveries(now time.Time) error {
	return s.db.Where("created_at < ?", now.Add(-deliveryKeep)).Delete(&webhookDelivery{}).Error
}

// pingEnvelope is the body of a ping. Its seq is the repo's latest event seq
// (at least 1), because a ping is not a feed event and takes no seq of its own.
func (s *server) pingBody(repo Repo, actor string, hookID uint) ([]byte, error) {
	var latest int64
	if err := s.db.Raw("SELECT event_seq FROM repos WHERE id = ?", repo.ID).Row().Scan(&latest); err != nil {
		return nil, err
	}
	if latest < 1 {
		latest = 1
	}
	id, err := newEventID()
	if err != nil {
		return nil, err
	}
	data, err := json.Marshal(map[string]uint{"webhook_id": hookID})
	if err != nil {
		return nil, err
	}
	env := eventEnvelope{
		SchemaVersion: eventSchemaVersion, ID: id, Type: "ping", CreatedAt: s.clockNow().UTC(), Seq: latest,
		Repo:  repoRef{Name: repo.Name, Private: repo.Private, DefaultBranch: defaultBranch(s.repoPath(repo.Name)), URL: s.repoURL(repo.Name)},
		Actor: actorRef{Name: actor}, Text: "ping from " + actor, Data: data,
	}
	return json.Marshal(env)
}
