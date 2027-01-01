package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

// TestBrowserSessionReadsPrivateRepos needs FORGE_TEST_DSN and is skipped
// otherwise.
func TestBrowserSessionReadsPrivateRepos(t *testing.T) {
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
	if err := db.Exec("TRUNCATE repos, users, audit_events RESTART IDENTITY CASCADE").Error; err != nil {
		t.Fatal(err)
	}
	s := &server{db: db, reposDir: t.TempDir()}
	srv := httptest.NewServer(s.routes())
	t.Cleanup(srv.Close)

	tokens := map[string]string{}
	for _, name := range []string{"owner", "member", "other"} {
		if tokens[name], err = newUser(db, name); err != nil {
			t.Fatal(err)
		}
	}
	if code, body := apiPost(t, srv.URL+"/api/repos", tokens["owner"], `{"name":"hidden","private":true}`); code != http.StatusCreated {
		t.Fatalf("create: %d %s", code, body)
	}
	if code, body := apiPost(t, srv.URL+"/api/repos/hidden/members", tokens["owner"], `{"user":"member"}`); code != http.StatusNoContent {
		t.Fatalf("add member: %d %s", code, body)
	}

	session := func(name string) string {
		u, err := findUser(db, name)
		if err != nil {
			t.Fatal(err)
		}
		value := "session-of-" + name
		ws := WebSession{UserID: u.ID, TokenHash: hashToken(value), CreatedAt: time.Now(), ExpiresAt: time.Now().Add(time.Hour)}
		if err := db.Create(&ws).Error; err != nil {
			t.Fatal(err)
		}
		return value
	}
	get := func(path, cookie string) (int, string) {
		req, _ := http.NewRequest(http.MethodGet, srv.URL+path, nil)
		if cookie != "" {
			req.AddCookie(&http.Cookie{Name: sessionCookie, Value: cookie})
		}
		return do(t, req)
	}

	for _, name := range []string{"owner", "member", "other"} {
		cookie, sees := session(name), name != "other"
		if _, body := get("/api/repos", cookie); strings.Contains(body, "hidden") != sees {
			t.Errorf("%s: repo list = %s", name, body)
		}
		want := http.StatusOK
		if !sees {
			want = http.StatusNotFound
		}
		if code, body := get("/api/repos/hidden/branches", cookie); code != want {
			t.Errorf("%s: branches %d %s, want %d", name, code, body, want)
		}
		// The cookie is for the web UI only, not for git.
		if code, _ := get("/git/hidden.git/info/refs?service=git-upload-pack", cookie); code != http.StatusNotFound {
			t.Errorf("%s: git with a cookie: %d, want 404", name, code)
		}
	}
	if _, body := get("/api/repos", ""); strings.Contains(body, "hidden") {
		t.Errorf("anonymous repo list = %s", body)
	}
	if err := db.Model(&WebSession{}).Where("1 = 1").Update("revoked_at", time.Now()).Error; err != nil {
		t.Fatal(err)
	}
	if code, _ := get("/api/repos/hidden/branches", "session-of-owner"); code != http.StatusNotFound {
		t.Errorf("signed out: %d, want 404", code)
	}
}
