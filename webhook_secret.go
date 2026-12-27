package main

// Webhook signing secrets. A secret is random, shown once at creation or
// rotation, and stored sealed (AES-256-GCM) under the server key. The key is
// read from FORGE_WEBHOOK_KEY_FILE: one line, 32 random bytes, base64 encoded.
// Secrets are never logged and never returned after creation or rotation.

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"os"
	"strings"
)

// secretBox seals and opens webhook secrets.
type secretBox struct {
	aead cipher.AEAD
}

// loadSecretBox reads the server key file. The error never includes the key.
func loadSecretBox(path string) (*secretBox, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, errors.New("cannot read the webhook key file")
	}
	key, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(raw)))
	if err != nil || len(key) != 32 {
		return nil, errors.New("the webhook key file must hold 32 random bytes, base64 encoded")
	}
	return newSecretBox(key)
}

func newSecretBox(key []byte) (*secretBox, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return &secretBox{aead: gcm}, nil
}

// seal encrypts plain with a fresh nonce. The output is base64(nonce || ciphertext).
func (b *secretBox) seal(plain string) (string, error) {
	return b.sealBound(plain, nil)
}

// open decrypts a value made by seal.
func (b *secretBox) open(sealed string) (string, error) {
	return b.openBound(sealed, nil)
}

// sealBound is seal with additional authenticated data: the ciphertext opens
// only with the same aad. Repo secrets bind their row (repo id and name), so a
// sealed value moved to another row does not open.
func (b *secretBox) sealBound(plain string, aad []byte) (string, error) {
	nonce := make([]byte, b.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(b.aead.Seal(nonce, nonce, []byte(plain), aad)), nil
}

// openBound decrypts a value made by sealBound with the same aad.
func (b *secretBox) openBound(sealed string, aad []byte) (string, error) {
	raw, err := base64.StdEncoding.DecodeString(sealed)
	if err != nil {
		return "", errors.New("stored secret is malformed")
	}
	ns := b.aead.NonceSize()
	if len(raw) < ns {
		return "", errors.New("stored secret is malformed")
	}
	plain, err := b.aead.Open(nil, raw[:ns], raw[ns:], aad)
	if err != nil {
		return "", errors.New("stored secret cannot be opened with this key")
	}
	return string(plain), nil
}

// newWebhookSecret returns 32 random bytes, base64url encoded without padding.
func newWebhookSecret() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}
