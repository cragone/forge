package main

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
)

func TestRepoFromGitPath(t *testing.T) {
	cases := []struct {
		path string
		want string
		ok   bool
	}{
		{"/demo.git/info/refs", "demo", true},
		{"/demo.git/git-receive-pack", "demo", true},
		{"/demo.git", "demo", true},
		{"/demo/info/refs", "", false},        // missing .git suffix
		{"/../etc.git/info", "", false},       // traversal attempt
		{"/.hidden.git/info/refs", "", false}, // name must start alphanumeric
		{"/a/b.git/info/refs", "", false},     // only first segment counts
		{"/" + string(make([]byte, 3)) + ".git", "", false},
		{"", "", false},
	}
	for _, tc := range cases {
		got, ok := repoFromGitPath(tc.path)
		if got != tc.want || ok != tc.ok {
			t.Errorf("repoFromGitPath(%q) = (%q, %v), want (%q, %v)", tc.path, got, ok, tc.want, tc.ok)
		}
	}
}

func TestNameRe(t *testing.T) {
	valid := []string{"demo", "my-repo", "a.b_c", "R1"}
	invalid := []string{"", ".hidden", "-dash", "has space", "slash/name", "..", "a/../b"}
	for _, v := range valid {
		if !nameRe.MatchString(v) {
			t.Errorf("nameRe rejected valid name %q", v)
		}
	}
	for _, v := range invalid {
		if nameRe.MatchString(v) {
			t.Errorf("nameRe accepted invalid name %q", v)
		}
	}
}

func TestHashTokenIsStableAndHex(t *testing.T) {
	a := hashToken("secret")
	b := hashToken("secret")
	if a != b {
		t.Fatalf("hashToken not deterministic: %q vs %q", a, b)
	}
	if len(a) != 64 {
		t.Fatalf("hashToken length = %d, want 64", len(a))
	}
	if hashToken("secret") == hashToken("Secret") {
		t.Fatal("different tokens produced the same hash")
	}
	if a == "secret" {
		t.Fatal("hashToken returned the token unchanged")
	}
}

func ginContextWithQuery(t *testing.T, rawQuery string) *gin.Context {
	t.Helper()
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodGet, "/?"+rawQuery, nil)
	return c
}

func TestCleanPath(t *testing.T) {
	cases := []struct {
		query string
		want  string
		ok    bool
	}{
		{"", "", true},
		{"path=src/x.go", "src/x.go", true},
		{"path=src/./x.go", "src/x.go", true},
		{"path=/etc/passwd", "", false},
		{"path=../secret", "", false},
		{"path=src/../../etc", "", false},
		{"path=a%3Ab", "", false}, // colon could select a different tree-ish
	}
	for _, tc := range cases {
		c := ginContextWithQuery(t, tc.query)
		got, ok := cleanPath(c)
		if got != tc.want || ok != tc.ok {
			t.Errorf("cleanPath(%q) = (%q, %v), want (%q, %v)", tc.query, got, ok, tc.want, tc.ok)
		}
	}
}

func TestRefValidation(t *testing.T) {
	cases := []struct {
		query string
		want  string
		ok    bool
	}{
		{"", "HEAD", true},
		{"ref=main", "main", true},
		{"ref=feature/login-2", "feature/login-2", true},
		{"ref=--upload-pack=evil", "", false},
		{"ref=-x", "", false},
		{"ref=a%20b", "", false},
	}
	for _, tc := range cases {
		c := ginContextWithQuery(t, tc.query)
		got, ok := ref(c)
		if got != tc.want || ok != tc.ok {
			t.Errorf("ref(%q) = (%q, %v), want (%q, %v)", tc.query, got, ok, tc.want, tc.ok)
		}
	}
}
