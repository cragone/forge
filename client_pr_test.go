package main

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestPRCommands checks the forge pr CLI against a fake API: text and JSON
// output, the request each command sends, and exit codes.
func TestPRCommands(t *testing.T) {
	var gotPath, gotBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		gotPath, gotBody = r.Method+" "+r.URL.RequestURI(), string(b)
		if r.Header.Get("Authorization") != "Bearer tok" {
			w.WriteHeader(http.StatusUnauthorized)
			w.Write([]byte(`{"error":"authentication required"}`))
			return
		}
		switch {
		case strings.HasSuffix(r.URL.Path, "/merge") && strings.Contains(gotBody, "conflict"):
			w.WriteHeader(http.StatusConflict)
			w.Write([]byte(`{"error":"merge conflicts: resolve them on the head branch first"}`))
		case strings.HasSuffix(r.URL.Path, "/merge"):
			w.Write([]byte(`{"number":4,"title":"Add b","state":"merged","head":"feature","base":"main","author":"alice"}`))
		case strings.HasSuffix(r.URL.Path, "/diff"):
			w.Write([]byte(`{"diff":"+b\n","base_sha":"a","head_sha":"b"}`))
		case strings.HasSuffix(r.URL.Path, "/pulls"):
			w.Write([]byte(`{"pulls":[{"number":4,"title":"Add b","state":"open","head":"feature","base":"main","author":"alice"}],"next":null}`))
		default:
			w.Write([]byte(`{"number":4,"title":"Add b","state":"open","head":"feature","base":"main","author":"alice"}`))
		}
	}))
	defer srv.Close()
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("FORGE_URL", srv.URL)
	t.Setenv("FORGE_TOKEN", "tok")

	run := func(args ...string) (int, string, string) {
		var out, errOut bytes.Buffer
		code := runClient(append([]string{"pr"}, args...), &out, &errOut)
		return code, out.String(), errOut.String()
	}

	if code, out, _ := run("list", "demo", "--json"); code != 0 || !strings.Contains(out, `"pulls"`) || gotPath != "GET /api/repos/demo/pulls?state=open" {
		t.Fatalf("list --json: code %d out %q path %q", code, out, gotPath)
	}
	if code, out, _ := run("list", "demo"); code != 0 || out != "#4 Add b [open] feature -> main (by alice)\n" {
		t.Fatalf("list text: %d %q", code, out)
	}
	if code, out, _ := run("view", "demo", "4"); code != 0 || !strings.Contains(out, "#4 Add b") {
		t.Fatalf("view: %d %q", code, out)
	}
	if code, out, _ := run("diff", "demo", "4"); code != 0 || out != "+b\n" {
		t.Fatalf("diff text prints the patch: %d %q", code, out)
	}
	if code, _, _ := run("create", "demo", "--head", "feature", "--base", "main", "--title", "Add b"); code != 0 || gotPath != "POST /api/repos/demo/pulls" || !strings.Contains(gotBody, `"head":"feature"`) {
		t.Fatalf("create: %d path %q body %q", code, gotPath, gotBody)
	}
	if code, out, _ := run("merge", "demo", "4", "--strategy", "squash", "--json"); code != 0 || !strings.Contains(out, `"merged"`) || !strings.Contains(gotBody, `"strategy":"squash"`) {
		t.Fatalf("merge: %d %q body %q", code, out, gotBody)
	}
	if code, _, errOut := run("comment", "demo", "4", "--body", "conflict here"); code != 0 {
		t.Fatalf("comment should succeed against this fake: %d %s", code, errOut)
	}
	if code, _, errOut := run("merge", "demo", "4", "--strategy", "conflict"); code != 1 || !strings.Contains(errOut, "conflicts") {
		t.Fatalf("server refusal exit %d, stderr %q; want 1 with the message", code, errOut)
	}
	if code, _, _ := run("merge", "demo", "0"); code != 2 {
		t.Fatalf("bad number exit %d, want 2", code)
	}
	if code, _, _ := run("comment", "demo", "4"); code != 2 {
		t.Fatalf("comment without body exit %d, want 2", code)
	}
	if code, _, _ := run("nonsense"); code != 2 {
		t.Fatalf("unknown command exit %d, want 2", code)
	}
	t.Setenv("FORGE_TOKEN", "")
	if code, _, _ := run("view", "demo", "4"); code != 1 {
		t.Fatalf("no token exit %d, want 1", code)
	}
}
