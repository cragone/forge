package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestParseConfig(t *testing.T) {
	vals, err := parseConfig(strings.NewReader("# comment\n[core]\nurl = \"https://forge.example\"\ntoken = \"abc\"\n"))
	if err != nil {
		t.Fatal(err)
	}
	if vals["url"] != "https://forge.example" || vals["token"] != "abc" {
		t.Fatalf("parsed %v", vals)
	}
	if _, err := parseConfig(strings.NewReader("url = https://bare\n")); err == nil {
		t.Fatal("unquoted value was accepted")
	}
}

// isolate points config lookups at an empty directory and clears the env.
func isolate(t *testing.T) {
	t.Helper()
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("FORGE_URL", "")
	t.Setenv("FORGE_TOKEN", "")
}

func TestLoadConfigPrecedence(t *testing.T) {
	isolate(t)
	if _, err := loadConfig(); err == nil {
		t.Fatal("no URL configured, want an error")
	}
	t.Setenv("FORGE_URL", "ftp://nope")
	if _, err := loadConfig(); err == nil {
		t.Fatal("non-http URL accepted")
	}
	t.Setenv("FORGE_URL", "http://127.0.0.1:8080")
	t.Setenv("FORGE_TOKEN", "from-env")
	cfg, err := loadConfig()
	if err != nil || cfg.URL != "http://127.0.0.1:8080" || cfg.Token != "from-env" {
		t.Fatalf("env config %+v, %v", cfg, err)
	}
}

// boardServer answers the board route with a fixed board and checks the token.
func boardServer(t *testing.T, status int, body string) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer secret-token" {
			w.WriteHeader(http.StatusUnauthorized)
			w.Write([]byte(`{"error":"authentication required"}`))
			return
		}
		w.WriteHeader(status)
		w.Write([]byte(body))
	}))
}

const boardJSON = `{"week":"","columns":[{"id":1,"name":"Future","position":1,"cards":[{"id":7,"position":0,"scheduled_for":"2027-01-04","week":"2027-W01","issue":{"number":3,"title":"Fix login","labels":["bug"]}}]}]}`

func TestBoardShowHuman(t *testing.T) {
	isolate(t)
	srv := boardServer(t, http.StatusOK, boardJSON)
	defer srv.Close()
	t.Setenv("FORGE_URL", srv.URL)
	t.Setenv("FORGE_TOKEN", "secret-token")
	var out, errOut bytes.Buffer
	if code := runClient([]string{"board", "show", "demo", "--week", "2027-W01"}, &out, &errOut); code != 0 {
		t.Fatalf("exit %d, stderr %q", code, errOut.String())
	}
	want := "Future (1)\n  #3 Fix login  2027-01-04 [bug]\n"
	if out.String() != want {
		t.Fatalf("output %q, want %q", out.String(), want)
	}
}

func TestBoardShowJSON(t *testing.T) {
	isolate(t)
	srv := boardServer(t, http.StatusOK, boardJSON)
	defer srv.Close()
	t.Setenv("FORGE_URL", srv.URL)
	t.Setenv("FORGE_TOKEN", "secret-token")
	var out, errOut bytes.Buffer
	// --json may come after the repo name.
	if code := runClient([]string{"board", "show", "demo", "--json"}, &out, &errOut); code != 0 {
		t.Fatalf("exit %d, stderr %q", code, errOut.String())
	}
	if !strings.Contains(out.String(), `"columns"`) {
		t.Fatalf("not JSON: %q", out.String())
	}
}

func TestBoardShowFailures(t *testing.T) {
	isolate(t)
	srv := boardServer(t, http.StatusNotFound, `{"error":"repo not found"}`)
	defer srv.Close()
	t.Setenv("FORGE_URL", srv.URL)
	var out, errOut bytes.Buffer

	t.Setenv("FORGE_TOKEN", "secret-token")
	if code := runClient([]string{"board", "show", "missing"}, &out, &errOut); code != 1 {
		t.Fatalf("missing repo: exit %d, want 1", code)
	}
	if !strings.Contains(errOut.String(), "repo not found") {
		t.Fatalf("stderr %q does not carry the server error", errOut.String())
	}

	t.Setenv("FORGE_TOKEN", "wrong")
	if code := runClient([]string{"board", "show", "demo"}, &out, &errOut); code != 1 {
		t.Fatalf("bad token: exit %d, want 1", code)
	}
	if code := runClient([]string{"board", "show"}, &out, &errOut); code != 2 {
		t.Fatalf("missing repo arg: exit %d, want 2", code)
	}
	if code := runClient([]string{"board", "show", "../bad"}, &out, &errOut); code != 2 {
		t.Fatalf("invalid repo name: exit %d, want 2", code)
	}
	if code := runClient([]string{"nope", "x"}, &out, &errOut); code != 2 {
		t.Fatalf("unknown command: exit %d, want 2", code)
	}
	if strings.Contains(out.String()+errOut.String(), "wrong") {
		t.Fatal("token leaked into output")
	}
}
