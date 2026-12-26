package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
)

// seenReq records what the fake server received.
type seenReq struct {
	mu     sync.Mutex
	calls  int
	method string
	path   string
	body   map[string]any
}

func (s *seenReq) snapshot() (int, string, string, map[string]any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls, s.method, s.path, s.body
}

// manageAPI answers every request with status and resp, after checking the
// bearer token the same way the real API does.
func manageAPI(t *testing.T, status int, resp string) (*httptest.Server, *seenReq) {
	t.Helper()
	seen := &seenReq{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen.mu.Lock()
		seen.calls++
		seen.method = r.Method
		seen.path = r.URL.Path
		seen.body = nil
		seen.mu.Unlock()
		if r.Header.Get("Authorization") != "Bearer secret-token" {
			w.WriteHeader(http.StatusUnauthorized)
			w.Write([]byte(`{"error":"invalid token"}`))
			return
		}
		if b, _ := io.ReadAll(r.Body); len(b) > 0 {
			var body map[string]any
			if err := json.Unmarshal(b, &body); err != nil {
				t.Errorf("request body is not JSON: %v", err)
			}
			seen.mu.Lock()
			seen.body = body
			seen.mu.Unlock()
		}
		w.WriteHeader(status)
		w.Write([]byte(resp))
	}))
	t.Cleanup(srv.Close)
	return srv, seen
}

func TestRepoList(t *testing.T) {
	const two = `[{"Name":"demo","Description":"d","Private":true},{"Name":"other","Description":"","Private":false}]`
	cases := []struct {
		name     string
		args     []string
		status   int
		resp     string
		wantCode int
		wantOut  string // exact stdout
		wantErr  string // substring of stderr
		wantHit  bool   // whether the server should be called
	}{
		{"human", nil, 200, two, 0, "demo\tprivate\td\nother\tpublic\t\n", "", true},
		{"json", []string{"--json"}, 200, two, 0, two + "\n", "", true},
		{"empty", nil, 200, `[]`, 0, "", "", true},
		{"extra argument", []string{"demo"}, 200, two, 2, "", "takes no arguments", false},
		{"unknown flag", []string{"--bogus"}, 200, two, 2, "", "", false},
		{"server error", nil, 500, `{"error":"database down"}`, 1, "", "database down", true},
		{"bad answer", nil, 200, `nope`, 1, "", "unexpected server answer", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			isolate(t)
			srv, seen := manageAPI(t, tc.status, tc.resp)
			t.Setenv("FORGE_URL", srv.URL)
			t.Setenv("FORGE_TOKEN", "secret-token")
			code, out, errOut := runRepoCLI(append([]string{"list"}, tc.args...)...)
			if code != tc.wantCode {
				t.Fatalf("exit %d, want %d (stdout %q, stderr %q)", code, tc.wantCode, out, errOut)
			}
			if tc.wantOut != "" && out != tc.wantOut {
				t.Errorf("stdout %q, want %q", out, tc.wantOut)
			}
			if tc.wantErr != "" && !strings.Contains(errOut, tc.wantErr) {
				t.Errorf("stderr %q, want it to contain %q", errOut, tc.wantErr)
			}
			calls, method, path, _ := seen.snapshot()
			if tc.wantHit != (calls == 1) {
				t.Fatalf("server calls %d, want hit=%v", calls, tc.wantHit)
			}
			if tc.wantHit && (method != http.MethodGet || path != "/api/repos") {
				t.Errorf("request %s %s, want GET /api/repos", method, path)
			}
		})
	}
}

func TestRepoUpdate(t *testing.T) {
	cases := []struct {
		name     string
		args     []string
		status   int
		resp     string
		wantCode int
		wantOut  string // substring of stdout
		wantErr  string // substring of stderr
		wantBody map[string]any
		wantPath string
		wantHit  bool
	}{
		{"description", []string{"demo", "--description", "a demo"}, 200, `{"Name":"demo"}`, 0, "updated repo demo", "", map[string]any{"description": "a demo"}, "/api/repos/demo", true},
		{"clear description", []string{"demo", "--description", ""}, 200, `{"Name":"demo"}`, 0, "updated repo demo", "", map[string]any{"description": ""}, "/api/repos/demo", true},
		{"rename", []string{"demo", "--name", "renamed"}, 200, `{"Name":"renamed"}`, 0, "updated repo renamed", "", map[string]any{"name": "renamed"}, "/api/repos/demo", true},
		{"make private", []string{"demo", "--private"}, 200, `{"Private":true}`, 0, "updated repo demo", "", map[string]any{"private": true}, "/api/repos/demo", true},
		{"make public", []string{"demo", "--public"}, 200, `{"Private":false}`, 0, "updated repo demo", "", map[string]any{"private": false}, "/api/repos/demo", true},
		{"several fields at once", []string{"demo", "--name", "renamed", "--description", "d", "--private"}, 200, `{}`, 0, "updated repo renamed", "", map[string]any{"name": "renamed", "description": "d", "private": true}, "/api/repos/demo", true},
		{"json", []string{"demo", "--private", "--json"}, 200, `{"Name":"demo","Private":true}`, 0, `{"Name":"demo","Private":true}` + "\n", "", map[string]any{"private": true}, "/api/repos/demo", true},
		{"no fields", []string{"demo"}, 200, `{}`, 2, "", "at least one of", nil, "", false},
		{"no flags after name", []string{"demo", "--json"}, 200, `{}`, 2, "", "at least one of", nil, "", false},
		{"private and public", []string{"demo", "--private", "--public"}, 200, `{}`, 2, "", "cannot be used together", nil, "", false},
		{"bad repo name", []string{"../demo", "--description", "d"}, 200, `{}`, 2, "", "invalid repo name", nil, "", false},
		{"bad new name", []string{"demo", "--name", "../x"}, 200, `{}`, 2, "", "invalid new repo name", nil, "", false},
		{"missing repo name", []string{"--description", "d"}, 200, `{}`, 2, "", "takes 1 arguments", nil, "", false},
		{"unknown flag", []string{"demo", "--bogus"}, 200, `{}`, 2, "", "", nil, "", false},
		{"name taken", []string{"demo", "--name", "other"}, 409, `{"error":"repo already exists"}`, 1, "", "repo already exists", map[string]any{"name": "other"}, "/api/repos/demo", true},
		{"not found", []string{"nope", "--public"}, 404, `{"error":"repo not found"}`, 1, "", "repo not found", map[string]any{"private": false}, "/api/repos/nope", true},
		{"server error", []string{"demo", "--public"}, 500, `boom`, 1, "", "server answered 500", map[string]any{"private": false}, "/api/repos/demo", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			isolate(t)
			srv, seen := manageAPI(t, tc.status, tc.resp)
			t.Setenv("FORGE_URL", srv.URL)
			t.Setenv("FORGE_TOKEN", "secret-token")
			code, out, errOut := runRepoCLI(append([]string{"update"}, tc.args...)...)
			if code != tc.wantCode {
				t.Fatalf("exit %d, want %d (stdout %q, stderr %q)", code, tc.wantCode, out, errOut)
			}
			if !strings.Contains(out, tc.wantOut) {
				t.Errorf("stdout %q, want it to contain %q", out, tc.wantOut)
			}
			if !strings.Contains(errOut, tc.wantErr) {
				t.Errorf("stderr %q, want it to contain %q", errOut, tc.wantErr)
			}
			calls, method, path, body := seen.snapshot()
			if tc.wantHit != (calls == 1) {
				t.Fatalf("server calls %d, want hit=%v", calls, tc.wantHit)
			}
			if !tc.wantHit {
				return
			}
			if method != http.MethodPatch || path != tc.wantPath {
				t.Errorf("request %s %s, want PATCH %s", method, path, tc.wantPath)
			}
			if !reflect.DeepEqual(body, tc.wantBody) {
				t.Errorf("body %v, want %v", body, tc.wantBody)
			}
		})
	}
}

func TestRepoDelete(t *testing.T) {
	cases := []struct {
		name     string
		args     []string
		status   int
		resp     string
		wantCode int
		wantOut  string // exact stdout
		wantErr  string // substring of stderr
		wantHit  bool
	}{
		{"delete", []string{"demo"}, 204, "", 0, "deleted repo demo\n", "", true},
		{"json", []string{"demo", "--json"}, 204, "", 0, `{"deleted":"demo"}` + "\n", "", true},
		{"missing name", nil, 204, "", 2, "", "takes 1 arguments", false},
		{"bad name", []string{"../demo"}, 204, "", 2, "", "invalid repo name", false},
		{"unknown flag", []string{"demo", "--yes"}, 204, "", 2, "", "", false},
		{"not found", []string{"nope"}, 404, `{"error":"repo not found"}`, 1, "", "repo not found", true},
		{"forbidden", []string{"demo"}, 403, `{"error":"only the repo owner can manage members"}`, 1, "", "server answered 403", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			isolate(t)
			srv, seen := manageAPI(t, tc.status, tc.resp)
			t.Setenv("FORGE_URL", srv.URL)
			t.Setenv("FORGE_TOKEN", "secret-token")
			code, out, errOut := runRepoCLI(append([]string{"delete"}, tc.args...)...)
			if code != tc.wantCode {
				t.Fatalf("exit %d, want %d (stdout %q, stderr %q)", code, tc.wantCode, out, errOut)
			}
			if tc.wantOut != "" && out != tc.wantOut {
				t.Errorf("stdout %q, want %q", out, tc.wantOut)
			}
			if !strings.Contains(errOut, tc.wantErr) {
				t.Errorf("stderr %q, want it to contain %q", errOut, tc.wantErr)
			}
			calls, method, path, _ := seen.snapshot()
			if tc.wantHit != (calls == 1) {
				t.Fatalf("server calls %d, want hit=%v", calls, tc.wantHit)
			}
			if tc.wantHit && (method != http.MethodDelete || path != "/api/repos/"+tc.args[0]) {
				t.Errorf("request %s %s, want DELETE /api/repos/%s", method, path, tc.args[0])
			}
		})
	}
}

func TestRepoManageNoToken(t *testing.T) {
	isolate(t)
	srv, _ := manageAPI(t, 200, `[]`)
	t.Setenv("FORGE_URL", srv.URL)
	t.Setenv("FORGE_TOKEN", "")
	for _, args := range [][]string{{"list"}, {"update", "demo", "--public"}, {"delete", "demo"}} {
		if code, _, errOut := runRepoCLI(args...); code != 1 || !strings.Contains(errOut, "server answered 401") {
			t.Fatalf("%v without token: exit %d, stderr %q", args, code, errOut)
		}
	}
}

func TestRepoManageNoServerURL(t *testing.T) {
	isolate(t)
	if code, _, _ := runRepoCLI("list"); code != 1 {
		t.Fatalf("no server URL: exit %d, want 1", code)
	}
}
