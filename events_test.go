package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

// These tests need FORGE_TEST_DSN and are skipped without it. They push over
// real git (the post-receive hook runs this test binary, see TestMain).

// eventDB opens the test database, migrates it, and empties it.
func eventDB(t *testing.T) *gorm.DB {
	t.Helper()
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
	t.Setenv("FORGE_DSN", dsn)
	t.Setenv("FORGE_PUBLIC_HOSTNAME", "git.test")
	return db
}

// evFixture is one repo "demo" owned by alice, with a bare repo, a work tree
// and the hook installed.
type evFixture struct {
	t     *testing.T
	db    *gorm.DB
	s     *server
	repo  Repo
	bare  string
	work  string
	hooks string
	token string
}

func newEvFixture(t *testing.T) *evFixture {
	t.Helper()
	db := eventDB(t)
	token, err := newUser(db, "alice")
	if err != nil {
		t.Fatal(err)
	}
	var alice User
	if err := db.Where("name = ?", "alice").First(&alice).Error; err != nil {
		t.Fatal(err)
	}
	reposDir := t.TempDir()
	if err := installHooks(reposDir); err != nil {
		t.Fatal(err)
	}
	hooks, err := hookDir(reposDir)
	if err != nil {
		t.Fatal(err)
	}
	repo := Repo{Name: "demo", OwnerID: alice.ID, Description: "demo repo", CreatedAt: time.Now()}
	if err := db.Create(&repo).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := createBoard(db, repo.ID); err != nil {
		t.Fatal(err)
	}
	f := &evFixture{t: t, db: db, repo: repo, hooks: hooks, token: token,
		s:    &server{db: db, reposDir: reposDir, publicHostname: "git.test"},
		bare: filepath.Join(reposDir, "demo.git"), work: t.TempDir()}
	f.git(reposDir, "init", "--bare", "-q", "--initial-branch=main", f.bare)
	f.git(f.work, "init", "-q", "--initial-branch=main")
	return f
}

// git runs git in dir with a fixed identity. It fails the test on error.
func (f *evFixture) git(dir string, args ...string) string {
	f.t.Helper()
	out, err := f.gitErr(dir, nil, args...)
	if err != nil {
		f.t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return out
}

func (f *evFixture) gitErr(dir string, extra []string, args ...string) (string, error) {
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=tester", "GIT_AUTHOR_EMAIL=tester@example.invalid",
		"GIT_COMMITTER_NAME=tester", "GIT_COMMITTER_EMAIL=tester@example.invalid")
	cmd.Env = append(cmd.Env, extra...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// commit writes files in the work tree and commits them on the current branch.
func (f *evFixture) commit(files map[string]string, msg string) {
	f.t.Helper()
	for name, body := range files {
		p := filepath.Join(f.work, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			f.t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			f.t.Fatal(err)
		}
	}
	f.git(f.work, "add", "-A")
	f.git(f.work, "commit", "-q", "-m", msg)
}

// pushEnv is the environment that lets the hook record events for alice.
// The local transport drops GIT_CONFIG_* before it starts receive-pack, so
// the hook path is given on the command line instead (see receivePack).
func (f *evFixture) pushEnv(dsn string) []string {
	env := receiveHookVars("demo", "alice")
	if dsn != "" {
		env = append(env, "FORGE_DSN="+dsn)
	}
	return env
}

// receivePack is the --receive-pack value that runs receive-pack with the
// forge hook directory, as the server does for real pushes.
func (f *evFixture) receivePack() string {
	return "git -c core.hooksPath=" + f.hooks + " receive-pack"
}

// push pushes refspecs from the work tree to the bare repo as alice.
func (f *evFixture) push(refspecs ...string) (string, error) {
	args := append([]string{"push", "-q", "--receive-pack=" + f.receivePack(), f.bare}, refspecs...)
	return f.gitErr(f.work, f.pushEnv(os.Getenv("FORGE_TEST_DSN")), args...)
}

// events returns the stored events of repo name, in seq order.
func (f *evFixture) events(name string) []eventEnvelope {
	f.t.Helper()
	var rows []struct{ Payload string }
	if err := f.db.Raw(`SELECT e.payload::text AS payload FROM repo_events e
		JOIN repos r ON r.id = e.repo_id WHERE r.name = ? ORDER BY e.seq`, name).Scan(&rows).Error; err != nil {
		f.t.Fatal(err)
	}
	var out []eventEnvelope
	for _, r := range rows {
		var ev eventEnvelope
		if err := json.Unmarshal([]byte(r.Payload), &ev); err != nil {
			f.t.Fatal(err)
		}
		out = append(out, ev)
	}
	return out
}

func typesOf(evs []eventEnvelope) []string {
	var t []string
	for _, e := range evs {
		t = append(t, e.Type)
	}
	return t
}

func (f *evFixture) only(evs []eventEnvelope, typ string) eventEnvelope {
	f.t.Helper()
	var found []eventEnvelope
	for _, e := range evs {
		if e.Type == typ {
			found = append(found, e)
		}
	}
	if len(found) != 1 {
		f.t.Fatalf("want one %s event, got %d in %v", typ, len(found), typesOf(evs))
	}
	return found[0]
}

func decodeData(t *testing.T, ev eventEnvelope, into any) {
	t.Helper()
	dec := json.NewDecoder(strings.NewReader(string(ev.Data)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(into); err != nil {
		t.Fatalf("%s data: %v", ev.Type, err)
	}
}

var uuidRe = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

func checkEnvelope(t *testing.T, ev eventEnvelope) {
	t.Helper()
	if ev.SchemaVersion != 1 || !uuidRe.MatchString(ev.ID) || ev.Seq < 1 || ev.Text == "" {
		t.Fatalf("bad envelope %+v", ev)
	}
	if ev.Repo.Name != "demo" || ev.Repo.URL != "https://git.test/git/demo.git" || ev.Actor.Name != "alice" {
		t.Fatalf("bad envelope repo or actor %+v", ev)
	}
}

func TestPushEventsCreateBranch(t *testing.T) {
	f := newEvFixture(t)
	f.commit(map[string]string{"a/x.txt": "1"}, "first")
	f.commit(map[string]string{"b/y.txt": "2"}, "second")
	if out, err := f.push("refs/heads/main:refs/heads/main"); err != nil {
		t.Fatalf("push: %v\n%s", err, out)
	}
	evs := f.events("demo")
	if got := strings.Join(typesOf(evs), ","); got != "push,branch.created" {
		t.Fatalf("events %s", got)
	}
	for i, ev := range evs {
		checkEnvelope(t, ev)
		if ev.Seq != int64(i+1) {
			t.Fatalf("seq %d at position %d", ev.Seq, i)
		}
	}
	var pd pushData
	decodeData(t, evs[0], &pd)
	if pd.Ref != "refs/heads/main" || !pd.Created || pd.Deleted || pd.Forced || pd.CommitCount != 2 || len(pd.Commits) != 2 {
		t.Fatalf("push data %+v", pd)
	}
	if len(pd.Files) != 2 || pd.Files[0].Status != "added" || pd.FilesTruncated {
		t.Fatalf("files %+v", pd.Files)
	}
	if strings.Join(pd.Directories, ",") != ".,a,b" {
		t.Fatalf("directories %v", pd.Directories)
	}
	if !strings.HasPrefix(pd.CompareURL, "https://git.test/api/repos/demo/compare?base=") {
		t.Fatalf("compare_url %q", pd.CompareURL)
	}
	var rc refChangeData
	decodeData(t, evs[1], &rc)
	if rc.Name != "main" || rc.SHA != pd.After {
		t.Fatalf("ref-change %+v", rc)
	}
}

func TestBranchMergedAndDeleteEvents(t *testing.T) {
	f := newEvFixture(t)
	f.commit(map[string]string{"a/x.txt": "1"}, "first")
	f.push("refs/heads/main:refs/heads/main")
	f.git(f.work, "checkout", "-q", "-b", "feat")
	f.commit(map[string]string{"c/z.txt": "3"}, "feature")
	if out, err := f.push("refs/heads/feat:refs/heads/feat"); err != nil {
		t.Fatalf("push feat: %v\n%s", err, out)
	}
	f.git(f.work, "checkout", "-q", "main")
	f.git(f.work, "merge", "-q", "--ff-only", "feat")
	if out, err := f.push("refs/heads/main:refs/heads/main"); err != nil {
		t.Fatalf("push main: %v\n%s", err, out)
	}
	evs := f.events("demo")
	merged := f.only(evs, "branch.merged")
	var bm branchMergedData
	decodeData(t, merged, &bm)
	if bm.Branch != "feat" || bm.Into != "main" || bm.MergeType != "fast_forward" || bm.BranchTip != bm.IntoAfter {
		t.Fatalf("branch.merged %+v", bm)
	}
	if len(bm.Files) != 1 || bm.Files[0].Path != "c/z.txt" {
		t.Fatalf("merge files %+v", bm.Files)
	}
	// Deleting the branch: push with deleted true, then branch.deleted.
	if out, err := f.push(":refs/heads/feat"); err != nil {
		t.Fatalf("delete: %v\n%s", err, out)
	}
	evs = f.events("demo")
	last := evs[len(evs)-2:]
	if last[0].Type != "push" || last[1].Type != "branch.deleted" {
		t.Fatalf("delete events %v", typesOf(evs))
	}
	var pd pushData
	decodeData(t, last[0], &pd)
	if !pd.Deleted || len(pd.Files) != 0 || len(pd.Commits) != 0 {
		t.Fatalf("delete push data %+v", pd)
	}
}

func TestTagEvents(t *testing.T) {
	f := newEvFixture(t)
	f.commit(map[string]string{"a/x.txt": "1"}, "first")
	f.push("refs/heads/main:refs/heads/main")
	f.git(f.work, "tag", "v1")
	if out, err := f.push("refs/tags/v1:refs/tags/v1"); err != nil {
		t.Fatalf("push tag: %v\n%s", err, out)
	}
	evs := f.events("demo")
	if got := strings.Join(typesOf(evs[2:]), ","); got != "push,tag.created" {
		t.Fatalf("tag events %s", got)
	}
	var rc refChangeData
	decodeData(t, evs[3], &rc)
	if rc.Name != "v1" || rc.Ref != "refs/tags/v1" {
		t.Fatalf("tag ref-change %+v", rc)
	}
}

func TestHookFailureDoesNotBlockPush(t *testing.T) {
	f := newEvFixture(t)
	f.commit(map[string]string{"a/x.txt": "1"}, "first")
	// A hook that cannot reach the database must not fail the push.
	cmd := f.pushEnv("postgres://forge@127.0.0.1:1/none?sslmode=disable")
	out, err := f.gitErr(f.work, cmd, "push", "-q", "--receive-pack="+f.receivePack(), f.bare, "refs/heads/main:refs/heads/main")
	if err != nil {
		t.Fatalf("push failed because the hook failed: %v\n%s", err, out)
	}
	if got := strings.TrimSpace(f.git(f.bare, "rev-parse", "refs/heads/main")); len(got) != 40 {
		t.Fatalf("ref not updated: %q", got)
	}
	if strings.Contains(out, "postgres") {
		t.Fatalf("hook error leaked connection details to the pusher: %s", out)
	}
	if n := len(f.events("demo")); n != 0 {
		t.Fatalf("%d events recorded with the database unreachable", n)
	}
}

func TestPullRequestIssueAndRepoEvents(t *testing.T) {
	f := newEvFixture(t)
	f.commit(map[string]string{"a/x.txt": "1"}, "first")
	f.push("refs/heads/main:refs/heads/main")
	f.git(f.work, "checkout", "-q", "-b", "feat")
	f.commit(map[string]string{"c/z.txt": "3"}, "feature")
	f.push("refs/heads/feat:refs/heads/feat")
	f.git(f.work, "checkout", "-q", "main")

	srv := httptest.NewServer(f.s.routes())
	t.Cleanup(srv.Close)
	base := srv.URL + "/api/repos/demo"

	if code, body := apiPost(t, base+"/issues", f.token, `{"title":"bug","body":"details"}`); code != http.StatusCreated {
		t.Fatalf("create issue: %d %s", code, body)
	}
	if code, body := apiDo(t, http.MethodPatch, base+"/issues/1", f.token, `{"state":"closed"}`); code != http.StatusOK {
		t.Fatalf("close issue: %d %s", code, body)
	}
	if code, body := apiPost(t, base+"/pulls", f.token, `{"title":"feat","body":"","head":"feat","base":"main"}`); code != http.StatusCreated {
		t.Fatalf("open pull: %d %s", code, body)
	}
	// A new commit on the head moves it, so pull_request.updated fires once.
	f.git(f.work, "checkout", "-q", "feat")
	f.commit(map[string]string{"c/w.txt": "4"}, "more")
	f.push("refs/heads/feat:refs/heads/feat")
	f.git(f.work, "checkout", "-q", "main")
	if code, body := apiPost(t, base+"/pulls/2/close", f.token, ""); code != http.StatusOK {
		t.Fatalf("close pull: %d %s", code, body)
	}
	if code, body := apiPost(t, base+"/pulls", f.token, `{"title":"feat again","body":"","head":"feat","base":"main"}`); code != http.StatusCreated {
		t.Fatalf("reopen as new pull: %d %s", code, body)
	}
	if code, body := apiPost(t, base+"/pulls/3/merge", f.token, `{"strategy":"merge"}`); code != http.StatusOK {
		t.Fatalf("merge pull: %d %s", code, body)
	}

	evs := f.events("demo")
	want := "push,branch.created,issue.opened,issue.closed,pull_request.opened,push,pull_request.updated,pull_request.closed,pull_request.opened,push,pull_request.merged"
	got := strings.Join(typesOf(evs), ",")
	if !strings.Contains(got, "issue.opened,issue.closed,pull_request.opened") {
		t.Fatalf("event order %s, want it to contain %s", got, want)
	}
	var upd pullEventData
	decodeData(t, f.only(evs, "pull_request.updated"), &upd)
	if upd.PreviousHeadSHA == nil || *upd.PreviousHeadSHA == upd.HeadSHA || upd.State != "open" || upd.Number != 2 {
		t.Fatalf("pull_request.updated data %+v", upd)
	}
	var merged pullEventData
	decodeData(t, f.only(evs, "pull_request.merged"), &merged)
	if merged.State != "merged" || merged.MergeCommit == nil || merged.MergedBy == nil || *merged.MergedBy != "alice" {
		t.Fatalf("pull_request.merged data %+v", merged)
	}
	var iss issueEventData
	decodeData(t, f.only(evs, "issue.closed"), &iss)
	if iss.Number != 1 || iss.State != "closed" || iss.Author != "alice" || iss.ClosedAt == nil {
		t.Fatalf("issue.closed data %+v", iss)
	}
	// The merge moved main through git, so a push event for main records it.
	var mainPush *eventEnvelope
	for i := range evs {
		if evs[i].Type == "push" && strings.Contains(string(evs[i].Data), `"refs/heads/main"`) {
			mainPush = &evs[i]
		}
	}
	if mainPush == nil {
		t.Fatal("no push event for main after the merge")
	}
	var pushMain pushData
	decodeData(t, *mainPush, &pushMain)
	if pushMain.Before == pushMain.After {
		t.Fatalf("merge push event %+v", pushMain)
	}

	// Repo and membership events.
	bob, err := newUser(f.db, "bob")
	if err != nil {
		t.Fatal(err)
	}
	_ = bob
	if code, body := apiDo(t, http.MethodPatch, base, f.token, `{"description":"changed","private":false}`); code != http.StatusOK {
		t.Fatalf("update repo: %d %s", code, body)
	}
	if code, body := apiPost(t, base+"/members", f.token, `{"user":"bob"}`); code != http.StatusNoContent {
		t.Fatalf("add member: %d %s", code, body)
	}
	if code, body := apiDo(t, http.MethodDelete, base+"/members/bob", f.token, ""); code != http.StatusNoContent {
		t.Fatalf("remove member: %d %s", code, body)
	}
	evs = f.events("demo")
	var ru repoEventData
	decodeData(t, f.only(evs, "repo.updated"), &ru)
	if strings.Join(ru.Changes, ",") != "description" {
		t.Fatalf("repo.updated changes %v", ru.Changes)
	}
	var mem memberEventData
	decodeData(t, f.only(evs, "member.added"), &mem)
	if mem.User != "bob" {
		t.Fatalf("member.added %+v", mem)
	}
	f.only(evs, "member.removed")
}

func TestFeedCursorTypeFilterAndCompare(t *testing.T) {
	f := newEvFixture(t)
	f.commit(map[string]string{"a/x.txt": "1"}, "first")
	f.push("refs/heads/main:refs/heads/main")
	f.git(f.work, "tag", "v1")
	f.push("refs/tags/v1:refs/tags/v1")
	srv := httptest.NewServer(f.s.routes())
	t.Cleanup(srv.Close)

	code, body := apiGet(t, srv.URL+"/api/repos/demo/events?after=2")
	if code != http.StatusOK {
		t.Fatalf("feed: %d %s", code, body)
	}
	var feed struct {
		Events    []eventEnvelope `json:"events"`
		NextAfter int64           `json:"next_after"`
		OldestSeq int64           `json:"oldest_seq"`
	}
	if err := json.Unmarshal([]byte(body), &feed); err != nil {
		t.Fatal(err)
	}
	if len(feed.Events) != 2 || feed.Events[0].Seq != 3 || feed.NextAfter != 4 || feed.OldestSeq != 1 {
		t.Fatalf("feed %+v", feed)
	}
	code, body = apiGet(t, srv.URL+"/api/repos/demo/events?type=tag.created")
	if code != http.StatusOK || strings.Count(body, `"tag.created"`) != 1 || strings.Contains(body, `"push"`) {
		t.Fatalf("type filter: %d %s", code, body)
	}
	if code, _ := apiGet(t, srv.URL+"/api/repos/demo/events?type=ping"); code != http.StatusBadRequest {
		t.Fatalf("unknown type gave %d, want 400", code)
	}
	if code, _ := apiGet(t, srv.URL+"/api/repos/demo/events?after=-1"); code != http.StatusBadRequest {
		t.Fatalf("negative cursor gave %d, want 400", code)
	}
	code, body = apiGet(t, srv.URL+"/api/repos/demo/compare?base=main&head=v1")
	if code != http.StatusOK || !strings.Contains(body, `"files"`) {
		t.Fatalf("compare: %d %s", code, body)
	}
	if code, _ := apiGet(t, srv.URL+"/api/repos/demo/compare?base=nope&head=main"); code != http.StatusNotFound {
		t.Fatalf("unknown ref gave %d, want 404", code)
	}
}

func TestSeqIsGapFreeAcrossChanges(t *testing.T) {
	f := newEvFixture(t)
	f.commit(map[string]string{"a/x.txt": "1"}, "first")
	f.push("refs/heads/main:refs/heads/main")
	for i := 0; i < 5; i++ {
		f.commit(map[string]string{fmt.Sprintf("d%d/f.txt", i): "v"}, "n")
		f.push("refs/heads/main:refs/heads/main")
	}
	evs := f.events("demo")
	for i, ev := range evs {
		if ev.Seq != int64(i+1) {
			t.Fatalf("gap at %d: seq %d", i, ev.Seq)
		}
	}
}

func TestPruneEventsKeepsRecent(t *testing.T) {
	f := newEvFixture(t)
	f.commit(map[string]string{"a/x.txt": "1"}, "first")
	f.push("refs/heads/main:refs/heads/main")
	f.db.Exec("UPDATE repo_events SET created_at = now() - interval '45 days' WHERE seq = 1")
	if err := f.s.pruneEvents(time.Now()); err != nil {
		t.Fatal(err)
	}
	evs := f.events("demo")
	if len(evs) != 1 || evs[0].Seq != 2 {
		t.Fatalf("after prune: %v", typesOf(evs))
	}
}

// TestGitHTTPPushRecordsEvents pushes over the server's git HTTP route, the
// same path a user's git client takes, and checks the events the hook wrote.
func TestGitHTTPPushRecordsEvents(t *testing.T) {
	f := newEvFixture(t)
	srv := httptest.NewServer(f.s.routes())
	t.Cleanup(srv.Close)
	f.commit(map[string]string{"a/x.txt": "1"}, "first")
	url := strings.Replace(srv.URL, "http://", "http://alice:"+f.token+"@", 1) + "/git/demo.git"
	out, err := f.gitErr(f.work, nil, "push", "-q", url, "refs/heads/main:refs/heads/main")
	if err != nil {
		t.Fatalf("http push: %v\n%s", err, out)
	}
	evs := f.events("demo")
	if got := strings.Join(typesOf(evs), ","); got != "push,branch.created" {
		t.Fatalf("events over HTTP: %s", got)
	}
	for _, ev := range evs {
		if ev.Actor.Name != "alice" {
			t.Fatalf("actor %q, want the authenticated pusher", ev.Actor.Name)
		}
	}
}

// TestSSHReceivePackRecordsEvents runs the forced-command helper that sshd
// uses for pushes (forge ssh-git-shell), as a real push's receive-pack.
func TestSSHReceivePackRecordsEvents(t *testing.T) {
	f := newEvFixture(t)
	var alice User
	if err := f.db.Where("name = ?", "alice").First(&alice).Error; err != nil {
		t.Fatal(err)
	}
	key := SSHKey{UserID: alice.ID, Fingerprint: "SHA256:test", KeyType: "ssh-ed25519", PublicKey: "ssh-ed25519 AAAA", CreatedAt: time.Now()}
	if err := f.db.Create(&key).Error; err != nil {
		t.Fatal(err)
	}
	f.commit(map[string]string{"a/x.txt": "1"}, "first")
	helper := fmt.Sprintf("env SSH_ORIGINAL_COMMAND='git-receive-pack demo' %s ssh-git-shell --key-id %d --data %s",
		os.Args[0], key.ID, f.s.reposDir)
	args := []string{"push", "-q", "--receive-pack=" + helper, f.bare, "refs/heads/main:refs/heads/main"}
	if out, err := f.gitErr(f.work, f.pushEnv(os.Getenv("FORGE_TEST_DSN")), args...); err != nil {
		t.Fatalf("ssh-style push: %v\n%s", err, out)
	}
	evs := f.events("demo")
	if got := strings.Join(typesOf(evs), ","); got != "push,branch.created" {
		t.Fatalf("events over SSH: %s", got)
	}
	if evs[0].Actor.Name != "alice" {
		t.Fatalf("actor %q", evs[0].Actor.Name)
	}
}
