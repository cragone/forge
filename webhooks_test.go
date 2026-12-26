package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"
)

// These tests need FORGE_TEST_DSN, like the others.

func testBox(t *testing.T) *secretBox {
	t.Helper()
	key := bytes.Repeat([]byte{7}, 32)
	box, err := newSecretBox(key)
	if err != nil {
		t.Fatal(err)
	}
	return box
}

func TestSecretBoxRoundTrip(t *testing.T) {
	box := testBox(t)
	a, err := box.seal("s3cret-value")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := box.seal("s3cret-value")
	if a == b {
		t.Fatal("two seals of one value are equal: nonce reuse")
	}
	if strings.Contains(a, "s3cret") {
		t.Fatal("sealed value contains the plaintext")
	}
	got, err := box.open(a)
	if err != nil || got != "s3cret-value" {
		t.Fatalf("open: %q %v", got, err)
	}
	other, _ := newSecretBox(bytes.Repeat([]byte{9}, 32))
	if _, err := other.open(a); err == nil {
		t.Fatal("opened with the wrong key")
	}
	tampered := a[:len(a)-4] + "AAAA"
	if _, err := box.open(tampered); err == nil {
		t.Fatal("opened a tampered value")
	}
}

func TestLoadSecretBoxRejectsBadKeyWithoutEchoingIt(t *testing.T) {
	path := t.TempDir() + "/key"
	bad := "not-a-valid-key-material-XYZ"
	if err := writeFile(path, bad); err != nil {
		t.Fatal(err)
	}
	_, err := loadSecretBox(path)
	if err == nil || strings.Contains(err.Error(), bad) {
		t.Fatalf("bad key accepted or echoed: %v", err)
	}
	good := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{1}, 32))
	if err := writeFile(path, good+"\n"); err != nil {
		t.Fatal(err)
	}
	if _, err := loadSecretBox(path); err != nil {
		t.Fatalf("good key refused: %v", err)
	}
}

func TestCheckHookURL(t *testing.T) {
	_, lan, _ := net.ParseCIDR("192.168.10.0/24")
	nets := []*net.IPNet{lan}
	cases := []struct {
		url  string
		nets []*net.IPNet
		ok   bool
	}{
		{"https://ci.example.test/hook", nil, true},
		{"http://ci.example.test/hook", nil, false},
		{"http://192.168.10.5:8080/hook", nets, true},
		{"http://10.0.0.5/hook", nets, false},
		{"https://user:pw@ci.example.test/hook", nil, false},
		{"ftp://ci.example.test/x", nil, false},
		{"https:///nohost", nil, false},
		{"", nil, false},
	}
	for _, c := range cases {
		err := checkHookURL(c.url, c.nets)
		if (err == nil) != c.ok {
			t.Errorf("checkHookURL(%q) = %v, want ok=%v", c.url, err, c.ok)
		}
	}
}

func TestNormalizeGlobsAndEvents(t *testing.T) {
	if _, err := normalizeGlobs([]string{"["}); err == nil {
		t.Error("bad glob accepted")
	}
	if _, err := normalizeGlobs([]string{"a,b"}); err == nil {
		t.Error("comma in glob accepted")
	}
	if _, err := normalizeEvents([]string{"ping"}); err == nil {
		t.Error("ping accepted as a subscribable event")
	}
	ev, err := normalizeEvents([]string{"push", "push", "branch.merged"})
	if err != nil || strings.Join(ev, ",") != "push,branch.merged" {
		t.Errorf("events %v %v", ev, err)
	}
}

// whFixture is a repo "demo" owned by alice, with bob as a stranger, and a
// running API with the webhook key set.
type whFixture struct {
	t     *testing.T
	db    *gorm.DB
	s     *server
	srv   *httptest.Server
	alice string
	bob   string
}

func newWHFixture(t *testing.T) *whFixture {
	t.Helper()
	db := eventDB(t)
	alice, err := newUser(db, "alice")
	if err != nil {
		t.Fatal(err)
	}
	bob, err := newUser(db, "bob")
	if err != nil {
		t.Fatal(err)
	}
	var owner User
	if err := db.Where("name = ?", "alice").First(&owner).Error; err != nil {
		t.Fatal(err)
	}
	repo := Repo{Name: "demo", OwnerID: owner.ID, CreatedAt: time.Now()}
	if err := db.Create(&repo).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := createBoard(db, repo.ID); err != nil {
		t.Fatal(err)
	}
	s := &server{db: db, reposDir: t.TempDir(), webhookBox: testBox(t)}
	srv := httptest.NewServer(s.routes())
	t.Cleanup(srv.Close)
	return &whFixture{t: t, db: db, s: s, srv: srv, alice: alice, bob: bob}
}

func (f *whFixture) base() string { return f.srv.URL + "/api/repos/demo/webhooks" }

func TestWebhookLifecycle(t *testing.T) {
	f := newWHFixture(t)
	code, body := apiPost(t, f.base(), f.alice, `{"url":"https://ci.example.test/hook","events":["push","branch.merged"],"branches":["main"],"paths":["src/**"]}`)
	if code != http.StatusCreated {
		t.Fatalf("create: %d %s", code, body)
	}
	var created struct {
		ID     uint   `json:"id"`
		Secret string `json:"secret"`
	}
	if err := json.Unmarshal([]byte(body), &created); err != nil {
		t.Fatal(err)
	}
	if len(created.Secret) != 43 {
		t.Fatalf("secret length %d", len(created.Secret))
	}
	var stored Webhook
	if err := f.db.First(&stored, created.ID).Error; err != nil {
		t.Fatal(err)
	}
	if strings.Contains(stored.SecretEnc, created.Secret) {
		t.Fatal("secret stored in the clear")
	}
	if got, err := f.s.webhookBox.open(stored.SecretEnc); err != nil || got != created.Secret {
		t.Fatal("stored secret does not open to the returned secret")
	}

	// Listing and showing never return the secret.
	code, body = apiGetAuth(t, f.base(), f.alice)
	if code != http.StatusOK || strings.Contains(body, created.Secret) || strings.Contains(body, "secret") {
		t.Fatalf("list leaks the secret or failed: %d %s", code, body)
	}
	code, body = apiGetAuth(t, f.base()+"/"+strconv.FormatUint(uint64(created.ID), 10), f.alice)
	if code != http.StatusOK || strings.Contains(body, "secret") {
		t.Fatalf("show: %d %s", code, body)
	}

	// Only the owner manages hooks.
	if code, _ := apiGetAuth(t, f.base(), f.bob); code != http.StatusForbidden {
		t.Fatalf("stranger listed hooks: %d", code)
	}
	if code, _ := apiPost(t, f.base(), f.bob, `{"url":"https://x.example.test/h","events":["push"]}`); code != http.StatusForbidden {
		t.Fatalf("stranger created a hook: %d", code)
	}

	// Validation at the boundary.
	bad := []string{
		`{"url":"http://ci.example.test/hook","events":["push"]}`,
		`{"url":"https://u:p@ci.example.test/hook","events":["push"]}`,
		`{"url":"https://ci.example.test/hook","events":["ping"]}`,
		`{"url":"https://ci.example.test/hook","events":["nope"]}`,
		`{"url":"https://ci.example.test/hook","events":["push"],"branches":["["]}`,
		`{"url":"https://ci.example.test/hook"}`,
	}
	for _, b := range bad {
		if code, body := apiPost(t, f.base(), f.alice, b); code != http.StatusBadRequest {
			t.Errorf("accepted %s: %d %s", b, code, body)
		}
	}

	// Update changes only the fields given.
	code, body = apiDo(t, http.MethodPatch, f.base()+"/"+strconv.FormatUint(uint64(created.ID), 10), f.alice, `{"events":["push"],"active":false}`)
	if code != http.StatusOK || !strings.Contains(body, `"events":["push"]`) || !strings.Contains(body, `"active":false`) {
		t.Fatalf("update: %d %s", code, body)
	}

	// Rotation: a new secret, and the old one kept for 24 hours.
	code, body = apiPost(t, f.base()+"/"+strconv.FormatUint(uint64(created.ID), 10)+"/rotate-secret", f.alice, "")
	if code != http.StatusOK {
		t.Fatalf("rotate: %d %s", code, body)
	}
	var rot struct {
		Secret string `json:"secret"`
	}
	if err := json.Unmarshal([]byte(body), &rot); err != nil || rot.Secret == "" || rot.Secret == created.Secret {
		t.Fatalf("rotate body %s", body)
	}
	if err := f.db.First(&stored, created.ID).Error; err != nil {
		t.Fatal(err)
	}
	if stored.PreviousSecretEnc == nil || stored.PreviousSecretUntil == nil {
		t.Fatal("old secret not kept")
	}
	if old, err := f.s.webhookBox.open(*stored.PreviousSecretEnc); err != nil || old != created.Secret {
		t.Fatal("previous secret not kept sealed")
	}
	if until := time.Until(*stored.PreviousSecretUntil); until < 23*time.Hour || until > 25*time.Hour {
		t.Fatalf("old secret valid for %v, want about 24h", until)
	}

	// A hook belongs to its repo: another repo's path does not find it.
	other := Repo{Name: "other", OwnerID: stored.CreatedByID, CreatedAt: time.Now()}
	if err := f.db.Create(&other).Error; err != nil {
		t.Fatal(err)
	}
	if code, _ := apiGetAuth(t, f.srv.URL+"/api/repos/other/webhooks/"+strconv.FormatUint(uint64(created.ID), 10), f.alice); code != http.StatusNotFound {
		t.Fatalf("hook found under another repo: %d", code)
	}

	// Delete, and the audit log records each change.
	if code, _ := apiDo(t, http.MethodDelete, f.base()+"/"+strconv.FormatUint(uint64(created.ID), 10), f.alice, ""); code != http.StatusNoContent {
		t.Fatalf("delete: %d", code)
	}
	for _, ev := range []string{"webhook.create", "webhook.update", "webhook.rotate", "webhook.delete"} {
		var n int64
		f.db.Model(&AuditEvent{}).Where("event = ? AND repo = ?", ev, "demo").Count(&n)
		if n != 1 {
			t.Errorf("audit %s: %d rows", ev, n)
		}
	}
}

func TestWebhookLimitAndMissingKey(t *testing.T) {
	f := newWHFixture(t)
	for i := 0; i < maxHooksPerRepo; i++ {
		if code, body := apiPost(t, f.base(), f.alice, `{"url":"https://ci.example.test/hook","events":["push"]}`); code != http.StatusCreated {
			t.Fatalf("hook %d: %d %s", i, code, body)
		}
	}
	if code, _ := apiPost(t, f.base(), f.alice, `{"url":"https://ci.example.test/hook","events":["push"]}`); code != http.StatusConflict {
		t.Fatalf("21st hook: %d, want 409", code)
	}
	f.s.webhookBox = nil
	if code, _ := apiPost(t, f.base(), f.alice, `{"url":"https://ci.example.test/hook","events":["push"]}`); code != http.StatusServiceUnavailable {
		t.Fatalf("without a key: %d, want 503", code)
	}
}

func writeFile(path, body string) error {
	return os.WriteFile(path, []byte(body), 0o600)
}
