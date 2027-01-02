package main

import (
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/url"
	"path"
	"strings"
	"sync"

	"github.com/gin-gonic/gin"
)

// The login modes (-auth, or FORGE_AUTH_MODE).
const (
	// authExternal leaves logins to the provider at FORGE_AUTH_VALIDATE_URL
	// (auth.go). With no provider configured the login gate is off.
	authExternal = "external"
	// authForge is forge's own login: a user name and password (password.go),
	// checked by forge. The login gate is always on.
	authForge = "forge"
)

// parseAuthMode checks the login mode. Empty means external, the default.
func parseAuthMode(raw string) (string, error) {
	switch raw {
	case "", authExternal:
		return authExternal, nil
	case authForge:
		return authForge, nil
	}
	return "", fmt.Errorf("auth mode %q must be %q or %q", raw, authExternal, authForge)
}

// maxPasswordChecks bounds how many password hashes are computed at once, so
// a flood of sign-in attempts cannot take every CPU.
const maxPasswordChecks = 4

// forgeAuth is the Authenticator for forge's own login. A live forge session
// passes the gate. Everyone else goes to forge's login page.
type forgeAuth struct {
	s      *server
	fails  attemptLimiter // failed sign-ins per client address
	checks chan struct{}  // one slot per running password check
}

func newForgeAuth(s *server) *forgeAuth {
	return &forgeAuth{s: s, checks: make(chan struct{}, maxPasswordChecks)}
}

func (f *forgeAuth) Authenticate(r *http.Request) (Verdict, error) {
	if _, _, ok := f.s.sessionFor(r); ok {
		return Allow(""), nil
	}
	return NeedsLogin, nil
}

// LoginURL is a path on this server, and so is rd, so the login works on
// whatever host and scheme the browser used.
func (f *forgeAuth) LoginURL(returnTo string) string {
	rd := "/"
	if u, err := url.Parse(returnTo); err == nil {
		rd = u.RequestURI()
	}
	return "/login?rd=" + url.QueryEscape(rd)
}

// isLoginPath reports whether a request is part of signing in to forge, and so
// must work with no session: the login page, the UI's static files (they hold
// no data), and the session API. Paths must match exactly. An unclean path
// such as /git/../login could reach another handler, so it stays gated.
func isLoginPath(r *http.Request) bool {
	p := r.URL.Path
	read := r.Method == http.MethodGet || r.Method == http.MethodHead
	switch p {
	case "/login", "/login/", "/api/auth", "/favicon.svg", "/favicon.ico":
		return read
	case "/api/session":
		return read || r.Method == http.MethodPost
	case "/api/session/password":
		return r.Method == http.MethodPost
	}
	if !read || path.Clean(p) != p || isMachinePath(p) {
		return false
	}
	sub, err := fs.Sub(webDist, "web/dist")
	return err == nil && isFile(sub, strings.TrimPrefix(p, "/"))
}

// dummyHash is checked when a user has no password, so the answer takes as
// long as for a wrong password and does not reveal which names exist.
var dummyHash = sync.OnceValue(func() string {
	h, err := hashPassword("no user has this password")
	if err != nil {
		panic(err)
	}
	return h
})

// userForPassword returns the enabled user with this name and password, and
// the password row that matched.
func (s *server) userForPassword(name, password string) (User, UserPassword, bool) {
	var u User
	var row UserPassword
	hash := dummyHash()
	found := nameRe.MatchString(name) &&
		s.db.Where("name = ? AND disabled_at IS NULL", name).First(&u).Error == nil &&
		s.db.Where("user_id = ?", u.ID).First(&row).Error == nil
	if found {
		hash = row.Hash
	}
	if !checkPassword(hash, password) || !found {
		return User{}, UserPassword{}, false
	}
	return u, row, true
}

// passwordBody is what sign-in and a password change send.
type passwordBody struct {
	User        string `json:"user"`
	Password    string `json:"password"`
	NewPassword string `json:"new_password"`
}

// passwordUser reads a user name and password from the request and checks them.
// On failure it writes the response and reports false. Every refusal of a
// name or password reads the same.
func (f *forgeAuth) passwordUser(c *gin.Context) (u User, row UserPassword, body passwordBody, ok bool) {
	if err := c.ShouldBindJSON(&body); err != nil || body.User == "" || body.Password == "" || len(body.Password) > maxPasswordLen {
		c.JSON(http.StatusBadRequest, gin.H{"error": "user and password are required"})
		return User{}, UserPassword{}, body, false
	}
	select {
	case f.checks <- struct{}{}:
		defer func() { <-f.checks }()
	case <-c.Request.Context().Done():
		c.Status(http.StatusServiceUnavailable)
		return User{}, UserPassword{}, body, false
	}
	// Checked with a slot held, so waiting attempts see earlier failures.
	ip := clientAddr(c.Request)
	if f.fails.locked(ip) {
		c.JSON(http.StatusTooManyRequests, gin.H{"error": "too many failed attempts, try later"})
		return User{}, UserPassword{}, body, false
	}
	u, row, ok = f.s.userForPassword(body.User, body.Password)
	if !ok {
		f.fails.fail(ip)
		f.s.audit(AuditEvent{Event: "session.refused", Status: http.StatusUnauthorized, IP: ip})
		c.JSON(http.StatusUnauthorized, gin.H{"error": "wrong user name or password"})
		return User{}, UserPassword{}, body, false
	}
	return u, row, body, true
}

// signIn opens a session for a user name and password. A temporary password
// gets 403 with must_change_password, and no session.
func (f *forgeAuth) signIn(c *gin.Context) {
	u, row, _, ok := f.passwordUser(c)
	if !ok {
		return
	}
	if row.MustChange {
		c.JSON(http.StatusForbidden, gin.H{"error": "this password is temporary. Choose a new one.", "must_change_password": true})
		return
	}
	f.s.startSession(c, u, row.Hash)
}

// changePasswordAPI replaces the caller's password. The current password is
// the credential, so it works with no session and for a temporary password.
// It ends the user's sessions, and a browser gets a new one.
func (s *server) changePasswordAPI(c *gin.Context) {
	f, ok := s.authn.(*forgeAuth)
	if !ok {
		c.JSON(http.StatusNotFound, gin.H{"error": "this server does not use forge's own login"})
		return
	}
	// Browsers always send one of these headers with a POST. The CLI sends neither.
	browser := c.GetHeader("Origin") != "" || c.GetHeader("Sec-Fetch-Site") != ""
	if browser && !s.sameOrigin(c.Request) {
		c.JSON(http.StatusForbidden, gin.H{"error": "cross-site request refused"})
		return
	}
	if c.ContentType() != "application/json" {
		c.JSON(http.StatusUnsupportedMediaType, gin.H{"error": "content type must be application/json"})
		return
	}
	u, row, body, ok := f.passwordUser(c)
	if !ok {
		return
	}
	if err := checkPasswordLen(body.NewPassword); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "new " + err.Error()})
		return
	}
	if body.NewPassword == body.Password {
		c.JSON(http.StatusBadRequest, gin.H{"error": "the new password must be different from the current one"})
		return
	}
	next, err := changePassword(s.db, row, body.NewPassword)
	if errors.Is(err, errPasswordChanged) {
		c.JSON(http.StatusConflict, gin.H{"error": "the password has just been changed, try again"})
		return
	}
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not change the password"})
		return
	}
	s.audit(AuditEvent{Event: "password.change", Actor: u.Name, Status: http.StatusOK, IP: clientAddr(c.Request)})
	if browser {
		s.startSession(c, u, next.Hash)
		return
	}
	c.JSON(http.StatusOK, gin.H{"user": u.Name})
}

// getAuth tells the login page which login is in use.
func (s *server) getAuth(c *gin.Context) {
	mode := authExternal
	if _, ok := s.authn.(*forgeAuth); ok {
		mode = authForge
	}
	c.JSON(http.StatusOK, gin.H{"mode": mode})
}
