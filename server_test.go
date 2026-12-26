package main

import "testing"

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
