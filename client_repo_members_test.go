package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// seenRequest is what the fake server received.
type seenRequest struct {
	method, path, query, body, auth string
}

// membersAPI answers every request with status and reply, after checking the
// bearer token. It records the request in got.
func membersAPI(t *testing.T, status int, reply string, got *seenRequest) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		*got = seenRequest{r.Method, r.URL.EscapedPath(), r.URL.RawQuery, string(b), r.Header.Get("Authorization")}
		if r.Header.Get("Authorization") != "Bearer secret-token" {
			w.WriteHeader(http.StatusUnauthorized)
			w.Write([]byte(`{"error":"invalid token"}`))
			return
		}
		w.WriteHeader(status)
		if reply != "" {
			w.Write([]byte(reply))
		}
	}))
}

// useAPI points the CLI at srv with the test token.
func useAPI(t *testing.T, srv *httptest.Server) {
	t.Helper()
	isolate(t)
	t.Setenv("FORGE_URL", srv.URL)
	t.Setenv("FORGE_TOKEN", "secret-token")
}

func TestRepoMemberList(t *testing.T) {
	var got seenRequest
	srv := membersAPI(t, http.StatusOK, `["alice","bob"]`, &got)
	defer srv.Close()
	useAPI(t, srv)
	code, out, errOut := runRepoCLI("member", "list", "demo")
	if code != 0 || out != "alice\nbob\n" {
		t.Fatalf("exit %d, out %q, err %q", code, out, errOut)
	}
	if got.method != http.MethodGet || got.path != "/api/repos/demo/members" || got.auth != "Bearer secret-token" {
		t.Fatalf("request %+v", got)
	}
}

func TestRepoMemberListJSON(t *testing.T) {
	var got seenRequest
	srv := membersAPI(t, http.StatusOK, `["alice"]`, &got)
	defer srv.Close()
	useAPI(t, srv)
	code, out, errOut := runRepoCLI("member", "list", "--json", "demo")
	if code != 0 || strings.TrimSpace(out) != `["alice"]` {
		t.Fatalf("exit %d, out %q, err %q", code, out, errOut)
	}
}

func TestRepoMemberAddRemove(t *testing.T) {
	var got seenRequest
	srv := membersAPI(t, http.StatusNoContent, "", &got)
	defer srv.Close()
	useAPI(t, srv)

	code, out, errOut := runRepoCLI("member", "add", "demo", "alice")
	if code != 0 || out != "added alice to demo\n" {
		t.Fatalf("add: exit %d, out %q, err %q", code, out, errOut)
	}
	if got.method != http.MethodPost || got.path != "/api/repos/demo/members" || got.body != `{"user":"alice"}` {
		t.Fatalf("add request %+v", got)
	}

	code, out, errOut = runRepoCLI("member", "remove", "demo", "alice")
	if code != 0 || out != "removed alice from demo\n" {
		t.Fatalf("remove: exit %d, out %q, err %q", code, out, errOut)
	}
	if got.method != http.MethodDelete || got.path != "/api/repos/demo/members/alice" {
		t.Fatalf("remove request %+v", got)
	}
}

func TestRepoMemberJSONWithoutBody(t *testing.T) {
	var got seenRequest
	srv := membersAPI(t, http.StatusNoContent, "", &got)
	defer srv.Close()
	useAPI(t, srv)
	// The server answers 204 with no body, so --json has nothing to print.
	code, out, errOut := runRepoCLI("member", "add", "--json", "demo", "alice")
	if code != 0 || out != "" {
		t.Fatalf("exit %d, out %q, err %q", code, out, errOut)
	}
	if code, out, _ := runRepoCLI("member", "remove", "demo", "alice", "--json"); code != 0 || out != "" {
		t.Fatalf("remove: exit %d, out %q", code, out)
	}
}

func TestRepoMemberUsageErrors(t *testing.T) {
	isolate(t)
	cases := [][]string{
		{"member"},
		{"member", "frob", "demo"},
		{"member", "list"},
		{"member", "list", "../etc"},
		{"member", "list", "demo", "extra"},
		{"member", "add", "demo"},
		{"member", "add", "demo", "bad/user"},
		{"member", "add", "demo", "-leading"},
		{"member", "remove", "demo"},
		{"member", "remove", "demo", "alice", "extra"},
		{"member", "list", "demo", "--bogus"},
		{"audit"},
		{"audit", "bad name"},
		{"audit", "demo", "--limit", "0"},
		{"audit", "demo", "--limit", "x"},
		{"audit", "demo", "extra"},
	}
	for _, args := range cases {
		if code, _, errOut := runRepoCLI(args...); code != 2 {
			t.Fatalf("%v: exit %d, want 2 (stderr %q)", args, code, errOut)
		}
	}
}

func TestRepoMemberFailures(t *testing.T) {
	var got seenRequest
	srv := membersAPI(t, http.StatusForbidden, `{"error":"only the repo owner can manage members"}`, &got)
	defer srv.Close()
	useAPI(t, srv)
	code, _, errOut := runRepoCLI("member", "list", "demo")
	if code != 1 || !strings.Contains(errOut, "only the repo owner can manage members") {
		t.Fatalf("forbidden: exit %d, stderr %q", code, errOut)
	}

	t.Setenv("FORGE_TOKEN", "")
	if code, _, _ := runRepoCLI("member", "add", "demo", "alice"); code != 1 {
		t.Fatalf("no token: exit %d, want 1", code)
	}
	t.Setenv("FORGE_TOKEN", "secret-token")
	srv.Close()
	if code, _, _ := runRepoCLI("member", "remove", "demo", "alice"); code != 1 {
		t.Fatalf("server down: exit %d, want 1", code)
	}
}

func TestRepoMemberNotFound(t *testing.T) {
	var got seenRequest
	srv := membersAPI(t, http.StatusNotFound, `{"error":"member not found"}`, &got)
	defer srv.Close()
	useAPI(t, srv)
	code, _, errOut := runRepoCLI("member", "remove", "demo", "alice")
	if code != 1 || !strings.Contains(errOut, "member not found") {
		t.Fatalf("exit %d, stderr %q", code, errOut)
	}
}

func TestRepoAudit(t *testing.T) {
	var got seenRequest
	reply := `[{"ID":2,"At":"2026-12-26T10:00:00Z","Event":"repo.create","Actor":"alice","Repo":"demo","Status":201,"IP":"203.0.113.5"}]`
	srv := membersAPI(t, http.StatusOK, reply, &got)
	defer srv.Close()
	useAPI(t, srv)
	code, out, errOut := runRepoCLI("audit", "demo", "--limit", "5")
	want := "2026-12-26T10:00:00Z  repo.create  alice  201  203.0.113.5\n"
	if code != 0 || out != want {
		t.Fatalf("exit %d, out %q, err %q", code, out, errOut)
	}
	if got.method != http.MethodGet || got.path != "/api/repos/demo/audit" || got.query != "limit=5" {
		t.Fatalf("request %+v", got)
	}
}

func TestRepoAuditJSON(t *testing.T) {
	var got seenRequest
	reply := `[{"ID":2,"Event":"git.push"}]`
	srv := membersAPI(t, http.StatusOK, reply, &got)
	defer srv.Close()
	useAPI(t, srv)
	code, out, errOut := runRepoCLI("audit", "--json", "demo")
	if code != 0 || strings.TrimSpace(out) != reply {
		t.Fatalf("exit %d, out %q, err %q", code, out, errOut)
	}
	if got.path != "/api/repos/demo/audit" || got.query != "" {
		t.Fatalf("request %+v", got)
	}
}

func TestRepoAuditOwnerOnly(t *testing.T) {
	var got seenRequest
	srv := membersAPI(t, http.StatusForbidden, `{"error":"only the repo owner can manage members"}`, &got)
	defer srv.Close()
	useAPI(t, srv)
	code, out, errOut := runRepoCLI("audit", "demo")
	if code != 1 || out != "" || !strings.Contains(errOut, "owner") {
		t.Fatalf("exit %d, out %q, err %q", code, out, errOut)
	}
	if strings.Contains(out+errOut, "secret-token") {
		t.Fatal("token printed")
	}
}
