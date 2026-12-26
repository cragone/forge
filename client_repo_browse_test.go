package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// browseAPI answers the browse endpoints for repo "demo". It checks the token
// and the query values the client must send. Any other path is a 404.
func browseAPI(t *testing.T) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer secret-token" {
			w.WriteHeader(http.StatusUnauthorized)
			w.Write([]byte(`{"error":"invalid token"}`))
			return
		}
		q := r.URL.Query()
		send := func(code int, ctype, body string) {
			w.Header().Set("Content-Type", ctype)
			w.WriteHeader(code)
			w.Write([]byte(body))
		}
		switch r.URL.Path {
		case "/api/repos/demo/tree":
			if q.Get("ref") != "v1.0" || q.Get("path") != "src dir/a&b" {
				t.Errorf("tree query %v", q)
			}
			send(http.StatusOK, "application/json", `[{"type":"tree","name":"inner"},{"type":"blob","name":"main.go"}]`)
		case "/api/repos/demo/blob":
			if q.Get("path") != "main.go" {
				t.Errorf("blob query %v", q)
			}
			send(http.StatusOK, "text/plain; charset=utf-8", "package main\n")
		case "/api/repos/demo/raw":
			if q.Get("path") == "missing.txt" {
				send(http.StatusNotFound, "application/json", `{"error":"file not found"}`)
				return
			}
			send(http.StatusOK, "text/plain; charset=utf-8", "\x00\xff\xfe\r\n\x80end")
		case "/api/repos/demo/commits":
			if q.Get("ref") != "main" {
				t.Errorf("commits query %v", q)
			}
			send(http.StatusOK, "application/json", `[{"hash":"abc123","author":"ann","time":1,"subject":"first"}]`)
		case "/api/repos/demo/commits/abc123":
			send(http.StatusOK, "application/json", `{"hash":"abc123","subject":"first","diff":"diff --git a/x b/x\n+hi\n"}`)
		case "/api/repos/demo/commits/deadbeef":
			send(http.StatusNotFound, "application/json", `{"error":"commit not found"}`)
		case "/api/repos/demo/branches":
			send(http.StatusOK, "application/json", `[{"name":"main","commit":"abc123","time":1}]`)
		case "/api/repos/demo/tags":
			send(http.StatusOK, "application/json", `[{"name":"v1.0","commit":"abc123","time":1}]`)
		case "/api/repos/demo/readme":
			send(http.StatusOK, "application/json", `{"name":"README.md","html":"<h1>demo</h1>\n"}`)
		case "/api/repos/bare/readme":
			send(http.StatusNotFound, "application/json", `{"error":"no README"}`)
		case "/api/repos/gone/blob":
			send(http.StatusNotFound, "application/json", `{"error":"repo not found"}`)
		default:
			send(http.StatusNotFound, "application/json", `{"error":"not found"}`)
		}
	}))
}

// browseEnv points the client at srv with a token.
func browseEnv(t *testing.T, url string) {
	t.Helper()
	isolate(t)
	t.Setenv("FORGE_URL", url)
	t.Setenv("FORGE_TOKEN", "secret-token")
}

func TestRepoBrowseTree(t *testing.T) {
	srv := browseAPI(t)
	defer srv.Close()
	browseEnv(t, srv.URL)
	code, out, errOut := runRepoCLI("tree", "demo", "src dir/a&b", "--ref", "v1.0")
	if code != 0 || out != "inner/\nmain.go\n" {
		t.Fatalf("exit %d, out %q, err %q", code, out, errOut)
	}
	code, out, _ = runRepoCLI("tree", "demo", "src dir/a&b", "--ref", "v1.0", "--json")
	if code != 0 || !json.Valid([]byte(out)) || !strings.Contains(out, `"main.go"`) {
		t.Fatalf("--json: exit %d, out %q", code, out)
	}
}

func TestRepoBrowseBlobAndRaw(t *testing.T) {
	srv := browseAPI(t)
	defer srv.Close()
	browseEnv(t, srv.URL)
	if code, out, errOut := runRepoCLI("blob", "demo", "main.go"); code != 0 || out != "package main\n" {
		t.Fatalf("blob: exit %d, out %q, err %q", code, out, errOut)
	}
	code, out, _ := runRepoCLI("blob", "demo", "main.go", "--json")
	var env struct {
		Ref     string `json:"ref"`
		Path    string `json:"path"`
		Content string `json:"content"`
	}
	if code != 0 || json.Unmarshal([]byte(out), &env) != nil {
		t.Fatalf("blob --json: exit %d, out %q", code, out)
	}
	if env.Ref != "HEAD" || env.Path != "main.go" || env.Content != "package main\n" {
		t.Fatalf("blob --json envelope %+v", env)
	}
	// Raw bytes must pass through unchanged, including NUL, invalid UTF-8 and CRLF.
	var out2, errOut2 bytes.Buffer
	if code := runClient([]string{"repo", "raw", "demo", "bin.dat"}, &out2, &errOut2); code != 0 {
		t.Fatalf("raw: exit %d, err %q", code, errOut2.String())
	}
	if want := "\x00\xff\xfe\r\n\x80end"; out2.String() != want {
		t.Fatalf("raw bytes %q, want %q", out2.String(), want)
	}
}

func TestRepoBrowseHistoryAndRefs(t *testing.T) {
	srv := browseAPI(t)
	defer srv.Close()
	browseEnv(t, srv.URL)
	if code, out, _ := runRepoCLI("commits", "demo", "--ref", "main"); code != 0 || out != "abc123  ann  first\n" {
		t.Fatalf("commits: exit %d, out %q", code, out)
	}
	if code, out, _ := runRepoCLI("commit", "demo", "abc123"); code != 0 || out != "diff --git a/x b/x\n+hi\n" {
		t.Fatalf("commit: exit %d, out %q", code, out)
	}
	if code, out, _ := runRepoCLI("commit", "demo", "abc123", "--json"); code != 0 || !strings.Contains(out, `"diff"`) {
		t.Fatalf("commit --json: exit %d, out %q", code, out)
	}
	if code, out, _ := runRepoCLI("branches", "demo"); code != 0 || out != "main  abc123\n" {
		t.Fatalf("branches: exit %d, out %q", code, out)
	}
	if code, out, _ := runRepoCLI("tags", "demo", "--json"); code != 0 || !strings.Contains(out, "v1.0") {
		t.Fatalf("tags --json: exit %d, out %q", code, out)
	}
}

func TestRepoBrowseReadme(t *testing.T) {
	srv := browseAPI(t)
	defer srv.Close()
	browseEnv(t, srv.URL)
	if code, out, _ := runRepoCLI("readme", "demo"); code != 0 || out != "<h1>demo</h1>\n" {
		t.Fatalf("readme: exit %d, out %q", code, out)
	}
	if code, out, _ := runRepoCLI("readme", "demo", "--json"); code != 0 || !strings.Contains(out, `"html"`) {
		t.Fatalf("readme --json: exit %d, out %q", code, out)
	}
}

func TestRepoBrowseUsageErrors(t *testing.T) {
	srv := browseAPI(t)
	defer srv.Close()
	browseEnv(t, srv.URL)
	bad := [][]string{
		{"tree"},
		{"tree", "../evil"},
		{"tree", "demo", "/etc/passwd"},
		{"tree", "demo", "a/../b"},
		{"tree", "demo", "a:b"},
		{"tree", "demo", "--ref", "-bad"},
		{"tree", "demo", "--ref", "a b"},
		{"tree", "demo", "a", "b"},
		{"tree", "demo", "--nope"},
		{"blob", "demo"},
		{"blob", "demo", ""},
		{"raw", "demo"},
		{"raw", "demo", "/abs"},
		{"commits"},
		{"commits", "demo", "--ref", "bad ref"},
		{"commit", "demo"},
		{"commit", "demo", "HEAD"},
		{"commit", "demo", "--abc"},
		{"commit", "demo", "xyz1"},
		{"branches"},
		{"branches", "demo", "extra"},
		{"tags", "bad/name"},
		{"readme"},
		{"readme", "demo", "--ref", "../x"},
	}
	for _, args := range bad {
		if code, _, errOut := runRepoCLI(args...); code != 2 {
			t.Errorf("%v: exit %d, want 2 (stderr %q)", args, code, errOut)
		}
	}
}

func TestRepoBrowseServerFailures(t *testing.T) {
	srv := browseAPI(t)
	defer srv.Close()
	browseEnv(t, srv.URL)
	if code, _, errOut := runRepoCLI("commit", "demo", "deadbeef"); code != 1 || !strings.Contains(errOut, "commit not found") {
		t.Fatalf("missing commit: exit %d, stderr %q", code, errOut)
	}
	if code, _, errOut := runRepoCLI("blob", "gone", "main.go"); code != 1 || !strings.Contains(errOut, "repo not found") {
		t.Fatalf("missing repo: exit %d, stderr %q", code, errOut)
	}
	if code, _, errOut := runRepoCLI("readme", "bare"); code != 1 || !strings.Contains(errOut, "no README") {
		t.Fatalf("no README: exit %d, stderr %q", code, errOut)
	}
	if code, _, errOut := runRepoCLI("raw", "demo", "missing.txt"); code != 1 || !strings.Contains(errOut, "file not found") {
		t.Fatalf("raw 404: exit %d, stderr %q", code, errOut)
	}
	t.Setenv("FORGE_TOKEN", "wrong")
	if code, _, errOut := runRepoCLI("tags", "demo"); code != 1 || !strings.Contains(errOut, "invalid token") {
		t.Fatalf("bad token: exit %d, stderr %q", code, errOut)
	}
	t.Setenv("FORGE_TOKEN", "secret-token")
	t.Setenv("FORGE_URL", "http://127.0.0.1:1")
	if code, _, errOut := runRepoCLI("branches", "demo"); code != 1 || !strings.Contains(errOut, "request failed") {
		t.Fatalf("network failure: exit %d, stderr %q", code, errOut)
	}
}
