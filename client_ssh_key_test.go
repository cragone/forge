package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// sshKeyAPI is a fake server for the ssh-key CLI. It knows user alice, who
// has one key, and answers like the real API.
func sshKeyAPI(t *testing.T) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer secret-token" {
			w.WriteHeader(http.StatusUnauthorized)
			w.Write([]byte(`{"error":"invalid token"}`))
			return
		}
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/users/alice/ssh-keys":
			var in struct {
				PublicKey string `json:"public_key"`
			}
			json.NewDecoder(r.Body).Decode(&in)
			if !strings.HasPrefix(in.PublicKey, "ssh-ed25519 ") {
				w.WriteHeader(http.StatusBadRequest)
				w.Write([]byte(`{"error":"invalid SSH public key"}`))
				return
			}
			w.WriteHeader(http.StatusCreated)
			w.Write([]byte(`{"id":7,"fingerprint":"SHA256:abc","type":"ssh-ed25519","public_key":"ssh-ed25519 x"}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/users/alice/ssh-keys":
			w.Write([]byte(`[{"id":7,"fingerprint":"SHA256:abc","type":"ssh-ed25519","created_at":"2026-01-01T00:00:00Z"}]`))
		case r.Method == http.MethodDelete && r.URL.Path == "/api/users/alice/ssh-keys/7":
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodDelete:
			w.WriteHeader(http.StatusNotFound)
			w.Write([]byte(`{"error":"key not found"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
}

func TestSSHKeyCLI(t *testing.T) {
	isolate(t)
	srv := sshKeyAPI(t)
	defer srv.Close()
	t.Setenv("FORGE_URL", srv.URL)
	t.Setenv("FORGE_TOKEN", "secret-token")
	run := func(args ...string) (int, string, string) {
		var out, errOut strings.Builder
		code := runClient(append([]string{"ssh-key"}, args...), &out, &errOut)
		return code, out.String(), errOut.String()
	}

	keyFile := filepath.Join(t.TempDir(), "id.pub")
	if err := os.WriteFile(keyFile, []byte("ssh-ed25519 AAAA laptop\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, out, errOut := run("add", "alice", keyFile); code != 0 || !strings.Contains(out, "added key SHA256:abc for alice") {
		t.Fatalf("add: exit %d out %q err %q", code, out, errOut)
	}
	if code, out, _ := run("add", "alice", keyFile, "--json"); code != 0 || !strings.Contains(out, `"id":7`) {
		t.Fatalf("add --json: exit %d out %q", code, out)
	}
	if code, _, errOut := run("add", "alice", filepath.Join(t.TempDir(), "missing.pub")); code != 1 || errOut == "" {
		t.Fatalf("missing file: exit %d, want 1", code)
	}
	if code, _, errOut := run("add", "alice", keyFile+"x", "extra"); code != 2 || !strings.Contains(errOut, "usage") {
		t.Fatalf("extra argument: exit %d, want 2", code)
	}
	if code, out, _ := run("list", "alice", "--json"); code != 0 || !strings.HasPrefix(strings.TrimSpace(out), "[") {
		t.Fatalf("list --json: exit %d out %q", code, out)
	}
	if code, out, _ := run("list", "alice"); code != 0 || !strings.Contains(out, "SHA256:abc") {
		t.Fatalf("list: exit %d out %q", code, out)
	}
	if code, out, _ := run("remove", "alice", "7"); code != 0 || !strings.Contains(out, "removed key 7") {
		t.Fatalf("remove: exit %d out %q", code, out)
	}
	if code, _, errOut := run("remove", "alice", "8"); code != 1 || !strings.Contains(errOut, "key not found") {
		t.Fatalf("remove unknown: exit %d err %q", code, errOut)
	}
	if code, _, _ := run("remove", "alice", "seven"); code != 2 {
		t.Fatalf("non-numeric id: exit %d, want 2", code)
	}
	if code, _, _ := run("list", "../alice"); code != 2 {
		t.Fatalf("bad user name: exit %d, want 2", code)
	}
	if code, _, _ := run("frobnicate"); code != 2 {
		t.Fatalf("unknown subcommand: exit %d, want 2", code)
	}
	t.Setenv("FORGE_TOKEN", "")
	if code, _, _ := run("list", "alice"); code != 1 {
		t.Fatalf("no token: exit %d, want 1", code)
	}
}
