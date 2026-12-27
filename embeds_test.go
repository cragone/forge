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
	if err := db.Exec("TRUNCATE repos, users, embed_origins RESTART IDENTITY CASCADE").Error; err != nil {
		t.Fatal(err)
	}
	if _, err := addEmbedOrigin(db, "https://runner.example.com"); err != nil {
		t.Fatal(err)
	}
	s := &server{db: db, reposDir: t.TempDir()}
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
		if _, err := removeEmbedOrigin(db, "https://runner.example.com"); err != nil {
			t.Fatal(err)
		}
		defer func() {
			if _, err := addEmbedOrigin(db, "https://runner.example.com"); err != nil {
				t.Fatal(err)
			}
		}()
		if code, out := apiDo(t, http.MethodPost, embeds, alice, good); code != http.StatusBadRequest || !strings.Contains(out, "off") {
			t.Errorf("add with no allow-list: %d %s, want 400", code, out)
		}
	})
}
