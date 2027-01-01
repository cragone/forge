package main

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// The example of RFC 8291, appendix A: fixed keys and salt give a fixed body.
func TestEncryptPushRFC8291(t *testing.T) {
	dec := func(s string) []byte {
		b, err := b64.DecodeString(s)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	sender, err := ecdh.P256().NewPrivateKey(dec("yfWPiYE-n46HLnH0KqZOF1fJJU3MYrct3AELtAQ-oRw"))
	if err != nil {
		t.Fatal(err)
	}
	got, err := encryptPush(
		dec("BCVxsr7N_eNgVRqvHtD0zTZsEc6-VV-JvLexhqUzORcxaOzi6-AYWXvTBHm4bjyPjs7Vd8pZGH6SRpkNtoIAiw4"),
		dec("BTBZMqHH6r4Tts7J_aSIgg"),
		[]byte("When I grow up, I want to be a watermelon"),
		sender, dec("DGv6ra1nlYgDCS1FRnbzlw"))
	if err != nil {
		t.Fatal(err)
	}
	want := "DGv6ra1nlYgDCS1FRnbzlwAAEABBBP4z9KsN6nGRTbVYI_c7VJSPQTBtkgcy27mlmlMoZIIgDll6e3vCYLocInmYWAmS6TlzAC8wEqKK6PBru3jl7A_yl95bQpu6cVPTpK4Mqgkf1CXztLVBSt2Ks3oZwbuwXPXLWyouBWLVWGNWQexSgSxsj_Qulcy4a-fN"
	if b64.EncodeToString(got) != want {
		t.Fatalf("body mismatch:\n%s", b64.EncodeToString(got))
	}
}

// openPush decrypts a push body as the browser would.
func openPush(t *testing.T, ua *ecdh.PrivateKey, auth, body []byte) []byte {
	t.Helper()
	salt, as := body[:16], body[21:21+int(body[20])]
	sender, err := ecdh.P256().NewPublicKey(as)
	if err != nil {
		t.Fatal(err)
	}
	shared, err := ua.ECDH(sender)
	if err != nil {
		t.Fatal(err)
	}
	ikm, _ := hkdf.Key(sha256.New, shared, auth, "WebPush: info\x00"+string(ua.PublicKey().Bytes())+string(as), 32)
	cek, _ := hkdf.Key(sha256.New, ikm, salt, "Content-Encoding: aes128gcm\x00", 16)
	nonce, _ := hkdf.Key(sha256.New, ikm, salt, "Content-Encoding: nonce\x00", 12)
	block, err := aes.NewCipher(cek)
	if err != nil {
		t.Fatal(err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		t.Fatal(err)
	}
	plain, err := gcm.Open(nil, nonce, body[21+len(as):], nil)
	if err != nil {
		t.Fatal(err)
	}
	return plain[:len(plain)-1]
}

// checkVAPID verifies the Authorization header against the server's public key.
func checkVAPID(t *testing.T, header string) {
	t.Helper()
	token, key, ok := strings.Cut(strings.TrimPrefix(header, "vapid t="), ", k=")
	parts := strings.Split(token, ".")
	if !ok || len(parts) != 3 {
		t.Fatalf("authorization %q", header)
	}
	raw, _ := b64.DecodeString(key)
	pub, err := ecdsa.ParseUncompressedPublicKey(elliptic.P256(), raw)
	if err != nil {
		t.Fatal(err)
	}
	sig, _ := b64.DecodeString(parts[2])
	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if len(sig) != 64 || !ecdsa.Verify(pub, sum[:], new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:])) {
		t.Fatal("bad VAPID signature")
	}
}

// denyAll is a login gate that no browser passes.
type denyAll struct{}

func (denyAll) Authenticate(*http.Request) (Verdict, error) { return NeedsLogin, nil }
func (denyAll) LoginURL(string) string                      { return "https://login.test/" }

func TestNotifications(t *testing.T) {
	db := eventDB(t)
	now := time.Date(2027, 1, 4, 12, 0, 0, 0, time.UTC)
	_, loopback, _ := net.ParseCIDR("127.0.0.0/8")
	s := &server{db: db, reposDir: t.TempDir(), webhookBox: testBox(t), webhookNets: []*net.IPNet{loopback},
		clock: func() time.Time { return now }}
	srv := httptest.NewServer(s.routes())
	t.Cleanup(srv.Close)
	alice, _ := newUser(db, "alice")
	bob, _ := newUser(db, "bob")
	want := func(code int, method, path, token, body string) string {
		t.Helper()
		got, out := apiDo(t, method, srv.URL+path, token, body)
		if got != code {
			t.Fatalf("%s %s: got %d want %d: %s", method, path, got, code, out)
		}
		return out
	}
	want(201, "POST", "/api/repos", alice, `{"name":"demo","private":true}`)
	want(201, "POST", "/api/repos", alice, `{"name":"other"}`)

	// A stranger cannot watch a private repo. A member can, until removed.
	want(404, "POST", "/api/notify/rules", bob, `{"repo":"demo","events":["status.failure"]}`)
	want(204, "POST", "/api/repos/demo/members", alice, `{"user":"bob"}`)
	want(201, "POST", "/api/notify/rules", bob, `{"repo":"demo","events":["status.failure"]}`)
	want(201, "POST", "/api/notify/rules", alice,
		`{"repo":"demo","events":["status.failure","status.success","card.due_soon","card.overdue"],"context":"deploy*"}`)
	want(400, "POST", "/api/notify/rules", alice, `{"repo":"demo","events":["nope"]}`)

	// A browser that accepts pushes.
	var pushed [][]byte
	var authz string
	status := http.StatusCreated
	push := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		pushed, authz = append(pushed, body), r.Header.Get("Authorization")
		w.WriteHeader(status)
	}))
	t.Cleanup(push.Close)
	ua, _ := ecdh.P256().GenerateKey(rand.Reader)
	auth := make([]byte, 16)
	rand.Read(auth)
	sub, _ := json.Marshal(map[string]any{"endpoint": push.URL + "/s/1", "label": "laptop",
		"keys": map[string]string{"p256dh": b64.EncodeToString(ua.PublicKey().Bytes()), "auth": b64.EncodeToString(auth)}})
	want(201, "POST", "/api/push/subscriptions", alice, string(sub))
	want(400, "POST", "/api/push/subscriptions", alice, `{"endpoint":"http://10.0.0.1/x","keys":{"p256dh":"AA","auth":"AA"}}`)

	var made struct {
		Key string `json:"key"`
	}
	if err := json.Unmarshal([]byte(want(201, "POST", "/api/repos/demo/report-keys", alice, `{"name":"ci"}`)), &made); err != nil {
		t.Fatal(err)
	}
	want(403, "POST", "/api/repos/demo/report-keys", bob, `{"name":"mine"}`)

	// The runner has no session and no token: only the report route opens.
	s.authn = denyAll{}
	want(202, "POST", "/api/repos/demo/report", made.Key, `{"state":"failure","context":"deploy-web","description":"tests failed"}`)
	want(202, "POST", "/api/repos/demo/report", made.Key, `{"state":"success","context":"lint"}`)
	want(400, "POST", "/api/repos/demo/report", made.Key, `{"state":"maybe"}`)
	want(400, "POST", "/api/repos/demo/report", made.Key, `{"state":"success","url":"javascript:alert(1)"}`)
	want(401, "POST", "/api/repos/other/report", made.Key, `{"state":"success"}`)
	want(401, "POST", "/api/repos/demo/report", "frk_wrong", `{"state":"success"}`)
	want(401, "GET", "/api/repos/demo/report-keys", made.Key, "")
	want(401, "GET", "/api/repos/demo/report", made.Key, "")
	s.authn = nil

	list := func(token string) []notification {
		t.Helper()
		var out struct {
			Notifications []notification `json:"notifications"`
		}
		if err := json.Unmarshal([]byte(want(200, "GET", "/api/notifications", token, "")), &out); err != nil {
			t.Fatal(err)
		}
		return out.Notifications
	}
	if got := want(200, "GET", "/api/notify/rules", bob, ""); !strings.Contains(got, `"repo":"demo"`) || !strings.Contains(got, "status.failure") {
		t.Fatalf("rules: %s", got)
	}
	// alice's rule is for deploy*, so lint is left out. bob has no context.
	if got := list(alice); len(got) != 1 || got[0].Title != "demo: deploy-web failed" || got[0].Body != "tests failed" {
		t.Fatalf("alice: %+v", got)
	}
	if got := list(bob); len(got) != 1 {
		t.Fatalf("bob: %+v", got)
	}
	want(204, "DELETE", "/api/repos/demo/members/bob", alice, "")
	if got := list(bob); len(got) != 0 {
		t.Fatalf("a removed member still sees: %+v", got)
	}

	key, err := s.pushKey()
	if err != nil {
		t.Fatal(err)
	}
	if err := s.pushDue(key, now); err != nil {
		t.Fatal(err)
	}
	if len(pushed) != 1 {
		t.Fatalf("pushes: %d", len(pushed))
	}
	checkVAPID(t, authz)
	if msg := string(openPush(t, ua, auth, pushed[0])); !strings.Contains(msg, "demo: deploy-web failed") {
		t.Fatalf("message %s", msg)
	}
	again, err := s.pushKey()
	if err != nil || !again.Equal(key) {
		t.Fatal("the push key must stay the same")
	}

	// Reminders: one card due tomorrow, sent once, then overdue once.
	want(201, "POST", "/api/repos/demo/issues", alice, `{"title":"ship it"}`)
	if err := db.Exec("UPDATE board_cards SET scheduled_for = '2027-01-05'").Error; err != nil {
		t.Fatal(err)
	}
	remind := func(at time.Time) []string {
		t.Helper()
		now = at
		if err := s.sendReminders(at); err != nil {
			t.Fatal(err)
		}
		var titles []string
		db.Model(&notification{}).Where("type LIKE 'card.%'").Order("id").Pluck("title", &titles)
		return titles
	}
	want(200, "PUT", "/api/repos/demo/reminders", alice, `{"days":[1,0],"overdue":true,"hour":9,"timezone":"America/New_York"}`)
	want(400, "PUT", "/api/repos/demo/reminders", alice, `{"days":[1],"hour":9,"timezone":"Mars/Base"}`)
	// 12:00 UTC is 07:00 in New York: too early.
	if got := remind(now); len(got) != 0 {
		t.Fatalf("early: %v", got)
	}
	day1 := time.Date(2027, 1, 4, 15, 0, 0, 0, time.UTC)
	remind(day1)
	if got := remind(day1.Add(time.Minute)); len(got) != 1 || got[0] != "demo: #1 is due tomorrow" {
		t.Fatalf("due soon: %v", got)
	}
	remind(day1.AddDate(0, 0, 3))
	if got := remind(day1.AddDate(0, 0, 4)); len(got) != 2 || got[1] != "demo: #1 is overdue" {
		t.Fatalf("overdue: %v", got)
	}
	// A closed issue is left alone.
	want(200, "PATCH", "/api/repos/demo/issues/1", alice, `{"state":"closed"}`)
	db.Exec("UPDATE board_cards SET scheduled_for = '2027-01-09'")
	if got := remind(day1.AddDate(0, 0, 4).Add(time.Minute)); len(got) != 2 {
		t.Fatalf("closed: %v", got)
	}

	// A subscription the push service dropped is removed.
	status = http.StatusGone
	want(200, "POST", "/api/push/test", alice, `{}`)
	if got := want(200, "GET", "/api/push/subscriptions", alice, ""); got != "[]" {
		t.Fatalf("subscriptions: %s", got)
	}
}
