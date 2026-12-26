package main

// SSH public keys: validation, fingerprints, and the API that adds, lists and
// removes them. Only the owner may add or list keys; the owner or an admin may
// remove one. The CLI is `forge ssh-key` (client_ssh_key.go).

import (
	"crypto/ecdh"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"math/big"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm/clause"
)

// maxSSHKeyBytes bounds the text of one public key. A 8192-bit RSA key is
// about 1.1 KiB in base64, so this leaves plenty of room.
const maxSSHKeyBytes = 16 << 10

// SSHKey is one public key of a user. The stored form has no comment.
type SSHKey struct {
	ID          uint      `gorm:"primaryKey" json:"id"`
	UserID      uint      `gorm:"not null" json:"-"`
	Fingerprint string    `gorm:"uniqueIndex;not null" json:"fingerprint"`
	KeyType     string    `gorm:"column:key_type;not null" json:"type"`
	PublicKey   string    `gorm:"not null" json:"public_key"`
	CreatedAt   time.Time `gorm:"not null" json:"created_at"`
}

func (SSHKey) TableName() string { return "ssh_keys" }

// sshKeyTypes are the key types forge accepts. Security-key (sk-*) types are
// not accepted yet.
var sshKeyTypes = map[string]string{
	"ssh-ed25519":         "",
	"ecdsa-sha2-nistp256": "nistp256",
	"ecdsa-sha2-nistp384": "nistp384",
	"ecdsa-sha2-nistp521": "nistp521",
	"ssh-rsa":             "",
}

const (
	minRSABits = 2048
	maxRSABits = 8192
)

var errInvalidSSHKey = errors.New("invalid SSH public key")

// parsedSSHKey is a validated key in its stored form.
type parsedSSHKey struct {
	Type        string
	PublicKey   string // "<type> <base64>", no comment
	Fingerprint string // "SHA256:<unpadded base64>", as ssh-keygen prints it
}

// parseSSHPublicKey validates one OpenSSH public key line ("<type> <base64>
// [comment]") and returns its normalized form and fingerprint. Anything that
// is not exactly one well-formed key is rejected, including embedded newlines
// and control characters.
func parseSSHPublicKey(in string) (parsedSSHKey, error) {
	if len(in) > maxSSHKeyBytes {
		return parsedSSHKey{}, errInvalidSSHKey
	}
	// A key file ends with a newline. Only the text inside it is checked.
	in = strings.TrimSpace(in)
	for _, r := range in {
		// Tabs and spaces separate fields. Any other control character,
		// including a newline, would make this more than one key.
		if unicode.IsControl(r) && r != '\t' {
			return parsedSSHKey{}, errInvalidSSHKey
		}
	}
	fields := strings.Fields(in)
	if len(fields) < 2 {
		return parsedSSHKey{}, errInvalidSSHKey
	}
	typ, b64 := fields[0], fields[1]
	curve, known := sshKeyTypes[typ]
	if !known {
		return parsedSSHKey{}, errInvalidSSHKey
	}
	blob, err := base64.StdEncoding.DecodeString(b64)
	if err != nil {
		return parsedSSHKey{}, errInvalidSSHKey
	}
	if err := checkKeyBlob(typ, curve, blob); err != nil {
		return parsedSSHKey{}, err
	}
	sum := sha256.Sum256(blob)
	return parsedSSHKey{
		Type:        typ,
		PublicKey:   typ + " " + b64,
		Fingerprint: "SHA256:" + base64.RawStdEncoding.EncodeToString(sum[:]),
	}, nil
}

// checkKeyBlob checks the SSH wire encoding of a public key blob: the leading
// type string, the key fields for that type, and no trailing bytes.
func checkKeyBlob(typ, curve string, blob []byte) error {
	r := wireReader{b: blob}
	if name, ok := r.str(); !ok || string(name) != typ {
		return errInvalidSSHKey
	}
	switch {
	case typ == "ssh-ed25519":
		pk, ok := r.str()
		if !ok || len(pk) != 32 {
			return errInvalidSSHKey
		}
	case strings.HasPrefix(typ, "ecdsa-"):
		name, ok := r.str()
		if !ok || string(name) != curve {
			return errInvalidSSHKey
		}
		pt, ok := r.str()
		if !ok {
			return errInvalidSSHKey
		}
		var c ecdh.Curve
		switch curve {
		case "nistp256":
			c = ecdh.P256()
		case "nistp384":
			c = ecdh.P384()
		case "nistp521":
			c = ecdh.P521()
		}
		// NewPublicKey checks that the point is on the curve.
		if _, err := c.NewPublicKey(pt); err != nil {
			return errInvalidSSHKey
		}
	case typ == "ssh-rsa":
		eb, ok := r.str()
		if !ok {
			return errInvalidSSHKey
		}
		nb, ok := r.str()
		if !ok {
			return errInvalidSSHKey
		}
		e := new(big.Int).SetBytes(eb)
		n := new(big.Int).SetBytes(nb)
		if e.Cmp(big.NewInt(3)) < 0 || e.Bit(0) == 0 {
			return errInvalidSSHKey
		}
		if n.BitLen() < minRSABits || n.BitLen() > maxRSABits {
			return errInvalidSSHKey
		}
	}
	if !r.done() {
		return errInvalidSSHKey
	}
	return nil
}

// wireReader reads SSH wire-format strings (uint32 length, then bytes).
type wireReader struct{ b []byte }

func (r *wireReader) str() ([]byte, bool) {
	if len(r.b) < 4 {
		return nil, false
	}
	n := int(uint32(r.b[0])<<24 | uint32(r.b[1])<<16 | uint32(r.b[2])<<8 | uint32(r.b[3]))
	r.b = r.b[4:]
	if n < 0 || n > len(r.b) {
		return nil, false
	}
	out := r.b[:n]
	r.b = r.b[n:]
	return out, true
}

func (r *wireReader) done() bool { return len(r.b) == 0 }

// sshKeyTarget loads the user named by :name and the caller. It writes the
// error response and reports false when either check fails.
func (s *server) sshKeyTarget(c *gin.Context) (target User, caller User, ok bool) {
	caller = c.MustGet("user").(User)
	name := c.Param("name")
	if !nameRe.MatchString(name) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid user name"})
		return User{}, User{}, false
	}
	if err := s.db.Where("name = ?", name).First(&target).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "user not found"})
		return User{}, User{}, false
	}
	return target, caller, true
}

// listSSHKeys returns a user's keys. Owner or admin only.
func (s *server) listSSHKeys(c *gin.Context) {
	target, caller, ok := s.sshKeyTarget(c)
	if !ok {
		return
	}
	if caller.ID != target.ID && !caller.IsAdmin {
		c.JSON(http.StatusForbidden, gin.H{"error": "not your keys"})
		return
	}
	var keys []SSHKey
	if err := s.db.Where("user_id = ?", target.ID).Order("id").Find(&keys).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not list keys"})
		return
	}
	c.JSON(http.StatusOK, keys)
}

// addSSHKey stores a key for the user. Only the owner may add a key to their
// own account. Duplicates (by fingerprint, for any user) get 409.
func (s *server) addSSHKey(c *gin.Context) {
	target, caller, ok := s.sshKeyTarget(c)
	if !ok {
		return
	}
	if caller.ID != target.ID {
		c.JSON(http.StatusForbidden, gin.H{"error": "only the owner can add a key"})
		return
	}
	var in struct {
		PublicKey string `json:"public_key"`
	}
	if err := c.ShouldBindJSON(&in); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request body"})
		return
	}
	parsed, err := parseSSHPublicKey(in.PublicKey)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": errInvalidSSHKey.Error()})
		return
	}
	key := SSHKey{
		UserID:      target.ID,
		Fingerprint: parsed.Fingerprint,
		KeyType:     parsed.Type,
		PublicKey:   parsed.PublicKey,
		CreatedAt:   time.Now(),
	}
	res := s.db.Clauses(clause.OnConflict{DoNothing: true}).Create(&key)
	if res.Error != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not store key"})
		return
	}
	if res.RowsAffected == 0 {
		c.JSON(http.StatusConflict, gin.H{"error": "key already registered"})
		return
	}
	c.JSON(http.StatusCreated, key)
}

// removeSSHKey deletes one of the user's keys. The owner or an admin may.
func (s *server) removeSSHKey(c *gin.Context) {
	target, caller, ok := s.sshKeyTarget(c)
	if !ok {
		return
	}
	if caller.ID != target.ID && !caller.IsAdmin {
		c.JSON(http.StatusForbidden, gin.H{"error": "not your keys"})
		return
	}
	id, err := strconv.ParseUint(c.Param("id"), 10, 63)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid key id"})
		return
	}
	res := s.db.Where("id = ? AND user_id = ?", id, target.ID).Delete(&SSHKey{})
	if res.Error != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not remove key"})
		return
	}
	if res.RowsAffected == 0 {
		c.JSON(http.StatusNotFound, gin.H{"error": "key not found"})
		return
	}
	c.Status(http.StatusNoContent)
}
