package main

import (
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// received is one request a fake receiver got.
type received struct {
	header http.Header
	body   []byte
}

// fakeReceiver records requests and answers with status(n), where n counts
// from 1. It stands in for a user's receiver.
type fakeReceiver struct {
	mu     sync.Mutex
	reqs   []received
	status func(n int, w http.ResponseWriter)
	srv    *httptest.Server
}

func newFakeReceiver(t *testing.T, status func(n int, w http.ResponseWriter)) *fakeReceiver {
	t.Helper()
	fr := &fakeReceiver{status: status}
	fr.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		fr.mu.Lock()
		fr.reqs = append(fr.reqs, received{header: r.Header.Clone(), body: body})
		n := len(fr.reqs)
		fr.mu.Unlock()
		if fr.status == nil {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		fr.status(n, w)
	}))
	t.Cleanup(fr.srv.Close)
	return fr
}

func (fr *fakeReceiver) count() int {
	fr.mu.Lock()
	defer fr.mu.Unlock()
	return len(fr.reqs)
}

func (fr *fakeReceiver) all() []received {
	fr.mu.Lock()
	defer fr.mu.Unlock()
	return append([]received(nil), fr.reqs...)
}

// deliveryFixture adds a loopback allow-list, a fake clock, no jitter, and a
// hook to the fixture repo, pointing at url.
type deliveryFixture struct {
	*evFixture
	cur    time.Time
	secret string
	hookID uint
}

func newDeliveryFixture(t *testing.T, url, events string) *deliveryFixture {
	t.Helper()
	f := newEvFixture(t)
	_, lan, _ := net.ParseCIDR("127.0.0.0/8")
	f.s.webhookNets = []*net.IPNet{lan}
	f.s.webhookBox = testBox(t)
	df := &deliveryFixture{evFixture: f, cur: time.Now().Add(time.Hour).Round(0).Truncate(time.Microsecond)}
	f.s.clock = func() time.Time { return df.cur }
	f.s.jitter = func(int64) int64 { return 0 }
	df.addHook(url, events, "", "")
	return df
}

// addHook inserts an active hook with a fresh secret.
func (df *deliveryFixture) addHook(url, events, branches, paths string) {
	df.t.Helper()
	secret, err := newWebhookSecret()
	if err != nil {
		df.t.Fatal(err)
	}
	sealed, err := df.s.webhookBox.seal(secret)
	if err != nil {
		df.t.Fatal(err)
	}
	var alice User
	if err := df.db.Where("name = ?", "alice").First(&alice).Error; err != nil {
		df.t.Fatal(err)
	}
	h := Webhook{RepoID: df.repo.ID, URL: url, Events: events, Branches: branches, Paths: paths, Active: true,
		SecretEnc: sealed, CreatedByID: alice.ID, CreatedAt: df.cur, UpdatedAt: df.cur}
	if err := df.db.Create(&h).Error; err != nil {
		df.t.Fatal(err)
	}
	df.secret = secret
	df.hookID = h.ID
}

func (df *deliveryFixture) hook() Webhook {
	df.t.Helper()
	var h Webhook
	if err := df.db.First(&h, df.hookID).Error; err != nil {
		df.t.Fatal(err)
	}
	return h
}

func (df *deliveryFixture) delivery(eventID string) webhookDelivery {
	df.t.Helper()
	var d webhookDelivery
	if err := df.db.Where("webhook_id = ? AND event_id = ?", df.hookID, eventID).First(&d).Error; err != nil {
		df.t.Fatal(err)
	}
	return d
}

// verifySignature checks the header against body with each secret given.
func verifySignature(t *testing.T, header string, body []byte, secrets ...string) {
	t.Helper()
	fields := strings.Split(header, ",")
	if !strings.HasPrefix(fields[0], "t=") {
		t.Fatalf("header %q has no timestamp", header)
	}
	ts, err := strconv.ParseInt(strings.TrimPrefix(fields[0], "t="), 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	if want := signDelivery(ts, body, secrets...); header != want {
		t.Fatalf("signature %q, want %q", header, want)
	}
}

func TestDeliverSignedEnvelope(t *testing.T) {
	fr := newFakeReceiver(t, nil)
	df := newDeliveryFixture(t, fr.srv.URL+"/hook", "push,branch.created")
	df.commit(map[string]string{"a/x.txt": "1"}, "first")
	df.push("refs/heads/main:refs/heads/main")

	df.s.deliverDue(df.cur)
	reqs := fr.all()
	evs := df.events("demo")
	if len(reqs) != 2 || len(evs) != 2 {
		t.Fatalf("requests %d, events %d", len(reqs), len(evs))
	}
	for i, r := range reqs {
		ev := evs[i]
		if r.header.Get("X-Forge-Event") != ev.Type || r.header.Get("X-Forge-Event-Id") != ev.ID {
			t.Fatalf("headers %v for event %s", r.header, ev.Type)
		}
		if r.header.Get("Idempotency-Key") != ev.ID || r.header.Get("X-Forge-Attempt") != "1" {
			t.Fatalf("idempotency or attempt header wrong: %v", r.header)
		}
		if r.header.Get("User-Agent") != "forge-webhooks/1" || r.header.Get("Content-Type") != "application/json" {
			t.Fatalf("user agent or content type wrong: %v", r.header)
		}
		var got eventEnvelope
		if err := json.Unmarshal(r.body, &got); err != nil || got.ID != ev.ID || got.Seq != ev.Seq {
			t.Fatalf("body is not the stored envelope: %v", err)
		}
		verifySignature(t, r.header.Get("X-Forge-Signature-256"), r.body, df.secret)
	}
	if h := df.delivery(evs[0].ID); h.State != "delivered" {
		t.Fatalf("state %s", h.State)
	}
}

func TestDeliveryRetriesOnSchedule(t *testing.T) {
	fr := newFakeReceiver(t, func(n int, w http.ResponseWriter) { w.WriteHeader(http.StatusInternalServerError) })
	df := newDeliveryFixture(t, fr.srv.URL+"/hook", "push")
	df.commit(map[string]string{"a/x.txt": "1"}, "first")
	df.push("refs/heads/main:refs/heads/main")
	evID := df.events("demo")[0].ID

	cur := df.cur
	for k := 1; k <= deliveryMaxAttempts; k++ {
		df.s.deliverDue(cur)
		if fr.count() != k {
			t.Fatalf("after pass %d: %d requests", k, fr.count())
		}
		if got := fr.all()[k-1].header.Get("X-Forge-Attempt"); got != strconv.Itoa(k) {
			t.Fatalf("attempt header %q, want %d", got, k)
		}
		if k == deliveryMaxAttempts {
			break
		}
		d := df.delivery(evID)
		want := cur.Add(deliveryBackoff[k-1])
		if !d.NextAttemptAt.Equal(want) {
			t.Fatalf("attempt %d: next at %v, want %v", k, d.NextAttemptAt, want)
		}
		// Not due a second before the schedule says.
		df.s.deliverDue(want.Add(-time.Second))
		if fr.count() != k {
			t.Fatalf("retried early after attempt %d", k)
		}
		cur = want
	}
	d := df.delivery(evID)
	if d.State != "failed" || d.Attempts != deliveryMaxAttempts {
		t.Fatalf("after %d attempts: state %s attempts %d", deliveryMaxAttempts, d.State, d.Attempts)
	}
	var attempts int64
	df.db.Model(&webhookAttempt{}).Where("delivery_id = ?", d.ID).Count(&attempts)
	if attempts != deliveryMaxAttempts {
		t.Fatalf("logged %d attempts", attempts)
	}
	df.s.deliverDue(cur.Add(48 * time.Hour))
	if fr.count() != deliveryMaxAttempts {
		t.Fatal("a failed delivery was sent again")
	}
	if h := df.hook(); h.ConsecutiveFailures != deliveryMaxAttempts || !h.Active {
		t.Fatalf("hook failures %d active %v", h.ConsecutiveFailures, h.Active)
	}
}

func TestRetryAfterIsHonoured(t *testing.T) {
	fr := newFakeReceiver(t, func(n int, w http.ResponseWriter) {
		w.Header().Set("Retry-After", "120")
		w.WriteHeader(http.StatusTooManyRequests)
	})
	df := newDeliveryFixture(t, fr.srv.URL+"/hook", "push")
	df.commit(map[string]string{"a/x.txt": "1"}, "first")
	df.push("refs/heads/main:refs/heads/main")
	evID := df.events("demo")[0].ID
	df.s.deliverDue(df.cur)
	if want := df.cur.Add(120 * time.Second); !df.delivery(evID).NextAttemptAt.Equal(want) {
		t.Fatalf("next attempt %v, want %v", df.delivery(evID).NextAttemptAt, want)
	}
}

func TestGoneDisablesHookAndAudits(t *testing.T) {
	fr := newFakeReceiver(t, func(n int, w http.ResponseWriter) { w.WriteHeader(http.StatusGone) })
	df := newDeliveryFixture(t, fr.srv.URL+"/hook", "push")
	df.commit(map[string]string{"a/x.txt": "1"}, "first")
	df.push("refs/heads/main:refs/heads/main")
	evID := df.events("demo")[0].ID
	df.s.deliverDue(df.cur)
	if fr.count() != 1 || df.delivery(evID).State != "failed" {
		t.Fatal("410 should end the delivery after one request")
	}
	h := df.hook()
	if h.Active || h.DisabledAt == nil || h.DisabledReason == nil {
		t.Fatalf("hook not disabled: %+v", h)
	}
	var n int64
	df.db.Model(&AuditEvent{}).Where("event = ?", "webhook.disabled").Count(&n)
	if n != 1 {
		t.Fatalf("webhook.disabled audit rows: %d", n)
	}
}

func TestLaterEventsWaitForRetries(t *testing.T) {
	fr := newFakeReceiver(t, func(n int, w http.ResponseWriter) {
		if n == 1 {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		w.WriteHeader(http.StatusOK)
	})
	df := newDeliveryFixture(t, fr.srv.URL+"/hook", "push")
	df.commit(map[string]string{"a/x.txt": "1"}, "first")
	df.push("refs/heads/main:refs/heads/main")
	df.commit(map[string]string{"b/y.txt": "2"}, "second")
	df.push("refs/heads/main:refs/heads/main")
	var evs []eventEnvelope
	for _, e := range df.events("demo") {
		if e.Type == "push" { // the hook subscribes to push only
			evs = append(evs, e)
		}
	}
	df.s.deliverDue(df.cur)
	if fr.count() != 1 {
		t.Fatalf("second event sent while the first retries: %d requests", fr.count())
	}
	df.s.deliverDue(df.cur.Add(10 * time.Second))
	reqs := fr.all()
	if len(reqs) != 3 {
		t.Fatalf("requests %d, want 3", len(reqs))
	}
	order := []string{reqs[0].header.Get("X-Forge-Event-Id"), reqs[1].header.Get("X-Forge-Event-Id"), reqs[2].header.Get("X-Forge-Event-Id")}
	if order[0] != evs[0].ID || order[1] != evs[0].ID || order[2] != evs[1].ID {
		t.Fatalf("delivery order %v", order)
	}
}

func TestPrivateAddressesAreNotDialled(t *testing.T) {
	df := newDeliveryFixture(t, "https://127.0.0.1:1/hook", "push")
	df.s.webhookNets = nil // no allow-list: loopback is refused
	df.commit(map[string]string{"a/x.txt": "1"}, "first")
	df.push("refs/heads/main:refs/heads/main")
	evID := df.events("demo")[0].ID
	df.s.deliverDue(df.cur)
	d := df.delivery(evID)
	if d.LastError == nil || *d.LastError != "address not allowed" {
		t.Fatalf("last error %v", d.LastError)
	}
	var a webhookAttempt
	if err := df.db.Where("delivery_id = ?", d.ID).First(&a).Error; err != nil {
		t.Fatal(err)
	}
	if a.Status != 0 {
		t.Fatalf("attempt status %d, want 0 (no response)", a.Status)
	}
}

func TestRotationSignsWithBothSecrets(t *testing.T) {
	fr := newFakeReceiver(t, nil)
	df := newDeliveryFixture(t, fr.srv.URL+"/hook", "push")
	oldSecret := df.secret
	newSecret, _ := newWebhookSecret()
	sealed, _ := df.s.webhookBox.seal(newSecret)
	prev := mustSeal(t, df, oldSecret)
	until := df.cur.Add(24 * time.Hour)
	if err := df.db.Model(&Webhook{}).Where("id = ?", df.hookID).Updates(map[string]any{
		"secret_enc": sealed, "previous_secret_enc": prev, "previous_secret_until": until,
	}).Error; err != nil {
		t.Fatal(err)
	}
	df.commit(map[string]string{"a/x.txt": "1"}, "first")
	df.push("refs/heads/main:refs/heads/main")
	df.s.deliverDue(df.cur)
	r := fr.all()[0]
	verifySignature(t, r.header.Get("X-Forge-Signature-256"), r.body, newSecret, oldSecret)

	// After the overlap, only the new secret signs.
	df.commit(map[string]string{"b/y.txt": "2"}, "second")
	df.push("refs/heads/main:refs/heads/main")
	df.s.deliverDue(until.Add(time.Minute))
	reqs := fr.all()
	last := reqs[len(reqs)-1]
	verifySignature(t, last.header.Get("X-Forge-Signature-256"), last.body, newSecret)
}

func mustSeal(t *testing.T, df *deliveryFixture, secret string) string {
	t.Helper()
	s, err := df.s.webhookBox.seal(secret)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestPingAndRedeliver(t *testing.T) {
	fr := newFakeReceiver(t, nil)
	df := newDeliveryFixture(t, fr.srv.URL+"/hook", "push")
	df.commit(map[string]string{"a/x.txt": "1"}, "first")
	df.push("refs/heads/main:refs/heads/main")
	srv := httptest.NewServer(df.s.routes())
	t.Cleanup(srv.Close)
	base := srv.URL + "/api/repos/demo/webhooks/" + strconv.FormatUint(uint64(df.hookID), 10)

	code, body := apiPost(t, base+"/ping", df.token, "")
	if code != http.StatusAccepted {
		t.Fatalf("ping: %d %s", code, body)
	}
	df.s.deliverDue(df.cur)
	pinged := fr.all()
	if len(pinged) != 2 { // the push event, then the ping
		t.Fatalf("requests %d", len(pinged))
	}
	var pingEnv eventEnvelope
	if err := json.Unmarshal(pinged[1].body, &pingEnv); err != nil || pingEnv.Type != "ping" {
		t.Fatalf("ping body: %v %s", err, pinged[1].body)
	}
	verifySignature(t, pinged[1].header.Get("X-Forge-Signature-256"), pinged[1].body, df.secret)

	// Redeliver the push: same event id, and the delivery is sent again.
	evID := df.events("demo")[0].ID
	d := df.delivery(evID)
	code, body = apiPost(t, base+"/deliveries/"+strconv.FormatUint(uint64(d.ID), 10)+"/redeliver", df.token, "")
	if code != http.StatusAccepted {
		t.Fatalf("redeliver: %d %s", code, body)
	}
	df.s.deliverDue(df.cur)
	reqs := fr.all()
	if last := reqs[len(reqs)-1]; last.header.Get("X-Forge-Event-Id") != evID {
		t.Fatalf("redelivered id %s, want %s", last.header.Get("X-Forge-Event-Id"), evID)
	}

	// The log lists deliveries with their attempts.
	code, body = apiGetAuth(t, base+"/deliveries?status=delivered", df.token)
	if code != http.StatusOK || !strings.Contains(body, `"attempts"`) || !strings.Contains(body, evID) {
		t.Fatalf("deliveries: %d %s", code, body)
	}
	if code, _ := apiGetAuth(t, base+"/deliveries?status=bogus", df.token); code != http.StatusBadRequest {
		t.Fatalf("bad status filter: %d", code)
	}
}

func TestFailureStreakDisablesAfterSevenDays(t *testing.T) {
	fr := newFakeReceiver(t, func(n int, w http.ResponseWriter) { w.WriteHeader(http.StatusInternalServerError) })
	df := newDeliveryFixture(t, fr.srv.URL+"/hook", "push")
	df.commit(map[string]string{"a/x.txt": "1"}, "first")
	df.push("refs/heads/main:refs/heads/main")
	long := df.cur.Add(-8 * 24 * time.Hour)
	if err := df.db.Model(&Webhook{}).Where("id = ?", df.hookID).Updates(map[string]any{
		"consecutive_failures": 49, "failing_since": long,
	}).Error; err != nil {
		t.Fatal(err)
	}
	df.s.deliverDue(df.cur)
	if h := df.hook(); h.Active || h.DisabledReason == nil || !strings.Contains(*h.DisabledReason, "50") {
		t.Fatalf("hook after 50th failure: active %v reason %v", h.Active, h.DisabledReason)
	}
}

func TestFilterMatching(t *testing.T) {
	h := Webhook{Events: "push,branch.merged,pull_request.opened", Branches: "main,rel-*", Paths: "src/*"}
	cases := []struct {
		name string
		ev   pendingEvent
		want bool
	}{
		{"push to main, path in src", pendingEvent{Type: "push", Branch: "main", Paths: []string{"src/a.go"}}, true},
		{"push to rel branch", pendingEvent{Type: "push", Branch: "rel-2", Paths: []string{"src/a.go"}}, true},
		{"push to dev", pendingEvent{Type: "push", Branch: "dev", Paths: []string{"src/a.go"}}, false},
		{"tag push is not a branch", pendingEvent{Type: "push", Branch: "", Paths: []string{"src/a.go"}}, false},
		{"path outside src", pendingEvent{Type: "push", Branch: "main", Paths: []string{"docs/x.md"}}, false},
		{"merge into main, path in src", pendingEvent{Type: "branch.merged", Branch: "main", Paths: []string{"src/b.go"}}, true},
		{"pull request ignores filters", pendingEvent{Type: "pull_request.opened", Branch: "dev", Paths: nil}, true},
		{"unsubscribed type", pendingEvent{Type: "issue.opened"}, false},
	}
	for _, c := range cases {
		if got := matchesHook(h, c.ev); got != c.want {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}

func mustAddr(t *testing.T, v string) netip.Addr {
	t.Helper()
	a, err := netip.ParseAddr(v)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func TestAddressAllowedRules(t *testing.T) {
	s := &server{}
	for _, ip := range []string{"127.0.0.1", "10.1.2.3", "192.168.1.1", "169.254.169.254", "0.0.0.0", "::1", "fe80::1", "224.0.0.1"} {
		if s.addressAllowed(mustAddr(t, ip)) {
			t.Errorf("%s allowed with no allow-list", ip)
		}
	}
	if !s.addressAllowed(mustAddr(t, "93.184.216.34")) {
		t.Error("public address refused")
	}
	_, lan, _ := net.ParseCIDR("192.168.10.0/24")
	s.webhookNets = []*net.IPNet{lan}
	if !s.addressAllowed(mustAddr(t, "192.168.10.5")) || s.addressAllowed(mustAddr(t, "192.168.11.5")) {
		t.Error("allow-list not applied to the CIDR only")
	}
}
