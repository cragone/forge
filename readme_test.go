package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

// TestReadmeAndRawLimits covers README rendering and sanitizing, and the
// size limits on raw files. It needs FORGE_TEST_DSN and is skipped otherwise.
func TestReadmeAndRawLimits(t *testing.T) {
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
	if code, body := apiPost(t, srv.URL+"/api/repos", alice, `{"name":"docs"}`); code != http.StatusCreated {
		t.Fatalf("create: %d %s", code, body)
	}

	work := t.TempDir()
	runGit(t, work, "init", "-q", "-b", "main")
	commit := func(name, content, msg string) {
		if err := os.WriteFile(filepath.Join(work, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		runGit(t, work, "add", name)
		runGit(t, work, "commit", "-q", "-m", msg)
	}
	commit("code.go", "package main\n", "no readme yet")
	rootSHA, err := gitTry(work, "rev-parse", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	rootSHA = strings.TrimSpace(rootSHA)
	push := func() {
		runGit(t, work, "-c", "http.extraHeader=Authorization: Bearer "+alice, "push", "-q",
			srv.URL+"/git/docs.git", "main")
	}
	push()

	t.Run("no README is 404", func(t *testing.T) {
		if code, _ := apiGet(t, srv.URL+"/api/repos/docs/readme?ref="+rootSHA); code != http.StatusNotFound {
			t.Fatalf("readme without README: %d, want 404", code)
		}
	})

	t.Run("README is rendered and sanitized", func(t *testing.T) {
		commit("README.md", "# Title\n\n<script>alert(1)</script>\n\n"+
			"[bad](javascript:alert(1))\n\n[ok](https://example.com)\n\n"+
			"<img src=x onerror=alert(1)>\n", "add readme")
		push()
		var out struct {
			Name string `json:"name"`
			HTML string `json:"html"`
		}
		getJSON(t, srv.URL+"/api/repos/docs/readme", &out)
		if out.Name != "README.md" || !strings.Contains(out.HTML, "<h1") || !strings.Contains(out.HTML, "Title") {
			t.Fatalf("readme = %+v", out)
		}
		for _, bad := range []string{"<script", "javascript:", "onerror", "alert(1)</script"} {
			if strings.Contains(out.HTML, bad) {
				t.Errorf("sanitized HTML still contains %q: %s", bad, out.HTML)
			}
		}
		if !strings.Contains(out.HTML, "https://example.com") {
			t.Errorf("safe link was dropped: %s", out.HTML)
		}
	})

	t.Run("raw and readme refuse files over the limit", func(t *testing.T) {
		big := strings.Repeat("x", maxRawBytes+10)
		commit("big.txt", big, "big file")
		push()
		if code, _ := apiGet(t, srv.URL+"/api/repos/docs/raw?path=big.txt"); code != http.StatusRequestEntityTooLarge {
			t.Fatalf("raw big file: %d, want 413", code)
		}
		commit("README.md", big, "huge readme")
		push()
		if code, _ := apiGet(t, srv.URL+"/api/repos/docs/readme?ref=HEAD"); code != http.StatusRequestEntityTooLarge {
			t.Fatalf("huge README: %d, want 413", code)
		}
	})
}
