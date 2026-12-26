package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

func TestValidDescription(t *testing.T) {
	if !validDescription("a short description") || !validDescription("") {
		t.Fatal("valid description rejected")
	}
	if validDescription("two\nlines") || validDescription("tab\there") {
		t.Fatal("control characters accepted")
	}
	if validDescription(strings.Repeat("x", maxDescriptionRunes+1)) {
		t.Fatal("over-long description accepted")
	}
	if !validDescription(strings.Repeat("é", maxDescriptionRunes)) {
		t.Fatal("description at the rune limit rejected")
	}
}

// TestRepoManagement covers delete, rename, description, visibility and
// private-repo access. It needs FORGE_TEST_DSN and is skipped otherwise.
func TestRepoManagement(t *testing.T) {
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

	reposDir := t.TempDir()
	s := &server{db: db, reposDir: reposDir}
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

	// Owner pushes go through the Authorization header, which git sends
	// without waiting for a 401 challenge.
	push := func(name string) {
		work := t.TempDir()
		runGit(t, work, "init", "-q", "-b", "main")
		if err := os.WriteFile(filepath.Join(work, "f.txt"), []byte(name+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		runGit(t, work, "add", "f.txt")
		runGit(t, work, "commit", "-q", "-m", "commit in "+name)
		runGit(t, work, "-c", "http.extraHeader=Authorization: Bearer "+alice,
			"push", "-q", srv.URL+"/git/"+name+".git", "main")
	}

	if code, body := apiDo(t, http.MethodPost, srv.URL+"/api/repos", alice,
		`{"name":"secret","description":"private stuff","private":true}`); code != http.StatusCreated {
		t.Fatalf("create private: %d %s", code, body)
	}
	if code, body := apiDo(t, http.MethodPost, srv.URL+"/api/repos", alice, `{"name":"demo"}`); code != http.StatusCreated {
		t.Fatalf("create public: %d %s", code, body)
	}
	push("secret")
	push("demo")

	t.Run("private repo is 404 to anonymous and non-members", func(t *testing.T) {
		for _, target := range []string{
			srv.URL + "/api/repos/secret/commits",
			srv.URL + "/api/repos/secret/tree",
			srv.URL + "/git/secret.git/info/refs?service=git-upload-pack",
		} {
			if code, _ := apiDo(t, http.MethodGet, target, "", ""); code != http.StatusNotFound {
				t.Errorf("anonymous GET %s: %d, want 404", target, code)
			}
			if code, _ := apiDo(t, http.MethodGet, target, bob, ""); code != http.StatusNotFound {
				t.Errorf("non-member GET %s: %d, want 404", target, code)
			}
		}
		if out, err := gitTry(t.TempDir(), "clone", "-q", srv.URL+"/git/secret.git", "x"); err == nil {
			t.Errorf("anonymous clone of private repo succeeded: %s", out)
		}
	})

	t.Run("owner and members can read private repo", func(t *testing.T) {
		if code, _ := apiDo(t, http.MethodGet, srv.URL+"/api/repos/secret/commits", alice, ""); code != http.StatusOK {
			t.Fatalf("owner commits: %d", code)
		}
		clone := t.TempDir()
		runGit(t, clone, "-c", "http.extraHeader=Authorization: Bearer "+alice, "clone", "-q", srv.URL+"/git/secret.git", "copy")
		if _, err := os.Stat(filepath.Join(clone, "copy", "f.txt")); err != nil {
			t.Fatalf("owner clone: %v", err)
		}
		if code, _ := apiDo(t, http.MethodPost, srv.URL+"/api/repos/secret/members", alice, `{"user":"bob"}`); code != http.StatusNoContent {
			t.Fatalf("add member: %d", code)
		}
		if code, _ := apiDo(t, http.MethodGet, srv.URL+"/api/repos/secret/commits", bob, ""); code != http.StatusOK {
			t.Fatalf("member commits: %d", code)
		}
		if code, _ := apiDo(t, http.MethodDelete, srv.URL+"/api/repos/secret/members/bob", alice, ""); code != http.StatusNoContent {
			t.Fatalf("remove member: %d", code)
		}
		if code, _ := apiDo(t, http.MethodGet, srv.URL+"/api/repos/secret/commits", bob, ""); code != http.StatusNotFound {
			t.Fatalf("removed member commits: %d, want 404", code)
		}
	})

	t.Run("list hides private repos from outsiders", func(t *testing.T) {
		names := func(token string) []string {
			code, body := apiDo(t, http.MethodGet, srv.URL+"/api/repos", token, "")
			if code != http.StatusOK {
				t.Fatalf("list: %d", code)
			}
			var repos []struct {
				Name string `json:"Name"`
			}
			if err := json.Unmarshal([]byte(body), &repos); err != nil {
				t.Fatal(err)
			}
			var out []string
			for _, r := range repos {
				out = append(out, r.Name)
			}
			return out
		}
		if got := names(""); len(got) != 1 || got[0] != "demo" {
			t.Errorf("anonymous list = %v, want [demo]", got)
		}
		if got := names(bob); len(got) != 1 || got[0] != "demo" {
			t.Errorf("bob list = %v, want [demo]", got)
		}
		if got := names(alice); len(got) != 2 {
			t.Errorf("alice list = %v, want both repos", got)
		}
	})

	t.Run("only the owner can change or delete", func(t *testing.T) {
		if code, _ := apiDo(t, http.MethodPatch, srv.URL+"/api/repos/demo", "", `{"description":"x"}`); code != http.StatusUnauthorized {
			t.Errorf("anonymous patch: %d, want 401", code)
		}
		if code, _ := apiDo(t, http.MethodPatch, srv.URL+"/api/repos/demo", bob, `{"description":"x"}`); code != http.StatusForbidden {
			t.Errorf("bob patch: %d, want 403", code)
		}
		if code, _ := apiDo(t, http.MethodDelete, srv.URL+"/api/repos/demo", bob, ""); code != http.StatusForbidden {
			t.Errorf("bob delete: %d, want 403", code)
		}
	})

	t.Run("description and visibility", func(t *testing.T) {
		code, body := apiDo(t, http.MethodPatch, srv.URL+"/api/repos/demo", alice, `{"description":"a demo"}`)
		if code != http.StatusOK || !strings.Contains(body, `"Description":"a demo"`) {
			t.Fatalf("set description: %d %s", code, body)
		}
		if code, body := apiDo(t, http.MethodPatch, srv.URL+"/api/repos/demo", alice, `{"description":"two\nlines"}`); code != http.StatusBadRequest {
			t.Fatalf("newline description: %d %s, want 400", code, body)
		}
		if code, _ := apiDo(t, http.MethodPatch, srv.URL+"/api/repos/demo", alice, `{"description":"`+strings.Repeat("x", maxDescriptionRunes+1)+`"}`); code != http.StatusBadRequest {
			t.Fatalf("long description: %d, want 400", code)
		}
		if code, _ := apiDo(t, http.MethodPatch, srv.URL+"/api/repos/demo", alice, `{"private":true}`); code != http.StatusOK {
			t.Fatalf("make private: %d", code)
		}
		if code, _ := apiDo(t, http.MethodGet, srv.URL+"/api/repos/demo/commits", "", ""); code != http.StatusNotFound {
			t.Fatalf("anonymous read after making private: %d, want 404", code)
		}
		if code, _ := apiDo(t, http.MethodPatch, srv.URL+"/api/repos/demo", alice, `{"private":false}`); code != http.StatusOK {
			t.Fatalf("make public: %d", code)
		}
		if code, _ := apiDo(t, http.MethodGet, srv.URL+"/api/repos/demo/commits", "", ""); code != http.StatusOK {
			t.Fatalf("anonymous read after making public: %d", code)
		}
	})

	t.Run("rename moves the repo", func(t *testing.T) {
		if code, body := apiDo(t, http.MethodPatch, srv.URL+"/api/repos/demo", alice, `{"name":"renamed"}`); code != http.StatusOK {
			t.Fatalf("rename: %d %s", code, body)
		}
		if _, err := os.Stat(filepath.Join(reposDir, "demo.git")); !os.IsNotExist(err) {
			t.Fatalf("old directory still present: %v", err)
		}
		if _, err := os.Stat(filepath.Join(reposDir, "renamed.git")); err != nil {
			t.Fatalf("new directory missing: %v", err)
		}
		if code, _ := apiDo(t, http.MethodGet, srv.URL+"/api/repos/demo/commits", "", ""); code != http.StatusNotFound {
			t.Fatalf("old name: %d, want 404", code)
		}
		var commits []struct {
			Subject string `json:"subject"`
		}
		getJSON(t, srv.URL+"/api/repos/renamed/commits", &commits)
		if len(commits) != 1 {
			t.Fatalf("renamed commits = %+v", commits)
		}
	})

	t.Run("rename conflicts and bad names", func(t *testing.T) {
		if code, _ := apiDo(t, http.MethodPatch, srv.URL+"/api/repos/renamed", alice, `{"name":"secret"}`); code != http.StatusConflict {
			t.Errorf("rename onto existing: %d, want 409", code)
		}
		if code, _ := apiDo(t, http.MethodPatch, srv.URL+"/api/repos/renamed", alice, `{"name":"../escape"}`); code != http.StatusBadRequest {
			t.Errorf("traversal rename: %d, want 400", code)
		}
		if _, err := os.Stat(filepath.Join(reposDir, "renamed.git")); err != nil {
			t.Errorf("repo moved after failed rename: %v", err)
		}
	})

	t.Run("delete removes row, directory and members", func(t *testing.T) {
		var repoRow Repo
		if err := db.Where("name = ?", "secret").First(&repoRow).Error; err != nil {
			t.Fatal(err)
		}
		if code, _ := apiDo(t, http.MethodDelete, srv.URL+"/api/repos/secret", "", ""); code != http.StatusUnauthorized {
			t.Fatalf("anonymous delete: %d, want 401", code)
		}
		if code, _ := apiDo(t, http.MethodDelete, srv.URL+"/api/repos/secret", alice, ""); code != http.StatusNoContent {
			t.Fatalf("delete: %d, want 204", code)
		}
		if code, _ := apiDo(t, http.MethodGet, srv.URL+"/api/repos/secret/commits", alice, ""); code != http.StatusNotFound {
			t.Fatalf("after delete: %d, want 404", code)
		}
		if _, err := os.Stat(filepath.Join(reposDir, "secret.git")); !os.IsNotExist(err) {
			t.Fatalf("directory still present: %v", err)
		}
		var n int64
		db.Model(&RepoMember{}).Where("repo_id = ?", repoRow.ID).Count(&n)
		if n != 0 {
			t.Fatalf("%d member rows left after delete", n)
		}
		// A repo created with the same name starts empty.
		if code, _ := apiDo(t, http.MethodPost, srv.URL+"/api/repos", alice, `{"name":"secret"}`); code != http.StatusCreated {
			t.Fatalf("recreate: %d", code)
		}
		if code, _ := apiDo(t, http.MethodGet, srv.URL+"/api/repos/secret/commits", "", ""); code != http.StatusNotFound {
			t.Fatalf("recreated repo has commits: %d", code)
		}
	})
}

// apiDo sends a request with an optional bearer token and optional JSON body.
func apiDo(t *testing.T, method, target, token, body string) (int, string) {
	t.Helper()
	req, err := http.NewRequest(method, target, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	return do(t, req)
}
