package main

import (
	"bytes"
	"encoding/json"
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

// TestCollaborators checks member push access against a real Postgres. It
// needs FORGE_TEST_DSN and is skipped otherwise; scripts/check.sh provides one.
func TestCollaborators(t *testing.T) {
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
	if err := db.Exec("TRUNCATE repo_members, repos, users RESTART IDENTITY CASCADE").Error; err != nil {
		t.Fatal(err)
	}

	s := &server{db: db, reposDir: t.TempDir()}
	srv := httptest.NewServer(s.routes())
	t.Cleanup(srv.Close)

	tok := map[string]string{}
	for _, name := range []string{"alice", "bob", "carol"} {
		token, err := newUser(db, name)
		if err != nil {
			t.Fatal(err)
		}
		tok[name] = token
	}

	members := srv.URL + "/api/repos/demo/members"
	if code, body := collabDo(t, http.MethodPost, srv.URL+"/api/repos", tok["alice"], `{"name":"demo"}`); code != http.StatusCreated {
		t.Fatalf("create repo: %d %s", code, body)
	}

	work := t.TempDir()
	collabGit(t, work, "init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(work, "f.txt"), []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	collabGit(t, work, "add", "f.txt")
	collabGit(t, work, "commit", "-q", "-m", "init")

	pushAs := func(user, token, ref string) error {
		u, _ := url.Parse(srv.URL + "/git/demo.git")
		u.User = url.UserPassword(user, token)
		_, err := collabTry(work, "push", "-q", u.String(), "main:refs/heads/"+ref)
		return err
	}

	t.Run("non-member cannot push", func(t *testing.T) {
		if err := pushAs("bob", tok["bob"], "before"); err == nil {
			t.Fatal("bob pushed before being added")
		}
	})

	t.Run("only the owner can add members", func(t *testing.T) {
		body := `{"user":"bob"}`
		if code, _ := collabDo(t, http.MethodPost, members, tok["bob"], body); code != http.StatusForbidden {
			t.Fatalf("non-owner add: %d, want 403", code)
		}
		if code, _ := collabDo(t, http.MethodPost, members, "", body); code != http.StatusUnauthorized {
			t.Fatalf("anonymous add: %d, want 401", code)
		}
	})

	t.Run("owner adds a member who can push", func(t *testing.T) {
		if code, body := collabDo(t, http.MethodPost, members, tok["alice"], `{"user":"bob"}`); code != http.StatusNoContent {
			t.Fatalf("add bob: %d %s, want 204", code, body)
		}
		// Adding again is a no-op, not an error.
		if code, body := collabDo(t, http.MethodPost, members, tok["alice"], `{"user":"bob"}`); code != http.StatusNoContent {
			t.Fatalf("re-add bob: %d %s, want 204", code, body)
		}
		if err := pushAs("bob", tok["bob"], "bob-branch"); err != nil {
			t.Fatalf("member push failed: %v", err)
		}
	})

	t.Run("members are listed", func(t *testing.T) {
		code, body := collabDo(t, http.MethodGet, members, tok["alice"], "")
		var names []string
		if code != http.StatusOK || json.Unmarshal([]byte(body), &names) != nil {
			t.Fatalf("list: %d %s", code, body)
		}
		if len(names) != 1 || names[0] != "bob" {
			t.Fatalf("members = %v, want [bob]", names)
		}
	})

	t.Run("members cannot change membership", func(t *testing.T) {
		if code, _ := collabDo(t, http.MethodPost, members, tok["bob"], `{"user":"carol"}`); code != http.StatusForbidden {
			t.Fatalf("member add: %d, want 403", code)
		}
		if code, _ := collabDo(t, http.MethodDelete, members+"/bob", tok["bob"], ""); code != http.StatusForbidden {
			t.Fatalf("member remove: %d, want 403", code)
		}
	})

	t.Run("bad input is rejected", func(t *testing.T) {
		if code, _ := collabDo(t, http.MethodPost, members, tok["alice"], `{"user":"no-such-user"}`); code != http.StatusNotFound {
			t.Fatalf("unknown user: %d, want 404", code)
		}
		if code, _ := collabDo(t, http.MethodPost, members, tok["alice"], `{"user":"../x"}`); code != http.StatusBadRequest {
			t.Fatalf("bad name: %d, want 400", code)
		}
		if code, _ := collabDo(t, http.MethodPost, members, tok["alice"], `{"user":"alice"}`); code != http.StatusBadRequest {
			t.Fatalf("owner as member: %d, want 400", code)
		}
	})

	t.Run("removing a member revokes push", func(t *testing.T) {
		if code, _ := collabDo(t, http.MethodDelete, members+"/bob", tok["alice"], ""); code != http.StatusNoContent {
			t.Fatalf("remove bob: %d, want 204", code)
		}
		if code, _ := collabDo(t, http.MethodDelete, members+"/bob", tok["alice"], ""); code != http.StatusNotFound {
			t.Fatalf("remove twice: %d, want 404", code)
		}
		if err := pushAs("bob", tok["bob"], "after"); err == nil {
			t.Fatal("bob pushed after removal")
		}
	})

	t.Run("owner can still push", func(t *testing.T) {
		if err := pushAs("alice", tok["alice"], "alice-branch"); err != nil {
			t.Fatalf("owner push failed: %v", err)
		}
	})

	t.Run("member list is owner only", func(t *testing.T) {
		if code, _ := collabDo(t, http.MethodGet, members, "", ""); code != http.StatusUnauthorized {
			t.Fatalf("anonymous list: %d, want 401", code)
		}
		if code, _ := collabDo(t, http.MethodGet, members, tok["bob"], ""); code != http.StatusForbidden {
			t.Fatalf("non-owner list: %d, want 403", code)
		}
		if code, body := collabDo(t, http.MethodGet, members, tok["alice"], ""); code != http.StatusOK {
			t.Fatalf("owner list: %d %s", code, body)
		}
	})
}

func collabDo(t *testing.T, method, target, token, body string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(method, target, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func collabTry(dir string, args ...string) (string, error) {
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(),
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1", "GIT_TERMINAL_PROMPT=0",
		"GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=test@example.invalid",
		"GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=test@example.invalid",
	)
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	err := cmd.Run()
	return out.String(), err
}

func collabGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	if out, err := collabTry(dir, args...); err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
}
