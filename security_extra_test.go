package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

func TestForwardedOnlyFromLocalRelay(t *testing.T) {
	cases := []struct {
		name, remote, xff, want string
	}{
		{"local relay, client address is the last entry", "127.0.0.1:5000", "203.0.113.9, 198.51.100.1", "198.51.100.1"},
		{"local relay without the header", "127.0.0.1:5000", "", "127.0.0.1"},
		{"other peer, header ignored", "203.0.113.7:4455", "198.51.100.1", "203.0.113.7"},
		{"loopback IPv6 is not the relay", "[::1]:5000", "198.51.100.1", "::1"},
	}
	for _, tc := range cases {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.RemoteAddr = tc.remote
		if tc.xff != "" {
			r.Header.Set("X-Forwarded-For", tc.xff)
		}
		if got := clientAddr(r); got != tc.want {
			t.Errorf("%s: clientAddr = %q, want %q", tc.name, got, tc.want)
		}
	}
}

// TestGitLimitsAndAuditRead checks the owner-only audit read and retention
// against a real Postgres. It needs FORGE_TEST_DSN and is skipped otherwise.
func TestGitLimitsAndAuditRead(t *testing.T) {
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
	bob, err := newUser(db, "bob")
	if err != nil {
		t.Fatal(err)
	}
	if code, body := apiPost(t, srv.URL+"/api/repos", alice, `{"name":"mine"}`); code != http.StatusCreated {
		t.Fatalf("create: %d %s", code, body)
	}

	t.Run("audit read is owner only", func(t *testing.T) {
		var events []AuditEvent
		if code, _ := apiGet(t, srv.URL+"/api/repos/mine/audit"); code != http.StatusUnauthorized {
			t.Fatalf("anonymous: %d, want 401", code)
		}
		if code, _ := apiGetAuth(t, srv.URL+"/api/repos/mine/audit", bob); code != http.StatusForbidden {
			t.Fatalf("other user: %d, want 403", code)
		}
		code, body := apiGetAuth(t, srv.URL+"/api/repos/mine/audit", alice)
		if code != http.StatusOK {
			t.Fatalf("owner: %d %s", code, body)
		}
		if err := json.Unmarshal([]byte(body), &events); err != nil || len(events) != 1 || events[0].Event != "repo.create" {
			t.Fatalf("owner events = %s", body)
		}
		if strings.Contains(body, "token") {
			t.Fatal("audit response mentions a token")
		}
	})

	t.Run("events past 90 days are pruned", func(t *testing.T) {
		old := AuditEvent{At: time.Now().Add(-91 * 24 * time.Hour), Event: "old", Actor: "alice", Repo: "mine", Status: 200, IP: "127.0.0.1"}
		if err := db.Create(&old).Error; err != nil {
			t.Fatal(err)
		}
		if err := s.pruneAudit(time.Now()); err != nil {
			t.Fatal(err)
		}
		var n int64
		db.Model(&AuditEvent{}).Where("event = ?", "old").Count(&n)
		if n != 0 {
			t.Fatalf("old event kept")
		}
		db.Model(&AuditEvent{}).Where("event = ?", "repo.create").Count(&n)
		if n != 1 {
			t.Fatalf("recent event pruned")
		}
	})

	t.Run("delete is audited", func(t *testing.T) {
		if code, _ := apiDelete(t, srv.URL+"/api/repos/mine", alice); code != http.StatusNoContent {
			t.Fatalf("delete: %d", code)
		}
		var n int64
		db.Model(&AuditEvent{}).Where("event = ? AND repo = ?", "repo.delete", "mine").Count(&n)
		if n != 1 {
			t.Fatalf("delete not audited")
		}
	})

	t.Run("git body over the cap is refused", func(t *testing.T) {
		big := strings.Repeat("x", maxGitBodyBytes+1)
		req, _ := http.NewRequest(http.MethodPost, srv.URL+"/git/mine.git/git-receive-pack", strings.NewReader(big))
		req.Header.Set("Authorization", "Bearer "+alice)
		resp, err := http.DefaultClient.Do(req)
		if err == nil {
			defer resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				t.Fatal("oversized git body accepted")
			}
		}
	})
}

// apiGetAuth is a GET with a bearer token.
func apiGetAuth(t *testing.T, target, token string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, target, nil)
	req.Header.Set("Authorization", "Bearer "+token)
	return do(t, req)
}

// apiDelete is a DELETE with a bearer token.
func apiDelete(t *testing.T, target, token string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodDelete, target, nil)
	req.Header.Set("Authorization", "Bearer "+token)
	return do(t, req)
}
