package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestParseAuthMode(t *testing.T) {
	for raw, want := range map[string]string{"": authExternal, "external": authExternal, "forge": authForge} {
		if got, err := parseAuthMode(raw); err != nil || got != want {
			t.Errorf("parseAuthMode(%q) = %q, %v, want %q", raw, got, err, want)
		}
	}
	for _, raw := range []string{"Forge", "none", "forge "} {
		if _, err := parseAuthMode(raw); err == nil {
			t.Errorf("parseAuthMode(%q) accepted", raw)
		}
	}
}

func TestPasswordHash(t *testing.T) {
	h, err := hashPassword("correct horse battery")
	if err != nil {
		t.Fatal(err)
	}
	if !checkPassword(h, "correct horse battery") || checkPassword(h, "wrong horse battery") {
		t.Fatal("password check is wrong")
	}
	for _, bad := range []string{"", "x", "pbkdf2-sha256$0$AA$AA", "pbkdf2-sha256$1$AA$", "other$1$AA$AA"} {
		if checkPassword(bad, "") {
			t.Errorf("malformed hash %q matched", bad)
		}
	}
}

func TestForgeLoginGatePaths(t *testing.T) {
	s := &server{publicHostname: testPublicHost}
	s.authn = newForgeAuth(s)
	r := gateEngine(s)
	// With no session cookie the gate never reads the database.
	for _, p := range []string{"/login", "/login/", "/login?rd=%2Fr%2Fx", "/api/auth", "/api/session", "/healthz"} {
		if rec := doGet(t, r, p, ""); rec.Code != http.StatusOK {
			t.Errorf("%s: %d, want 200", p, rec.Code)
		}
	}
	for _, p := range []string{"/api/repos", "/api/session/logout", "/git/demo.git/info/refs",
		"/git/demo.git/../../login", "/api/repos/../session"} {
		if rec := doGet(t, r, p, ""); rec.Code != http.StatusUnauthorized && rec.Code != http.StatusFound {
			t.Errorf("%s: %d, want it gated", p, rec.Code)
		}
	}
	rec := doGet(t, r, "/r/demo?x=1", "")
	if got := rec.Header().Get("Location"); rec.Code != http.StatusFound || got != "/login?rd=%2Fr%2Fdemo%3Fx%3D1" {
		t.Errorf("redirect: %d %q", rec.Code, got)
	}
	// git needs the Basic challenge. The UI must not get it.
	if doGet(t, r, "/git/demo.git/info/refs", "").Header().Get("WWW-Authenticate") == "" {
		t.Error("git got no Basic challenge")
	}
	if doGet(t, r, "/api/repos", "").Header().Get("WWW-Authenticate") != "" {
		t.Error("the API sent a Basic challenge")
	}
}

func TestForgeLogin(t *testing.T) {
	db := idTestDB(t)
	s := &server{db: db, reposDir: t.TempDir()}
	s.authn = newForgeAuth(s)
	srv := httptest.NewServer(s.routes())
	t.Cleanup(srv.Close)
	tokens := map[string]string{}
	for _, name := range []string{"alice", "bob", "carol"} {
		tok, err := newUser(db, name)
		if err != nil {
			t.Fatal(err)
		}
		tokens[name] = tok
	}

	cli := func(stdin string, args ...string) (int, string) {
		var out, errOut bytes.Buffer
		code := runPassword(db, append([]string{"password"}, args...), strings.NewReader(stdin), &out, &errOut)
		return code, out.String()
	}
	const alicePass = "alice's long password"
	if code, out := cli(alicePass+"\n", "set", "alice"); code != 0 || strings.Contains(out, alicePass) {
		t.Fatalf("set: %d %q", code, out)
	}
	code, out := cli("", "set", "bob", "--generate", "--json")
	var gen struct{ Password string }
	if err := json.Unmarshal([]byte(out), &gen); code != 0 || err != nil || len(gen.Password) < minPasswordLen {
		t.Fatalf("generate: %d %q", code, out)
	}
	for _, tc := range []struct {
		want  int
		stdin string
		args  []string
	}{
		{1, "short", []string{"set", "alice"}},
		{1, "", []string{"set", "alice"}},
		{1, strings.Repeat("x", maxPasswordLen+50), []string{"set", "alice"}},
		{1, alicePass, []string{"set", "nobody"}},
		{1, "", []string{"clear", "carol"}},
		{2, "", []string{"set"}},
		{2, "", []string{"clear", "alice", "--generate"}},
		{2, "", []string{"show", "alice"}},
	} {
		if code, _ := cli(tc.stdin, tc.args...); code != tc.want {
			t.Errorf("%v: exit %d, want %d", tc.args, code, tc.want)
		}
	}
	var row UserPassword
	if err := db.First(&row).Error; err != nil || strings.Contains(row.Hash, alicePass) {
		t.Fatalf("stored row: %v", err)
	}

	do := func(method, path, body, cookie, token, origin string) *http.Response {
		t.Helper()
		req, _ := http.NewRequest(method, srv.URL+path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", origin)
		if cookie != "" {
			req.Header.Set("Cookie", sessionCookie+"="+cookie)
		}
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { res.Body.Close() })
		return res
	}
	signIn := func(user, pass string) (int, string) {
		t.Helper()
		b, _ := json.Marshal(map[string]string{"user": user, "password": pass})
		res := do(http.MethodPost, "/api/session", string(b), "", "", srv.URL)
		for _, c := range res.Cookies() {
			if c.Name == sessionCookie {
				return res.StatusCode, c.Value
			}
		}
		return res.StatusCode, ""
	}
	get := func(path, cookie, token string) int {
		t.Helper()
		return do(http.MethodGet, path, "", cookie, token, srv.URL).StatusCode
	}

	if got := get("/api/repos", "", ""); got != http.StatusUnauthorized {
		t.Fatalf("anonymous read: %d", got)
	}
	if got := get("/api/repos", "", tokens["alice"]); got != http.StatusOK {
		t.Fatalf("token read: %d", got)
	}
	status, cookie := signIn("alice", alicePass)
	if status != http.StatusCreated || cookie == "" {
		t.Fatalf("sign in: %d", status)
	}
	if got := get("/api/repos", cookie, ""); got != http.StatusOK {
		t.Fatalf("session read: %d", got)
	}
	if status, _ := signIn("bob", gen.Password); status != http.StatusCreated {
		t.Fatalf("generated password: %d", status)
	}

	// Another site cannot sign a browser in.
	body := fmt.Sprintf(`{"user":"alice","password":%q}`, alicePass)
	if res := do(http.MethodPost, "/api/session", body, "", "", "https://evil.example"); res.StatusCode != http.StatusForbidden {
		t.Fatalf("cross-site sign in: %d", res.StatusCode)
	}

	// Every refusal looks the same and sets no cookie.
	if err := setDisabled(db, "bob", true); err != nil {
		t.Fatal(err)
	}
	for _, tc := range [][2]string{{"alice", "wrong password!"}, {"nobody", alicePass}, {"carol", alicePass},
		{"bob", gen.Password}, {"alice", tokens["alice"]}, {"../alice", alicePass}} {
		if status, c := signIn(tc[0], tc[1]); status != http.StatusUnauthorized || c != "" {
			t.Errorf("sign in as %s: %d, want 401 and no cookie", tc[0], status)
		}
	}

	// A new password ends the old sessions and replaces the old password.
	if code, _ := cli("another long password", "set", "alice"); code != 0 {
		t.Fatal("could not change the password")
	}
	if got := get("/api/repos", cookie, ""); got != http.StatusUnauthorized {
		t.Fatalf("old session after a password change: %d", got)
	}
	if status, _ := signIn("alice", alicePass); status != http.StatusUnauthorized {
		t.Fatalf("old password: %d", status)
	}
	if status, _ := signIn("alice", "another long password"); status != http.StatusCreated {
		t.Fatalf("new password: %d", status)
	}
	if code, _ := cli("", "clear", "alice"); code != 0 {
		t.Fatal("could not clear the password")
	}
	if status, _ := signIn("alice", "another long password"); status != http.StatusUnauthorized {
		t.Fatalf("cleared password: %d", status)
	}

	// Too many failures from one address stop further attempts.
	for range tokenFailLimit {
		s.authn.(*forgeAuth).fails.fail("127.0.0.1")
	}
	if status, _ := signIn("alice", "another long password"); status != http.StatusTooManyRequests {
		t.Fatalf("over the limit: %d", status)
	}
}

// The default mode must not accept passwords, even for a user who has one.
func TestExternalModeIgnoresPasswords(t *testing.T) {
	db := idTestDB(t)
	if _, err := newUser(db, "alice"); err != nil {
		t.Fatal(err)
	}
	if err := setPassword(db, "alice", "a long enough password"); err != nil {
		t.Fatal(err)
	}
	s := &server{db: db, reposDir: t.TempDir()}
	srv := httptest.NewServer(s.routes())
	t.Cleanup(srv.Close)
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/session",
		strings.NewReader(`{"user":"alice","password":"a long enough password"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", srv.URL)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusForbidden {
		t.Fatalf("password in external mode: %d, want 403", res.StatusCode)
	}
}
