package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

func TestParseEmbedOrigins(t *testing.T) {
	got, err := parseEmbedOrigins("")
	if err != nil || len(got) != 0 {
		t.Fatalf("empty: %v, %v; want no origins and no error", got, err)
	}
	got, err = parseEmbedOrigins(" https://Runner.Example.com:443 , https://runner.example.com, https://ci.example.com:8443 ")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"https://runner.example.com", "https://ci.example.com:8443"}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("got %v, want %v", got, want)
	}
	for _, bad := range []string{
		"http://runner.example.com",
		"https://runner.example.com/path",
		"https://runner.example.com?x=1",
		"https://user@runner.example.com",
		"runner.example.com",
		"https://",
	} {
		if _, err := parseEmbedOrigins(bad); err == nil {
			t.Errorf("parseEmbedOrigins(%q) accepted, want an error", bad)
		}
	}
}

func TestCheckEmbedURLAllowList(t *testing.T) {
	s := &server{embedOrigins: []string{"https://runner.example.com", "https://ci.example.com:8443"}}
	for _, ok := range []string{
		"https://runner.example.com/runs",
		"https://RUNNER.example.com:443/runs?x=1",
		"https://ci.example.com:8443/",
	} {
		if err := s.checkEmbedURL(ok); err != nil {
			t.Errorf("%s refused: %v", ok, err)
		}
	}
	for _, bad := range []string{
		"https://evil.example.com/runs",
		"https://runner.example.com.evil.example.net/",
		"https://ci.example.com/",    // wrong port: not on the list
		"http://runner.example.com/", // not https
		"javascript:alert(1)",
		"https://runner.example.com/" + strings.Repeat("a", maxEmbedURLBytes),
	} {
		if err := s.checkEmbedURL(bad); err == nil {
			t.Errorf("%s accepted, want refused", bad[:min(len(bad), 60)])
		}
	}
	err := s.checkEmbedURL("https://evil.example.com/runs")
	if err == nil || !strings.Contains(err.Error(), "allow-list") || !strings.Contains(err.Error(), "https://evil.example.com") {
		t.Fatalf("refusal message %v does not name the origin and the allow-list", err)
	}

	off := &server{}
	if err := off.checkEmbedURL("https://runner.example.com/"); err == nil || !strings.Contains(err.Error(), "off") {
		t.Fatalf("empty allow-list: %v, want embeds off", err)
	}
}

func TestValidEmbedTitle(t *testing.T) {
	if !validEmbedTitle("CI runs") || validEmbedTitle("") || validEmbedTitle("two\nlines") {
		t.Fatal("title rules wrong")
	}
	if validEmbedTitle(strings.Repeat("x", maxEmbedTitleRunes+1)) {
		t.Fatal("over-long title accepted")
	}
}

// TestUICSPFrameRules checks the UI policy without a database. Embed origins
// are added to frame-src only. Nothing in forge may be framed, so
// frame-ancestors stays 'none' and the UI keeps its X-Frame-Options DENY.
func TestUICSPFrameRules(t *testing.T) {
	none := uiCSPFor(nil)
	if strings.Contains(none, "frame-src") {
		t.Errorf("no embed origins: policy has frame-src: %s", none)
	}
	with := uiCSPFor([]string{"https://runner.example.com"})
	if !strings.Contains(with, "frame-src 'self' https://runner.example.com;") {
		t.Errorf("frame-src does not list the embed origin: %s", with)
	}
	for _, csp := range []string{none, with} {
		if !strings.Contains(csp, "frame-ancestors 'none'") {
			t.Errorf("frame-ancestors is not 'none': %s", csp)
		}
	}
}

// TestRepoEmbeds covers the API with a database: the allow-list, owner-only
// writes, and read access for public and private repos. It needs
// FORGE_TEST_DSN and is skipped otherwise.
func TestRepoEmbeds(t *testing.T) {
	dsn := os.Getenv("FORGE_TEST_DSN")
	if dsn == "" {
		t.Skip("FORGE_TEST_DSN not set")
	}
	db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := migrate(db); err != nil {
		t.Fatal(err)
	}
	if err := db.Exec("TRUNCATE repos, users RESTART IDENTITY CASCADE").Error; err != nil {
		t.Fatal(err)
	}
	s := &server{db: db, reposDir: t.TempDir(), embedOrigins: []string{"https://runner.example.com"}}
	srv := httptest.NewServer(s.routes())
	t.Cleanup(srv.Close)

	alice, err := newUser(db, "alice")
	if err != nil {
		t.Fatal(err)
	}
	bob, err := newUser(db, "bob")
	if err != nil {
		t.Fatal(err)
	}
	for _, body := range []string{`{"name":"demo"}`, `{"name":"secret","private":true}`} {
		if code, out := apiDo(t, http.MethodPost, srv.URL+"/api/repos", alice, body); code != http.StatusCreated {
			t.Fatalf("create repo: %d %s", code, out)
		}
	}
	embeds := srv.URL + "/api/repos/demo/embeds"
	good := `{"title":"CI runs","url":"https://runner.example.com/runs"}`

	t.Run("refuses an origin that is not on the allow-list", func(t *testing.T) {
		code, out := apiDo(t, http.MethodPost, embeds, alice, `{"title":"x","url":"https://evil.example.com/"}`)
		if code != http.StatusBadRequest || !strings.Contains(out, "allow-list") {
			t.Fatalf("non-allowed origin: %d %s, want 400 naming the allow-list", code, out)
		}
	})

	t.Run("owner adds, anyone who can read lists", func(t *testing.T) {
		if code, out := apiDo(t, http.MethodPost, embeds, alice, good); code != http.StatusCreated {
			t.Fatalf("owner add: %d %s", code, out)
		}
		for _, token := range []string{"", bob} {
			code, out := apiDo(t, http.MethodGet, embeds, token, "")
			var list []RepoEmbed
			if code != http.StatusOK || json.Unmarshal([]byte(out), &list) != nil || len(list) != 1 || list[0].URL != "https://runner.example.com/runs" {
				t.Fatalf("list as %q: %d %s", token, code, out)
			}
		}
	})

	t.Run("only the owner can write", func(t *testing.T) {
		if code, _ := apiDo(t, http.MethodPost, embeds, "", good); code != http.StatusUnauthorized {
			t.Errorf("anonymous add: %d, want 401", code)
		}
		if code, _ := apiDo(t, http.MethodPost, embeds, bob, good); code != http.StatusForbidden {
			t.Errorf("bob add: %d, want 403", code)
		}
		if code, _ := apiDo(t, http.MethodDelete, embeds+"/1", bob, ""); code != http.StatusForbidden {
			t.Errorf("bob remove: %d, want 403", code)
		}
		if code, _ := apiDo(t, http.MethodDelete, embeds+"/1", "", ""); code != http.StatusUnauthorized {
			t.Errorf("anonymous remove: %d, want 401", code)
		}
	})

	t.Run("private repo embeds are hidden from non-members", func(t *testing.T) {
		priv := srv.URL + "/api/repos/secret/embeds"
		if code, out := apiDo(t, http.MethodPost, priv, alice, good); code != http.StatusCreated {
			t.Fatalf("owner add on private: %d %s", code, out)
		}
		if code, _ := apiDo(t, http.MethodGet, priv, bob, ""); code != http.StatusNotFound {
			t.Errorf("non-member list: %d, want 404", code)
		}
		if code, _ := apiDo(t, http.MethodGet, priv, "", ""); code != http.StatusNotFound {
			t.Errorf("anonymous list: %d, want 404", code)
		}
	})

	t.Run("remove by owner, then not found", func(t *testing.T) {
		if code, out := apiDo(t, http.MethodDelete, embeds+"/1", alice, ""); code != http.StatusNoContent {
			t.Fatalf("owner remove: %d %s", code, out)
		}
		if code, _ := apiDo(t, http.MethodDelete, embeds+"/1", alice, ""); code != http.StatusNotFound {
			t.Errorf("second remove: %d, want 404", code)
		}
		if code, _ := apiDo(t, http.MethodDelete, embeds+"/abc", alice, ""); code != http.StatusBadRequest {
			t.Errorf("bad id: %d, want 400", code)
		}
	})

	t.Run("embeds are off when the allow-list is empty", func(t *testing.T) {
		s.embedOrigins = nil
		defer func() { s.embedOrigins = []string{"https://runner.example.com"} }()
		if code, out := apiDo(t, http.MethodPost, embeds, alice, good); code != http.StatusBadRequest || !strings.Contains(out, "off") {
			t.Errorf("add with no allow-list: %d %s, want 400", code, out)
		}
	})
}
