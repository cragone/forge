package main

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/url"
	"time"

	"github.com/gin-gonic/gin"
)

// Browser sessions. With forge's own login, a browser signs in with a user name
// and password (forge_auth.go), and the session cookie is what passes the gate.
//
// With an external login, a browser signs in once, at the login gate (auth.go). The
// gate names the login-gate identity, and the server maps it to the
// forge user an admin linked to it (identity.go). Then it stores a session row
// and sets an HttpOnly cookie. No token is typed in the browser. The session
// never replaces the token for the API or git: requireAuth still accepts only
// tokens.
//
// There, the session cookie is not a gate credential.

const (
	sessionCookie = "forge_session"
	sessionTTL    = 12 * time.Hour
	csrfHeader    = "X-CSRF-Token"
)

// WebSession is a browser session. TokenHash is the SHA-256 of the cookie value.
type WebSession struct {
	ID        uint      `gorm:"primaryKey"`
	UserID    uint      `gorm:"not null"`
	TokenHash string    `gorm:"uniqueIndex;not null"`
	CreatedAt time.Time `gorm:"not null"`
	ExpiresAt time.Time `gorm:"not null"`
	RevokedAt *time.Time
}

// csrfToken derives the CSRF token for a session from its cookie value. The
// value is secret, so a cross-site page cannot compute the token, and nothing
// extra is stored.
func csrfToken(cookieValue string) string {
	mac := hmac.New(sha256.New, []byte(cookieValue))
	mac.Write([]byte("forge-csrf"))
	return hex.EncodeToString(mac.Sum(nil))
}

// sameOrigin reports whether a browser request came from this site. It needs
// an Origin that matches the host, or, with no Origin, Sec-Fetch-Site of
// same-origin. Anything else is refused.
func (s *server) sameOrigin(r *http.Request) bool {
	if origin := r.Header.Get("Origin"); origin != "" {
		u, err := url.Parse(origin)
		if err != nil {
			return false
		}
		if u.Host == r.Host {
			return true
		}
		return s.publicHostname != "" && u.Host == s.publicHostname
	}
	return r.Header.Get("Sec-Fetch-Site") == "same-origin"
}

// sessionFor returns the live session behind the request's cookie: not
// revoked, not expired, and for an enabled user.
func (s *server) sessionFor(r *http.Request) (WebSession, User, bool) {
	c, err := r.Cookie(sessionCookie)
	if err != nil || c.Value == "" {
		return WebSession{}, User{}, false
	}
	var ws WebSession
	var u User
	err = s.db.Model(&WebSession{}).
		Joins("JOIN users ON users.id = web_sessions.user_id").
		Where("web_sessions.token_hash = ? AND web_sessions.revoked_at IS NULL AND web_sessions.expires_at > ? AND users.disabled_at IS NULL",
			hashToken(c.Value), time.Now()).
		Select("web_sessions.*").First(&ws).Error
	if err != nil {
		return WebSession{}, User{}, false
	}
	if err := s.db.First(&u, ws.UserID).Error; err != nil {
		return WebSession{}, User{}, false
	}
	return ws, u, true
}

// setSessionCookie writes the session cookie. It is HttpOnly, Secure and
// SameSite=Strict.
func setSessionCookie(c *gin.Context, value string, maxAge int) {
	http.SetCookie(c.Writer, &http.Cookie{
		Name:     sessionCookie,
		Value:    value,
		Path:     "/",
		MaxAge:   maxAge,
		HttpOnly: true,
		Secure:   true,
		SameSite: http.SameSiteStrictMode,
	})
}

// createSession signs a browser in. With forge's own login (forge_auth.go) the
// body carries a user name and password. Otherwise the user is the one linked
// to the identity the login gate just validated. That request carries no
// credential: the gate already checked the login, and the body is ignored. An
// identity with no link gets 403.
func (s *server) createSession(c *gin.Context) {
	if !s.sameOrigin(c.Request) {
		c.JSON(http.StatusForbidden, gin.H{"error": "cross-site sign-in refused"})
		return
	}
	if c.ContentType() != "application/json" {
		c.JSON(http.StatusUnsupportedMediaType, gin.H{"error": "content type must be application/json"})
		return
	}
	ip := clientAddr(c.Request)
	if f, ok := s.authn.(*forgeAuth); ok {
		if u, ok := f.passwordUser(c); ok {
			s.startSession(c, u, ip)
		}
		return
	}
	identity := c.GetString(gateIdentityKey)
	if identity == "" {
		c.JSON(http.StatusForbidden, gin.H{"error": "no login identity for this request. Sign in through the login page."})
		return
	}
	u, ok := s.userForIdentity(identity)
	if !ok {
		s.audit(AuditEvent{Event: "session.refused", Actor: "", Status: http.StatusForbidden, IP: ip})
		c.JSON(http.StatusForbidden, gin.H{"error": "this login is not linked to a forge user. Ask an admin to link it."})
		return
	}
	s.startSession(c, u, ip)
}

// startSession stores a session for u, sets its cookie and answers 201.
func (s *server) startSession(c *gin.Context, u User, ip string) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not start session"})
		return
	}
	value := hex.EncodeToString(buf)
	now := time.Now()
	ws := WebSession{UserID: u.ID, TokenHash: hashToken(value), CreatedAt: now, ExpiresAt: now.Add(sessionTTL)}
	if err := s.db.Create(&ws).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not start session"})
		return
	}
	setSessionCookie(c, value, int(sessionTTL.Seconds()))
	s.audit(AuditEvent{Event: "session.login", Actor: u.Name, Status: http.StatusCreated, IP: ip})
	c.JSON(http.StatusCreated, gin.H{"user": u.Name, "is_admin": u.IsAdmin, "csrf_token": csrfToken(value)})
}

// getSession says who is signed in. A session cookie also returns the CSRF
// token the UI sends back on state-changing requests. A valid token in the
// Authorization header works too, without a CSRF token.
func (s *server) getSession(c *gin.Context) {
	if cookie, err := c.Request.Cookie(sessionCookie); err == nil {
		if _, u, ok := s.sessionFor(c.Request); ok {
			c.JSON(http.StatusOK, gin.H{"user": u.Name, "is_admin": u.IsAdmin, "csrf_token": csrfToken(cookie.Value)})
			return
		}
	}
	if u, ok := s.optionalUser(c.Request); ok {
		c.JSON(http.StatusOK, gin.H{"user": u.Name, "is_admin": u.IsAdmin})
		return
	}
	c.JSON(http.StatusUnauthorized, gin.H{"error": "not signed in"})
}

// requireSession authenticates a browser by its session cookie. Unsafe
// methods also need a same-origin request and the matching CSRF token.
func (s *server) requireSession() gin.HandlerFunc {
	return func(c *gin.Context) {
		ws, u, ok := s.sessionFor(c.Request)
		if !ok {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "not signed in"})
			return
		}
		if c.Request.Method != http.MethodGet && c.Request.Method != http.MethodHead {
			cookie, _ := c.Request.Cookie(sessionCookie)
			given := c.GetHeader(csrfHeader)
			if !s.sameOrigin(c.Request) || given == "" || !hmac.Equal([]byte(given), []byte(csrfToken(cookie.Value))) {
				c.AbortWithStatusJSON(http.StatusForbidden, gin.H{"error": "CSRF check failed"})
				return
			}
		}
		c.Set("user", u)
		c.Set("session", ws)
		c.Next()
	}
}

// requireUser accepts either a browser session (cookie, with the CSRF check of
// requireSession) or a forge token (requireAuth). Use it on routes that the UI
// and the CLI both call.
func (s *server) requireUser() gin.HandlerFunc {
	session := s.requireSession()
	token := s.requireAuth()
	return func(c *gin.Context) {
		if _, _, ok := s.sessionFor(c.Request); ok {
			session(c)
			return
		}
		token(c)
	}
}

// logoutSession ends the caller's session and clears the cookie.
func (s *server) logoutSession(c *gin.Context) {
	ws := c.MustGet("session").(WebSession)
	u := c.MustGet("user").(User)
	now := time.Now()
	if err := s.db.Model(&WebSession{}).Where("id = ?", ws.ID).Update("revoked_at", now).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not end session"})
		return
	}
	setSessionCookie(c, "", -1)
	s.audit(AuditEvent{Event: "session.logout", Actor: u.Name, Status: http.StatusOK, IP: clientAddr(c.Request)})
	c.Status(http.StatusNoContent)
}
