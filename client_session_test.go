package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestWhoamiUsesBearerToken(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/session" || r.Header.Get("Authorization") != "Bearer tok" {
			w.WriteHeader(http.StatusUnauthorized)
			w.Write([]byte(`{"error":"not signed in"}`))
			return
		}
		w.Write([]byte(`{"user":"alice","is_admin":true}`))
	}))
	defer srv.Close()
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("FORGE_URL", srv.URL)
	t.Setenv("FORGE_TOKEN", "tok")

	var out, errOut bytes.Buffer
	if code := runClient([]string{"whoami", "--json"}, &out, &errOut); code != 0 {
		t.Fatalf("whoami exit %d: %s", code, errOut.String())
	}
	if !strings.Contains(out.String(), `"user":"alice"`) {
		t.Fatalf("whoami output %q", out.String())
	}
	out.Reset()
	if code := runClient([]string{"whoami"}, &out, &errOut); code != 0 || strings.TrimSpace(out.String()) != "alice (admin)" {
		t.Fatalf("plain whoami: %d %q", code, out.String())
	}

	t.Setenv("FORGE_TOKEN", "bad")
	out.Reset()
	errOut.Reset()
	if code := runClient([]string{"whoami"}, &out, &errOut); code != 1 {
		t.Fatalf("whoami with a bad token exit %d, want 1", code)
	}
}
