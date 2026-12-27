package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

// The CLI runs against the fake API from client_webhook_test.go. These tests
// need no database.

const cliSecretValue = "tok-CLI-value-7d31"

func runSecretCLI(stdin string, args ...string) (int, string, string) {
	var out, errb bytes.Buffer
	code := runSecret(args, strings.NewReader(stdin), &out, &errb)
	return code, out.String(), errb.String()
}

func TestSecretCLIList(t *testing.T) {
	fa := setupCLI(t, func(n int, w http.ResponseWriter, r *http.Request, body string) {
		jsonAnswer(w, http.StatusOK, map[string]any{"owner": true, "secrets": []map[string]string{
			{"name": "API_KEY", "created_at": "2026-12-01T00:00:00Z", "updated_at": "2026-12-02T00:00:00Z"},
		}})
	})
	code, out, errs := runSecretCLI("", "list", "demo")
	if code != 0 || errs != "" {
		t.Fatalf("exit %d, stderr %q", code, errs)
	}
	if got := fa.last(t); got.method != http.MethodGet || got.path != "/api/repos/demo/secrets" || got.auth != "Bearer tok-test-123" {
		t.Fatalf("request: %+v", got)
	}
	if !strings.HasPrefix(out, "API_KEY\t") || strings.Contains(out, "value") {
		t.Fatalf("plain list: %q", out)
	}
	if code, out, _ := runSecretCLI("", "list", "demo", "--json"); code != 0 || !strings.Contains(out, `"secrets"`) {
		t.Fatalf("json list: %d %q", code, out)
	}
}

func TestSecretCLIGetOwnerValue(t *testing.T) {
	fa := setupCLI(t, func(n int, w http.ResponseWriter, r *http.Request, body string) {
		jsonAnswer(w, http.StatusOK, map[string]string{"name": "API_KEY", "value": cliSecretValue})
	})
	code, out, _ := runSecretCLI("", "get", "demo", "API_KEY")
	if code != 0 || out != cliSecretValue+"\n" {
		t.Fatalf("get: %d %q", code, out)
	}
	got := fa.last(t)
	if got.method != http.MethodGet || got.path != "/api/repos/demo/secrets/API_KEY/value" {
		t.Fatalf("request: %+v", got)
	}
	if code, out, _ := runSecretCLI("", "get", "demo", "API_KEY", "--json"); code != 0 || !strings.Contains(out, `"value"`) {
		t.Fatalf("get --json: %d %q", code, out)
	}
}

func TestSecretCLIGetRefusedExitsOne(t *testing.T) {
	setupCLI(t, func(n int, w http.ResponseWriter, r *http.Request, body string) {
		jsonAnswer(w, http.StatusForbidden, map[string]string{"error": "only the repo owner can read or change secret values"})
	})
	code, out, errs := runSecretCLI("", "get", "demo", "API_KEY")
	if code != 1 || out != "" || !strings.Contains(errs, "only the repo owner") {
		t.Fatalf("refused get: %d out=%q err=%q", code, out, errs)
	}
}

func TestSecretCLISetReadsStdinAndNeverArgs(t *testing.T) {
	fa := setupCLI(t, func(n int, w http.ResponseWriter, r *http.Request, body string) {
		jsonAnswer(w, http.StatusOK, map[string]string{"name": "API_KEY", "action": "rotated", "updated_at": "2026-12-26T00:00:00Z"})
	})
	code, out, errs := runSecretCLI(cliSecretValue+"\n", "set", "demo", "API_KEY")
	if code != 0 || errs != "" {
		t.Fatalf("set: %d %q", code, errs)
	}
	if !strings.Contains(out, "API_KEY\trotated\t") {
		t.Fatalf("plain set: %q", out)
	}
	got := fa.last(t)
	if got.method != http.MethodPut || got.path != "/api/repos/demo/secrets/API_KEY" {
		t.Fatalf("request: %+v", got)
	}
	var sent map[string]string
	if err := json.Unmarshal([]byte(got.body), &sent); err != nil || sent["value"] != cliSecretValue {
		t.Fatalf("body does not carry the stdin value without its newline: %q", got.body)
	}
	if got.query != "" || strings.Contains(got.path, cliSecretValue) {
		t.Fatal("value reached the URL")
	}
}

func TestSecretCLISetRejectsEmptyAndBadArgs(t *testing.T) {
	fa := setupCLI(t, nil)
	cases := []struct {
		stdin string
		args  []string
	}{
		{"", []string{"set", "demo", "API_KEY"}},
		{"\n", []string{"set", "demo", "API_KEY"}},
		{"x", []string{"set", "demo", "1BAD"}},
		{"x", []string{"set", "demo"}},
		{"x", []string{"set", "demo", "API_KEY", cliSecretValue}},
		{"x", []string{"get", "bad/repo", "API_KEY"}},
		{"x", []string{"frobnicate"}},
		{"x", []string{}},
	}
	for _, c := range cases {
		code, _, errs := runSecretCLI(c.stdin, c.args...)
		if code != 2 {
			t.Errorf("%v: exit %d, want 2 (stderr %q)", c.args, code, errs)
		}
		if strings.Contains(errs, cliSecretValue) {
			t.Errorf("%v: value echoed in an error", c.args)
		}
	}
	if len(fa.reqs) != 0 {
		t.Fatalf("usage errors reached the API: %d requests", len(fa.reqs))
	}
}

func TestSecretCLIDelete(t *testing.T) {
	fa := setupCLI(t, nil)
	code, out, _ := runSecretCLI("", "delete", "demo", "API_KEY", "--json")
	if code != 0 || !strings.Contains(out, `"deleted":true`) {
		t.Fatalf("delete: %d %q", code, out)
	}
	if got := fa.last(t); got.method != http.MethodDelete || got.path != "/api/repos/demo/secrets/API_KEY" {
		t.Fatalf("request: %+v", got)
	}
}

func TestSecretCLIServerErrorExitsOne(t *testing.T) {
	setupCLI(t, func(n int, w http.ResponseWriter, r *http.Request, body string) {
		jsonAnswer(w, http.StatusServiceUnavailable, map[string]string{"error": "secrets are not configured on this server"})
	})
	code, _, errs := runSecretCLI("x", "set", "demo", "API_KEY")
	if code != 1 || !strings.Contains(errs, "not configured") {
		t.Fatalf("exit %d, stderr %q", code, errs)
	}
}

func TestSecretCLIDispatchFromClient(t *testing.T) {
	setupCLI(t, func(n int, w http.ResponseWriter, r *http.Request, body string) {
		jsonAnswer(w, http.StatusOK, map[string]any{"owner": false, "secrets": []any{}})
	})
	var out, errb bytes.Buffer
	if code := runClient([]string{"secret", "list", "demo"}, &out, &errb); code != 0 {
		t.Fatalf("dispatch: %d %q", code, errb.String())
	}
}
