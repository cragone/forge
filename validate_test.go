package main

import (
	"net/http/httptest"
	"testing"
)

// Edge cases beyond server_test.go: encoded traversal, NUL bytes, and the
// push detection that decides whether a git request needs a token.

func TestCleanPathEdgeCases(t *testing.T) {
	cases := []struct {
		query string
		want  string
		ok    bool
	}{
		{"path=a%00b", "", false},         // NUL byte
		{"path=..%2F..%2Fetc", "", false}, // encoded traversal
		{"path=a/..%2Fb", "", false},
	}
	for _, tc := range cases {
		c := ginContextWithQuery(t, tc.query)
		got, ok := cleanPath(c)
		if got != tc.want || ok != tc.ok {
			t.Errorf("cleanPath(%q) = (%q, %v), want (%q, %v)", tc.query, got, ok, tc.want, tc.ok)
		}
	}
}

func TestIsPush(t *testing.T) {
	cases := []struct {
		target string
		want   bool
	}{
		{"/git/demo.git/info/refs?service=git-receive-pack", true},
		{"/git/demo.git/git-receive-pack", true},
		{"/git/demo.git/info/refs?service=git-upload-pack", false},
		{"/git/demo.git/git-upload-pack", false},
	}
	for _, tc := range cases {
		r := httptest.NewRequest("GET", tc.target, nil)
		if got := isPush(r); got != tc.want {
			t.Errorf("isPush(%q) = %v, want %v", tc.target, got, tc.want)
		}
	}
}
