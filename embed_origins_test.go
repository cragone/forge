package main

import (
	"bytes"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

// embedOriginDB opens the test database with migrations applied and an empty
// embed allow-list. It needs FORGE_TEST_DSN and skips otherwise.
func embedOriginDB(t *testing.T) *gorm.DB {
	t.Helper()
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
	if err := db.Exec("TRUNCATE embed_origins RESTART IDENTITY").Error; err != nil {
		t.Fatal(err)
	}
	return db
}

// TestNormalizeOrigin covers the bare-origin rules the allow-list uses.
func TestNormalizeOrigin(t *testing.T) {
	for raw, want := range map[string]string{
		"https://Runner.Example.com:443": "https://runner.example.com",
		"https://runner.example.com/":    "https://runner.example.com",
		"https://ci.example.com:8443":    "https://ci.example.com:8443",
	} {
		got, err := normalizeOrigin(raw)
		if err != nil || got != want {
			t.Errorf("normalizeOrigin(%q) = %q, %v; want %q", raw, got, err, want)
		}
	}
	for _, bad := range []string{
		"",
		"http://runner.example.com",
		"https://runner.example.com/path",
		"https://runner.example.com?x=1",
		"https://user@runner.example.com",
		"runner.example.com",
		"https://",
	} {
		if _, err := normalizeOrigin(bad); err == nil {
			t.Errorf("normalizeOrigin(%q) accepted, want an error", bad)
		}
	}
}

// TestEmbedURLOrigin covers the shape check on an embed URL. The allow-list is
// checked against the database in addEmbed.
func TestEmbedURLOrigin(t *testing.T) {
	for raw, want := range map[string]string{
		"https://runner.example.com/runs":         "https://runner.example.com",
		"https://RUNNER.example.com:443/runs?x=1": "https://runner.example.com",
		"https://ci.example.com:8443/":            "https://ci.example.com:8443",
	} {
		got, err := embedURLOrigin(raw)
		if err != nil || got != want {
			t.Errorf("embedURLOrigin(%q) = %q, %v; want %q", raw, got, err, want)
		}
	}
	for _, bad := range []string{
		"http://runner.example.com/",
		"javascript:alert(1)",
		"https://user@runner.example.com/",
		"https://runner.example.com/" + strings.Repeat("a", maxEmbedURLBytes),
	} {
		if _, err := embedURLOrigin(bad); err == nil {
			t.Errorf("embedURLOrigin(%q) accepted, want an error", bad[:min(len(bad), 60)])
		}
	}
}

// runOriginCmd runs the embed-origin admin command and returns its exit code and output.
func runOriginCmd(t *testing.T, db *gorm.DB, o adminOptions) (int, string, string) {
	t.Helper()
	var out, errOut bytes.Buffer
	code := runEmbedOriginAdmin(db, o, &out, &errOut)
	return code, out.String(), errOut.String()
}

// TestEmbedOriginAdminCommands covers add, remove and list, text and --json,
// and their exit codes.
func TestEmbedOriginAdminCommands(t *testing.T) {
	db := embedOriginDB(t)

	if code, out, _ := runOriginCmd(t, db, adminOptions{EmbedOriginList: true}); code != 0 || out != "" {
		t.Fatalf("list empty: exit %d, out %q; want 0 and no output", code, out)
	}

	code, out, errOut := runOriginCmd(t, db, adminOptions{EmbedOriginAdd: "https://Runner.Example.com:443/"})
	if code != 0 || !strings.Contains(out, "https://runner.example.com added") {
		t.Fatalf("add: exit %d, out %q, err %q", code, out, errOut)
	}

	code, out, errOut = runOriginCmd(t, db, adminOptions{EmbedOriginAdd: "https://runner.example.com", JSON: true})
	if code != 1 || !strings.Contains(out, `"error"`) || !strings.Contains(out, "already") {
		t.Fatalf("duplicate add --json: exit %d, out %q, err %q; want 1 with a JSON error", code, out, errOut)
	}

	code, out, _ = runOriginCmd(t, db, adminOptions{EmbedOriginAdd: "http://runner.example.com", JSON: true})
	if code != 1 || !strings.Contains(out, `"error"`) {
		t.Fatalf("non-https add: exit %d, out %q; want 1", code, out)
	}

	code, out, _ = runOriginCmd(t, db, adminOptions{EmbedOriginAdd: "https://ci.example.com:8443", JSON: true})
	var added EmbedOrigin
	if code != 0 || json.Unmarshal([]byte(out), &added) != nil || added.Origin != "https://ci.example.com:8443" || added.ID == 0 {
		t.Fatalf("add --json: exit %d, out %q", code, out)
	}

	code, out, _ = runOriginCmd(t, db, adminOptions{EmbedOriginList: true, JSON: true})
	var list []EmbedOrigin
	if code != 0 || json.Unmarshal([]byte(out), &list) != nil || len(list) != 2 ||
		list[0].Origin != "https://ci.example.com:8443" || list[1].Origin != "https://runner.example.com" {
		t.Fatalf("list --json: exit %d, out %q; want two origins sorted", code, out)
	}

	code, out, _ = runOriginCmd(t, db, adminOptions{EmbedOriginList: true})
	if code != 0 || !strings.Contains(out, "https://runner.example.com\t") {
		t.Fatalf("list text: exit %d, out %q", code, out)
	}

	code, out, _ = runOriginCmd(t, db, adminOptions{EmbedOriginRemove: "https://runner.example.com", JSON: true})
	if code != 0 || strings.TrimSpace(out) != `{"removed":"https://runner.example.com"}` {
		t.Fatalf("remove --json: exit %d, out %q", code, out)
	}

	code, out, _ = runOriginCmd(t, db, adminOptions{EmbedOriginRemove: "https://runner.example.com", JSON: true})
	if code != 1 || !strings.Contains(out, "not on the embed allow-list") {
		t.Fatalf("remove missing: exit %d, out %q; want 1", code, out)
	}

	code, out, _ = runOriginCmd(t, db, adminOptions{EmbedOriginRemove: "https://ci.example.com:8443"})
	if code != 0 || !strings.Contains(out, "removed") {
		t.Fatalf("remove text: exit %d, out %q", code, out)
	}

	// Bad flags: no command, or more than one.
	if code, _, _ := runOriginCmd(t, db, adminOptions{}); code != exitUsage {
		t.Errorf("no command: exit %d, want %d", code, exitUsage)
	}
	if code, _, _ := runOriginCmd(t, db, adminOptions{EmbedOriginList: true, EmbedOriginAdd: "https://a.example.com"}); code != exitUsage {
		t.Errorf("two commands: exit %d, want %d", code, exitUsage)
	}
}

// TestEmbedRefusalAndCSPFromDB checks that the allow-list comes from the
// database only: a refusal for an origin that is not listed, the CSP built
// from the table, and the cache that refreshes it. No environment variable is
// read.
func TestEmbedRefusalAndCSPFromDB(t *testing.T) {
	db := embedOriginDB(t)
	s := &server{db: db, reposDir: t.TempDir()}

	refusal, err := s.embedRefusal("https://runner.example.com")
	if err != nil || !strings.Contains(refusal, "off") {
		t.Fatalf("empty table: refusal %q, %v; want embeds off", refusal, err)
	}
	if csp := s.uiCSP(); strings.Contains(csp, "frame-src") {
		t.Fatalf("empty table: CSP has frame-src: %s", csp)
	}

	if _, err := addEmbedOrigin(db, "https://runner.example.com"); err != nil {
		t.Fatal(err)
	}
	if refusal, _ := s.embedRefusal("https://evil.example.com"); !strings.Contains(refusal, "allow-list") || !strings.Contains(refusal, "https://evil.example.com") {
		t.Errorf("non-listed origin: refusal %q; want it to name the origin and the allow-list", refusal)
	}
	if refusal, _ := s.embedRefusal("https://runner.example.com"); refusal != "" {
		t.Errorf("listed origin refused: %s", refusal)
	}

	expireEmbedOriginCache(s)
	if csp := s.uiCSP(); !strings.Contains(csp, "frame-src 'self' https://runner.example.com;") {
		t.Fatalf("CSP does not come from the table: %s", csp)
	}

	// The CSP is cached for a short time. Expiring the cache shows the change.
	if _, err := addEmbedOrigin(db, "https://ci.example.com:8443"); err != nil {
		t.Fatal(err)
	}
	if csp := s.uiCSP(); strings.Contains(csp, "ci.example.com") {
		t.Errorf("CSP refreshed before the cache expired: %s", csp)
	}
	expireEmbedOriginCache(s)
	if csp := s.uiCSP(); !strings.Contains(csp, "https://ci.example.com:8443") {
		t.Errorf("CSP not refreshed after the cache expired: %s", csp)
	}

	if _, err := removeEmbedOrigin(db, "https://runner.example.com"); err != nil {
		t.Fatal(err)
	}
	expireEmbedOriginCache(s)
	if csp := s.uiCSP(); strings.Contains(csp, "runner.example.com") {
		t.Errorf("removed origin still in CSP: %s", csp)
	}
	if refusal, _ := s.embedRefusal("https://runner.example.com"); refusal == "" {
		t.Error("removed origin still accepted for a new embed")
	}
}

// expireEmbedOriginCache makes the next CSP read go to the database.
func expireEmbedOriginCache(s *server) {
	s.originCache.mu.Lock()
	s.originCache.loaded = time.Time{}
	s.originCache.mu.Unlock()
}
