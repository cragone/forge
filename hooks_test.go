package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestMain answers the post-receive hook. installHooks points the hook at the
// running binary, which for tests is the test binary.
func TestMain(m *testing.M) {
	if len(os.Args) == 3 && os.Args[1] == "hook" {
		os.Exit(runHook(os.Args[2:], os.Stdin, os.Stderr))
	}
	if len(os.Args) > 1 && os.Args[1] == "ssh-git-shell" {
		os.Exit(runSSHHelper(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
	}
	os.Exit(m.Run())
}

func TestInstallHooksWritesExecutableScript(t *testing.T) {
	reposDir := t.TempDir()
	if err := installHooks(reposDir); err != nil {
		t.Fatal(err)
	}
	dir, err := hookDir(reposDir)
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(dir, "post-receive"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o755 {
		t.Fatalf("hook mode %v, want 0755", info.Mode().Perm())
	}
	body, err := os.ReadFile(filepath.Join(dir, "post-receive"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(body), "#!/bin/sh\nexec '") || !strings.HasSuffix(string(body), "' hook post-receive\n") {
		t.Fatalf("unexpected hook script %q", body)
	}
	// The hook directory must not be a valid repo name, so git over HTTP
	// never serves it.
	if _, ok := repoFromGitPath("/" + hookDirName + ".git/info/refs"); ok {
		t.Fatal("hook directory name passes repo name checks")
	}
}

func TestGitConfigEnvEncoding(t *testing.T) {
	got := gitConfigEnv([][2]string{{"http.receivepack", "true"}, hookPair("/srv/hooks")})
	want := []string{
		"GIT_CONFIG_COUNT=2",
		"GIT_CONFIG_KEY_0=http.receivepack", "GIT_CONFIG_VALUE_0=true",
		"GIT_CONFIG_KEY_1=core.hooksPath", "GIT_CONFIG_VALUE_1=/srv/hooks",
	}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestParseReceiveLines(t *testing.T) {
	zero := zeroSHA
	sha := strings.Repeat("a", 40)
	in := strings.Join([]string{
		zero + " " + sha + " refs/heads/main",
		sha + " " + zero + " refs/tags/v1",
		sha + " " + sha + " refs/notes/x", // not a branch or tag: skipped
		"",
	}, "\n")
	updates, err := parseReceiveLines(strings.NewReader(in))
	if err != nil {
		t.Fatal(err)
	}
	if len(updates) != 2 || updates[0].Ref != "refs/heads/main" || updates[0].Old != zero || updates[1].New != zero {
		t.Fatalf("unexpected updates %+v", updates)
	}
	for _, bad := range []string{
		"nothex " + sha + " refs/heads/main",
		sha + " " + sha,
		sha + " " + sha + " refs/heads/main extra",
	} {
		if _, err := parseReceiveLines(strings.NewReader(bad)); err == nil {
			t.Fatalf("accepted malformed line %q", bad)
		}
	}
}

func TestPostReceiveRefusesUnknownDirectory(t *testing.T) {
	dir := t.TempDir() // not named <repo>.git
	cmd := exec.Command(os.Args[0], "hook", "post-receive")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "FORGE_DSN=postgres://x@127.0.0.1:1/x", "FORGE_REPO=demo", "FORGE_ACTOR=alice")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err == nil {
		t.Fatal("hook ran in a directory that is not a repo")
	}
	if strings.Contains(stderr.String(), "postgres") {
		t.Fatalf("hook error leaked connection details: %q", stderr.String())
	}
}
