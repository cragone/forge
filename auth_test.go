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

// gateServer returns a server gated by a fake auth provider. The fake answers
// with status, and counts the calls it receives.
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

	authn, err := newForwardAuth(fake.URL+"/auth/validate", "", []string{"cr_session"})
	if err != nil {
		t.Fatal(err)
	}
	s := &server{
		authn:          authn,
		publicHostname: testPublicHost,
		tokenCheck:     func(tok string) bool { return tok == "forge-token" },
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

func TestLoginGateDisabledWithoutAuthenticator(t *testing.T) {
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
	prefix := s.authn.(*forwardAuth).loginURL + "?rd="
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
	if !strings.HasPrefix(rec.Header().Get("Location"), s.authn.(*forwardAuth).loginURL+"?rd=") {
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
	authn, err := newForwardAuth(fake.URL+"/auth/validate", "", []string{"cr_session"})
	if err != nil {
		t.Fatal(err)
	}
	s := &server{authn: authn, publicHostname: testPublicHost}
	rec := doGet(t, gateEngine(s), "/", "cr_session=good-token")
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", rec.Code)
	}
}

func TestLoginGateOnlyHealthzIsExempt(t *testing.T) {
	s, calls, _ := gateServer(t, http.StatusUnauthorized)
	r := gateEngine(s)
	if rec := doGet(t, r, "/healthz", ""); rec.Code != http.StatusOK {
		t.Errorf("/healthz: status = %d, want 200", rec.Code)
	}
	for _, p := range []string{"/api", "/api/repos", "/api/repos/demo/commits", "/git", "/git/demo.git/info/refs"} {
		rec := doGet(t, r, p, "")
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("%s: status = %d, want 401 (gated, no redirect for machines)", p, rec.Code)
		}
	}
	if n := calls.Load(); n != 0 {
		t.Fatalf("validate called %d times for cookie-less requests", n)
	}
}

func TestLoginGateForgeTokens(t *testing.T) {
	s, calls, _ := gateServer(t, http.StatusUnauthorized)
	r := gateEngine(s)
	get := func(path, token string) int {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		return rec.Code
	}
	if code := get("/api/repos", "forge-token"); code != http.StatusOK {
		t.Errorf("valid token: status = %d, want 200", code)
	}
	if code := get("/api/repos", "bogus"); code != http.StatusUnauthorized {
		t.Errorf("bogus token: status = %d, want 401", code)
	}
	if code := get("/", "bogus"); code != http.StatusUnauthorized {
		t.Errorf("bogus token on UI: status = %d, want 401", code)
	}
	if n := calls.Load(); n != 0 {
		t.Fatalf("validate called %d times for token requests", n)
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

func TestNewForwardAuth(t *testing.T) {
	cookies := []string{"cr_session"}
	good := []string{"https://auth.example/auth/validate", "http://127.0.0.1:9000/auth/validate"}
	for _, raw := range good {
		if _, err := newForwardAuth(raw, "", cookies); err != nil {
			t.Errorf("newForwardAuth(%q): %v", raw, err)
		}
	}
	bad := []string{"", "auth.example/auth/validate", "ftp://auth.example/x", "https:///validate", "://bad"}
	for _, raw := range bad {
		if _, err := newForwardAuth(raw, "", cookies); err == nil {
			t.Errorf("newForwardAuth(%q) accepted an invalid URL", raw)
		}
	}
	if _, err := newForwardAuth(good[0], "", nil); err == nil {
		t.Error("no cookie names accepted")
	}
	if _, err := newForwardAuth(good[0], "ftp://login", cookies); err == nil {
		t.Error("bad login URL accepted")
	}
}

func TestForwardAuthLoginURL(t *testing.T) {
	f, err := newForwardAuth("https://auth.example/auth/validate?x=1", "", []string{"c"})
	if err != nil {
		t.Fatal(err)
	}
	if got := f.LoginURL("https://a/b"); got != "https://auth.example/?rd=https%3A%2F%2Fa%2Fb" {
		t.Errorf("default login URL = %q", got)
	}
	f, _ = newForwardAuth("https://auth.example/v", "https://login.example/in?app=1", []string{"c"})
	if got := f.LoginURL("https://a"); got != "https://login.example/in?app=1&rd=https%3A%2F%2Fa" {
		t.Errorf("explicit login URL = %q", got)
	}
}
