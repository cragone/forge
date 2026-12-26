package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

func TestSameOrigin(t *testing.T) {
	s := &server{publicHostname: "forge.example.test"}
	cases := []struct {
		name   string
		host   string
		origin string
		fetch  string
		want   bool
	}{
		{"origin matches host", "forge.example.test", "https://forge.example.test", "", true},
		{"origin matches public hostname", "127.0.0.1:8080", "https://forge.example.test", "", true},
		{"other origin refused", "forge.example.test", "https://evil.example", "", false},
		{"null origin refused", "forge.example.test", "null", "", false},
		{"no origin, same-origin fetch", "forge.example.test", "", "same-origin", true},
		{"no origin, cross-site fetch refused", "forge.example.test", "", "cross-site", false},
		{"no origin and no fetch metadata refused", "forge.example.test", "", "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodPost, "/api/session", nil)
			r.Host = tc.host
			if tc.origin != "" {
				r.Header.Set("Origin", tc.origin)
			}
			if tc.fetch != "" {
				r.Header.Set("Sec-Fetch-Site", tc.fetch)
			}
			if got := s.sameOrigin(r); got != tc.want {
				t.Errorf("sameOrigin = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestCSRFTokenIsDerivedFromCookie(t *testing.T) {
	a := csrfToken("cookie-one")
	if a != csrfToken("cookie-one") {
		t.Fatal("csrf token not deterministic")
	}
	if a == csrfToken("cookie-two") {
		t.Fatal("different sessions share a csrf token")
	}
	if a == "cookie-one" || len(a) != 64 {
		t.Fatalf("unexpected csrf token shape: %q", a)
	}
}

// TestWebSessions covers sign-in, the cookie attributes, CSRF on logout,
// logout, and a disabled user. It needs FORGE_TEST_DSN and is skipped otherwise.
func TestWebSessions(t *testing.T) {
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
	if err := db.Exec("TRUNCATE repos, users RESTART IDENTITY CASCADE").Error; err != nil {
		t.Fatal(err)
	}
	s := &server{db: db, reposDir: t.TempDir(), publicHostname: "forge.example.test"}
	srv := httptest.NewServer(s.routes())
	t.Cleanup(srv.Close)

	token, err := newUser(db, "alice")
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	// do sends a request as a same-origin browser would, with optional cookie and CSRF header.
	do := func(method, path, body, cookie, csrf string) *http.Response {
		t.Helper()
		req, _ := http.NewRequest(method, srv.URL+path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", srv.URL)
		if cookie != "" {
			req.Header.Set("Cookie", sessionCookie+"="+cookie)
		}
		if csrf != "" {
			req.Header.Set(csrfHeader, csrf)
		}
		res, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { res.Body.Close() })
		return res
	}
	cookieValue := func(res *http.Response) *http.Cookie {
		for _, c := range res.Cookies() {
			if c.Name == sessionCookie {
				return c
			}
		}
		return nil
	}

	if res := do(http.MethodPost, "/api/session", `{"token":"nope"}`, "", ""); res.StatusCode != http.StatusUnauthorized {
		t.Fatalf("bad token: %d", res.StatusCode)
	}
	if res := do(http.MethodPost, "/api/session", `{"token":"`+token+`"}`, "", ""); res.StatusCode != http.StatusCreated {
		t.Fatalf("sign in with a token: %d", res.StatusCode)
	}
	res := do(http.MethodPost, "/api/session", `{"token":"`+token+`"}`, "", "")
	c := cookieValue(res)
	if c == nil || !c.HttpOnly || !c.Secure || c.SameSite != http.SameSiteStrictMode {
		t.Fatalf("session cookie attributes wrong: %+v", c)
	}
	cookie := c.Value

	if res := do(http.MethodPost, "/api/session", `{"token":"`+token+`"}`, "", ""); res.StatusCode != http.StatusCreated {
		t.Fatalf("second sign in: %d", res.StatusCode)
	}
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/session", strings.NewReader(`{"token":"x"}`))
	req.Header.Set("Content-Type", "text/plain")
	req.Header.Set("Origin", srv.URL)
	if r, err := client.Do(req); err != nil || r.StatusCode != http.StatusUnsupportedMediaType {
		t.Fatalf("non-JSON sign in not refused")
	}

	if res := do(http.MethodGet, "/api/session", "", cookie, ""); res.StatusCode != http.StatusOK {
		t.Fatalf("who am i with cookie: %d", res.StatusCode)
	}
	csrf := csrfToken(cookie)

	if res := do(http.MethodPost, "/api/session/logout", "", cookie, ""); res.StatusCode != http.StatusForbidden {
		t.Fatalf("logout without CSRF token: %d", res.StatusCode)
	}
	if res := do(http.MethodPost, "/api/session/logout", "", cookie, "wrong"); res.StatusCode != http.StatusForbidden {
		t.Fatalf("logout with wrong CSRF token: %d", res.StatusCode)
	}
	if res := do(http.MethodPost, "/api/session/logout", "", cookie, csrf); res.StatusCode != http.StatusNoContent {
		t.Fatalf("logout with CSRF token: %d", res.StatusCode)
	}
	if res := do(http.MethodGet, "/api/session", "", cookie, ""); res.StatusCode != http.StatusUnauthorized {
		t.Fatalf("cookie still works after logout: %d", res.StatusCode)
	}

	// The token still works for the API, with no session involved.
	if res := do(http.MethodGet, "/api/repos", "", "", ""); res.StatusCode != http.StatusOK {
		t.Fatalf("api after logout: %d", res.StatusCode)
	}

	// A disabled user loses the session at once.
	fresh := do(http.MethodPost, "/api/session", `{"token":"`+token+`"}`, "", "")
	live := cookieValue(fresh).Value
	if err := setDisabled(db, "alice", true); err != nil {
		t.Fatal(err)
	}
	if res := do(http.MethodGet, "/api/session", "", live, ""); res.StatusCode != http.StatusUnauthorized {
		t.Fatalf("disabled user's session still works: %d", res.StatusCode)
	}
}
