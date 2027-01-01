package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/pressly/goose/v3"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

func TestMapLines(t *testing.T) {
	// old lines are 1..20
	for _, tc := range []struct {
		name       string
		hunk       string
		start, end int
		want       [2]int
		ok         bool
	}{
		{"insert above", "@@ -2,0 +3,4 @@", 5, 6, [2]int{9, 10}, true},
		{"insert at the top", "@@ -0,0 +1 @@", 1, 1, [2]int{2, 2}, true},
		{"insert just before", "@@ -4,0 +5 @@", 5, 5, [2]int{6, 6}, true},
		{"insert just after", "@@ -5,0 +6 @@", 5, 5, [2]int{5, 5}, true},
		{"insert inside a range", "@@ -5,0 +6 @@", 5, 6, [2]int{}, false},
		{"delete above", "@@ -1,2 +0,0 @@", 5, 5, [2]int{3, 3}, true},
		{"change on the line", "@@ -5 +5 @@", 5, 5, [2]int{}, false},
		{"change inside a range", "@@ -6,2 +6,2 @@", 5, 9, [2]int{}, false},
		{"change below", "@@ -9 +9,3 @@", 5, 8, [2]int{5, 8}, true},
		{"change that grows above", "@@ -2 +2,3 @@", 5, 5, [2]int{7, 7}, true},
	} {
		h, ok := parseHunkHeader(tc.hunk)
		if !ok {
			t.Fatalf("%s: header not parsed", tc.name)
		}
		s, e, ok := mapLines([]hunkRange{h}, tc.start, tc.end)
		if ok != tc.ok || (ok && [2]int{s, e} != tc.want) {
			t.Errorf("%s: got %d-%d %v, want %v %v", tc.name, s, e, ok, tc.want, tc.ok)
		}
	}
}

func TestParsePatch(t *testing.T) {
	// Content that looks like headers stays content.
	patch := "diff --git a/x b/x\n--- a/x\n+++ b/x\n@@ -1,2 +1,2 @@ func x\n--- gone\n+++ added\n same\n\\ No newline at end of file\n@@ -10 +10 @@\n-a\n+b\n"
	h := parsePatch(patch)
	if len(h) != 2 || len(h[0].Lines) != 3 || len(h[1].Lines) != 2 {
		t.Fatalf("hunks: %+v", h)
	}
	if l := h[0].Lines; l[0].Type != "-" || l[0].Text != "-- gone" || l[0].Old != 1 || l[1].Text != "++ added" || l[1].New != 1 || l[2].Old != 2 || l[2].New != 2 || !l[2].NoNewline {
		t.Fatalf("lines: %+v", l)
	}
}

// TestReview covers changed files, file diffs, threads that follow their lines,
// resolving, permissions, browser writes and viewed marks. It needs
// FORGE_TEST_DSN and is skipped otherwise.
func TestReview(t *testing.T) {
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
	tokens := map[string]string{}
	for _, name := range []string{"alice", "bob", "carol"} {
		if tokens[name], err = newUser(db, name); err != nil {
			t.Fatal(err)
		}
	}
	call := func(want int, method, path, who, body string) string {
		t.Helper()
		code, got := collabDo(t, method, srv.URL+path, tokens[who], body)
		if code != want {
			t.Fatalf("%s %s as %q: got %d, want %d: %s", method, path, who, code, want, got)
		}
		return got
	}
	call(201, "POST", "/api/repos", "alice", `{"name":"demo","private":true}`)
	call(200, "GET", "/api/repos/demo/pulls", "alice", "")
	collabDo(t, http.MethodPost, srv.URL+"/api/repos/demo/members", tokens["alice"], `{"user":"bob"}`)

	work := t.TempDir()
	bare := s.repoPath("demo")
	write := func(name, text string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(filepath.Join(work, name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(work, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	commit := func() {
		t.Helper()
		collabGit(t, work, "add", "-A")
		collabGit(t, work, "commit", "-q", "-m", "c")
		collabGit(t, work, "push", "-q", "-f", bare, "HEAD")
	}
	numbered := func(n int) []string {
		var l []string
		for i := 1; i <= n; i++ {
			l = append(l, "line "+strconv.Itoa(i))
		}
		return l
	}
	text := func(l []string) string { return strings.Join(l, "\n") + "\n" }
	const odd = "app/[...slug] é:x.js"
	collabGit(t, work, "init", "-q", "-b", "main")
	write("a.txt", text(numbered(30)))
	write("old-name.txt", text(numbered(12)))
	commit()
	collabGit(t, work, "checkout", "-q", "-b", "feature")
	changed := numbered(30)
	changed[9] = "line ten, changed"
	write("a.txt", text(changed))
	collabGit(t, work, "mv", "old-name.txt", "new-name.txt")
	write(odd, "one\ntwo\n")
	write("img.bin", "\x00\x01\x02")
	commit()

	call(201, "POST", "/api/repos/demo/pulls", "alice", `{"title":"t","head":"feature","base":"main"}`)
	const pr = "/api/repos/demo/pulls/1"

	type fileList struct {
		HeadSHA   string       `json:"head_sha"`
		MergeBase string       `json:"merge_base"`
		Files     []reviewFile `json:"files"`
	}
	files := func(who string) (fileList, map[string]reviewFile) {
		t.Helper()
		var l fileList
		if err := json.Unmarshal([]byte(call(200, "GET", pr+"/files", who, "")), &l); err != nil {
			t.Fatal(err)
		}
		by := map[string]reviewFile{}
		for _, f := range l.Files {
			by[f.Path] = f
		}
		return l, by
	}
	first, by := files("bob")
	if len(by) != 4 || by["new-name.txt"].OldPath != "old-name.txt" || by["new-name.txt"].Status != "renamed" ||
		by["a.txt"].Additions != 1 || by["a.txt"].Deletions != 1 || !by["img.bin"].Binary || by[odd].Status != "added" {
		t.Fatalf("files: %+v", first.Files)
	}
	diff := call(200, "GET", pr+"/files/diff?path="+url.QueryEscape(odd), "bob", "")
	if !strings.Contains(diff, `"text":"two"`) {
		t.Fatalf("odd name diff: %s", diff)
	}
	if diff = call(200, "GET", pr+"/files/diff?path=a.txt&context=0", "bob", ""); strings.Contains(diff, `"line 9"`) || !strings.Contains(diff, "line ten, changed") {
		t.Fatalf("context=0: %s", diff)
	}
	call(404, "GET", pr+"/files/diff?path=nope", "bob", "")
	call(400, "GET", pr+"/files/diff?path=../x", "bob", "")
	call(400, "GET", pr+"/files/diff?path=a.txt&base=HEAD&head=HEAD", "bob", "")
	call(404, "GET", pr+"/files", "carol", "") // private repo

	thread := func(body string) threadJSON {
		t.Helper()
		var v threadJSON
		if err := json.Unmarshal([]byte(call(201, "POST", pr+"/threads", "bob", body)), &v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	line := thread(`{"body":"on 20","path":"a.txt","line":21,"start_line":20}`)
	changedLine := thread(`{"body":"on 10","path":"a.txt","line":10}`)
	removed := thread(`{"body":"old 10","path":"a.txt","line":10,"side":"old"}`)
	renamed := thread(`{"body":"on rename","path":"new-name.txt","line":5}`)
	general := thread(`{"body":"overall"}`)
	if line.Snippet != "line 20\nline 21" || removed.Snippet != "line 10" || general.Path != "" || general.Current != nil || general.Outdated {
		t.Fatalf("new threads: %+v %+v %+v", line, removed, general)
	}
	for _, bad := range []string{
		`{"body":""}`, `{"body":"x","path":"a.txt"}`, `{"body":"x","path":"a.txt","line":31}`,
		`{"body":"x","path":"missing","line":1}`, `{"body":"x","path":"a.txt","line":1,"side":"up"}`,
		`{"body":"x","path":"a.txt","line":1,"commit":"--all"}`, `{"body":"x","line":3}`,
	} {
		call(400, "POST", pr+"/threads", "bob", bad)
	}

	// New commits: lines move down, line 10 changes again, and the rename's file moves.
	moved := append([]string{"new first", "new second"}, changed...)
	moved[11] = "line ten, again"
	write("a.txt", text(moved))
	collabGit(t, work, "mv", "new-name.txt", "newer-name.txt")
	commit()

	list := func() map[uint]threadJSON {
		t.Helper()
		var d struct {
			Threads []threadJSON `json:"threads"`
		}
		if err := json.Unmarshal([]byte(call(200, "GET", pr+"/threads", "alice", "")), &d); err != nil {
			t.Fatal(err)
		}
		by := map[uint]threadJSON{}
		for _, v := range d.Threads {
			by[v.ID] = v
		}
		return by
	}
	now := list()
	if c := now[line.ID].Current; c == nil || c.StartLine != 22 || c.Line != 23 {
		t.Fatalf("thread did not follow its lines: %+v", now[line.ID])
	}
	if v := now[changedLine.ID]; !v.Outdated || v.Current != nil || v.Snippet != "line ten, changed" {
		t.Fatalf("changed line is not outdated: %+v", v)
	}
	if c := now[removed.ID].Current; c == nil || c.Line != 10 {
		t.Fatalf("old side thread moved: %+v", now[removed.ID])
	}
	if c := now[renamed.ID].Current; c == nil || c.Path != "newer-name.txt" || c.Line != 5 {
		t.Fatalf("thread did not follow the rename: %+v", now[renamed.ID])
	}
	// A pinned view still reads the commits it started with.
	pinned := call(200, "GET", pr+"/files/diff?path=a.txt&base="+first.MergeBase+"&head="+first.HeadSHA, "bob", "")
	if strings.Contains(pinned, "new first") {
		t.Fatalf("pinned diff moved: %s", pinned)
	}

	// Positions can be asked for at the commits a page is still showing.
	at := call(200, "GET", pr+"/threads?base="+first.MergeBase+"&head="+first.HeadSHA, "bob", "")
	if !strings.Contains(at, `"current":{"path":"a.txt","start_line":20,"line":21}`) {
		t.Fatalf("pinned threads: %s", at)
	}
	call(400, "GET", pr+"/threads?head=HEAD", "bob", "")

	// Comments through the old routes start and end general threads.
	var cm commentJSON
	json.Unmarshal([]byte(call(201, "POST", pr+"/comments", "alice", `{"body":"plain"}`)), &cm)
	if cm.ThreadID == nil || len(list()[*cm.ThreadID].Comments) != 1 {
		t.Fatalf("pull comment has no thread: %+v", cm)
	}
	tid := pr + "/threads/" + strconv.Itoa(int(*cm.ThreadID))
	call(201, "POST", tid+"/comments", "bob", `{"body":"reply"}`)
	call(204, "DELETE", pr+"/comments/"+strconv.Itoa(int(cm.ID)), "alice", "")
	if len(list()[*cm.ThreadID].Comments) != 1 {
		t.Fatal("reply lost with the first comment")
	}
	rest := list()[*cm.ThreadID].Comments[0]
	call(204, "DELETE", pr+"/comments/"+strconv.Itoa(int(rest.ID)), "bob", "")
	if _, ok := list()[*cm.ThreadID]; ok {
		t.Fatal("empty thread kept")
	}
	call(404, "POST", tid+"/comments", "bob", `{"body":"x"}`)

	// A plain issue's comments have no thread.
	call(201, "POST", "/api/repos/demo/issues", "alice", `{"title":"bug"}`)
	if got := call(201, "POST", "/api/repos/demo/issues/2/comments", "alice", `{"body":"x"}`); strings.Contains(got, "thread_id") {
		t.Fatalf("issue comment got a thread: %s", got)
	}

	// Resolving. carol can read once the repo is public, but did not write the
	// thread or the pull request.
	res := pr + "/threads/" + strconv.Itoa(int(line.ID))
	call(404, "POST", res+"/resolve", "carol", "")
	call(200, "PATCH", "/api/repos/demo", "alice", `{"private":false}`)
	call(403, "POST", res+"/resolve", "carol", "")
	call(401, "POST", res+"/resolve", "", "")
	if got := call(200, "POST", res+"/resolve", "bob", ""); !strings.Contains(got, `"resolved_by":"bob"`) {
		t.Fatalf("resolve: %s", got)
	}
	if got := call(200, "POST", res+"/resolve", "alice", ""); !strings.Contains(got, `"resolved_by":"bob"`) {
		t.Fatalf("resolving twice changed who: %s", got)
	}
	if got := call(200, "POST", res+"/unresolve", "alice", ""); !strings.Contains(got, `"resolved":false`) {
		t.Fatalf("unresolve: %s", got)
	}
	call(200, "PATCH", "/api/repos/demo", "alice", `{"private":true}`)

	// Viewed marks hold until the file changes, and belong to one user.
	call(200, "PUT", pr+"/viewed", "bob", `{"path":"a.txt"}`)
	call(200, "PUT", pr+"/viewed", "bob", `{"path":"img.bin"}`)
	call(404, "PUT", pr+"/viewed", "bob", `{"path":"nope"}`)
	if _, by := files("bob"); !by["a.txt"].Viewed || !by["img.bin"].Viewed {
		t.Fatal("not marked viewed")
	}
	if _, by := files("alice"); by["a.txt"].Viewed {
		t.Fatal("mark leaked to another user")
	}
	write("a.txt", text(append(moved, "one more")))
	commit()
	if _, by := files("bob"); by["a.txt"].Viewed || !by["img.bin"].Viewed {
		t.Fatalf("mark should clear only for the changed file: %+v", by)
	}
	call(200, "DELETE", pr+"/viewed?path=img.bin", "bob", "")
	if _, by := files("bob"); by["img.bin"].Viewed {
		t.Fatal("still marked")
	}

	// A browser session writes to a private repo, but only with its CSRF token.
	var bob User
	db.Where("name = ?", "bob").First(&bob)
	const cookie = "test-session-value"
	db.Create(&WebSession{UserID: bob.ID, TokenHash: hashToken(cookie), CreatedAt: time.Now(), ExpiresAt: time.Now().Add(time.Hour)})
	browser := func(csrf string) int {
		t.Helper()
		req, _ := http.NewRequest("POST", srv.URL+pr+"/threads", strings.NewReader(`{"body":"from the browser"}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", srv.URL)
		req.Header.Set("X-CSRF-Token", csrf)
		req.AddCookie(&http.Cookie{Name: sessionCookie, Value: cookie})
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		io.Copy(io.Discard, resp.Body)
		return resp.StatusCode
	}
	if code := browser(csrfToken(cookie)); code != 201 {
		t.Fatalf("session write: %d", code)
	}
	if code := browser("wrong"); code != 403 {
		t.Fatalf("session write without CSRF: %d", code)
	}

	// Merging from the browser: CSRF, push access, and only the head reviewed.
	merge := func(csrf, body string) (int, string) {
		t.Helper()
		req, _ := http.NewRequest("POST", srv.URL+pr+"/merge", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", srv.URL)
		req.Header.Set("X-CSRF-Token", csrf)
		req.AddCookie(&http.Cookie{Name: sessionCookie, Value: cookie})
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	if got := call(200, "GET", pr, "bob", ""); !strings.Contains(got, `"can_merge":true`) {
		t.Fatalf("a member can merge: %s", got)
	}
	if code, got := merge("wrong", `{}`); code != 403 {
		t.Fatalf("merge without CSRF: %d %s", code, got)
	}
	if code, got := merge(csrfToken(cookie), `{"head_sha":"`+first.HeadSHA+`"}`); code != 409 || !strings.Contains(got, "new commits") {
		t.Fatalf("merge of a stale head: %d %s", code, got)
	}
	latest, _ := files("bob")
	if code, got := merge(csrfToken(cookie), `{"strategy":"squash","head_sha":"`+latest.HeadSHA+`"}`); code != 200 || !strings.Contains(got, `"state":"merged"`) {
		t.Fatalf("session merge: %d %s", code, got)
	}
	if got := call(200, "GET", pr, "bob", ""); strings.Contains(got, "can_merge") {
		t.Fatalf("merged pull request still offers a merge: %s", got)
	}

	// The CLI against the real server.
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("FORGE_URL", srv.URL)
	t.Setenv("FORGE_TOKEN", tokens["bob"])
	cli := func(want int, args ...string) string {
		t.Helper()
		var out, errOut bytes.Buffer
		if code := runClient(append([]string{"pr"}, args...), &out, &errOut); code != want {
			t.Fatalf("pr %v: exit %d, want %d: %s", args, code, want, errOut.String())
		}
		return out.String()
	}
	if out := cli(0, "comment", "demo", "1", "--body", "from cli", "--path", "a.txt", "--line", "3"); !strings.Contains(out, "a.txt:3") {
		t.Fatalf("cli line comment: %s", out)
	}
	id := strconv.Itoa(int(renamed.ID))
	cli(0, "reply", "demo", "1", id, "--body", "ok")
	cli(0, "resolve", "demo", "1", id)
	if out := cli(0, "threads", "demo", "1"); !strings.Contains(out, "resolved by bob") || !strings.Contains(out, "(outdated)") {
		t.Fatalf("cli threads: %s", out)
	}
	if out := cli(0, "threads", "demo", "1", "--unresolved", "--json"); strings.Contains(out, `"resolved":true`) {
		t.Fatalf("cli --unresolved: %s", out)
	}
	cli(0, "unresolve", "demo", "1", id)
	cli(0, "viewed", "demo", "1", odd)
	if out := cli(0, "files", "demo", "1"); !strings.Contains(out, "[x] added "+odd) {
		t.Fatalf("cli files: %s", out)
	}
	cli(0, "unviewed", "demo", "1", odd)
	if out := cli(0, "diff", "demo", "1", "--path", "a.txt", "--ignore-whitespace"); !strings.Contains(out, "+new first") {
		t.Fatalf("cli file diff: %s", out)
	}
	var made commentJSON
	json.Unmarshal([]byte(cli(0, "comment", "demo", "1", "--body", "tmp", "--json")), &made)
	cli(0, "comment-edit", "demo", "1", strconv.Itoa(int(made.ID)), "--body", "edited")
	cli(0, "comment-delete", "demo", "1", strconv.Itoa(int(made.ID)))
	cli(2, "comment", "demo", "1", "--body", "x", "--line", "2")
	cli(2, "resolve", "demo", "1", "0")
	cli(1, "resolve", "demo", "1", "99999")
}

// TestReviewBackfill checks that the migration gives each existing pull request
// comment its own thread and leaves issue comments alone.
func TestReviewBackfill(t *testing.T) {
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
	sqlDB, _ := db.DB()
	if err := goose.DownTo(sqlDB, "migrations", 20); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := migrate(db); err != nil {
			t.Error(err)
		}
	})
	for _, q := range []string{
		"TRUNCATE repos, users RESTART IDENTITY CASCADE",
		"INSERT INTO users (id, name) VALUES (1, 'alice')",
		"INSERT INTO repos (id, name, owner_id) VALUES (1, 'demo', 1)",
		"INSERT INTO issues (id, repo_id, number, title, author_id) VALUES (101, 1, 1, 'pr', 1), (102, 1, 2, 'issue', 1)",
		"INSERT INTO pull_requests (issue_id, repo_id, head_ref, base_ref) VALUES (101, 1, 'f', 'main')",
		"INSERT INTO issue_comments (issue_id, author_id, body) VALUES (101, 1, 'a'), (101, 1, 'b'), (102, 1, 'c')",
	} {
		if err := db.Exec(q).Error; err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	if err := migrate(db); err != nil {
		t.Fatal(err)
	}
	var got struct{ Threaded, Threads, Loose int }
	db.Raw(`SELECT (SELECT COUNT(DISTINCT thread_id) FROM issue_comments WHERE issue_id = 101) AS threaded,
		(SELECT COUNT(*) FROM review_threads) AS threads,
		(SELECT COUNT(*) FROM issue_comments WHERE thread_id IS NULL) AS loose`).Scan(&got)
	if got.Threaded != 2 || got.Threads != 2 || got.Loose != 1 {
		t.Fatalf("backfill: %+v", got)
	}
}
