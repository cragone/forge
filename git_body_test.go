package main

import (
	"crypto/rand"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

// TestChunkedGitBody pushes a pack larger than git's post buffer, which git
// sends chunked. It needs FORGE_TEST_DSN and is skipped otherwise.
func TestChunkedGitBody(t *testing.T) {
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
	if err := installHooks(s.reposDir); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(s.routes())
	t.Cleanup(srv.Close)
	alice, err := newUser(db, "alice")
	if err != nil {
		t.Fatal(err)
	}
	if code, body := apiPost(t, srv.URL+"/api/repos", alice, `{"name":"big"}`); code != http.StatusCreated {
		t.Fatalf("create: %d %s", code, body)
	}

	// Random bytes do not compress, so the pack is well over the buffer.
	data := make([]byte, 1<<20)
	if _, err := rand.Read(data); err != nil {
		t.Fatal(err)
	}
	work := t.TempDir()
	runGit(t, work, "init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(work, "big.bin"), data, 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, work, "add", "big.bin")
	runGit(t, work, "commit", "-q", "-m", "big commit")

	u, _ := url.Parse(srv.URL + "/git/big.git")
	u.User = url.UserPassword("alice", alice)
	runGit(t, work, "-c", "http.postBuffer=65536", "push", "-q", u.String(), "main")

	clone := t.TempDir()
	runGit(t, clone, "clone", "-q", u.String(), "copy")
	got, err := os.ReadFile(filepath.Join(clone, "copy", "big.bin"))
	if err != nil || string(got) != string(data) {
		t.Fatalf("clone differs from push, err %v", err)
	}

	// A chunked body over the cap is refused, not buffered without limit.
	body := io.LimitReader(strings.NewReader(strings.Repeat("x", maxGitBodyBytes+1)), maxGitBodyBytes+1)
	req := httptest.NewRequest(http.MethodPost, "/git/big.git/git-receive-pack", body)
	req.ContentLength = -1
	req.Header.Set("Authorization", "Bearer "+alice)
	w := httptest.NewRecorder()
	s.routes().ServeHTTP(w, req)
	if w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized chunked body: %d, want 413", w.Code)
	}
}
