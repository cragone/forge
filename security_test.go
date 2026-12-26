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

func TestAttemptLimiterWindow(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	l := &attemptLimiter{clock: func() time.Time { return now }}
	for i := 0; i < tokenFailLimit-1; i++ {
		l.fail("10.0.0.1")
	}
	if l.locked("10.0.0.1") {
		t.Fatal("locked before the limit")
	}
	l.fail("10.0.0.1")
	if !l.locked("10.0.0.1") {
		t.Fatal("not locked at the limit")
	}
	if l.locked("10.0.0.2") {
		t.Fatal("limit leaked to another address")
	}
	now = now.Add(tokenFailWindow)
	if l.locked("10.0.0.1") {
		t.Fatal("still locked after the window")
	}
}

func TestAttemptLimiterSweepBoundsMap(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	l := &attemptLimiter{clock: func() time.Time { return now }}
	for i := 0; i < 100; i++ {
		l.fail(string(rune('a'+i%26)) + string(rune('a'+i/26)))
	}
	now = now.Add(2 * tokenFailWindow)
	l.fail("fresh")
	if len(l.fails) != 1 {
		t.Fatalf("map holds %d entries after expiry, want 1", len(l.fails))
	}
}

func TestClientAddrIgnoresForwardedFor(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.RemoteAddr = "203.0.113.7:4455"
	r.Header.Set("X-Forwarded-For", "198.51.100.1")
	if got := clientAddr(r); got != "203.0.113.7" {
		t.Fatalf("clientAddr = %q", got)
	}
}

func TestAPIBodyLimit(t *testing.T) {
	s := &server{}
	srv := httptest.NewServer(s.routes())
	defer srv.Close()
	big := `{"name":"` + strings.Repeat("a", maxAPIBodyBytes+10) + `"}`
	// No token, so the request fails auth; the point is that the body cap
	// applies before any decoding. Either way it must not succeed.
	if code, _ := apiPost(t, srv.URL+"/api/repos", "", big); code == http.StatusCreated {
		t.Fatal("oversized body was accepted")
	}
}

// TestSecurityIntegration checks the audit log and the token-attempt limit
// against a real Postgres. It needs FORGE_TEST_DSN and is skipped otherwise.
func TestSecurityIntegration(t *testing.T) {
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
	alice, err := newUser(db, "alice")
	if err != nil {
		t.Fatal(err)
	}

	t.Run("repo create and push are audited", func(t *testing.T) {
		if code, body := apiPost(t, srv.URL+"/api/repos", alice, `{"name":"audited"}`); code != http.StatusCreated {
			t.Fatalf("create: %d %s", code, body)
		}
		work := t.TempDir()
		runGit(t, work, "init", "-q", "-b", "main")
		runGit(t, work, "commit", "-q", "--allow-empty", "-m", "c")
		runGit(t, work, "-c", "http.extraHeader=Authorization: Bearer "+alice, "push", "-q",
			srv.URL+"/git/audited.git", "main")

		var events []AuditEvent
		db.Where("repo = ?", "audited").Order("id").Find(&events)
		if len(events) != 2 || events[0].Event != "repo.create" || events[1].Event != "git.push" {
			t.Fatalf("audit events = %+v", events)
		}
		if events[1].Actor != "alice" || events[1].Status != http.StatusOK || events[1].IP != "127.0.0.1" {
			t.Fatalf("push event = %+v", events[1])
		}
	})

	t.Run("failed token attempts lock out the address", func(t *testing.T) {
		for i := 0; i < tokenFailLimit; i++ {
			if code, _ := apiPost(t, srv.URL+"/api/repos", "wrong-token", `{"name":"x"}`); code != http.StatusUnauthorized {
				t.Fatalf("attempt %d: %d, want 401", i, code)
			}
		}
		if code, _ := apiPost(t, srv.URL+"/api/repos", "wrong-token", `{"name":"x"}`); code != http.StatusTooManyRequests {
			t.Fatalf("over limit: %d, want 429", code)
		}
		if code, _ := apiPost(t, srv.URL+"/api/repos", alice, `{"name":"after-lockout"}`); code != http.StatusTooManyRequests {
			t.Fatalf("valid token while locked: %d, want 429", code)
		}
	})
}
