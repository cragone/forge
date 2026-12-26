package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

// TestTokenLifecycle covers labels, expiry, revocation, rotation, disabling
// and the admin CLI. It needs FORGE_TEST_DSN and is skipped otherwise.
func TestTokenLifecycle(t *testing.T) {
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
	s := &server{db: db, reposDir: t.TempDir()}
	srv := httptest.NewServer(s.routes())
	t.Cleanup(srv.Close)

	alice, err := newUser(db, "alice")
	if err != nil {
		t.Fatal(err)
	}
	works := func(token string) bool {
		code, _ := apiPost(t, srv.URL+"/api/repos", token, `{"name":"probe-`+token[:6]+`"}`)
		return code == http.StatusCreated || code == http.StatusConflict // 409: the name exists, so auth passed
	}
	// A 401 means the token was refused.
	refused := func(token string) bool {
		code, _ := apiPost(t, srv.URL+"/api/repos", token, `{"name":"x-`+token[:6]+`"}`)
		return code == http.StatusUnauthorized
	}

	t.Run("initial token from migration and newUser works", func(t *testing.T) {
		if !works(alice) {
			t.Fatal("initial token refused")
		}
	})

	t.Run("second token with a label, then revoke", func(t *testing.T) {
		second, err := newTokenFor(db, "alice", "laptop", nil)
		if err != nil {
			t.Fatal(err)
		}
		if !works(second) {
			t.Fatal("new token refused")
		}
		var tk Token
		if err := db.Where("label = ? AND user_id = (SELECT id FROM users WHERE name = 'alice')", "laptop").First(&tk).Error; err != nil {
			t.Fatal(err)
		}
		if err := revokeToken(db, tk.ID); err != nil {
			t.Fatal(err)
		}
		if !refused(second) {
			t.Fatal("revoked token still works")
		}
		if err := revokeToken(db, tk.ID); err == nil {
			t.Fatal("second revoke succeeded")
		}
		if !works(alice) {
			t.Fatal("revoking one token affected another")
		}
	})

	t.Run("expired token is refused", func(t *testing.T) {
		past := time.Now().Add(-time.Hour)
		tok, err := newTokenFor(db, "alice", "old", &past)
		if err != nil {
			t.Fatal(err)
		}
		if !refused(tok) {
			t.Fatal("expired token works")
		}
	})

	t.Run("rotate replaces the token", func(t *testing.T) {
		tok, err := newTokenFor(db, "alice", "rotating", nil)
		if err != nil {
			t.Fatal(err)
		}
		var old Token
		if err := db.Where("label = ? AND revoked_at IS NULL", "rotating").First(&old).Error; err != nil {
			t.Fatal(err)
		}
		fresh, err := rotateToken(db, old.ID)
		if err != nil {
			t.Fatal(err)
		}
		if !refused(tok) || !works(fresh) {
			t.Fatal("rotation did not swap the token")
		}
	})

	t.Run("disabling stops tokens at once; enabling restores them", func(t *testing.T) {
		bob, err := newUser(db, "bob")
		if err != nil {
			t.Fatal(err)
		}
		if err := setDisabled(db, "bob", true); err != nil {
			t.Fatal(err)
		}
		if !refused(bob) {
			t.Fatal("disabled user's token works")
		}
		if err := setDisabled(db, "bob", false); err != nil {
			t.Fatal(err)
		}
		if !works(bob) {
			t.Fatal("re-enabled user's token refused")
		}
	})

	t.Run("admin flag and listings", func(t *testing.T) {
		if err := setAdmin(db, "alice", true); err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		if err := listUsers(db, &out); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out.String(), "alice") || !strings.Contains(out.String(), "true") {
			t.Fatalf("list users:\n%s", out.String())
		}
		out.Reset()
		if err := listTokens(db, "alice", &out); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(out.String(), "token_hash") || !strings.Contains(out.String(), "revoked") {
			t.Fatalf("list tokens:\n%s", out.String())
		}
		if err := setAdmin(db, "nobody", true); err == nil {
			t.Fatal("admin flag set on a missing user")
		}
	})

	t.Run("one admin command at a time", func(t *testing.T) {
		var out bytes.Buffer
		if err := runAdmin(db, adminOptions{}, &out); err == nil {
			t.Fatal("no command accepted")
		}
		if err := runAdmin(db, adminOptions{ListUsers: true, Disable: "bob"}, &out); err == nil {
			t.Fatal("two commands accepted")
		}
	})

	t.Run("expiry dates parse", func(t *testing.T) {
		if e, err := parseExpiry("2027-06-30"); err != nil || e == nil {
			t.Fatalf("parse: %v", err)
		}
		if _, err := parseExpiry("June"); err == nil {
			t.Fatal("bad date accepted")
		}
		if e, err := parseExpiry(""); err != nil || e != nil {
			t.Fatal("empty expiry should mean none")
		}
	})
}
