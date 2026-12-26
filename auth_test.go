package main

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/gin-gonic/gin"
)

const testPublicHost = "forge.example.test"

// gateServer returns a server gated by a fake charlesragone-auth. The fake
// answers with status, and counts the calls it receives.
func gateServer(t *testing.T, status int) (*server, *atomic.Int32, *httptest.Server) {
	t.Helper()
	var calls atomic.Int32
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path != "/auth/validate" {
			t.Errorf("validate called on %q", r.URL.Path)
		}
		// Only the session cookie may be forwarded.
		if got := r.Header.Get("Cookie"); got != "cr_session=good-token" {
			t.Errorf("validate got Cookie %q, want only cr_session", got)
		}
		w.WriteHeader(status)
	}))
	t.Cleanup(fake.Close)

	validate, err := parseValidateURL(fake.URL + "/auth/validate")
	if err != nil {
		t.Fatal(err)
	}
	s := &server{
		authValidate:   validate,
		loginPage:      loginURL(validate),
		publicHostname: testPublicHost,
	}
	return s, &calls, fake
}

// gateEngine serves every path with a 200 "ok", behind the login gate.
func gateEngine(s *server) *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(s.loginGate())
	r.Any("/*path", func(c *gin.Context) { c.String(http.StatusOK, "ok") })
	return r
}

func doGet(t *testing.T, r http.Handler, target string, cookie string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, target, nil)
	req.Host = testPublicHost
	if cookie != "" {
		req.Header.Set("Cookie", cookie)
	}
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	return rec
}

func TestLoginGateDisabledWithoutValidateURL(t *testing.T) {
	s := &server{}
	rec := doGet(t, gateEngine(s), "/", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 with the gate disabled", rec.Code)
	}
}

func TestLoginGateRedirectsWithoutCookie(t *testing.T) {
	s, calls, _ := gateServer(t, http.StatusOK)
	rec := doGet(t, gateEngine(s), "/repos/demo?tab=log", "")

	if rec.Code != http.StatusFound {
		t.Fatalf("status = %d, want 302", rec.Code)
	}
	loc := rec.Header().Get("Location")
	wantRD := "https://" + testPublicHost + "/repos/demo?tab=log"
	prefix := s.loginPage + "?rd="
	if !strings.HasPrefix(loc, prefix) {
		t.Fatalf("Location = %q, want the login page %q", loc, prefix)
	}
	rd, err := url.QueryUnescape(strings.TrimPrefix(loc, prefix))
	if err != nil {
		t.Fatal(err)
	}
	if rd != wantRD {
		t.Fatalf("rd = %q, want %q", rd, wantRD)
	}
	if n := calls.Load(); n != 0 {
		t.Fatalf("validate called %d times for a request with no cookie", n)
	}
}

func TestLoginGateEmptyCookieRedirects(t *testing.T) {
	s, _, _ := gateServer(t, http.StatusOK)
	rec := doGet(t, gateEngine(s), "/", "cr_session=")
	if rec.Code != http.StatusFound {
		t.Fatalf("status = %d, want 302", rec.Code)
	}
}

func TestLoginGateValidSessionPasses(t *testing.T) {
	s, calls, _ := gateServer(t, http.StatusOK)
	rec := doGet(t, gateEngine(s), "/", "other=1; cr_session=good-token; x=2")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if n := calls.Load(); n != 1 {
		t.Fatalf("validate called %d times, want 1", n)
	}
}

func TestLoginGateInvalidSessionRedirects(t *testing.T) {
	s, _, _ := gateServer(t, http.StatusUnauthorized)
	rec := doGet(t, gateEngine(s), "/", "cr_session=good-token")
	if rec.Code != http.StatusFound {
		t.Fatalf("status = %d, want 302", rec.Code)
	}
	if !strings.HasPrefix(rec.Header().Get("Location"), s.loginPage+"?rd=") {
		t.Fatalf("Location = %q", rec.Header().Get("Location"))
	}
}

func TestLoginGateFailsClosed(t *testing.T) {
	cases := map[string]int{
		"server error":   http.StatusInternalServerError,
		"redirect":       http.StatusFound,
		"forbidden":      http.StatusForbidden,
		"unexpected 2xx": http.StatusNoContent,
	}
	for name, status := range cases {
		t.Run(name, func(t *testing.T) {
			s, _, _ := gateServer(t, status)
			rec := doGet(t, gateEngine(s), "/", "cr_session=good-token")
			if rec.Code != http.StatusServiceUnavailable {
				t.Fatalf("status = %d, want 503 (fail closed)", rec.Code)
			}
			if strings.Contains(rec.Body.String(), "ok") {
				t.Fatal("gated content leaked")
			}
		})
	}
}

func TestLoginGateUnreachableAuthFailsClosed(t *testing.T) {
	fake := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	fake.Close() // nothing listens here any more
	validate, err := parseValidateURL(fake.URL + "/auth/validate")
	if err != nil {
		t.Fatal(err)
	}
	s := &server{authValidate: validate, loginPage: loginURL(validate), publicHostname: testPublicHost}
	rec := doGet(t, gateEngine(s), "/", "cr_session=good-token")
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", rec.Code)
	}
}

func TestLoginGateExemptPathsSkipTheGate(t *testing.T) {
	s, calls, _ := gateServer(t, http.StatusUnauthorized)
	r := gateEngine(s)
	for _, p := range []string{
		"/healthz",
		"/api",
		"/api/repos",
		"/api/repos/demo/commits",
		"/git",
		"/git/demo.git/info/refs",
	} {
		rec := doGet(t, r, p, "")
		if rec.Code != http.StatusOK {
			t.Errorf("%s: status = %d, want 200 (exempt from the login)", p, rec.Code)
		}
	}
	if n := calls.Load(); n != 0 {
		t.Fatalf("validate called %d times for exempt paths", n)
	}
}

func TestLoginGateTraversalIsGated(t *testing.T) {
	s, _, _ := gateServer(t, http.StatusOK)
	r := gateEngine(s)
	for _, p := range []string{
		"/api/../ui",
		"/git/../secret",
		"/api/../../index.html",
		"/apiary",
		"/healthz/../admin",
	} {
		rec := doGet(t, r, p, "")
		if rec.Code != http.StatusFound {
			t.Errorf("%s: status = %d, want 302 (gated)", p, rec.Code)
		}
	}
}

func TestParseValidateURL(t *testing.T) {
	good := []string{
		"https://auth.charlesragone.com/auth/validate",
		"http://127.0.0.1:9000/auth/validate",
	}
	for _, raw := range good {
		if _, err := parseValidateURL(raw); err != nil {
			t.Errorf("parseValidateURL(%q): %v", raw, err)
		}
	}
	bad := []string{"", "auth.charlesragone.com/auth/validate", "ftp://auth.example/x", "https:///validate", "://bad"}
	for _, raw := range bad {
		if _, err := parseValidateURL(raw); err == nil {
			t.Errorf("parseValidateURL(%q) accepted an invalid URL", raw)
		}
	}
}

func TestLoginURLIsSameOrigin(t *testing.T) {
	u, err := parseValidateURL("https://auth.charlesragone.com/auth/validate?x=1")
	if err != nil {
		t.Fatal(err)
	}
	if got := loginURL(u); got != "https://auth.charlesragone.com/" {
		t.Fatalf("loginURL = %q", got)
	}
}
