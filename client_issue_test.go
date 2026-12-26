package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// fakeIssueAPI answers the issue routes the way the server does, for repo
// "demo" and issue 3 with comment 11. It records each request as
// "METHOD request-uri body". If fail is set, every request gets that status.
type fakeIssueAPI struct {
	mu   sync.Mutex
	reqs []string
	fail int
}

const fakeIssueJSON = `{"number":3,"title":"Fix login","body":"b","state":"open","author":"ann","labels":["bug"],"assignees":["bob"],"created_at":"2026-01-01T00:00:00Z","updated_at":"2026-01-01T00:00:00Z","closed_at":null}`

const fakeCommentJSON = `{"id":11,"author":"ann","body":"hello","created_at":"2026-01-02T00:00:00Z","updated_at":"2026-01-02T00:00:00Z"}`

func (f *fakeIssueAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	body, _ := io.ReadAll(r.Body)
	f.reqs = append(f.reqs, r.Method+" "+r.URL.RequestURI()+" "+strings.TrimSpace(string(body)))
	if r.Header.Get("Authorization") != "Bearer secret-token" {
		w.WriteHeader(http.StatusUnauthorized)
		w.Write([]byte(`{"error":"authentication required"}`))
		return
	}
	if f.fail != 0 {
		w.WriteHeader(f.fail)
		w.Write([]byte(`{"error":"something broke"}`))
		return
	}
	const issues = "/api/repos/demo/issues"
	p := r.URL.Path
	switch {
	case r.Method == http.MethodGet && p == issues:
		w.Write([]byte(`{"issues":[` + fakeIssueJSON + `],"next":2}`))
	case r.Method == http.MethodPost && p == issues:
		w.WriteHeader(http.StatusCreated)
		w.Write([]byte(fakeIssueJSON))
	case r.Method == http.MethodGet && p == issues+"/3":
		w.Write([]byte(fakeIssueJSON))
	case r.Method == http.MethodPatch && p == issues+"/3":
		w.Write([]byte(fakeIssueJSON))
	case r.Method == http.MethodGet && p == issues+"/3/comments":
		w.Write([]byte(`[` + fakeCommentJSON + `]`))
	case r.Method == http.MethodPost && p == issues+"/3/comments":
		w.WriteHeader(http.StatusCreated)
		w.Write([]byte(fakeCommentJSON))
	case r.Method == http.MethodPatch && p == issues+"/3/comments/11":
		w.Write([]byte(fakeCommentJSON))
	case r.Method == http.MethodDelete && p == issues+"/3/comments/11":
		w.WriteHeader(http.StatusNoContent)
	default:
		w.WriteHeader(http.StatusNotFound)
		w.Write([]byte(`{"error":"not found"}`))
	}
}

// issueServer starts the fake API with the CLI pointed at it.
func issueServer(t *testing.T) (*fakeIssueAPI, func()) {
	t.Helper()
	isolate(t)
	f := &fakeIssueAPI{}
	srv := httptest.NewServer(f)
	t.Setenv("FORGE_URL", srv.URL)
	t.Setenv("FORGE_TOKEN", "secret-token")
	return f, srv.Close
}

func (f *fakeIssueAPI) last(t *testing.T) string {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.reqs) == 0 {
		t.Fatal("no request reached the server")
	}
	return f.reqs[len(f.reqs)-1]
}

func runIssueCLI(args ...string) (int, string, string) {
	var out, errOut bytes.Buffer
	code := runClient(append([]string{"issue"}, args...), &out, &errOut)
	return code, out.String(), errOut.String()
}

// sentBody returns the JSON body of the last request, decoded.
func sentBody(t *testing.T, f *fakeIssueAPI) map[string]any {
	t.Helper()
	line := f.last(t)
	_, body, _ := strings.Cut(line, " ")
	_, body, _ = strings.Cut(body, " ")
	var m map[string]any
	if err := json.Unmarshal([]byte(body), &m); err != nil {
		t.Fatalf("body %q is not JSON: %v", body, err)
	}
	return m
}

func TestIssueListAndShow(t *testing.T) {
	f, done := issueServer(t)
	defer done()

	code, out, errOut := runIssueCLI("list", "demo")
	if code != 0 || !strings.Contains(out, "#3 [open] Fix login [bug]") || !strings.Contains(out, "next cursor: 2") {
		t.Fatalf("list: exit %d, out %q, err %q", code, out, errOut)
	}
	if got := f.last(t); got != "GET /api/repos/demo/issues?state=open " {
		t.Fatalf("default list request %q", got)
	}
	if code, _, _ := runIssueCLI("list", "demo", "--state", "closed", "--cursor", "5", "--limit", "10"); code != 0 {
		t.Fatalf("paged list: exit %d", code)
	}
	if got := f.last(t); !strings.Contains(got, "state=closed") || !strings.Contains(got, "after=5") || !strings.Contains(got, "limit=10") {
		t.Fatalf("paged list request %q", got)
	}
	code, out, _ = runIssueCLI("list", "demo", "--json")
	if code != 0 || !strings.Contains(out, `"next":2`) || strings.Contains(out, "next cursor") {
		t.Fatalf("list --json: exit %d, out %q", code, out)
	}

	code, out, _ = runIssueCLI("show", "demo", "3")
	if code != 0 || !strings.Contains(out, "#3 Fix login") || !strings.Contains(out, "assignees: bob") {
		t.Fatalf("show: exit %d, out %q", code, out)
	}
	code, out, _ = runIssueCLI("show", "demo", "3", "--json")
	if code != 0 || !strings.Contains(out, `"author":"ann"`) {
		t.Fatalf("show --json: exit %d, out %q", code, out)
	}
}

func TestIssueCreateSendsTextAsJSON(t *testing.T) {
	f, done := issueServer(t)
	defer done()

	title := `title with "quotes" and $(touch pwned) and ; rm -rf ~`
	body := "line one\n-- not a flag\n`backticks`"
	code, out, errOut := runIssueCLI("create", "demo", title, "--body", body, "--label", "bug", "--label", "ui", "--assignee", "bob")
	if code != 0 || !strings.Contains(out, "created issue #3 in demo") {
		t.Fatalf("create: exit %d, out %q, err %q", code, out, errOut)
	}
	got := sentBody(t, f)
	if got["title"] != title || got["body"] != body {
		t.Fatalf("create sent title %q body %q", got["title"], got["body"])
	}
	if labels, _ := got["labels"].([]any); len(labels) != 2 {
		t.Fatalf("labels sent %v", got["labels"])
	}
	if assignees, _ := got["assignees"].([]any); len(assignees) != 1 {
		t.Fatalf("assignees sent %v", got["assignees"])
	}
	if code, out, _ := runIssueCLI("create", "demo", "plain", "--json"); code != 0 || !strings.Contains(out, `"number":3`) {
		t.Fatalf("create --json: exit %d, out %q", code, out)
	}
	if got := sentBody(t, f); len(got) != 2 {
		t.Fatalf("create with no labels or assignees sent %v", got)
	}
	// A title that starts with a dash goes after "--".
	if code, _, _ := runIssueCLI("create", "demo", "--", "-dash title"); code != 0 {
		t.Fatalf("dash title: exit %d", code)
	}
}

func TestIssueEditSendsOnlyGivenFields(t *testing.T) {
	f, done := issueServer(t)
	defer done()

	if code, out, errOut := runIssueCLI("edit", "demo", "3", "--title", "New"); code != 0 || !strings.Contains(out, "updated issue #3") {
		t.Fatalf("edit: exit %d, out %q, err %q", code, out, errOut)
	}
	if got := f.last(t); !strings.HasSuffix(got, `PATCH /api/repos/demo/issues/3 {"title":"New"}`) {
		t.Fatalf("edit title sent %q", got)
	}
	runIssueCLI("edit", "demo", "3", "--state", "closed")
	if got := f.last(t); !strings.HasSuffix(got, `{"state":"closed"}`) {
		t.Fatalf("edit state sent %q", got)
	}
	runIssueCLI("edit", "demo", "3", "--label", "a", "--label", "b")
	if got := f.last(t); !strings.HasSuffix(got, `{"labels":["a","b"]}`) {
		t.Fatalf("edit labels sent %q", got)
	}
	runIssueCLI("edit", "demo", "3", "--clear-labels", "--clear-assignees")
	if got := f.last(t); !strings.HasSuffix(got, `{"assignees":[],"labels":[]}`) {
		t.Fatalf("clear sent %q", got)
	}
	if code, out, _ := runIssueCLI("edit", "demo", "3", "--body", "", "--json"); code != 0 || !strings.Contains(out, `"number":3`) {
		t.Fatalf("edit --json: exit %d, out %q", code, out)
	}
	if got := f.last(t); !strings.HasSuffix(got, `{"body":""}`) {
		t.Fatalf("empty body sent %q", got)
	}
}

func TestIssueCommentCommands(t *testing.T) {
	f, done := issueServer(t)
	defer done()

	code, out, _ := runIssueCLI("comment", "list", "demo", "3")
	if code != 0 || !strings.Contains(out, "comment 11 by ann") || !strings.Contains(out, "hello") {
		t.Fatalf("comment list: exit %d, out %q", code, out)
	}
	if code, out, _ := runIssueCLI("comment", "list", "demo", "3", "--json"); code != 0 || !strings.Contains(out, `"body":"hello"`) {
		t.Fatalf("comment list --json: exit %d, out %q", code, out)
	}
	if code, out, _ := runIssueCLI("comment", "add", "demo", "3", "hi there"); code != 0 || !strings.Contains(out, "added comment 11") {
		t.Fatalf("comment add: exit %d, out %q", code, out)
	}
	if got := sentBody(t, f); got["body"] != "hi there" {
		t.Fatalf("comment add sent %v", got)
	}
	if code, out, _ := runIssueCLI("comment", "add", "demo", "3", "--json", "--", "-x; $(id)"); code != 0 || !strings.Contains(out, `"id":11`) {
		t.Fatalf("comment add --json: exit %d, out %q", code, out)
	}
	if got := sentBody(t, f); got["body"] != "-x; $(id)" {
		t.Fatalf("comment body sent %v", got)
	}
	if code, out, _ := runIssueCLI("comment", "edit", "demo", "3", "11", "changed"); code != 0 || !strings.Contains(out, "updated comment 11") {
		t.Fatalf("comment edit: exit %d, out %q", code, out)
	}
	if got := f.last(t); !strings.HasPrefix(got, "PATCH /api/repos/demo/issues/3/comments/11 ") {
		t.Fatalf("comment edit request %q", got)
	}
	if code, out, _ := runIssueCLI("comment", "delete", "demo", "3", "11"); code != 0 || !strings.Contains(out, "deleted comment 11") {
		t.Fatalf("comment delete: exit %d, out %q", code, out)
	}
	if got := f.last(t); !strings.HasPrefix(got, "DELETE /api/repos/demo/issues/3/comments/11 ") {
		t.Fatalf("comment delete request %q", got)
	}
}

func TestIssueUsageErrorsExitTwo(t *testing.T) {
	_, done := issueServer(t)
	defer done()

	bad := [][]string{
		{},
		{"nope"},
		{"list"},
		{"list", "../bad"},
		{"list", "demo", "extra"},
		{"list", "demo", "--state", "merged"},
		{"list", "demo", "--limit", "0"},
		{"list", "demo", "--cursor", "0"},
		{"create", "demo"},
		{"create", "demo", "   "},
		{"show", "demo", "0"},
		{"show", "demo", "-1"},
		{"show", "demo", "abc"},
		{"show", "demo"},
		{"edit", "demo", "3"},
		{"edit", "demo", "3", "--state", "archived"},
		{"edit", "demo", "3", "--title", " "},
		{"edit", "demo", "3", "--label", "a", "--clear-labels"},
		{"edit", "demo", "3", "--assignee", "a", "--clear-assignees"},
		{"edit", "demo", "x", "--title", "t"},
		{"comment"},
		{"comment", "list", "demo"},
		{"comment", "add", "demo", "3"},
		{"comment", "edit", "demo", "3", "0", "body"},
		{"comment", "edit", "demo", "3", "x", "body"},
		{"comment", "delete", "demo", "3"},
		{"comment", "frobnicate", "demo", "3"},
	}
	for _, args := range bad {
		if code, _, errOut := runIssueCLI(args...); code != 2 || errOut == "" {
			t.Errorf("%v: exit %d, want 2 with a message (stderr %q)", args, code, errOut)
		}
	}
}

func TestIssueServerAndNetworkFailuresExitOne(t *testing.T) {
	f, done := issueServer(t)
	defer done()

	f.fail = http.StatusInternalServerError
	cmds := [][]string{
		{"list", "demo"},
		{"create", "demo", "t"},
		{"show", "demo", "3"},
		{"edit", "demo", "3", "--title", "t"},
		{"comment", "list", "demo", "3"},
		{"comment", "add", "demo", "3", "b"},
		{"comment", "edit", "demo", "3", "11", "b"},
		{"comment", "delete", "demo", "3", "11"},
	}
	for _, args := range cmds {
		code, _, errOut := runIssueCLI(args...)
		if code != 1 || !strings.Contains(errOut, "something broke") {
			t.Errorf("%v: exit %d, stderr %q, want 1 with the server's error", args, code, errOut)
		}
	}
	f.fail = 0

	t.Setenv("FORGE_TOKEN", "wrong")
	if code, _, errOut := runIssueCLI("show", "demo", "3"); code != 1 || !strings.Contains(errOut, "authentication required") {
		t.Fatalf("bad token: exit %d, stderr %q", code, errOut)
	}
	t.Setenv("FORGE_TOKEN", "secret-token")
	if code, _, errOut := runIssueCLI("show", "demo", "9"); code != 1 || !strings.Contains(errOut, "not found") {
		t.Fatalf("missing issue: exit %d, stderr %q", code, errOut)
	}
	t.Setenv("FORGE_URL", "http://127.0.0.1:1")
	if code, _, _ := runIssueCLI("list", "demo"); code != 1 {
		t.Fatalf("unreachable server: exit %d, want 1", code)
	}
}
