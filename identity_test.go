package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

// gateIdentityHeader is the validate response header the test gate uses.
const gateIdentityHeader = "X-Auth-Identity"

// identityGate is a fake login gate. The cookie value picks the answer: a
// linked identity, an unlinked one, a linked but disabled one, or no login.
func identityGate(t *testing.T) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var calls atomic.Int32
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		c, err := r.Cookie("cr_session")
		if err != nil {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		ids := map[string]string{"linked": "id-alice", "stranger": "id-stranger", "disabled": "id-bob"}
		id, ok := ids[c.Value]
		if !ok {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set(gateIdentityHeader, id)
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(fake.Close)
	return fake, &calls
}

func TestIdentityFromGateAnswer(t *testing.T) {
	fake, _ := identityGate(t)
	authn, err := newForwardAuthIdentity(fake.URL+"/auth/validate", "", []string{"cr_session"}, gateIdentityHeader)
	if err != nil {
		t.Fatal(err)
	}
	req := func(cookie string) *http.Request {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		if cookie != "" {
			r.AddCookie(&http.Cookie{Name: "cr_session", Value: cookie})
		}
		return r
	}
	if v, id, err := authn.AuthenticateIdentity(req("linked")); err != nil || v != Allow || id != "id-alice" {
		t.Fatalf("linked: verdict %v identity %q err %v", v, id, err)
	}
	if v, id, err := authn.AuthenticateIdentity(req("nobody")); err != nil || v != NeedsLogin || id != "" {
		t.Fatalf("no login: verdict %v identity %q err %v", v, id, err)
	}

	// Without an identity header configured, an allowed request names no one.
	plain, err := newForwardAuth(fake.URL+"/auth/validate", "", []string{"cr_session"})
	if err != nil {
		t.Fatal(err)
	}
	if v, id, err := plain.AuthenticateIdentity(req("linked")); err != nil || v != Allow || id != "" {
		t.Fatalf("no header configured: verdict %v identity %q err %v", v, id, err)
	}

	// An identity longer than the limit fails closed.
	long := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(gateIdentityHeader, strings.Repeat("x", maxIdentityLen+1))
	}))
	t.Cleanup(long.Close)
	longAuthn, err := newForwardAuthIdentity(long.URL+"/auth/validate", "", []string{"cr_session"}, gateIdentityHeader)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := longAuthn.AuthenticateIdentity(req("x")); err == nil {
		t.Fatal("over-long identity was accepted")
	}

	if _, err := newForwardAuthIdentity(fake.URL+"/auth/validate", "", []string{"cr_session"}, "bad name"); err == nil {
		t.Fatal("invalid identity header name accepted")
	}
}

func TestValidIdentity(t *testing.T) {
	good := []string{"id-alice", "9f1c2a7e-0b7d-4f3a-9d1e-1234567890ab", "user@example.test"}
	for _, s := range good {
		if !validIdentity(s) {
			t.Errorf("%q refused", s)
		}
	}
	bad := []string{"", "has space", "tab\tin", "ctrl\x01", "é", strings.Repeat("x", maxIdentityLen+1)}
	for _, s := range bad {
		if validIdentity(s) {
			t.Errorf("%q accepted", s)
		}
	}
}

func TestIdentityCLIUsage(t *testing.T) {
	var out, errOut bytes.Buffer
	for _, args := range [][]string{
		{"identity"},
		{"identity", "bogus"},
		{"identity", "link", "only-one"},
		{"identity", "unlink"},
		{"identity", "list", "extra"},
		{"identity", "link", "a", "b", "--bad-flag"},
	} {
		if code := runIdentity(nil, args, &out, &errOut); code != 2 {
			t.Errorf("%v: exit %d, want 2", args, code)
		}
	}
}

// idTestDB opens the test database and resets the tables the identity tests use.
func idTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	dsn := os.Getenv("FORGE_TEST_DSN")
	if dsn == "" {
		t.Skip("FORGE_TEST_DSN not set")
	}
	db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := migrate(db); err != nil {
		t.Fatal(err)
	}
	if err := db.Exec("TRUNCATE repos, users, auth_identities RESTART IDENTITY CASCADE").Error; err != nil {
		t.Fatal(err)
	}
	return db
}

func TestIdentityLinkCLI(t *testing.T) {
	db := idTestDB(t)
	for _, name := range []string{"carol", "dan", "erin"} {
		if _, err := newUser(db, name); err != nil {
			t.Fatal(err)
		}
	}
	if err := setDisabled(db, "erin", true); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) (int, string, string) {
		var out, errOut bytes.Buffer
		code := runIdentity(db, append([]string{"identity"}, args...), &out, &errOut)
		return code, out.String(), errOut.String()
	}

	if code, out, _ := run("link", "id-carol", "carol"); code != 0 || !strings.Contains(out, "linked id-carol to carol") {
		t.Fatalf("link: exit %d out %q", code, out)
	}
	// Each side is unique: the identity, and the user.
	if code, _, _ := run("link", "id-carol", "dan"); code != 1 {
		t.Fatalf("relinking an identity: exit %d, want 1", code)
	}
	if code, _, _ := run("link", "id-other", "carol"); code != 1 {
		t.Fatalf("second identity for one user: exit %d, want 1", code)
	}
	if code, _, _ := run("link", "id-x", "nobody"); code != 1 {
		t.Fatalf("unknown user: exit %d, want 1", code)
	}
	if code, _, _ := run("link", "id-erin", "erin"); code != 1 {
		t.Fatalf("disabled user: exit %d, want 1", code)
	}
	if code, _, _ := run("link", "has space", "dan"); code != 1 {
		t.Fatalf("invalid identity: exit %d, want 1", code)
	}

	code, out, _ := run("link", "--json", "id-dan", "dan")
	if code != 0 {
		t.Fatalf("link --json: exit %d", code)
	}
	var linked identityRow
	if err := json.Unmarshal([]byte(out), &linked); err != nil || linked.Identity != "id-dan" || linked.User != "dan" {
		t.Fatalf("link --json output %q: %v", out, err)
	}

	code, out, _ = run("list", "--json")
	if code != 0 {
		t.Fatalf("list --json: exit %d", code)
	}
	var rows []identityRow
	if err := json.Unmarshal([]byte(out), &rows); err != nil || len(rows) != 2 {
		t.Fatalf("list --json output %q: %v", out, err)
	}
	if code, out, _ := run("list"); code != 0 || !strings.Contains(out, "id-carol") {
		t.Fatalf("list: exit %d out %q", code, out)
	}

	if code, out, _ := run("unlink", "--json", "id-carol"); code != 0 || !strings.Contains(out, `"unlinked":true`) {
		t.Fatalf("unlink --json: exit %d out %q", code, out)
	}
	if code, _, _ := run("unlink", "id-carol"); code != 1 {
		t.Fatalf("unlink twice: exit %d, want 1", code)
	}

	// An unlinked identity can no longer open a browser session.
	s := &server{db: db}
	if _, ok := s.userForIdentity("id-carol"); ok {
		t.Fatal("unlinked identity still maps to a user")
	}
	if u, ok := s.userForIdentity("id-dan"); !ok || u.Name != "dan" {
		t.Fatal("linked identity does not map to its user")
	}
}

// TestBrowserSignInByIdentity covers the browser path through the login gate:
// a linked identity gets a session, an unlinked one gets 403, and the token
// paste path is gone.
func TestBrowserSignInByIdentity(t *testing.T) {
	db := idTestDB(t)
	fake, _ := identityGate(t)
	authn, err := newForwardAuthIdentity(fake.URL+"/auth/validate", "", []string{"cr_session"}, gateIdentityHeader)
	if err != nil {
		t.Fatal(err)
	}
	s := &server{db: db, reposDir: t.TempDir(), publicHostname: "forge.example.test", authn: authn}
	srv := httptest.NewServer(s.routes())
	t.Cleanup(srv.Close)

	aliceToken, err := newUser(db, "alice")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := newUser(db, "stranger"); err != nil {
		t.Fatal(err)
	}
	if _, err := newUser(db, "bob"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := linkIdentity(db, "id-alice", "alice"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := linkIdentity(db, "id-bob", "bob"); err != nil {
		t.Fatal(err)
	}
	if err := setDisabled(db, "bob", true); err != nil {
		t.Fatal(err)
	}

	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	// do sends a same-origin browser request with the given Cookie header and
	// optional bearer token.
	do := func(method, path, body, cookies, bearer, origin, contentType string) *http.Response {
		t.Helper()
		req, _ := http.NewRequest(method, srv.URL+path, strings.NewReader(body))
		if contentType != "" {
			req.Header.Set("Content-Type", contentType)
		}
		if origin == "" {
			origin = srv.URL
		}
		req.Header.Set("Origin", origin)
		if cookies != "" {
			req.Header.Set("Cookie", cookies)
		}
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		res, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { res.Body.Close() })
		return res
	}
	gate := func(v string) string { return "cr_session=" + v }
	sessionCookieOf := func(res *http.Response) *http.Cookie {
		for _, c := range res.Cookies() {
			if c.Name == sessionCookie {
				return c
			}
		}
		return nil
	}

	// Linked identity: 201, a session cookie with the right attributes, and
	// the session works.
	res := do(http.MethodPost, "/api/session", "{}", gate("linked"), "", "", "application/json")
	if res.StatusCode != http.StatusCreated {
		t.Fatalf("linked identity sign in: %d", res.StatusCode)
	}
	c := sessionCookieOf(res)
	if c == nil || !c.HttpOnly || !c.Secure || c.SameSite != http.SameSiteStrictMode {
		t.Fatalf("session cookie attributes wrong: %+v", c)
	}
	whoRes := do(http.MethodGet, "/api/session", "", gate("linked")+"; "+sessionCookie+"="+c.Value, "", "", "")
	var who struct {
		User string `json:"user"`
	}
	if err := json.NewDecoder(whoRes.Body).Decode(&who); err != nil || whoRes.StatusCode != http.StatusOK || who.User != "alice" {
		t.Fatalf("who am i after sign in: %d %+v", whoRes.StatusCode, who)
	}

	// Unlinked identity: 403 with the ask-an-admin message, and no session.
	res = do(http.MethodPost, "/api/session", "{}", gate("stranger"), "", "", "application/json")
	var body struct {
		Error string `json:"error"`
	}
	_ = json.NewDecoder(res.Body).Decode(&body)
	if res.StatusCode != http.StatusForbidden || !strings.Contains(body.Error, "Ask an admin") {
		t.Fatalf("unlinked identity: %d %q", res.StatusCode, body.Error)
	}
	if sessionCookieOf(res) != nil {
		t.Fatal("unlinked identity got a session cookie")
	}

	// A linked identity whose user is disabled gets the same 403.
	if res := do(http.MethodPost, "/api/session", "{}", gate("disabled"), "", "", "application/json"); res.StatusCode != http.StatusForbidden {
		t.Fatalf("disabled user: %d", res.StatusCode)
	}

	// The token paste path is gone. A token in the body does nothing with no
	// login, and a bearer token has no identity, so both are refused.
	tokenBody := `{"token":"` + aliceToken + `"}`
	if res := do(http.MethodPost, "/api/session", tokenBody, "", "", "", "application/json"); res.StatusCode != http.StatusUnauthorized {
		t.Fatalf("token body without login: %d, want 401", res.StatusCode)
	}
	if res := do(http.MethodPost, "/api/session", "{}", "", aliceToken, "", "application/json"); res.StatusCode != http.StatusForbidden {
		t.Fatalf("bearer token sign in: %d, want 403", res.StatusCode)
	}

	// Cross-site and non-JSON sign-ins are refused, as before.
	if res := do(http.MethodPost, "/api/session", "{}", gate("linked"), "", "https://evil.example", "application/json"); res.StatusCode != http.StatusForbidden {
		t.Fatalf("cross-site sign in: %d", res.StatusCode)
	}
	if res := do(http.MethodPost, "/api/session", "{}", gate("linked"), "", "", "text/plain"); res.StatusCode != http.StatusUnsupportedMediaType {
		t.Fatalf("non-JSON sign in: %d", res.StatusCode)
	}

	// After unlinking, the same login is refused.
	if err := unlinkIdentity(db, "id-alice"); err != nil {
		t.Fatal(err)
	}
	if res := do(http.MethodPost, "/api/session", "{}", gate("linked"), "", "", "application/json"); res.StatusCode != http.StatusForbidden {
		t.Fatalf("unlinked after unlink: %d", res.StatusCode)
	}
}
