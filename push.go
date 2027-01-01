package main

// Web Push: how notifications reach an installed forge app. Messages are
// encrypted for the browser (RFC 8291) and signed with the server's key
// (VAPID, RFC 8292), using only the standard library.

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const (
	maxSubsPerUser  = 20
	maxEndpointLen  = 2048
	pushMaxAttempts = 5
	pushTTL         = 24 * time.Hour
	pushRecordSize  = 4096
)

var b64 = base64.RawURLEncoding

type pushSubscription struct {
	ID        uint      `gorm:"primaryKey" json:"id"`
	UserID    uint      `json:"-"`
	Endpoint  string    `json:"endpoint"`
	P256dh    string    `gorm:"column:p256dh" json:"-"`
	Auth      string    `json:"-"`
	Label     string    `json:"label"`
	CreatedAt time.Time `json:"created_at"`
}

// pushKey returns the server's VAPID key, making it on first use. It is stored
// sealed with the webhook key, so push needs that key to be configured.
func (s *server) pushKey() (*ecdsa.PrivateKey, error) {
	if s.webhookBox == nil {
		return nil, errors.New("push is not configured: set FORGE_WEBHOOK_KEY_FILE")
	}
	load := func() (*ecdsa.PrivateKey, error) {
		var sealed []string
		if err := s.db.Raw("SELECT private_enc FROM push_keys WHERE id = 1").Scan(&sealed).Error; err != nil {
			return nil, err
		}
		if len(sealed) == 0 {
			return nil, nil
		}
		plain, err := s.webhookBox.openBound(sealed[0], []byte("push-key"))
		if err != nil {
			return nil, err
		}
		raw, err := b64.DecodeString(plain)
		if err != nil {
			return nil, err
		}
		return ecdsa.ParseRawPrivateKey(elliptic.P256(), raw)
	}
	if key, err := load(); key != nil || err != nil {
		return key, err
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	raw, err := key.Bytes()
	if err != nil {
		return nil, err
	}
	sealed, err := s.webhookBox.sealBound(b64.EncodeToString(raw), []byte("push-key"))
	if err != nil {
		return nil, err
	}
	// Another process may have made one first: its key wins.
	if err := s.db.Exec("INSERT INTO push_keys (id, private_enc) VALUES (1, ?) ON CONFLICT DO NOTHING", sealed).Error; err != nil {
		return nil, err
	}
	return load()
}

// encryptPush builds the aes128gcm body for one browser. sender and salt are
// fresh for every message.
func encryptPush(uaPublic, authSecret, plain []byte, sender *ecdh.PrivateKey, salt []byte) ([]byte, error) {
	ua, err := ecdh.P256().NewPublicKey(uaPublic)
	if err != nil {
		return nil, err
	}
	shared, err := sender.ECDH(ua)
	if err != nil {
		return nil, err
	}
	as := sender.PublicKey().Bytes()
	ikm, err := hkdf.Key(sha256.New, shared, authSecret, "WebPush: info\x00"+string(uaPublic)+string(as), 32)
	if err != nil {
		return nil, err
	}
	cek, err := hkdf.Key(sha256.New, ikm, salt, "Content-Encoding: aes128gcm\x00", 16)
	if err != nil {
		return nil, err
	}
	nonce, err := hkdf.Key(sha256.New, ikm, salt, "Content-Encoding: nonce\x00", 12)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(cek)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	// Header: salt, record size, sender key. Then one record, ending in 0x02.
	out := append([]byte{}, salt...)
	out = binary.BigEndian.AppendUint32(out, pushRecordSize)
	out = append(out, byte(len(as)))
	out = append(out, as...)
	return gcm.Seal(out, nonce, append(append([]byte{}, plain...), 2), nil), nil
}

// vapidHeader signs the Authorization header for one push service.
func vapidHeader(key *ecdsa.PrivateKey, endpoint, subject string, now time.Time) (string, error) {
	u, err := url.Parse(endpoint)
	if err != nil {
		return "", err
	}
	claims, err := json.Marshal(map[string]any{"aud": u.Scheme + "://" + u.Host, "exp": now.Add(12 * time.Hour).Unix(), "sub": subject})
	if err != nil {
		return "", err
	}
	signing := b64.EncodeToString([]byte(`{"typ":"JWT","alg":"ES256"}`)) + "." + b64.EncodeToString(claims)
	sum := sha256.Sum256([]byte(signing))
	r, s, err := ecdsa.Sign(rand.Reader, key, sum[:])
	if err != nil {
		return "", err
	}
	sig := make([]byte, 64)
	r.FillBytes(sig[:32])
	s.FillBytes(sig[32:])
	pub, err := key.PublicKey.Bytes()
	if err != nil {
		return "", err
	}
	return "vapid t=" + signing + "." + b64.EncodeToString(sig) + ", k=" + b64.EncodeToString(pub), nil
}

// sendPush posts one message to one subscription and returns the status. The
// endpoint comes from the client, so it goes through the same address checks
// as a webhook.
func (s *server) sendPush(key *ecdsa.PrivateKey, sub pushSubscription, msg []byte) (int, error) {
	if err := checkHookURL(sub.Endpoint, s.webhookNets); err != nil {
		return 0, errors.New("endpoint not allowed")
	}
	ua, err1 := b64.DecodeString(sub.P256dh)
	auth, err2 := b64.DecodeString(sub.Auth)
	if err1 != nil || err2 != nil {
		return 0, errors.New("malformed subscription")
	}
	sender, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		return 0, err
	}
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return 0, err
	}
	body, err := encryptPush(ua, auth, msg, sender, salt)
	if err != nil {
		return 0, err
	}
	subject := s.publicHostname
	if subject == "" {
		subject = "localhost"
	}
	authz, err := vapidHeader(key, sub.Endpoint, "https://"+subject, s.clockNow())
	if err != nil {
		return 0, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), deliveryTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, sub.Endpoint, bytes.NewReader(body))
	if err != nil {
		return 0, errors.New("request could not be built")
	}
	req.Header.Set("Authorization", authz)
	req.Header.Set("Content-Encoding", "aes128gcm")
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set("TTL", "86400")
	req.Header.Set("Urgency", "normal")
	resp, err := s.httpClient().Do(req)
	if err != nil {
		return 0, errors.New(deliveryErrorLabel(err))
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, deliveryBodyPreview))
	return resp.StatusCode, nil
}

// pushToUser sends msg to every browser of a user. It drops subscriptions the
// push service says are gone, and reports how many took the message and
// whether any failure is worth retrying.
func (s *server) pushToUser(key *ecdsa.PrivateKey, userID uint, msg []byte) (sent int, retry bool, err error) {
	var subs []pushSubscription
	if err := s.db.Where("user_id = ?", userID).Find(&subs).Error; err != nil {
		return 0, true, err
	}
	for _, sub := range subs {
		status, err := s.sendPush(key, sub, msg)
		switch {
		case status >= 200 && status < 300:
			sent++
		case status == http.StatusNotFound || status == http.StatusGone:
			s.db.Delete(&pushSubscription{}, sub.ID)
		default:
			// The endpoint is a capability, so it is not logged.
			slog.Warn("push failed", "subscription", sub.ID, "status", status, "error", err)
			retry = true
		}
	}
	return sent, retry, nil
}

// pushDue sends the notifications that are waiting.
func (s *server) pushDue(key *ecdsa.PrivateKey, now time.Time) error {
	var due []notification
	if err := s.db.Where("NOT pushed AND next_attempt_at <= ?", now).Order("id").Limit(50).Find(&due).Error; err != nil {
		return err
	}
	for _, n := range due {
		done := true
		var visible int64
		if err := s.visibleNotifications(n.UserID).Where("id = ?", n.ID).Count(&visible).Error; err != nil {
			return err
		}
		if visible == 1 && now.Sub(n.CreatedAt) < pushTTL {
			msg, err := json.Marshal(map[string]any{"id": n.ID, "title": n.Title, "body": n.Body, "url": n.URL})
			if err != nil {
				return err
			}
			_, retry, err := s.pushToUser(key, n.UserID, msg)
			if err != nil {
				return err
			}
			done = !retry || n.Attempts+1 >= pushMaxAttempts
		}
		if err := s.db.Model(&notification{}).Where("id = ?", n.ID).Updates(map[string]any{
			"pushed": done, "attempts": n.Attempts + 1,
			"next_attempt_at": now.Add(time.Duration(n.Attempts+1) * time.Minute),
		}).Error; err != nil {
			return err
		}
	}
	return nil
}

// pushLoop sends waiting notifications until the process exits.
func (s *server) pushLoop() {
	var pruned time.Time
	for {
		now := s.clockNow()
		if now.Sub(pruned) > 24*time.Hour {
			if err := s.db.Where("created_at < ?", now.Add(-notificationKeep)).Delete(&notification{}).Error; err != nil {
				slog.Warn("notification prune failed", "error", err)
			}
			pruned = now
		}
		if key, err := s.pushKey(); err == nil {
			if err := s.pushDue(key, now); err != nil {
				slog.Warn("push failed", "error", err)
			}
		}
		time.Sleep(2 * time.Second)
	}
}

// ---- Subscriptions ----

// getPushKey gives the browser the key it subscribes with.
func (s *server) getPushKey(c *gin.Context) {
	key, err := s.pushKey()
	if err != nil {
		slog.Warn("push key unavailable", "error", err)
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "push is not configured on this server"})
		return
	}
	pub, err := key.PublicKey.Bytes()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not read push key"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"key": b64.EncodeToString(pub)})
}

func (s *server) listSubscriptions(c *gin.Context) {
	u := c.MustGet("user").(User)
	subs := []pushSubscription{}
	if err := s.db.Where("user_id = ?", u.ID).Order("id").Find(&subs).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not list devices"})
		return
	}
	c.JSON(http.StatusOK, subs)
}

// addSubscription stores the subscription a browser made. The browser's
// padded base64 is accepted too.
func (s *server) addSubscription(c *gin.Context) {
	u := c.MustGet("user").(User)
	var in struct {
		Endpoint string `json:"endpoint"`
		Keys     struct {
			P256dh string `json:"p256dh"`
			Auth   string `json:"auth"`
		} `json:"keys"`
		Label string `json:"label"`
	}
	if err := c.ShouldBindJSON(&in); err != nil || len(in.Endpoint) > maxEndpointLen {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid subscription"})
		return
	}
	p256dh := strings.TrimRight(in.Keys.P256dh, "=")
	auth := strings.TrimRight(in.Keys.Auth, "=")
	pub, err1 := b64.DecodeString(p256dh)
	secret, err2 := b64.DecodeString(auth)
	if err1 != nil || err2 != nil || len(secret) != 16 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid subscription keys"})
		return
	}
	if _, err := ecdh.P256().NewPublicKey(pub); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid subscription keys"})
		return
	}
	if err := checkHookURL(in.Endpoint, s.webhookNets); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid endpoint"})
		return
	}
	var n int64
	if err := s.db.Model(&pushSubscription{}).Where("user_id = ? AND endpoint <> ?", u.ID, in.Endpoint).Count(&n).Error; err != nil || n >= maxSubsPerUser {
		c.JSON(http.StatusConflict, gin.H{"error": "too many devices, remove one first"})
		return
	}
	sub := pushSubscription{UserID: u.ID, Endpoint: in.Endpoint, P256dh: p256dh, Auth: auth,
		Label: truncateRunes(in.Label, 100), CreatedAt: time.Now()}
	// A browser has one subscription. Signing in as someone else moves it.
	err := s.db.Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "endpoint"}},
		DoUpdates: clause.AssignmentColumns([]string{"user_id", "p256dh", "auth", "label"}),
	}).Create(&sub).Error
	if err != nil && !errors.Is(err, gorm.ErrDuplicatedKey) {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not add device"})
		return
	}
	c.JSON(http.StatusCreated, sub)
}

func (s *server) deleteSubscription(c *gin.Context) {
	s.deleteOwn(c, &pushSubscription{}, "device")
}

// testPush sends a test message to the caller's devices.
func (s *server) testPush(c *gin.Context) {
	u := c.MustGet("user").(User)
	key, err := s.pushKey()
	if err != nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "push is not configured on this server"})
		return
	}
	msg := []byte(`{"title":"forge","body":"Test notification","url":"/notifications"}`)
	sent, _, err := s.pushToUser(key, u.ID, msg)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not send"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"sent": sent})
}
