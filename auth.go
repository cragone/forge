package main

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"path"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
)

// Verdict is an Authenticator's answer for one request.
type Verdict struct {
	// Allowed lets the request through. False means the caller has no valid
	// session, and browsers are sent to the login page.
	Allowed bool
	// Identity is the provider's opaque, stable id for the login. It is set
	// only when Allowed, and empty when the provider names no one. forge keys
	// browser sessions and identity links on it, and never looks inside it.
	Identity string
}

// NeedsLogin is the verdict for a caller with no valid session.
var NeedsLogin = Verdict{}

// Allow is the verdict that lets a request through. identity is the
// provider's opaque id for the login, or "" when the provider names none.
func Allow(identity string) Verdict {
	return Verdict{Allowed: true, Identity: identity}
}

// Authenticator is the pluggable login check in front of all of forge. Any
// identity provider fits by implementing it. An error means the provider could
// not answer, and the gate fails closed (503).
type Authenticator interface {
	Authenticate(r *http.Request) (Verdict, error)
	// LoginURL is where to send a browser that needs to log in. returnTo is
	// the page it asked for.
	LoginURL(returnTo string) string
}

// maxIdentityLen bounds the identity value a provider may send.
const maxIdentityLen = 255

// authTimeout bounds one call to the provider's validate endpoint.
const authTimeout = 5 * time.Second

// authClient calls the provider. Redirects are not followed: a 3xx from the
// validate endpoint is not a valid answer and fails closed.
var authClient = &http.Client{
	Timeout: authTimeout,
	CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	},
}

// forwardAuth is the generic HTTP Authenticator (the "forward auth" pattern).
// It sends the named session cookies, and nothing else of the caller's, to
// validateURL. 200 allows, 401 needs login, anything else is an error.
type forwardAuth struct {
	validateURL string
	loginURL    string
	cookies     []string
	// identityHeader names the validate response header that carries the
	// provider's stable user id. Empty means no identity is read, and browser
	// sign-in into forge is refused.
	identityHeader string
}

// newForwardAuth checks the configuration at startup, so a typo fails the
// service instead of locking every request out later. loginURL may be empty,
// which means the root of the validate URL's origin.
func newForwardAuth(validateRaw, loginRaw string, cookies []string) (*forwardAuth, error) {
	return newForwardAuthIdentity(validateRaw, loginRaw, cookies, "")
}

// newForwardAuthIdentity is newForwardAuth with the name of the validate
// response header that carries the identity. identityHeader may be empty.
func newForwardAuthIdentity(validateRaw, loginRaw string, cookies []string, identityHeader string) (*forwardAuth, error) {
	validate, err := parseHTTPURL("auth validate URL", validateRaw)
	if err != nil {
		return nil, err
	}
	login := validate.Scheme + "://" + validate.Host + "/"
	if loginRaw != "" {
		l, err := parseHTTPURL("auth login URL", loginRaw)
		if err != nil {
			return nil, err
		}
		login = l.String()
	}
	if len(cookies) == 0 {
		return nil, fmt.Errorf("auth needs at least one session cookie name")
	}
	if identityHeader != "" && !validHeaderName(identityHeader) {
		return nil, fmt.Errorf("auth identity header %q is not a valid header name", identityHeader)
	}
	return &forwardAuth{validateURL: validate.String(), loginURL: login, cookies: cookies, identityHeader: identityHeader}, nil
}

// validHeaderName reports whether s is a plain HTTP header name.
func validHeaderName(s string) bool {
	if s == "" {
		return false
	}
	for _, c := range s {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-') {
			return false
		}
	}
	return true
}

func parseHTTPURL(what, raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", what, err)
	}
	if u.Scheme != "https" && u.Scheme != "http" {
		return nil, fmt.Errorf("%s %q must use http or https", what, raw)
	}
	if u.Host == "" {
		return nil, fmt.Errorf("%s %q has no host", what, raw)
	}
	return u, nil
}

func (f *forwardAuth) LoginURL(returnTo string) string {
	sep := "?"
	if strings.Contains(f.loginURL, "?") {
		sep = "&"
	}
	return f.loginURL + sep + "rd=" + url.QueryEscape(returnTo)
}

// Authenticate sends the session cookies to the validate endpoint. On 200 the
// request is allowed. The identity is the response header named by
// identityHeader, when one is configured. It comes from the provider's answer,
// never from the request.
func (f *forwardAuth) Authenticate(r *http.Request) (Verdict, error) {
	var sent []*http.Cookie
	for _, name := range f.cookies {
		if c, err := r.Cookie(name); err == nil && c.Value != "" {
			sent = append(sent, c)
		}
	}
	if len(sent) == 0 {
		return NeedsLogin, nil // no network call
	}
	ctx, cancel := context.WithTimeout(r.Context(), authTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, f.validateURL, nil)
	if err != nil {
		return NeedsLogin, err
	}
	for _, c := range sent {
		req.AddCookie(&http.Cookie{Name: c.Name, Value: c.Value})
	}
	resp, err := authClient.Do(req)
	if err != nil {
		return NeedsLogin, err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	switch resp.StatusCode {
	case http.StatusOK:
		identity := ""
		if f.identityHeader != "" {
			identity = strings.TrimSpace(resp.Header.Get(f.identityHeader))
			if len(identity) > maxIdentityLen {
				return NeedsLogin, fmt.Errorf("auth provider sent an identity longer than %d bytes", maxIdentityLen)
			}
		}
		return Allow(identity), nil
	case http.StatusUnauthorized:
		return NeedsLogin, nil
	}
	return NeedsLogin, fmt.Errorf("auth provider answered %d", resp.StatusCode)
}

// exemptFromLogin reports whether a request is served without the gate. Only
// /healthz is, so monitoring works. The path is cleaned first, so a traversal
// such as /healthz/../admin is gated like the path it resolves to.
func exemptFromLogin(p string) bool {
	return path.Clean("/"+p) == "/healthz"
}

// isReport reports whether a request is a runner's report. A runner has no
// browser session and no forge token, so this one route skips the gate and
// checks its report key itself (notify.go).
func isReport(r *http.Request) bool {
	ok, err := path.Match("/api/repos/*/report", r.URL.Path)
	return err == nil && ok && r.Method == http.MethodPost
}

// isMachinePath reports whether a path is for programs (the JSON API and git
// HTTP). They get 401 JSON instead of a redirect to the login page.
func isMachinePath(p string) bool {
	clean := path.Clean("/" + p)
	return clean == "/api" || strings.HasPrefix(clean, "/api/") ||
		clean == "/git" || strings.HasPrefix(clean, "/git/")
}

// loginGate puts every request, except /healthz and runner reports, behind the Authenticator:
//
//   - a request with a forge token (CLI, git) passes if the token is valid,
//     and gets 401 if not. Handlers still check what the token may do;
//   - with forge's own login, the login page and its API pass (isLoginPath);
//   - otherwise the Authenticator decides: Allow continues, NeedsLogin sends a
//     browser to the login page (API and git callers get 401);
//   - a provider error is 503. The gate fails closed.
//
// With no Authenticator configured it does nothing.
func (s *server) loginGate() gin.HandlerFunc {
	return func(c *gin.Context) {
		if s.authn == nil || exemptFromLogin(c.Request.URL.Path) || isReport(c.Request) {
			c.Next()
			return
		}
		if token := requestToken(c.Request); token != "" {
			ip := clientAddr(c.Request)
			if s.tokenFails.locked(ip) {
				c.AbortWithStatusJSON(http.StatusTooManyRequests, gin.H{"error": "too many failed attempts, try later"})
				return
			}
			if s.validToken(token) {
				c.Next()
				return
			}
			s.tokenFails.fail(ip)
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "invalid token"})
			return
		}
		_, ownLogin := s.authn.(*forgeAuth)
		if ownLogin && isLoginPath(c.Request) {
			c.Next()
			return
		}
		verdict, err := s.authn.Authenticate(c.Request)
		switch {
		case err != nil:
			slog.Warn("login check failed", "error", err)
			c.AbortWithStatusJSON(http.StatusServiceUnavailable, gin.H{"error": "login check unavailable"})
		case verdict.Allowed:
			c.Set(gateIdentityKey, verdict.Identity)
			c.Next()
		case isMachinePath(c.Request.URL.Path):
			// With forge's own login the UI calls the API before sign-in. The
			// header would make the browser open its own password dialog.
			if !ownLogin || strings.HasPrefix(c.Request.URL.Path, "/git/") {
				c.Header("WWW-Authenticate", `Basic realm="forge"`)
			}
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "authentication required"})
		default:
			s.redirectToLogin(c)
		}
	}
}

// gateIdentityKey is the gin context key under which the gate stores the
// opaque identity from an allowed request's Verdict. It is empty when the
// provider names none.
const gateIdentityKey = "gate_identity"

// validToken reports whether token is a valid forge token.
func (s *server) validToken(token string) bool {
	if s.tokenCheck != nil {
		return s.tokenCheck(token)
	}
	_, ok := s.userForToken(token)
	return ok
}

// redirectToLogin sends the browser to the login page, with rd set to the
// page it asked for on forge's public hostname. The hostname comes from
// configuration (FORGE_PUBLIC_HOSTNAME). The Host header is used only when
// that is unset, which the NixOS module rules out when the gate is on.
func (s *server) redirectToLogin(c *gin.Context) {
	host := s.publicHostname
	if host == "" {
		host = c.Request.Host
	}
	target := "https://" + host + c.Request.URL.RequestURI()
	c.Redirect(http.StatusFound, s.authn.LoginURL(target))
}
