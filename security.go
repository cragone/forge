package main

import (
	"log/slog"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
)

// maxAPIBodyBytes caps request bodies on the JSON API. Git bodies are not
// capped here; see docs/threat-model.md.
const maxAPIBodyBytes = 1 << 20 // 1 MiB

// limitAPIBody makes reads past maxAPIBodyBytes fail, so a large body is
// rejected before it is decoded.
func limitAPIBody() gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxAPIBodyBytes)
		c.Next()
	}
}

const (
	// tokenFailLimit failed token attempts per client address are allowed in
	// each tokenFailWindow. Once an address is over the limit, every request
	// that presents a token from it is refused until the window ends.
	tokenFailLimit  = 20
	tokenFailWindow = 15 * time.Minute
)

// attemptLimiter counts failed token attempts per client address. The zero
// value is ready to use.
type attemptLimiter struct {
	mu        sync.Mutex
	clock     func() time.Time // nil means time.Now; tests set it
	fails     map[string]failWindow
	nextSweep time.Time
}

type failWindow struct {
	count int
	start time.Time
}

func (l *attemptLimiter) now() time.Time {
	if l.clock != nil {
		return l.clock()
	}
	return time.Now()
}

// locked reports whether ip is over its failed-attempt limit in this window.
func (l *attemptLimiter) locked(ip string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	f, ok := l.fails[ip]
	if !ok {
		return false
	}
	if l.now().Sub(f.start) >= tokenFailWindow {
		delete(l.fails, ip)
		return false
	}
	return f.count >= tokenFailLimit
}

// fail records one failed token attempt from ip.
func (l *attemptLimiter) fail(ip string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.fails == nil {
		l.fails = map[string]failWindow{}
	}
	now := l.now()
	l.sweep(now)
	f, ok := l.fails[ip]
	if !ok || now.Sub(f.start) >= tokenFailWindow {
		f = failWindow{start: now}
	}
	f.count++
	l.fails[ip] = f
}

// sweep drops expired windows, at most once per window, so the map stays
// bounded by the addresses seen recently. Caller holds mu.
func (l *attemptLimiter) sweep(now time.Time) {
	if now.Before(l.nextSweep) {
		return
	}
	l.nextSweep = now.Add(tokenFailWindow)
	for ip, f := range l.fails {
		if now.Sub(f.start) >= tokenFailWindow {
			delete(l.fails, ip)
		}
	}
}

// clientAddr is the client's address for rate limits and the audit log: the
// peer address, unless the connection comes from the local relay (see
// forwardedFromLocalRelay). Forwarded headers from anywhere else are ignored.
func clientAddr(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	return forwardedFromLocalRelay(r, host)
}

// AuditEvent is one entry in the audit log. Actor is a user name, never a
// token or an email address.
type AuditEvent struct {
	ID    uint      `gorm:"primaryKey"`
	At    time.Time `gorm:"not null"`
	Event string    `gorm:"not null"`
	Actor string    `gorm:"not null"`
	Repo  string    `gorm:"not null"`
	// Subject names what the action was on (a secret name). It never holds a secret value.
	Subject string `gorm:"not null;default:''"`
	Status  int    `gorm:"not null"`
	IP      string `gorm:"not null"`
}

// auditStrict records an event and returns the write error. Use it where the
// action must not happen unlogged, such as reading a secret value.
func (s *server) auditStrict(ev AuditEvent) error {
	ev.At = time.Now()
	return s.db.Create(&ev).Error
}

// audit records an event. A failed write is logged and does not undo the
// action it describes.
func (s *server) audit(ev AuditEvent) {
	ev.At = time.Now()
	if err := s.db.Create(&ev).Error; err != nil {
		slog.Error("audit write failed", "event", ev.Event, "repo", ev.Repo, "error", err)
	}
}
