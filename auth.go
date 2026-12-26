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

// sessionCookie is the charlesragone-auth session cookie. It is scoped to
// .charlesragone.com, so the browser sends it to forge's public hostname.
const sessionCookie = "cr_session"

// authTimeout bounds one call to charlesragone-auth's validate endpoint.
const authTimeout = 5 * time.Second

// authClient calls charlesragone-auth. Redirects are not followed: a 3xx from
// the validate endpoint is not a valid answer and fails closed.
var authClient = &http.Client{
	Timeout: authTimeout,
	CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	},
}

// parseValidateURL checks the charlesragone-auth validate URL at startup, so a
// typo fails the service instead of locking every request out later.
func parseValidateURL(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("parse auth validate URL: %w", err)
	}
	if u.Scheme != "https" && u.Scheme != "http" {
		return nil, fmt.Errorf("auth validate URL %q must use http or https", raw)
	}
	if u.Host == "" {
		return nil, fmt.Errorf("auth validate URL %q has no host", raw)
	}
	return u, nil
}

// loginURL is the login page on the same origin as the validate endpoint,
// for example https://auth.charlesragone.com/.
func loginURL(validate *url.URL) string {
	return validate.Scheme + "://" + validate.Host + "/"
}

// exemptFromLogin reports whether a request is served without the login gate.
// /healthz, the JSON API and git HTTP keep their own auth (none, or a forge
// token). The path is cleaned first, so a traversal such as /api/../ui is
// gated like the path it resolves to.
func exemptFromLogin(p string) bool {
	clean := path.Clean("/" + p)
	return clean == "/healthz" ||
		clean == "/api" || strings.HasPrefix(clean, "/api/") ||
		clean == "/git" || strings.HasPrefix(clean, "/git/")
}

// loginGate requires a valid charlesragone-auth session for every request
// outside exemptFromLogin. With no validate URL configured it does nothing.
//
//   - no cr_session cookie: redirect to the login page (no network call);
//   - validate answers 200: the request continues;
//   - validate answers 401: redirect to the login page;
//   - anything else, including a network error: 503. The gate fails closed.
func (s *server) loginGate() gin.HandlerFunc {
	return func(c *gin.Context) {
		if s.authValidate == nil || exemptFromLogin(c.Request.URL.Path) {
			c.Next()
			return
		}
		cookie, err := c.Request.Cookie(sessionCookie)
		if err != nil || cookie.Value == "" {
			s.redirectToLogin(c)
			return
		}
		status, err := checkSession(c.Request.Context(), s.authValidate.String(), cookie.Value)
		switch {
		case err != nil:
			slog.Warn("login check failed", "error", err)
			c.AbortWithStatusJSON(http.StatusServiceUnavailable, gin.H{"error": "login check unavailable"})
		case status == http.StatusOK:
			c.Next()
		case status == http.StatusUnauthorized:
			s.redirectToLogin(c)
		default:
			slog.Warn("login check unexpected status", "status", status)
			c.AbortWithStatusJSON(http.StatusServiceUnavailable, gin.H{"error": "login check unavailable"})
		}
	}
}

// checkSession asks charlesragone-auth whether token is a valid session. Only
// the session cookie is sent, never the caller's other cookies.
func checkSession(ctx context.Context, validateURL, token string) (int, error) {
	ctx, cancel := context.WithTimeout(ctx, authTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, validateURL, nil)
	if err != nil {
		return 0, err
	}
	req.AddCookie(&http.Cookie{Name: sessionCookie, Value: token})
	resp, err := authClient.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	return resp.StatusCode, nil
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
	c.Redirect(http.StatusFound, s.loginPage+"?rd="+url.QueryEscape(target))
}
