package main

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

// These tests need FORGE_TEST_DSN, like the others. They use the webhook
// fixture: repo "demo" owned by alice, bob is a stranger.

const secretPlainValue = "tok-PLAIN-value-4f2a9c"

// secretFixture adds carol as a member of demo, next to alice (owner) and bob (stranger).
type secretFixture struct {
	*whFixture
	carol string
}

func newSecretFixture(t *testing.T) *secretFixture {
	t.Helper()
	f := newWHFixture(t)
	carol, err := newUser(f.db, "carol")
	if err != nil {
		t.Fatal(err)
	}
	var repo Repo
	if err := f.db.Where("name = ?", "demo").First(&repo).Error; err != nil {
		t.Fatal(err)
	}
	var u User
	if err := f.db.Where("name = ?", "carol").First(&u).Error; err != nil {
		t.Fatal(err)
	}
	if err := f.db.Create(&RepoMember{RepoID: repo.ID, UserID: u.ID, CreatedAt: time.Now()}).Error; err != nil {
		t.Fatal(err)
	}
	return &secretFixture{whFixture: f, carol: carol}
}

func (f *secretFixture) secretURL(rest string) string {
	return f.srv.URL + "/api/repos/demo/secrets" + rest
}

// put sets or rotates a secret through the API as the given token.
func (f *secretFixture) put(token, name, value string) (int, string) {
	return apiDo(f.t, http.MethodPut, f.secretURL("/"+name), token, `{"value":"`+value+`"}`)
}

func TestSecretSealedAtRest(t *testing.T) {
	f := newSecretFixture(t)
	if code, body := f.put(f.alice, "DEPLOY_TOKEN", secretPlainValue); code != http.StatusCreated {
		t.Fatalf("set: %d %s", code, body)
	}
	var stored RepoSecret
	if err := f.db.Where("name = ?", "DEPLOY_TOKEN").First(&stored).Error; err != nil {
		t.Fatal(err)
	}
	if stored.ValueEnc == nil || strings.Contains(*stored.ValueEnc, secretPlainValue) {
		t.Fatal("value stored in the clear or missing")
	}
	if got, err := f.s.webhookBox.openBound(*stored.ValueEnc, secretAAD(stored.RepoID, stored.Name)); err != nil || got != secretPlainValue {
		t.Fatalf("sealed value does not open to the set value: %v", err)
	}
	// The row and every table that could hold a copy stay free of the value.
	var dump string
	if err := f.db.Raw("SELECT COALESCE(string_agg(payload::text, ' '), '') FROM repo_events").Scan(&dump).Error; err != nil {
		t.Fatal(err)
	}
	if strings.Contains(dump, secretPlainValue) {
		t.Fatal("value found in repo_events")
	}
}

func TestSecretOwnerOnlyRead(t *testing.T) {
	f := newSecretFixture(t)
	f.put(f.alice, "API_KEY", secretPlainValue)

	code, body := apiDo(t, http.MethodGet, f.secretURL("/API_KEY/value"), f.alice, "")
	if code != http.StatusOK || !strings.Contains(body, secretPlainValue) {
		t.Fatalf("owner read: %d %s", code, body)
	}
	if code, body := apiDo(t, http.MethodGet, f.secretURL("/API_KEY/value"), f.carol, ""); code != http.StatusForbidden || strings.Contains(body, secretPlainValue) {
		t.Fatalf("member read: %d %s", code, body)
	}
	if code, body := apiDo(t, http.MethodGet, f.secretURL("/API_KEY/value"), f.bob, ""); code != http.StatusForbidden || strings.Contains(body, secretPlainValue) {
		t.Fatalf("stranger read: %d %s", code, body)
	}
	if code, _ := apiDo(t, http.MethodGet, f.secretURL("/API_KEY/value"), "", ""); code != http.StatusUnauthorized {
		t.Fatalf("anonymous read: %d", code)
	}
}

func TestSecretMembersListNamesOnly(t *testing.T) {
	f := newSecretFixture(t)
	f.put(f.alice, "API_KEY", secretPlainValue)

	code, body := apiDo(t, http.MethodGet, f.secretURL(""), f.carol, "")
	if code != http.StatusOK || strings.Contains(body, secretPlainValue) {
		t.Fatalf("member list: %d %s", code, body)
	}
	var out struct {
		Owner   bool `json:"owner"`
		Secrets []struct {
			Name      string    `json:"name"`
			CreatedAt time.Time `json:"created_at"`
			UpdatedAt time.Time `json:"updated_at"`
		} `json:"secrets"`
	}
	if err := json.Unmarshal([]byte(body), &out); err != nil {
		t.Fatal(err)
	}
	if out.Owner || len(out.Secrets) != 1 || out.Secrets[0].Name != "API_KEY" {
		t.Fatalf("member list shape: %+v", out)
	}
	if strings.Contains(body, "value") {
		t.Fatalf("list has a value field: %s", body)
	}
	if code, _ := apiDo(t, http.MethodGet, f.secretURL(""), f.bob, ""); code != http.StatusForbidden {
		t.Fatalf("stranger list: %d", code)
	}
}

func TestSecretMemberRefusedWrites(t *testing.T) {
	f := newSecretFixture(t)
	f.put(f.alice, "API_KEY", "first-value")

	if code, body := f.put(f.carol, "API_KEY", secretPlainValue); code != http.StatusForbidden {
		t.Fatalf("member rotate: %d %s", code, body)
	}
	if code, _ := f.put(f.carol, "NEW_ONE", secretPlainValue); code != http.StatusForbidden {
		t.Fatalf("member create: %d", code)
	}
	if code, _ := apiDo(t, http.MethodDelete, f.secretURL("/API_KEY"), f.carol, ""); code != http.StatusForbidden {
		t.Fatalf("member delete: %d", code)
	}
	var stored RepoSecret
	f.db.Where("name = ?", "API_KEY").First(&stored)
	if got, _ := f.s.webhookBox.openBound(*stored.ValueEnc, secretAAD(stored.RepoID, stored.Name)); got != "first-value" {
		t.Fatal("a refused member write changed the value")
	}
}

func TestSecretRotateKeepsNameAndDeleteTombstones(t *testing.T) {
	f := newSecretFixture(t)
	if code, _ := f.put(f.alice, "DEPLOY_TOKEN", "v1-value"); code != http.StatusCreated {
		t.Fatalf("set: %d", code)
	}
	code, body := f.put(f.alice, "DEPLOY_TOKEN", "v2-value")
	if code != http.StatusOK || !strings.Contains(body, `"action":"rotated"`) {
		t.Fatalf("rotate: %d %s", code, body)
	}
	var n int64
	f.db.Model(&RepoSecret{}).Where("name = ?", "DEPLOY_TOKEN").Count(&n)
	if n != 1 {
		t.Fatalf("rotate made %d rows", n)
	}

	if code, _ := apiDo(t, http.MethodDelete, f.secretURL("/DEPLOY_TOKEN"), f.alice, ""); code != http.StatusNoContent {
		t.Fatalf("delete: %d", code)
	}
	var tomb RepoSecret
	if err := f.db.Where("name = ?", "DEPLOY_TOKEN").First(&tomb).Error; err != nil {
		t.Fatal("delete removed the row instead of leaving a tombstone")
	}
	if tomb.DeletedAt == nil || tomb.ValueEnc != nil {
		t.Fatal("tombstone still holds a value or has no deleted_at")
	}
	if code, _ := apiDo(t, http.MethodGet, f.secretURL("/DEPLOY_TOKEN/value"), f.alice, ""); code != http.StatusNotFound {
		t.Fatalf("read after delete: %d", code)
	}
	if _, body := apiDo(t, http.MethodGet, f.secretURL(""), f.alice, ""); strings.Contains(body, "DEPLOY_TOKEN") {
		t.Fatal("tombstone listed")
	}
	if code, _ := f.put(f.alice, "DEPLOY_TOKEN", "v3-value"); code != http.StatusCreated {
		t.Fatalf("set after delete: %d", code)
	}
}

func TestSecretRejectsBadNameAndValue(t *testing.T) {
	f := newSecretFixture(t)
	if code, _ := f.put(f.alice, "1BAD", "x"); code != http.StatusBadRequest {
		t.Fatalf("bad name: %d", code)
	}
	if code, _ := f.put(f.alice, "OK_NAME", ""); code != http.StatusBadRequest {
		t.Fatalf("empty value: %d", code)
	}
	big := strings.Repeat("a", maxSecretValueBytes+1)
	if code, _ := apiDo(t, http.MethodPut, f.secretURL("/OK_NAME"), f.alice, `{"value":"`+big+`"}`); code != http.StatusBadRequest {
		t.Fatalf("oversize value: %d", code)
	}
}

func TestSecretAuditEntryHasNoValue(t *testing.T) {
	f := newSecretFixture(t)
	f.put(f.alice, "API_KEY", secretPlainValue)
	if code, _ := apiDo(t, http.MethodGet, f.secretURL("/API_KEY/value"), f.alice, ""); code != http.StatusOK {
		t.Fatalf("read: %d", code)
	}
	var read AuditEvent
	if err := f.db.Where("event = ?", "secret.read").First(&read).Error; err != nil {
		t.Fatalf("no audit entry for the read: %v", err)
	}
	if read.Actor != "alice" || read.Repo != "demo" || read.Subject != "API_KEY" {
		t.Fatalf("audit entry: %+v", read)
	}
	var all []AuditEvent
	f.db.Find(&all)
	raw, _ := json.Marshal(all)
	if strings.Contains(string(raw), secretPlainValue) {
		t.Fatal("a value reached the audit log")
	}
}

func TestSecretUpdatedEventHasNoValue(t *testing.T) {
	f := newSecretFixture(t)
	f.put(f.alice, "API_KEY", secretPlainValue)
	f.put(f.alice, "API_KEY", secretPlainValue+"-rotated")
	apiDo(t, http.MethodDelete, f.secretURL("/API_KEY"), f.alice, "")

	var payloads []string
	if err := f.db.Raw("SELECT payload::text FROM repo_events WHERE type IN ('secret.updated', 'secret.deleted') ORDER BY seq").Scan(&payloads).Error; err != nil {
		t.Fatal(err)
	}
	if len(payloads) != 3 {
		t.Fatalf("want 3 secret events, got %d", len(payloads))
	}
	for _, p := range payloads {
		if strings.Contains(p, "PLAIN") {
			t.Fatalf("value in event payload: %s", p)
		}
		var env struct {
			Type string `json:"type"`
			Repo struct {
				Name string `json:"name"`
			} `json:"repo"`
			Data map[string]any `json:"data"`
		}
		if err := json.Unmarshal([]byte(p), &env); err != nil {
			t.Fatal(err)
		}
		if env.Repo.Name != "demo" || len(env.Data) != 1 || env.Data["name"] != "API_KEY" {
			t.Fatalf("event data is not name only: %+v", env)
		}
	}
}

// sessionReq sends a request with the browser session cookie of user name.
func (f *secretFixture) sessionReq(t *testing.T, method, target, name, csrf, body string) (int, string) {
	t.Helper()
	var u User
	if err := f.db.Where("name = ?", name).First(&u).Error; err != nil {
		t.Fatal(err)
	}
	cookie := "session-" + name + "-7c1e"
	now := time.Now()
	if err := f.db.Where(WebSession{TokenHash: hashToken(cookie)}).Attrs(WebSession{UserID: u.ID, CreatedAt: now, ExpiresAt: now.Add(defaultSessionTTL)}).FirstOrCreate(&WebSession{}).Error; err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest(method, target, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Cookie", sessionCookie+"="+cookie)
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	if csrf != "" {
		req.Header.Set(csrfHeader, csrf)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(b)
}

func TestSecretBrowserSessionNeedsCSRFForWrites(t *testing.T) {
	f := newSecretFixture(t)
	target := f.secretURL("/SESSION_KEY")
	body := `{"value":"` + secretPlainValue + `"}`

	// A write with the cookie but no CSRF token is refused, and nothing is stored.
	if code, _ := f.sessionReq(t, http.MethodPut, target, "alice", "", body); code != http.StatusForbidden {
		t.Fatalf("write without CSRF: %d", code)
	}
	var n int64
	f.db.Model(&RepoSecret{}).Where("name = ?", "SESSION_KEY").Count(&n)
	if n != 0 {
		t.Fatal("a write without CSRF stored a secret")
	}

	// With the CSRF token the owner can write, and then read the value back.
	csrf := csrfToken("session-alice-7c1e")
	if code, b := f.sessionReq(t, http.MethodPut, target, "alice", csrf, body); code != http.StatusCreated {
		t.Fatalf("owner session write: %d %s", code, b)
	}
	if code, b := f.sessionReq(t, http.MethodGet, target+"/value", "alice", "", ""); code != http.StatusOK || !strings.Contains(b, secretPlainValue) {
		t.Fatalf("owner session read: %d %s", code, b)
	}
	// A member's session lists names but cannot read the value.
	if code, b := f.sessionReq(t, http.MethodGet, f.secretURL(""), "carol", "", ""); code != http.StatusOK || strings.Contains(b, secretPlainValue) {
		t.Fatalf("member session list: %d %s", code, b)
	}
	if code, _ := f.sessionReq(t, http.MethodGet, target+"/value", "carol", "", ""); code != http.StatusForbidden {
		t.Fatalf("member session read: %d", code)
	}
}

// A sealed value moved to another row does not open: the ciphertext is bound
// to its repo and name.
func TestSecretValueMovedToAnotherRowFailsToOpen(t *testing.T) {
	f := newSecretFixture(t)
	f.put(f.alice, "FIRST_KEY", secretPlainValue)
	f.put(f.alice, "SECOND_KEY", "other-value")
	if err := f.db.Exec("UPDATE repo_secrets SET value_enc = (SELECT value_enc FROM repo_secrets WHERE name = 'FIRST_KEY') WHERE name = 'SECOND_KEY'").Error; err != nil {
		t.Fatal(err)
	}
	code, body := apiDo(t, http.MethodGet, f.secretURL("/SECOND_KEY/value"), f.alice, "")
	if code == http.StatusOK || strings.Contains(body, secretPlainValue) {
		t.Fatalf("moved value opened: %d %s", code, body)
	}
	var moved RepoSecret
	f.db.Where("name = ?", "SECOND_KEY").First(&moved)
	if _, err := f.s.webhookBox.openBound(*moved.ValueEnc, secretAAD(moved.RepoID, "SECOND_KEY")); err == nil {
		t.Fatal("ciphertext opened under the other row's name")
	}
}

// On a private repo a non-member gets 404 on every secret route, and a member
// can list names but not read values.
func TestSecretPrivateRepoHidesFromNonMembers(t *testing.T) {
	f := newSecretFixture(t)
	f.put(f.alice, "API_KEY", secretPlainValue)
	if err := f.db.Model(&Repo{}).Where("name = ?", "demo").Update("is_private", true).Error; err != nil {
		t.Fatal(err)
	}
	if code, _ := apiDo(t, http.MethodGet, f.secretURL(""), f.bob, ""); code != http.StatusNotFound {
		t.Fatalf("stranger list on private repo: %d", code)
	}
	if code, _ := apiDo(t, http.MethodGet, f.secretURL("/API_KEY/value"), f.bob, ""); code != http.StatusNotFound {
		t.Fatalf("stranger read on private repo: %d", code)
	}
	if code, _ := f.put(f.bob, "API_KEY", "x"); code != http.StatusNotFound {
		t.Fatalf("stranger write on private repo: %d", code)
	}
	if code, body := apiDo(t, http.MethodGet, f.secretURL(""), f.carol, ""); code != http.StatusOK || strings.Contains(body, secretPlainValue) {
		t.Fatalf("member list on private repo: %d %s", code, body)
	}
	if code, _ := apiDo(t, http.MethodGet, f.secretURL("/API_KEY/value"), f.carol, ""); code != http.StatusForbidden {
		t.Fatalf("member read on private repo: %d", code)
	}
}
