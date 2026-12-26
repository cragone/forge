package main

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

// Fixtures made with ssh-keygen. The fingerprints are what ssh-keygen -lf
// prints, so the parser is checked against the real tool.
const (
	fixtureEd25519   = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIEcMVASwmQsRXiy5nP8BWmqSx3jY9mg2OsvkDq1K4q3B fixture"
	fixtureEd25519FP = "SHA256:magBWJxUSV5JAkYAPRUq+QUrxi4/UMIz6Rq1aKhtks0"
	fixtureECDSA     = "ecdsa-sha2-nistp256 AAAAE2VjZHNhLXNoYTItbmlzdHAyNTYAAAAIbmlzdHAyNTYAAABBBJ55PUf+mPF2NdWH792pp8u0QL4mVxdLCabZKklEZgVF3wlVeB3kp4SklEApEd03X3D4vWTonj3O655ZiImeEqQ= fixture"
	fixtureECDSAFP   = "SHA256:42RXt1Ja3LR4JeCZ+3zrCz2+Zmbv2nBGOGIMQ1cXRxo"
)

// wire encodes SSH wire-format strings for building test keys.
func wire(parts ...[]byte) []byte {
	var out []byte
	for _, p := range parts {
		var n [4]byte
		binary.BigEndian.PutUint32(n[:], uint32(len(p)))
		out = append(out, n[:]...)
		out = append(out, p...)
	}
	return out
}

func authLine(typ string, blob []byte) string {
	return typ + " " + base64.StdEncoding.EncodeToString(blob)
}

func ed25519Line(t *testing.T) string {
	t.Helper()
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return authLine("ssh-ed25519", wire([]byte("ssh-ed25519"), pub))
}

func ecdsaLine(t *testing.T, name string, c elliptic.Curve) string {
	t.Helper()
	k, err := ecdsa.GenerateKey(c, rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pt, err := k.PublicKey.ECDH()
	if err != nil {
		t.Fatal(err)
	}
	return authLine("ecdsa-sha2-"+name, wire([]byte("ecdsa-sha2-"+name), []byte(name), pt.Bytes()))
}

func rsaLine(t *testing.T, bits int) string {
	t.Helper()
	k, err := rsa.GenerateKey(rand.Reader, bits)
	if err != nil {
		t.Fatal(err)
	}
	e := big.NewInt(int64(k.E)).Bytes()
	return authLine("ssh-rsa", wire([]byte("ssh-rsa"), e, k.N.Bytes()))
}

func TestParseSSHPublicKeyFixtures(t *testing.T) {
	for _, tc := range []struct{ line, fp, typ string }{
		{fixtureEd25519, fixtureEd25519FP, "ssh-ed25519"},
		{fixtureECDSA, fixtureECDSAFP, "ecdsa-sha2-nistp256"},
	} {
		got, err := parseSSHPublicKey(tc.line)
		if err != nil {
			t.Fatalf("%s: %v", tc.typ, err)
		}
		if got.Fingerprint != tc.fp || got.Type != tc.typ {
			t.Errorf("got %+v, want fingerprint %s type %s", got, tc.fp, tc.typ)
		}
		if strings.Contains(got.PublicKey, "fixture") {
			t.Errorf("comment kept in stored key: %q", got.PublicKey)
		}
	}
}

func TestParseSSHPublicKeyAcceptsTypes(t *testing.T) {
	if _, err := parseSSHPublicKey(fixtureEd25519 + "\n"); err != nil {
		t.Errorf("key file with trailing newline rejected: %v", err)
	}
	good := []string{
		ed25519Line(t),
		ecdsaLine(t, "nistp256", elliptic.P256()),
		ecdsaLine(t, "nistp384", elliptic.P384()),
		ecdsaLine(t, "nistp521", elliptic.P521()),
		rsaLine(t, 2048),
		rsaLine(t, 3072),
	}
	for _, line := range good {
		if _, err := parseSSHPublicKey(line + " me@laptop"); err != nil {
			t.Errorf("rejected valid key %q: %v", line[:20], err)
		}
	}
}

func TestParseSSHPublicKeyRejects(t *testing.T) {
	ed := ed25519Line(t)
	// Point not on the curve: all-zero uncompressed point.
	offCurve := authLine("ecdsa-sha2-nistp256", wire([]byte("ecdsa-sha2-nistp256"), []byte("nistp256"), append([]byte{4}, make([]byte, 64)...)))
	// Wrong curve name inside the blob.
	wrongCurve := authLine("ecdsa-sha2-nistp256", wire([]byte("ecdsa-sha2-nistp256"), []byte("nistp384"), []byte{4}))
	// Type in the line does not match the blob.
	mismatch := strings.Replace(ed, "ssh-ed25519", "ssh-rsa", 1)
	// Trailing bytes after the key fields.
	trailing := authLine("ssh-ed25519", append(wire([]byte("ssh-ed25519"), make([]byte, 32)), 0xff))
	// Ed25519 key of the wrong length.
	shortEd := authLine("ssh-ed25519", wire([]byte("ssh-ed25519"), make([]byte, 31)))
	cases := map[string]string{
		"empty":            "",
		"type only":        "ssh-ed25519",
		"unknown type":     "ssh-dss " + strings.Fields(ed)[1],
		"security key":     "sk-ssh-ed25519@openssh.com " + strings.Fields(ed)[1],
		"bad base64":       "ssh-ed25519 not*base64!",
		"type mismatch":    mismatch,
		"off-curve point":  offCurve,
		"wrong curve name": wrongCurve,
		"trailing bytes":   trailing,
		"short ed25519":    shortEd,
		"rsa 1024":         rsaLine(t, 1024),
		"newline injected": ed + "\nssh-ed25519 AAAA",
		"carriage return":  ed + "\rx",
		"NUL byte":         ed + "\x00",
		"too long":         ed + strings.Repeat(" c", maxSSHKeyBytes),
	}
	for name, line := range cases {
		if _, err := parseSSHPublicKey(line); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// sshKeysServer runs the real router against a test database. It needs
// FORGE_TEST_DSN and is skipped otherwise.
func sshKeysServer(t *testing.T) (*server, *gorm.DB) {
	t.Helper()
	dsn := os.Getenv("FORGE_TEST_DSN")
	if dsn == "" {
		t.Skip("FORGE_TEST_DSN not set")
	}
	db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := migrate(db); err != nil {
		t.Fatal(err)
	}
	if err := db.Exec("TRUNCATE users, repos RESTART IDENTITY CASCADE").Error; err != nil {
		t.Fatal(err)
	}
	return &server{db: db, reposDir: t.TempDir()}, db
}

func TestSSHKeyAPI(t *testing.T) {
	s, db := sshKeysServer(t)
	srv := httptest.NewServer(s.routes())
	defer srv.Close()

	alice, err := newUser(db, "alice")
	if err != nil {
		t.Fatal(err)
	}
	bob, err := newUser(db, "bob")
	if err != nil {
		t.Fatal(err)
	}
	carol, err := newUser(db, "carol")
	if err != nil {
		t.Fatal(err)
	}
	db.Exec("UPDATE users SET is_admin = true WHERE name = 'carol'")

	do := func(method, path, token, body string) (int, []byte) {
		t.Helper()
		req, _ := http.NewRequest(method, srv.URL+path, strings.NewReader(body))
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		req.Header.Set("Content-Type", "application/json")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		var buf bytes.Buffer
		buf.ReadFrom(res.Body)
		return res.StatusCode, buf.Bytes()
	}
	post := func(token, key string) (int, []byte) {
		b, _ := json.Marshal(map[string]string{"public_key": key})
		return do(http.MethodPost, "/api/users/alice/ssh-keys", token, string(b))
	}

	if code, _ := do(http.MethodGet, "/api/users/alice/ssh-keys", "", ""); code != http.StatusUnauthorized {
		t.Fatalf("anonymous list: %d, want 401", code)
	}
	if code, body := post(alice, fixtureEd25519); code != http.StatusCreated {
		t.Fatalf("add: %d %s", code, body)
	} else {
		var k SSHKey
		json.Unmarshal(body, &k)
		if k.Fingerprint != fixtureEd25519FP || k.KeyType != "ssh-ed25519" {
			t.Fatalf("add answer: %+v", k)
		}
	}
	if code, body := post(alice, fixtureEd25519); code != http.StatusConflict {
		t.Fatalf("duplicate for owner: %d %s, want 409", code, body)
	}
	if code, _ := post(bob, fixtureEd25519); code != http.StatusForbidden {
		t.Fatalf("bob adds to alice: %d, want 403", code)
	}
	if code, _ := post(alice, "ssh-dss AAAA"); code != http.StatusBadRequest {
		t.Fatalf("invalid key: %d, want 400", code)
	}
	if code, _ := do(http.MethodPost, "/api/users/alice/ssh-keys", alice, `{"public_key":`); code != http.StatusBadRequest {
		t.Fatalf("bad JSON: %d, want 400", code)
	}
	if code, _ := do(http.MethodGet, "/api/users/alice/ssh-keys", bob, ""); code != http.StatusForbidden {
		t.Fatalf("bob lists alice: %d, want 403", code)
	}
	if code, _ := do(http.MethodGet, "/api/users/nobody/ssh-keys", alice, ""); code != http.StatusNotFound {
		t.Fatalf("unknown user: %d, want 404", code)
	}
	if code, _ := do(http.MethodGet, "/api/users/bad%20name/ssh-keys", alice, ""); code != http.StatusBadRequest {
		t.Fatalf("bad user name: %d, want 400", code)
	}

	code, body := do(http.MethodGet, "/api/users/alice/ssh-keys", alice, "")
	if code != http.StatusOK || !strings.Contains(string(body), fixtureEd25519FP) {
		t.Fatalf("owner list: %d %s", code, body)
	}
	var keys []SSHKey
	json.Unmarshal(body, &keys)
	if len(keys) != 1 {
		t.Fatalf("owner list has %d keys, want 1", len(keys))
	}
	if code, _ := do(http.MethodGet, "/api/users/alice/ssh-keys", carol, ""); code != http.StatusOK {
		t.Fatalf("admin list: %d, want 200", code)
	}

	// Alice's key is refused for bob too: fingerprints are unique across users.
	bobOwn, _ := json.Marshal(map[string]string{"public_key": ed25519Line(t)})
	if code, _ := do(http.MethodPost, "/api/users/bob/ssh-keys", bob, string(bobOwn)); code != http.StatusCreated {
		t.Fatalf("bob adds own key: %d, want 201", code)
	}
	b, _ := json.Marshal(map[string]string{"public_key": fixtureEd25519})
	if code, _ := do(http.MethodPost, "/api/users/bob/ssh-keys", bob, string(b)); code != http.StatusConflict {
		t.Fatalf("bob adds alice's key: %d, want 409", code)
	}

	id := keys[0].ID
	rm := fmt.Sprintf("/api/users/alice/ssh-keys/%d", id)
	if code, _ := do(http.MethodDelete, rm, bob, ""); code != http.StatusForbidden {
		t.Fatalf("bob removes alice's key: %d, want 403", code)
	}
	if code, _ := do(http.MethodDelete, "/api/users/alice/ssh-keys/abc", alice, ""); code != http.StatusBadRequest {
		t.Fatalf("bad key id: %d, want 400", code)
	}
	if code, _ := do(http.MethodDelete, rm, carol, ""); code != http.StatusNoContent {
		t.Fatalf("admin removes: %d, want 204", code)
	}
	if code, _ := do(http.MethodDelete, rm, alice, ""); code != http.StatusNotFound {
		t.Fatalf("remove again: %d, want 404", code)
	}
	// After removal the key can be added again.
	if code, _ := post(alice, fixtureEd25519); code != http.StatusCreated {
		t.Fatalf("re-add after removal: %d, want 201", code)
	}
}
