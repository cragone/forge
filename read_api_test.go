package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

// TestRepoBrowse covers branches, tags, commit detail, diffs and raw files.
// It needs FORGE_TEST_DSN and is skipped otherwise.
func TestRepoBrowse(t *testing.T) {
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
	if code, body := apiPost(t, srv.URL+"/api/repos", alice, `{"name":"demo"}`); code != http.StatusCreated {
		t.Fatalf("create: %d %s", code, body)
	}

	work := t.TempDir()
	runGit(t, work, "init", "-q", "-b", "main")
	write := func(name, content string) {
		if err := os.WriteFile(filepath.Join(work, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		runGit(t, work, "add", name)
	}
	write("hello.txt", "hi\n")
	runGit(t, work, "commit", "-q", "-m", "root commit\n\nwith a body")
	write("hello.txt", "hi\nthere\n")
	runGit(t, work, "commit", "-q", "-m", "second")
	head, err := gitTry(work, "rev-parse", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	head = strings.TrimSpace(head)
	runGit(t, work, "tag", "-a", "v1", "-m", "release one")
	runGit(t, work, "tag", "light")
	runGit(t, work, "checkout", "-q", "-b", "feature/x")
	write("other.txt", "x\n")
	runGit(t, work, "commit", "-q", "-m", "on feature")
	runGit(t, work, "checkout", "-q", "main")

	push := []string{"-c", "http.extraHeader=Authorization: Bearer " + alice, "push", "-q", "--tags",
		srv.URL + "/git/demo.git", "main", "feature/x"}
	runGit(t, work, push...)

	t.Run("branches", func(t *testing.T) {
		var list []struct {
			Name   string `json:"name"`
			Commit string `json:"commit"`
		}
		getJSON(t, srv.URL+"/api/repos/demo/branches", &list)
		names := map[string]bool{}
		for _, b := range list {
			names[b.Name] = true
		}
		if !names["main"] || !names["feature/x"] || len(list) != 2 {
			t.Fatalf("branches = %+v", list)
		}
	})

	t.Run("tags peel annotated tags to commits", func(t *testing.T) {
		var list []struct {
			Name   string `json:"name"`
			Commit string `json:"commit"`
		}
		getJSON(t, srv.URL+"/api/repos/demo/tags", &list)
		got := map[string]string{}
		for _, tg := range list {
			got[tg.Name] = tg.Commit
		}
		if got["v1"] != head || got["light"] != head || len(list) != 2 {
			t.Fatalf("tags = %+v, want v1 and light at %s", list, head)
		}
	})

	t.Run("commit detail with diff", func(t *testing.T) {
		var d struct {
			Hash    string   `json:"hash"`
			Parents []string `json:"parents"`
			Subject string   `json:"subject"`
			Body    string   `json:"body"`
			Diff    string   `json:"diff"`
		}
		getJSON(t, srv.URL+"/api/repos/demo/commits/"+head, &d)
		if d.Hash != head || len(d.Parents) != 1 || d.Subject != "second" {
			t.Fatalf("detail = %+v", d)
		}
		if !strings.Contains(d.Diff, "+there") {
			t.Fatalf("diff missing change: %q", d.Diff)
		}
		var root struct {
			Parents []string `json:"parents"`
			Body    string   `json:"body"`
			Diff    string   `json:"diff"`
		}
		rootSHA, _ := gitTry(work, "rev-list", "--max-parents=0", "HEAD")
		getJSON(t, srv.URL+"/api/repos/demo/commits/"+strings.TrimSpace(rootSHA), &root)
		if len(root.Parents) != 0 || root.Body != "with a body" || !strings.Contains(root.Diff, "+hi") {
			t.Fatalf("root detail = %+v", root)
		}
	})

	t.Run("commit lookup rejects bad input", func(t *testing.T) {
		cases := map[string]int{
			"/api/repos/demo/commits/main":             http.StatusBadRequest,
			"/api/repos/demo/commits/--output=x":       http.StatusBadRequest,
			"/api/repos/demo/commits/0000000000000000": http.StatusNotFound,
		}
		for path, want := range cases {
			if code, _ := apiGet(t, srv.URL+path); code != want {
				t.Errorf("GET %s: %d, want %d", path, code, want)
			}
		}
		// A tree object is not a commit.
		treeSHA, _ := gitTry(work, "rev-parse", "HEAD^{tree}")
		if code, _ := apiGet(t, srv.URL+"/api/repos/demo/commits/"+strings.TrimSpace(treeSHA)); code != http.StatusNotFound {
			t.Errorf("tree sha: %d, want 404", code)
		}
	})

	t.Run("diff size limit", func(t *testing.T) {
		big := strings.Repeat("a line of text that is long enough\n", 40000) // about 1.3 MiB
		write("big.txt", big)
		runGit(t, work, "commit", "-q", "-m", "big")
		bigSHA, _ := gitTry(work, "rev-parse", "HEAD")
		runGit(t, work, "-c", "http.extraHeader=Authorization: Bearer "+alice, "push", "-q",
			srv.URL+"/git/demo.git", "main")
		if code, _ := apiGet(t, srv.URL+"/api/repos/demo/commits/"+strings.TrimSpace(bigSHA)); code != http.StatusRequestEntityTooLarge {
			t.Fatalf("big diff: %d, want 413", code)
		}
	})

	t.Run("raw serves plain text, not sniffed", func(t *testing.T) {
		req, _ := http.NewRequest(http.MethodGet, srv.URL+"/api/repos/demo/raw?path=hello.txt", nil)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		data, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != http.StatusOK || string(data) != "hi\nthere\n" {
			t.Fatalf("raw: %d %q", resp.StatusCode, data)
		}
		if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/plain") {
			t.Errorf("content type %q", ct)
		}
		if resp.Header.Get("X-Content-Type-Options") != "nosniff" {
			t.Errorf("missing nosniff")
		}
	})

	t.Run("raw serves images by content", func(t *testing.T) {
		png := "\x89PNG\r\n\x1a\n"
		big := strings.Repeat("\x00", 2<<20)
		write("small.dat", png)
		write("big.png", png+big)
		write("huge.png", png+strings.Repeat("\x00", maxImageBytes))
		write("fake.png", "<html><script>alert(1)</script>")
		write("big.bin", big)
		write("pic.svg", `<svg xmlns="http://www.w3.org/2000/svg"/>`)
		runGit(t, work, "commit", "-q", "-m", "images")
		runGit(t, work, "-c", "http.extraHeader=Authorization: Bearer "+alice, "push", "-q",
			srv.URL+"/git/demo.git", "main")

		for name, want := range map[string]struct {
			code int
			kind string
		}{
			"small.dat": {http.StatusOK, "image/png"},
			"big.png":   {http.StatusOK, "image/png"},
			"huge.png":  {http.StatusRequestEntityTooLarge, "application/json"},
			"big.bin":   {http.StatusRequestEntityTooLarge, "application/json"},
			"fake.png":  {http.StatusOK, "text/plain"},
			"pic.svg":   {http.StatusOK, "text/plain"},
		} {
			resp, err := http.Get(srv.URL + "/api/repos/demo/raw?path=" + name)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			ct := resp.Header.Get("Content-Type")
			if resp.StatusCode != want.code || !strings.HasPrefix(ct, want.kind) {
				t.Errorf("%s: %d %q, want %d %s", name, resp.StatusCode, ct, want.code, want.kind)
			}
		}
	})

	t.Run("raw rejects bad paths", func(t *testing.T) {
		cases := map[string]int{
			"/api/repos/demo/raw?path=../x":              http.StatusBadRequest,
			"/api/repos/demo/raw":                        http.StatusBadRequest,
			"/api/repos/demo/raw?path=missing":           http.StatusNotFound,
			"/api/repos/demo/raw?path=hello.txt&ref=--x": http.StatusBadRequest,
		}
		for path, want := range cases {
			if code, _ := apiGet(t, srv.URL+path); code != want {
				t.Errorf("GET %s: %d, want %d", path, code, want)
			}
		}
	})

}
