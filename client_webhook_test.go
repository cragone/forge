package main

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeAPI answers the CLI's requests. handle gets each request and its body
// and writes the answer. Requests are recorded for assertions.
type fakeAPI struct {
	mu     sync.Mutex
	reqs   []fakeReq
	handle func(n int, w http.ResponseWriter, r *http.Request, body string)
}

type fakeReq struct {
	method, path, query, auth, body string
}

// setupCLI points the CLI at a fake API with a token, and isolates the config file.
func setupCLI(t *testing.T, handle func(n int, w http.ResponseWriter, r *http.Request, body string)) *fakeAPI {
	t.Helper()
	fa := &fakeAPI{handle: handle}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		fa.mu.Lock()
		fa.reqs = append(fa.reqs, fakeReq{method: r.Method, path: r.URL.Path, query: r.URL.RawQuery,
			auth: r.Header.Get("Authorization"), body: string(b)})
		n := len(fa.reqs)
		fa.mu.Unlock()
		if fa.handle == nil {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		fa.handle(n, w, r, string(b))
	}))
	t.Cleanup(srv.Close)
	t.Setenv("FORGE_URL", srv.URL)
	t.Setenv("FORGE_TOKEN", "tok-test-123")
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("HOME", t.TempDir())
	return fa
}

func (fa *fakeAPI) last(t *testing.T) fakeReq {
	t.Helper()
	fa.mu.Lock()
	defer fa.mu.Unlock()
	if len(fa.reqs) == 0 {
		t.Fatal("no request reached the fake API")
	}
	return fa.reqs[len(fa.reqs)-1]
}

func runWHCLI(args ...string) (int, string, string) {
	var out, errb bytes.Buffer
	code := runClient(args, &out, &errb)
	return code, out.String(), errb.String()
}

func jsonAnswer(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func TestWebhookListTextJSONAndAuth(t *testing.T) {
	list := `[{"id":1,"url":"https://ci.example.test/h","events":["push"],"branches":[],"paths":[],"active":true}]`
	fa := setupCLI(t, func(n int, w http.ResponseWriter, r *http.Request, body string) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, list)
	})
	code, out, _ := runWHCLI("webhook", "list", "demo")
	if code != 0 || !strings.Contains(out, "1\thttps://ci.example.test/h") {
		t.Fatalf("list: %d %q", code, out)
	}
	if got := fa.last(t).auth; got != "Bearer tok-test-123" {
		t.Fatalf("auth header %q", got)
	}
	code, out, _ = runWHCLI("webhook", "list", "demo", "--json")
	if code != 0 || strings.TrimSpace(out) != list {
		t.Fatalf("list --json: %d %q", code, out)
	}
}

func TestWebhookCreateSendsSettingsAndShowsSecretOnce(t *testing.T) {
	fa := setupCLI(t, func(n int, w http.ResponseWriter, r *http.Request, body string) {
		jsonAnswer(w, http.StatusCreated, map[string]any{"id": 9, "secret": "SECRET-SHOWN-ONCE"})
	})
	code, out, errb := runWHCLI("webhook", "create", "demo", "--url", "https://ci.example.test/h",
		"--events", "push,branch.merged", "--branch", "main", "--path", "src/*")
	if code != 0 || !strings.Contains(out, "SECRET-SHOWN-ONCE") || !strings.Contains(out, "shown once") {
		t.Fatalf("create: %d %q %q", code, out, errb)
	}
	var sent map[string]any
	if err := json.Unmarshal([]byte(fa.last(t).body), &sent); err != nil {
		t.Fatal(err)
	}
	events, _ := sent["events"].([]any)
	if sent["url"] != "https://ci.example.test/h" || len(events) != 2 || sent["active"] != true {
		t.Fatalf("body %v", sent)
	}
	if strings.Join(toStrings(sent["branches"]), ",") != "main" || strings.Join(toStrings(sent["paths"]), ",") != "src/*" {
		t.Fatalf("filters %v", sent)
	}
	if strings.Contains(fa.last(t).path, "secret") {
		t.Fatal("secret in the path")
	}
}

func toStrings(v any) []string {
	var out []string
	for _, x := range v.([]any) {
		out = append(out, x.(string))
	}
	return out
}

func TestWebhookSecretCannotBeGivenAsArgument(t *testing.T) {
	setupCLI(t, nil)
	if code, _, _ := runWHCLI("webhook", "create", "demo", "--url", "https://x.example.test/h", "--events", "push", "--secret", "abc"); code != 2 {
		t.Fatalf("--secret accepted: exit %d", code)
	}
}

func TestWebhookUsageErrorsExitTwo(t *testing.T) {
	setupCLI(t, nil)
	cases := [][]string{
		{"webhook"},
		{"webhook", "nope"},
		{"webhook", "create", "demo", "--url", "https://x.example.test/h"},
		{"webhook", "create", "bad name", "--url", "https://x.example.test/h", "--events", "push"},
		{"webhook", "show", "demo", "abc"},
		{"webhook", "update", "demo", "7"},
		{"webhook", "delete", "demo"},
		{"webhook", "redeliver", "demo", "7"},
		{"webhook", "deliveries", "demo", "7", "--limit", "0"},
		{"events"},
		{"compare", "demo", "main"},
	}
	for _, args := range cases {
		if code, _, _ := runWHCLI(args...); code != 2 {
			t.Errorf("%v: exit %d, want 2", args, code)
		}
	}
}

func TestWebhookUpdateSendsOnlyGivenFields(t *testing.T) {
	fa := setupCLI(t, func(n int, w http.ResponseWriter, r *http.Request, body string) {
		jsonAnswer(w, http.StatusOK, map[string]any{"id": 7, "url": "https://x.example.test/h", "events": []string{"push"}, "active": false})
	})
	if code, _, errb := runWHCLI("webhook", "update", "demo", "7", "--active=false"); code != 0 {
		t.Fatalf("update: %d %s", code, errb)
	}
	if got := fa.last(t).body; got != `{"active":false}` {
		t.Fatalf("body %s", got)
	}
	if code, _, _ := runWHCLI("webhook", "update", "demo", "7", "--branch", ""); code != 0 {
		t.Fatal("clearing branches failed")
	}
	if got := fa.last(t).body; got != `{"branches":[]}` {
		t.Fatalf("clear body %s", got)
	}
}

func TestWebhookDeleteAndServerErrors(t *testing.T) {
	fa := setupCLI(t, func(n int, w http.ResponseWriter, r *http.Request, body string) {
		if n == 1 {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		jsonAnswer(w, http.StatusNotFound, map[string]any{"error": "webhook not found"})
	})
	if code, out, _ := runWHCLI("webhook", "delete", "demo", "7"); code != 0 || !strings.Contains(out, "deleted webhook 7") {
		t.Fatalf("delete: %d %q", code, out)
	}
	if fa.last(t).method != http.MethodDelete || fa.last(t).path != "/api/repos/demo/webhooks/7" {
		t.Fatalf("delete request %+v", fa.last(t))
	}
	code, _, errb := runWHCLI("webhook", "delete", "demo", "7")
	if code != 1 || !strings.Contains(errb, "webhook not found") {
		t.Fatalf("server error: exit %d stderr %q", code, errb)
	}
}

func TestWebhookPingRedeliverAndDeliveries(t *testing.T) {
	fa := setupCLI(t, func(n int, w http.ResponseWriter, r *http.Request, body string) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/ping"):
			jsonAnswer(w, http.StatusAccepted, map[string]any{"delivery_id": 5, "event_id": "e"})
		case strings.HasSuffix(r.URL.Path, "/redeliver"):
			jsonAnswer(w, http.StatusAccepted, map[string]any{"delivery_id": 5})
		default:
			jsonAnswer(w, http.StatusOK, []map[string]any{{"id": 5, "event_type": "push", "seq": 3, "state": "failed", "attempt_count": 8, "event_id": "e"}})
		}
	})
	if code, out, _ := runWHCLI("webhook", "ping", "demo", "7"); code != 0 || !strings.Contains(out, "delivery 5") {
		t.Fatalf("ping: %d %q", code, out)
	}
	if code, _, _ := runWHCLI("webhook", "redeliver", "demo", "7", "5"); code != 0 {
		t.Fatal("redeliver failed")
	}
	if p := fa.last(t).path; p != "/api/repos/demo/webhooks/7/deliveries/5/redeliver" {
		t.Fatalf("redeliver path %s", p)
	}
	code, out, _ := runWHCLI("webhook", "deliveries", "demo", "7", "--status", "failed")
	if code != 0 || !strings.Contains(out, "failed") || !strings.Contains(out, "attempts=8") {
		t.Fatalf("deliveries: %d %q", code, out)
	}
	if q := fa.last(t).query; !strings.Contains(q, "status=failed") {
		t.Fatalf("status filter not sent: %s", q)
	}
}

// signed returns a header and body as the server would sign them at t.
func signed(secret string, at int64, body string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	fmt.Fprintf(mac, "%d.", at)
	mac.Write([]byte(body))
	return "t=" + strconv.FormatInt(at, 10) + ",v1=" + hex.EncodeToString(mac.Sum(nil))
}

func TestWebhookVerifyOffline(t *testing.T) {
	setupCLI(t, nil)
	t.Setenv("WH_TEST_SECRET", "receiver-secret")
	dir := t.TempDir()
	body := `{"schema_version":1,"type":"push"}`
	bodyPath := filepath.Join(dir, "body.json")
	if err := os.WriteFile(bodyPath, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Unix()
	good := signed("receiver-secret", now, body)

	if code, out, _ := runWHCLI("webhook", "verify", "--secret-env", "WH_TEST_SECRET", "--header", good, "--body-file", bodyPath); code != 0 || strings.TrimSpace(out) != "valid" {
		t.Fatalf("valid: %d %q", code, out)
	}
	if code, out, _ := runWHCLI("webhook", "verify", "--secret-env", "WH_TEST_SECRET", "--header", good, "--body-file", bodyPath, "--json"); code != 0 || !strings.Contains(out, `"valid":true`) {
		t.Fatalf("valid json: %d %q", code, out)
	}
	cases := map[string]string{
		"wrong secret": signed("other", now, body),
		"stale":        signed("receiver-secret", now-3600, body),
	}
	for name, h := range cases {
		if code, out, _ := runWHCLI("webhook", "verify", "--secret-env", "WH_TEST_SECRET", "--header", h, "--body-file", bodyPath); code != 1 || !strings.HasPrefix(out, "invalid") {
			t.Errorf("%s: exit %d %q, want 1", name, code, out)
		}
	}
	// A tampered body fails under the correct secret.
	if err := os.WriteFile(bodyPath, []byte(`{"schema_version":1,"type":"pushX"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, _, _ := runWHCLI("webhook", "verify", "--secret-env", "WH_TEST_SECRET", "--header", good, "--body-file", bodyPath); code != 1 {
		t.Fatalf("tampered body: exit %d", code)
	}
	if code, _, _ := runWHCLI("webhook", "verify", "--secret-env", "WH_UNSET_VAR", "--header", good, "--body-file", bodyPath); code != 2 {
		t.Fatalf("unset secret variable: exit %d, want 2", code)
	}
}

func TestEventsFeedAndFilters(t *testing.T) {
	fa := setupCLI(t, func(n int, w http.ResponseWriter, r *http.Request, body string) {
		jsonAnswer(w, http.StatusOK, map[string]any{
			"events": []json.RawMessage{
				json.RawMessage(`{"seq":1,"type":"push","text":"alice pushed 1 commit(s) to main"}`),
				json.RawMessage(`{"seq":2,"type":"push","text":"alice pushed 2 commit(s) to main"}`),
			},
			"next_after": 2, "oldest_seq": 1,
		})
	})
	code, out, _ := runWHCLI("events", "demo", "--type", "push")
	if code != 0 || !strings.Contains(out, "1\tpush\talice pushed 1") || strings.Count(out, "\n") != 2 {
		t.Fatalf("events text: %d %q", code, out)
	}
	if q := fa.last(t).query; !strings.Contains(q, "type=push") || !strings.Contains(q, "after=0") {
		t.Fatalf("query %s", q)
	}
	code, out, _ = runWHCLI("events", "demo", "--json")
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if code != 0 || len(lines) != 2 || !json.Valid([]byte(lines[0])) {
		t.Fatalf("events json: %d %q", code, out)
	}
}

func TestEventsPrunedGapExitsOne(t *testing.T) {
	setupCLI(t, func(n int, w http.ResponseWriter, r *http.Request, body string) {
		jsonAnswer(w, http.StatusOK, map[string]any{"events": []any{}, "next_after": 2, "oldest_seq": 9})
	})
	code, _, errb := runWHCLI("events", "demo", "--after", "2")
	if code != 1 || !strings.Contains(errb, "pruned") {
		t.Fatalf("gap: exit %d stderr %q", code, errb)
	}
}

func TestEventsFollowStopsOnServerError(t *testing.T) {
	setupCLI(t, func(n int, w http.ResponseWriter, r *http.Request, body string) {
		if n == 1 {
			jsonAnswer(w, http.StatusOK, map[string]any{
				"events":     []json.RawMessage{json.RawMessage(`{"seq":1,"type":"push","text":"x"}`)},
				"next_after": 1, "oldest_seq": 1,
			})
			return
		}
		jsonAnswer(w, http.StatusInternalServerError, map[string]any{"error": "boom"})
	})
	code, out, errb := runWHCLI("events", "demo", "--follow")
	if code != 1 || !strings.Contains(out, "1\tpush") || !strings.Contains(errb, "boom") {
		t.Fatalf("follow: exit %d out %q err %q", code, out, errb)
	}
}

func TestCompareOutput(t *testing.T) {
	fa := setupCLI(t, func(n int, w http.ResponseWriter, r *http.Request, body string) {
		jsonAnswer(w, http.StatusOK, map[string]any{"commit_count": 2, "files": []any{
			map[string]any{"status": "added", "path": "c/z.txt"},
		}})
	})
	code, out, _ := runWHCLI("compare", "demo", "main", "feat")
	if code != 0 || !strings.Contains(out, "2 commit(s), 1 file(s)") || !strings.Contains(out, "added\tc/z.txt") {
		t.Fatalf("compare: %d %q", code, out)
	}
	if q := fa.last(t).query; !strings.Contains(q, "base=main") || !strings.Contains(q, "head=feat") {
		t.Fatalf("compare query %s", q)
	}
}

func TestMissingServerURLExitsOne(t *testing.T) {
	t.Setenv("FORGE_URL", "")
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("HOME", t.TempDir())
	if code, _, _ := runWHCLI("webhook", "list", "demo"); code != 1 {
		t.Fatalf("no URL: exit %d, want 1", code)
	}
}
