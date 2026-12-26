package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

// TestIntegration runs the server against a real Postgres. It needs
// FORGE_TEST_DSN (a migrated or migratable database it may truncate) and is
// skipped otherwise. scripts/check.sh provides one.
func TestIntegration(t *testing.T) {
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
	bob, err := newUser(db, "bob")
	if err != nil {
		t.Fatal(err)
	}

	t.Run("create repo needs a token", func(t *testing.T) {
		if code, _ := apiPost(t, srv.URL+"/api/repos", "", `{"name":"demo"}`); code != http.StatusUnauthorized {
			t.Fatalf("anonymous create: status %d, want 401", code)
		}
		if code, _ := apiPost(t, srv.URL+"/api/repos", "wrong-token", `{"name":"demo"}`); code != http.StatusUnauthorized {
			t.Fatalf("bad token create: status %d, want 401", code)
		}
	})

	t.Run("create repo", func(t *testing.T) {
		if code, body := apiPost(t, srv.URL+"/api/repos", alice, `{"name":"demo"}`); code != http.StatusCreated {
			t.Fatalf("create: status %d body %s, want 201", code, body)
		}
		if code, _ := apiPost(t, srv.URL+"/api/repos", alice, `{"name":"demo"}`); code != http.StatusConflict {
			t.Fatalf("duplicate create: status %d, want 409", code)
		}
		if code, _ := apiPost(t, srv.URL+"/api/repos", alice, `{"name":"../escape"}`); code != http.StatusBadRequest {
			t.Fatalf("traversal name: status %d, want 400", code)
		}
	})

	work := t.TempDir()
	runGit(t, work, "init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(work, "hello.txt"), []byte("hi\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, work, "add", "hello.txt")
	runGit(t, work, "commit", "-q", "-m", "first commit")

	remote := func(user, token string) string {
		u, _ := url.Parse(srv.URL + "/git/demo.git")
		if user != "" {
			u.User = url.UserPassword(user, token)
		}
		return u.String()
	}

	t.Run("owner can push", func(t *testing.T) {
		runGit(t, work, "push", "-q", remote("alice", alice), "main")
	})

	t.Run("other user cannot push", func(t *testing.T) {
		out, err := gitTry(work, "push", "-q", remote("bob", bob), "main:refs/heads/bobs")
		if err == nil || !strings.Contains(out, "403") {
			t.Fatalf("bob push: err %v, output %q; want HTTP 403", err, out)
		}
	})

	t.Run("anonymous push is refused", func(t *testing.T) {
		out, err := gitTry(work, "push", "-q", remote("", ""), "main:refs/heads/anon")
		if err == nil || !(strings.Contains(out, "401") || strings.Contains(out, "could not read Username")) {
			t.Fatalf("anonymous push: err %v, output %q; want 401 or no credentials", err, out)
		}
	})

	t.Run("anonymous clone works", func(t *testing.T) {
		clone := t.TempDir()
		runGit(t, clone, "clone", "-q", remote("", ""), "copy")
		data, err := os.ReadFile(filepath.Join(clone, "copy", "hello.txt"))
		if err != nil || string(data) != "hi\n" {
			t.Fatalf("clone content %q, err %v", data, err)
		}
	})

	t.Run("api reads", func(t *testing.T) {
		var commits []struct {
			Subject string `json:"subject"`
		}
		getJSON(t, srv.URL+"/api/repos/demo/commits", &commits)
		if len(commits) != 1 || commits[0].Subject != "first commit" {
			t.Fatalf("commits = %+v", commits)
		}

		var entries []struct {
			Type string `json:"type"`
			Name string `json:"name"`
		}
		getJSON(t, srv.URL+"/api/repos/demo/tree", &entries)
		if len(entries) != 1 || entries[0].Name != "hello.txt" || entries[0].Type != "blob" {
			t.Fatalf("tree = %+v", entries)
		}

		code, body := apiGet(t, srv.URL+"/api/repos/demo/blob?path=hello.txt")
		if code != http.StatusOK || body != "hi\n" {
			t.Fatalf("blob: status %d body %q", code, body)
		}
	})

	t.Run("api rejects bad input", func(t *testing.T) {
		cases := []struct {
			path string
			want int
		}{
			{"/api/repos/demo/blob?path=../../etc/passwd", http.StatusBadRequest},
			{"/api/repos/demo/blob?path=/etc/passwd", http.StatusBadRequest},
			{"/api/repos/demo/commits?ref=--upload-pack=x", http.StatusBadRequest},
			{"/api/repos/demo/tree?ref=HEAD:..", http.StatusBadRequest},
			{"/api/repos/missing/commits", http.StatusNotFound},
			{"/api/repos/demo/blob?path=nope.txt", http.StatusNotFound},
		}
		for _, tc := range cases {
			if code, _ := apiGet(t, srv.URL+tc.path); code != tc.want {
				t.Errorf("GET %s: status %d, want %d", tc.path, code, tc.want)
			}
		}
	})
}

func apiPost(t *testing.T, target, token, body string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, target, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	return do(t, req)
}

func apiGet(t *testing.T, target string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, target, nil)
	return do(t, req)
}

func do(t *testing.T, req *http.Request) (int, string) {
	t.Helper()
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func getJSON(t *testing.T, target string, v any) {
	t.Helper()
	code, body := apiGet(t, target)
	if code != http.StatusOK {
		t.Fatalf("GET %s: status %d body %s", target, code, body)
	}
	if err := json.Unmarshal([]byte(body), v); err != nil {
		t.Fatalf("GET %s: bad JSON %q: %v", target, body, err)
	}
}

// gitEnv keeps the test away from the developer's git config and prevents
// credential prompts.
func gitEnv() []string {
	return append(os.Environ(),
		"GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_TERMINAL_PROMPT=0",
		"GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=test@example.invalid",
		"GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=test@example.invalid",
	)
}

func gitTry(dir string, args ...string) (string, error) {
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = gitEnv()
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	err := cmd.Run()
	return out.String(), err
}

func runGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	out, err := gitTry(dir, args...)
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, fmt.Sprint(out))
	}
}
