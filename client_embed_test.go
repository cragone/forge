package main

import (
	"bytes"
	"net/http"
	"strings"
	"testing"
)

// runEmbedCLI runs `forge embed ...` and returns the exit code and output.
func runEmbedCLI(args ...string) (int, string, string) {
	var out, errOut bytes.Buffer
	code := runClient(append([]string{"embed"}, args...), &out, &errOut)
	return code, out.String(), errOut.String()
}

func TestEmbedList(t *testing.T) {
	var got seenRequest
	srv := membersAPI(t, http.StatusOK, `[{"id":7,"title":"CI","url":"https://runner.example.com/runs"}]`, &got)
	defer srv.Close()
	useAPI(t, srv)
	code, out, errOut := runEmbedCLI("list", "demo")
	if code != 0 || out != "7\tCI\thttps://runner.example.com/runs\n" {
		t.Fatalf("exit %d, out %q, err %q", code, out, errOut)
	}
	if got.method != http.MethodGet || got.path != "/api/repos/demo/embeds" || got.auth != "Bearer secret-token" {
		t.Fatalf("request %+v", got)
	}
}

func TestEmbedListJSON(t *testing.T) {
	var got seenRequest
	srv := membersAPI(t, http.StatusOK, `[]`, &got)
	defer srv.Close()
	useAPI(t, srv)
	code, out, _ := runEmbedCLI("list", "--json", "demo")
	if code != 0 || strings.TrimSpace(out) != `[]` {
		t.Fatalf("exit %d, out %q", code, out)
	}
}

func TestEmbedAdd(t *testing.T) {
	var got seenRequest
	srv := membersAPI(t, http.StatusCreated, `{"id":7,"title":"CI","url":"https://runner.example.com/runs"}`, &got)
	defer srv.Close()
	useAPI(t, srv)
	code, out, errOut := runEmbedCLI("add", "demo", "--title", "CI", "--url", "https://runner.example.com/runs")
	if code != 0 || out != "added embed 7 to demo\n" {
		t.Fatalf("exit %d, out %q, err %q", code, out, errOut)
	}
	if got.method != http.MethodPost || got.path != "/api/repos/demo/embeds" ||
		got.body != `{"title":"CI","url":"https://runner.example.com/runs"}` {
		t.Fatalf("request %+v", got)
	}
}

func TestEmbedAddJSONAndRefused(t *testing.T) {
	var got seenRequest
	srv := membersAPI(t, http.StatusCreated, `{"id":8}`, &got)
	defer srv.Close()
	useAPI(t, srv)
	if code, out, _ := runEmbedCLI("add", "--json", "demo", "--title", "CI", "--url", "https://runner.example.com/"); code != 0 || strings.TrimSpace(out) != `{"id":8}` {
		t.Fatalf("json add: exit %d, out %q", code, out)
	}

	refused := membersAPI(t, http.StatusBadRequest, `{"error":"origin https://evil.example.com is not on the server's FORGE_EMBED_ORIGINS allow-list"}`, &got)
	defer refused.Close()
	useAPI(t, refused)
	code, _, errOut := runEmbedCLI("add", "demo", "--title", "x", "--url", "https://evil.example.com/")
	if code != 1 || !strings.Contains(errOut, "allow-list") {
		t.Fatalf("refused add: exit %d, err %q; want 1 with the server's message", code, errOut)
	}
}

func TestEmbedRemove(t *testing.T) {
	var got seenRequest
	srv := membersAPI(t, http.StatusNoContent, "", &got)
	defer srv.Close()
	useAPI(t, srv)
	code, out, errOut := runEmbedCLI("remove", "demo", "7")
	if code != 0 || out != "removed embed 7 from demo\n" {
		t.Fatalf("exit %d, out %q, err %q", code, out, errOut)
	}
	if got.method != http.MethodDelete || got.path != "/api/repos/demo/embeds/7" {
		t.Fatalf("request %+v", got)
	}
	if code, out, _ := runEmbedCLI("remove", "--json", "demo", "7"); code != 0 || strings.TrimSpace(out) != `{"removed":7}` {
		t.Fatalf("json remove: exit %d, out %q", code, out)
	}
}

// TestEmbedExitCodes covers the usage, failure and success exit codes. Usage
// problems exit 2 before any request is sent.
func TestEmbedExitCodes(t *testing.T) {
	var got seenRequest
	srv := membersAPI(t, http.StatusOK, `[]`, &got)
	defer srv.Close()
	useAPI(t, srv)

	usage := [][]string{
		{},
		{"nope"},
		{"list"},
		{"add", "demo", "--url", "https://runner.example.com/"},
		{"add", "demo", "--title", "CI"},
		{"remove", "demo", "abc"},
		{"remove", "demo", "0"},
		{"remove", "demo"},
	}
	for _, args := range usage {
		got = seenRequest{}
		if code, _, _ := runEmbedCLI(args...); code != 2 {
			t.Errorf("forge embed %v: exit %d, want 2", args, code)
		}
		if got.method != "" {
			t.Errorf("forge embed %v sent a request before the usage check", args)
		}
	}

	// A bad token is a server failure: exit 1.
	t.Setenv("FORGE_TOKEN", "wrong")
	if code, _, _ := runEmbedCLI("list", "demo"); code != 1 {
		t.Errorf("bad token: exit %d, want 1", code)
	}
	// No server configured is also a failure, not a usage error.
	isolate(t)
	if code, _, _ := runEmbedCLI("list", "demo"); code != 1 {
		t.Errorf("no server URL: exit %d, want 1", code)
	}
}
