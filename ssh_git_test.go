package main

import (
	"bytes"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"
)

func TestParseGitCommand(t *testing.T) {
	ok := map[string][2]string{
		"git-upload-pack 'demo.git'":     {"git-upload-pack", "demo"},
		"git-receive-pack '/demo.git'":   {"git-receive-pack", "demo"},
		"git-upload-pack demo":           {"git-upload-pack", "demo"},
		"git-receive-pack '/my-repo.v2'": {"git-receive-pack", "my-repo.v2"},
	}
	for in, want := range ok {
		verb, repo, err := parseGitCommand(in)
		if err != nil || verb != want[0] || repo != want[1] {
			t.Errorf("parseGitCommand(%q) = (%q, %q, %v), want (%q, %q)", in, verb, repo, err, want[0], want[1])
		}
	}
	bad := []string{
		"",
		"git-upload-pack",
		"git-upload-pack ",
		"git-upload-pack  'demo.git'",
		"git-upload-pack 'demo.git' extra",
		"ls",
		"sh -c id",
		"git-upload-pack ../etc.git",
		"git-upload-pack '/etc/passwd'",
		"git-upload-pack 'a;id'",
		"git-upload-pack 'a$(id)'",
		"git-upload-pack 'a`id`'",
		"git-upload-pack '--upload-pack=evil'",
		"git-upload-pack 'a b.git'",
		"git-upload-pack 'demo.git\n'",
		"git-upload-pack 'demo'x'",
	}
	for _, in := range bad {
		if _, _, err := parseGitCommand(in); err == nil {
			t.Errorf("parseGitCommand(%q) accepted", in)
		}
	}
}

func TestSSHAuthorizedKeysLine(t *testing.T) {
	// Without a database nothing can match, so the guard checks run first.
	var out bytes.Buffer
	if err := sshAuthorizedKeys(nil, "forge", "/bin/shell", "other", "ssh-ed25519", "AAAA", &out); err != nil || out.Len() != 0 {
		t.Fatalf("other login name: err %v, out %q", err, out.String())
	}
	if err := sshAuthorizedKeys(nil, "forge", "relative/shell", "forge", "ssh-ed25519", "AAAA", &out); err == nil {
		t.Fatal("relative shell path accepted")
	}
	if err := sshAuthorizedKeys(nil, "forge", "/bin/sh\"x", "forge", "ssh-ed25519", "AAAA", &out); err == nil {
		t.Fatal("shell path with a quote accepted")
	}
	if err := sshAuthorizedKeys(nil, "forge", "/bin/shell", "forge", "ssh-ed25519", "not-base64!", &out); err != nil || out.Len() != 0 {
		t.Fatalf("malformed key: err %v, out %q", err, out.String())
	}
}

// sshDB returns a migrated test database, or skips without FORGE_TEST_DSN.
func sshDB(t *testing.T) *gorm.DB {
	t.Helper()
	_, db := sshKeysServer(t)
	return db
}

func TestSSHAccessAgainstDatabase(t *testing.T) {
	db := sshDB(t)
	_, err := newUser(db, "alice")
	if err != nil {
		t.Fatal(err)
	}
	_, err = newUser(db, "bob")
	if err != nil {
		t.Fatal(err)
	}
	var aliceRow, bobRow User
	db.Where("name = ?", "alice").First(&aliceRow)
	db.Where("name = ?", "bob").First(&bobRow)

	pk, err := parseSSHPublicKey(fixtureEd25519)
	if err != nil {
		t.Fatal(err)
	}
	key := SSHKey{UserID: aliceRow.ID, Fingerprint: pk.Fingerprint, KeyType: pk.Type, PublicKey: pk.PublicKey}
	if err := db.Create(&key).Error; err != nil {
		t.Fatal(err)
	}
	parts := strings.Fields(pk.PublicKey)

	var out bytes.Buffer
	if err := sshAuthorizedKeys(db, "forge", "/bin/shell", "forge", parts[0], parts[1], &out); err != nil {
		t.Fatal(err)
	}
	want := "restrict,command=\"/bin/shell --key-id " + strconv.FormatUint(uint64(key.ID), 10) + "\" " + pk.PublicKey + "\n"
	if out.String() != want {
		t.Fatalf("authorized line:\n got %q\nwant %q", out.String(), want)
	}

	// A disabled user's keys are not offered.
	db.Model(&User{}).Where("id = ?", aliceRow.ID).Update("disabled_at", gorm.Expr("now()"))
	out.Reset()
	if err := sshAuthorizedKeys(db, "forge", "/bin/shell", "forge", parts[0], parts[1], &out); err != nil || out.Len() != 0 {
		t.Fatalf("disabled user: err %v, out %q", err, out.String())
	}
	db.Model(&User{}).Where("id = ?", aliceRow.ID).Update("disabled_at", nil)

	// Git access: the command is authorized before anything runs. A key
	// that is not registered, a bad command, and a missing repo are refused.
	reposDir := t.TempDir()
	if out, err := exec.Command("git", "init", "--bare", "-q", filepath.Join(reposDir, "pub.git")).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v %s", err, out)
	}
	if out, err := exec.Command("git", "init", "--bare", "-q", filepath.Join(reposDir, "priv.git")).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v %s", err, out)
	}
	db.Create(&Repo{Name: "pub", OwnerID: aliceRow.ID, Description: "", CreatedAt: time.Now()})
	db.Create(&Repo{Name: "priv", OwnerID: aliceRow.ID, Private: true, Description: "", CreatedAt: time.Now()})

	var stderr bytes.Buffer
	run := func(keyID uint, orig string) int {
		stderr.Reset()
		return sshGitShell(db, reposDir, keyID, orig, "", strings.NewReader(""), &bytes.Buffer{}, &stderr)
	}
	if code := run(key.ID, ""); code != 1 || !strings.Contains(stderr.String(), "not a shell") {
		t.Fatalf("shell request: code %d, stderr %q", code, stderr.String())
	}
	if code := run(key.ID, "git-upload-pack '../x'"); code != 1 {
		t.Fatalf("traversal: code %d, want 1", code)
	}
	if code := run(999, "git-upload-pack 'pub.git'"); code != 1 {
		t.Fatalf("unknown key id: code %d, want 1", code)
	}
	if code := run(key.ID, "git-upload-pack 'missing.git'"); code != 1 || !strings.Contains(stderr.String(), "repo not found") {
		t.Fatalf("missing repo: code %d, stderr %q", code, stderr.String())
	}
	// Bob has no access to alice's private repo: it looks absent to him.
	bobKey := SSHKey{UserID: bobRow.ID, Fingerprint: "SHA256:bobkey", KeyType: "ssh-ed25519", PublicKey: "ssh-ed25519 AAAA"}
	db.Create(&bobKey)
	if code := run(bobKey.ID, "git-upload-pack 'priv.git'"); code != 1 || !strings.Contains(stderr.String(), "repo not found") {
		t.Fatalf("private read by non-member: code %d, stderr %q", code, stderr.String())
	}
	if code := run(bobKey.ID, "git-receive-pack 'pub.git'"); code != 1 || !strings.Contains(stderr.String(), "no push access") {
		t.Fatalf("push by non-member: code %d, stderr %q", code, stderr.String())
	}
	// A disabled user is refused even with a valid key.
	db.Model(&User{}).Where("id = ?", bobRow.ID).Update("disabled_at", gorm.Expr("now()"))
	if code := run(bobKey.ID, "git-upload-pack 'pub.git'"); code != 1 {
		t.Fatalf("disabled user: code %d, want 1", code)
	}
	// Alice is allowed through: git runs. With no protocol input it fails on
	// its own, so the check is that forge's refusal text is absent.
	run(key.ID, "git-upload-pack 'priv.git'")
	if strings.Contains(stderr.String(), "forge:") {
		t.Fatalf("owner read refused: stderr %q", stderr.String())
	}
}
