package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

// TestPullRequests covers the lifecycle: create, duplicate and invalid refs,
// list and view, diff, comments, close and reopen, permissions, the three merge
// strategies, and merge conflicts. It needs FORGE_TEST_DSN and is skipped otherwise.
func TestPullRequests(t *testing.T) {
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
	base := srv.URL + "/api/repos/demo"
	if code, body := collabDo(t, http.MethodPost, srv.URL+"/api/repos", alice, `{"name":"demo"}`); code != http.StatusCreated {
		t.Fatalf("create repo: %d %s", code, body)
	}

	// Branches: main (c1, c3), feature (c1+b.txt), old (c1), conf (c1 changes a.txt
	// the other way), ff (c3+e.txt, a fast-forward of main).
	work := t.TempDir()
	write := func(name, text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(work, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	commit := func(msg string) {
		t.Helper()
		collabGit(t, work, "add", "-A")
		collabGit(t, work, "commit", "-q", "-m", msg)
	}
	collabGit(t, work, "init", "-q", "-b", "main")
	write("a.txt", "one\n")
	commit("c1")
	collabGit(t, work, "branch", "old")
	collabGit(t, work, "checkout", "-q", "-b", "feature")
	write("b.txt", "feature\n")
	commit("c2")
	collabGit(t, work, "checkout", "-q", "main")
	write("a.txt", "main-change\n")
	write("d.txt", "d\n")
	commit("c3")
	collabGit(t, work, "checkout", "-q", "-b", "ff")
	write("e.txt", "e\n")
	commit("c4")
	collabGit(t, work, "checkout", "-q", "-b", "conf", "old")
	write("a.txt", "conf-change\n")
	commit("c5")
	bare := s.repoPath("demo")
	collabGit(t, work, "push", "-q", bare, "main", "feature", "old", "conf", "ff")

	decode := func(body string) pullJSON {
		t.Helper()
		var p pullJSON
		if err := json.Unmarshal([]byte(body), &p); err != nil {
			t.Fatalf("decode pull: %v: %s", err, body)
		}
		return p
	}
	expect := func(what string, code, want int, body string) {
		t.Helper()
		if code != want {
			t.Fatalf("%s: got %d, want %d: %s", what, code, want, body)
		}
	}
	open := func(head, baseRef string) (int, string) {
		return collabDo(t, http.MethodPost, base+"/pulls", alice,
			`{"title":"PR `+head+`","body":"","head":"`+head+`","base":"`+baseRef+`"}`)
	}

	t.Run("create checks refs", func(t *testing.T) {
		code, body := open("feature", "main")
		expect("create", code, http.StatusCreated, body)
		if p := decode(body); p.Number != 1 || p.State != "open" || p.Head != "feature" || p.Base != "main" {
			t.Fatalf("created pull: %+v", p)
		}
		code, body = open("feature", "main")
		expect("duplicate", code, http.StatusConflict, body)
		code, body = open("old", "main")
		expect("nothing to merge", code, http.StatusConflict, body)
		code, body = collabDo(t, http.MethodPost, base+"/pulls", alice, `{"title":"x","head":"main","base":"main"}`)
		expect("head equals base", code, http.StatusBadRequest, body)
		code, body = open("missing", "main")
		expect("unknown branch", code, http.StatusBadRequest, body)
		code, body = open("a..b", "main")
		expect("bad ref name", code, http.StatusBadRequest, body)
		code, body = collabDo(t, http.MethodPost, base+"/pulls", "", `{"title":"x","head":"ff","base":"main"}`)
		expect("create without a token", code, http.StatusUnauthorized, body)
	})

	t.Run("pull requests are not issues", func(t *testing.T) {
		code, body := collabDo(t, http.MethodGet, base+"/issues", "", "")
		expect("issue list", code, http.StatusOK, body)
		if strings.Contains(body, `"number":1`) {
			t.Fatalf("pull request listed as an issue: %s", body)
		}
		code, body = collabDo(t, http.MethodPatch, base+"/issues/1", alice, `{"state":"closed"}`)
		expect("close a pull through the issue API", code, http.StatusBadRequest, body)
	})

	t.Run("list, view, diff", func(t *testing.T) {
		code, body := collabDo(t, http.MethodGet, base+"/pulls", "", "")
		expect("list", code, http.StatusOK, body)
		if !strings.Contains(body, `"number":1`) {
			t.Fatalf("open list missing PR 1: %s", body)
		}
		code, body = collabDo(t, http.MethodGet, base+"/pulls/1", "", "")
		expect("view", code, http.StatusOK, body)
		if p := decode(body); p.HeadSHA == "" || p.BaseSHA == "" {
			t.Fatalf("view has no branch tips: %+v", p)
		}
		code, body = collabDo(t, http.MethodGet, base+"/pulls/1/diff", "", "")
		expect("diff", code, http.StatusOK, body)
		if !strings.Contains(body, "b.txt") {
			t.Fatalf("diff does not show b.txt: %s", body)
		}
		code, body = collabDo(t, http.MethodGet, base+"/pulls/99", "", "")
		expect("missing pull", code, http.StatusNotFound, body)
	})

	t.Run("comments are issue comments", func(t *testing.T) {
		code, body := collabDo(t, http.MethodPost, base+"/pulls/1/comments", bob, `{"body":"looks good"}`)
		expect("comment", code, http.StatusCreated, body)
		code, body = collabDo(t, http.MethodGet, base+"/pulls/1/comments", "", "")
		expect("list comments", code, http.StatusOK, body)
		if !strings.Contains(body, "looks good") {
			t.Fatalf("comment missing: %s", body)
		}
		code, body = collabDo(t, http.MethodGet, base+"/issues/1/comments", "", "")
		expect("issue route shows the same comments", code, http.StatusOK, body)
	})

	t.Run("close and reopen need the author or a member", func(t *testing.T) {
		code, body := collabDo(t, http.MethodPost, base+"/pulls/1/close", bob, "")
		expect("close by a stranger", code, http.StatusForbidden, body)
		code, body = collabDo(t, http.MethodPost, base+"/pulls/1/close", alice, "")
		expect("close", code, http.StatusOK, body)
		if decode(body).State != "closed" {
			t.Fatalf("not closed: %s", body)
		}
		code, body = collabDo(t, http.MethodPost, base+"/pulls/1/close", alice, "")
		expect("close twice", code, http.StatusConflict, body)
		code, body = collabDo(t, http.MethodPost, base+"/pulls/1/reopen", alice, "")
		expect("reopen", code, http.StatusOK, body)
	})

	t.Run("merge needs the owner or a member", func(t *testing.T) {
		code, body := collabDo(t, http.MethodPost, base+"/pulls/1/merge", bob, `{"strategy":"merge"}`)
		expect("merge by a stranger", code, http.StatusForbidden, body)
		code, body = collabDo(t, http.MethodPost, base+"/members", alice, `{"user":"bob"}`)
		if code >= 300 {
			t.Fatalf("add member: %d %s", code, body)
		}
		code, body = collabDo(t, http.MethodPost, base+"/pulls/1/merge", bob, `{"strategy":"sideways"}`)
		expect("unknown strategy", code, http.StatusBadRequest, body)
	})

	var mergeSHA string
	t.Run("merge commit", func(t *testing.T) {
		code, body := collabDo(t, http.MethodPost, base+"/pulls/1/merge", bob, `{"strategy":"merge"}`)
		expect("merge", code, http.StatusOK, body)
		p := decode(body)
		if p.State != "merged" || p.MergeCommit == nil || p.MergedBy == nil || *p.MergedBy != "bob" {
			t.Fatalf("merged pull: %+v", p)
		}
		mergeSHA = *p.MergeCommit
		if got := gitOutTest(t, bare, "rev-parse", "refs/heads/main"); got != mergeSHA {
			t.Fatalf("main is %s, want merge commit %s", got, mergeSHA)
		}
		if parents := strings.Fields(gitOutTest(t, bare, "rev-list", "--parents", "-n1", mergeSHA)); len(parents) != 3 {
			t.Fatalf("merge commit has %d parents, want 2", len(parents)-1)
		}
		if gitOutTest(t, bare, "show", "main:b.txt") != "feature" || gitOutTest(t, bare, "show", "main:a.txt") != "main-change" {
			t.Fatal("merged tree is missing a change")
		}
	})

	t.Run("merged pulls stay merged", func(t *testing.T) {
		code, body := collabDo(t, http.MethodPost, base+"/pulls/1/reopen", alice, "")
		expect("reopen merged", code, http.StatusConflict, body)
		code, body = collabDo(t, http.MethodPost, base+"/pulls/1/close", alice, "")
		expect("close merged", code, http.StatusConflict, body)
		code, body = collabDo(t, http.MethodPost, base+"/pulls/1/merge", bob, `{"strategy":"merge"}`)
		expect("merge twice", code, http.StatusConflict, body)
		code, body = collabDo(t, http.MethodGet, base+"/pulls?state=merged", "", "")
		expect("list merged", code, http.StatusOK, body)
		if !strings.Contains(body, `"number":1`) {
			t.Fatalf("merged list missing PR 1: %s", body)
		}
		code, body = collabDo(t, http.MethodGet, base+"/pulls/1/diff", "", "")
		expect("diff of merged pull", code, http.StatusOK, body)
		if !strings.Contains(body, "b.txt") {
			t.Fatalf("merged diff lost b.txt: %s", body)
		}
	})

	t.Run("fast-forward only and squash", func(t *testing.T) {
		code, body := open("ff", "main")
		expect("create ff", code, http.StatusCreated, body)
		// main has a merge commit that ff does not contain, so ff-only must refuse.
		code, body = collabDo(t, http.MethodPost, base+"/pulls/2/merge", alice, `{"strategy":"ff-only"}`)
		expect("ff-only when base moved", code, http.StatusConflict, body)
		code, body = collabDo(t, http.MethodPost, base+"/pulls/2/merge", alice, `{"strategy":"squash"}`)
		expect("squash", code, http.StatusOK, body)
		if parents := strings.Fields(gitOutTest(t, bare, "rev-list", "--parents", "-n1", "main")); len(parents) != 2 {
			t.Fatalf("squash commit has %d parents, want 1", len(parents)-1)
		}
		if gitOutTest(t, bare, "show", "main:e.txt") != "e" {
			t.Fatal("squash lost e.txt")
		}
	})

	t.Run("conflicts are refused and main does not move", func(t *testing.T) {
		code, body := open("conf", "main")
		expect("create conf", code, http.StatusCreated, body)
		before := gitOutTest(t, bare, "rev-parse", "refs/heads/main")
		code, body = collabDo(t, http.MethodPost, base+"/pulls/3/merge", alice, `{"strategy":"merge"}`)
		expect("conflicting merge", code, http.StatusConflict, body)
		if !strings.Contains(body, "conflicts") {
			t.Fatalf("conflict message: %s", body)
		}
		if after := gitOutTest(t, bare, "rev-parse", "refs/heads/main"); after != before {
			t.Fatal("main moved on a refused merge")
		}
	})
}

// gitOutTest runs git in dir and returns trimmed stdout.
func gitOutTest(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).Output()
	if err != nil {
		t.Fatalf("git %s: %v", strings.Join(args, " "), err)
	}
	return strings.TrimSpace(string(out))
}
