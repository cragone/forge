package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// repoAPI answers POST /api/repos: 201 for new names, 409 for "demo" if taken.
func repoAPI(t *testing.T, taken bool) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer secret-token" {
			w.WriteHeader(http.StatusUnauthorized)
			w.Write([]byte(`{"error":"invalid token"}`))
			return
		}
		if taken {
			w.WriteHeader(http.StatusConflict)
			w.Write([]byte(`{"error":"repo already exists"}`))
			return
		}
		w.WriteHeader(http.StatusCreated)
		w.Write([]byte(`{"name":"demo","description":"d","is_private":true}`))
	}))
}

func runRepoCLI(args ...string) (int, string, string) {
	var out, errOut bytes.Buffer
	code := runClient(append([]string{"repo"}, args...), &out, &errOut)
	return code, out.String(), errOut.String()
}

func TestRepoCreate(t *testing.T) {
	isolate(t)
	srv := repoAPI(t, false)
	defer srv.Close()
	t.Setenv("FORGE_URL", srv.URL)
	t.Setenv("FORGE_TOKEN", "secret-token")
	code, out, errOut := runRepoCLI("create", "demo", "--private", "--description", "d")
	if code != 0 || !strings.Contains(out, "created private repo demo") {
		t.Fatalf("exit %d, out %q, err %q", code, out, errOut)
	}
	if code, _, _ := runRepoCLI("create", "../bad"); code != 2 {
		t.Fatalf("bad name: exit %d, want 2", code)
	}
	if code, _, _ := runRepoCLI("create"); code != 2 {
		t.Fatalf("no name: exit %d, want 2", code)
	}
}

func TestRepoCreateJSONAndFailures(t *testing.T) {
	isolate(t)
	srv := repoAPI(t, true)
	defer srv.Close()
	t.Setenv("FORGE_URL", srv.URL)
	t.Setenv("FORGE_TOKEN", "secret-token")
	if code, _, errOut := runRepoCLI("create", "demo"); code != 1 || !strings.Contains(errOut, "repo already exists") {
		t.Fatalf("taken name: exit %d, stderr %q", code, errOut)
	}
	t.Setenv("FORGE_TOKEN", "")
	if code, _, _ := runRepoCLI("create", "other"); code != 1 {
		t.Fatalf("no token: exit %d, want 1", code)
	}
}

func TestRepoCreateRemote(t *testing.T) {
	isolate(t)
	srv := repoAPI(t, false)
	defer srv.Close()
	t.Setenv("FORGE_URL", srv.URL)
	t.Setenv("FORGE_TOKEN", "secret-token")
	dir := t.TempDir()
	if out, err := exec.Command("git", "-C", dir, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("git init: %v %s", err, out)
	}
	t.Chdir(dir)

	if code, _, errOut := runRepoCLI("create", "demo", "--remote", "forge"); code != 0 {
		t.Fatalf("exit %d, stderr %q", code, errOut)
	}
	url, err := exec.Command("git", "-C", dir, "remote", "get-url", "forge").Output()
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(url)) != srv.URL+"/git/demo.git" {
		t.Fatalf("remote URL %q", url)
	}
	cfgFile, err := os.ReadFile(filepath.Join(dir, ".git", "config"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(cfgFile), "secret-token") {
		t.Fatal("token was written to .git/config")
	}
	if !strings.Contains(string(cfgFile), "$FORGE_TOKEN") {
		t.Fatalf("credential helper does not read FORGE_TOKEN: %s", cfgFile)
	}
	// A second run must not replace the existing remote.
	if code, _, errOut := runRepoCLI("create", "demo2", "--remote", "forge"); code != 1 || !strings.Contains(errOut, "already exists") {
		t.Fatalf("existing remote: exit %d, stderr %q", code, errOut)
	}
}

func TestRepoCreateRemoteOutsideGit(t *testing.T) {
	isolate(t)
	srv := repoAPI(t, false)
	defer srv.Close()
	t.Setenv("FORGE_URL", srv.URL)
	t.Setenv("FORGE_TOKEN", "secret-token")
	t.Chdir(t.TempDir())
	code, _, errOut := runRepoCLI("create", "demo", "--remote", "forge")
	if code != 1 || !strings.Contains(errOut, "not a git repository") {
		t.Fatalf("outside git: exit %d, stderr %q", code, errOut)
	}
}
