package main

// Repo secrets: deploy tokens and API keys. The owner sets, rotates, reads and
// deletes values. Members (users with push access) list names and timestamps.
// A value is sealed under the webhook key (webhook_secret.go) before it is
// stored, and is returned only to the owner, one read at a time, with an audit
// entry. Events and audit entries name a secret; they never carry its value.
//
//	GET    /api/repos/:name/secrets                 owner or member: names and timestamps
//	PUT    /api/repos/:name/secrets/:secret         owner: set or rotate, body {"value": "..."}
//	GET    /api/repos/:name/secrets/:secret/value   owner: the value (audited)
//	DELETE /api/repos/:name/secrets/:secret         owner: delete, leaves a tombstone
//
// Every route is also a forge CLI command (client_secret.go). Browsers reach
// the same routes with their session cookie (requireUser).

import (
	"errors"
	"net/http"
	"regexp"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

const maxSecretValueBytes = 64 << 10

// secretNameRe is the allowed secret name: environment-variable style.
var secretNameRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,63}$`)

// RepoSecret is one secret of a repo. ValueEnc is nil for a tombstone.
type RepoSecret struct {
	ID        uint       `gorm:"primaryKey"`
	RepoID    uint       `gorm:"column:repo_id;not null"`
	Name      string     `gorm:"not null"`
	ValueEnc  *string    `gorm:"column:value_enc"`
	CreatedAt time.Time  `gorm:"not null"`
	UpdatedAt time.Time  `gorm:"not null"`
	DeletedAt *time.Time `gorm:"column:deleted_at"`
}

// secretJSON is the list and set shape. It never carries a value.
type secretJSON struct {
	Name      string    `json:"name"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

func secretView(r RepoSecret) secretJSON {
	return secretJSON{Name: r.Name, CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt}
}

// secretRepo loads the repo for a secret route. A caller with no access to a
// private repo gets 404, the same as for a missing repo. Routes that need the
// owner (ownerOnly) answer 403 to members and other callers.
func (s *server) secretRepo(c *gin.Context, ownerOnly bool) (Repo, User, bool) {
	repo, ok := s.repoByName(c)
	if !ok {
		return Repo{}, User{}, false
	}
	u := c.MustGet("user").(User)
	member, err := s.canPush(repo, u.ID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "access check failed"})
		return Repo{}, User{}, false
	}
	if repo.Private && !member {
		c.JSON(http.StatusNotFound, gin.H{"error": "repo not found"})
		return Repo{}, User{}, false
	}
	if ownerOnly && repo.OwnerID != u.ID {
		c.JSON(http.StatusForbidden, gin.H{"error": "only the repo owner can read or change secret values"})
		return Repo{}, User{}, false
	}
	return repo, u, true
}

// secretAAD binds a sealed value to its row: the repo id and the secret name.
// A value sealed for one row does not open for another.
func secretAAD(repoID uint, name string) []byte {
	return []byte("forge-repo-secret\x00" + strconv.FormatUint(uint64(repoID), 10) + "\x00" + name)
}

// secretName validates the :secret route parameter.
func secretName(c *gin.Context) (string, bool) {
	name := c.Param("secret")
	if !secretNameRe.MatchString(name) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid secret name"})
		return "", false
	}
	return name, true
}

// liveSecret loads a secret that has a value (not a tombstone).
func (s *server) liveSecret(repo Repo, name string) (RepoSecret, error) {
	var r RepoSecret
	err := s.db.Where("repo_id = ? AND name = ? AND deleted_at IS NULL", repo.ID, name).First(&r).Error
	return r, err
}

// listSecrets returns the live secret names and timestamps. Owner and members
// may read it; the owner flag tells a client which actions it may take.
func (s *server) listSecrets(c *gin.Context) {
	repo, u, ok := s.secretRepo(c, false)
	if !ok {
		return
	}
	member, err := s.canPush(repo, u.ID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not list secrets"})
		return
	}
	if !member {
		c.JSON(http.StatusForbidden, gin.H{"error": "only the repo owner and members can list secrets"})
		return
	}
	var rows []RepoSecret
	if err := s.db.Where("repo_id = ? AND deleted_at IS NULL", repo.ID).Order("name").Find(&rows).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not list secrets"})
		return
	}
	out := make([]secretJSON, 0, len(rows))
	for _, r := range rows {
		out = append(out, secretView(r))
	}
	c.JSON(http.StatusOK, gin.H{"owner": repo.OwnerID == u.ID, "secrets": out})
}

// setSecret creates a secret or rotates its value. A set on a live name is a
// rotation: the value is replaced and the name is kept. Either way the repo
// gets a secret.updated event with the name only.
func (s *server) setSecret(c *gin.Context) {
	repo, u, ok := s.secretRepo(c, true)
	if !ok {
		return
	}
	name, ok := secretName(c)
	if !ok {
		return
	}
	if s.webhookBox == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "secrets are not configured on this server"})
		return
	}
	var in struct {
		Value *string `json:"value"`
	}
	if err := c.ShouldBindJSON(&in); err != nil || in.Value == nil || *in.Value == "" || len(*in.Value) > maxSecretValueBytes {
		c.JSON(http.StatusBadRequest, gin.H{"error": "value must be 1 to 65536 bytes"})
		return
	}
	sealed, err := s.webhookBox.sealBound(*in.Value, secretAAD(repo.ID, name))
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not store secret"})
		return
	}
	var out RepoSecret
	var action string
	err = s.db.Transaction(func(tx *gorm.DB) error {
		// Lock the repo row so two sets of one name do not both insert.
		if err := tx.Exec("SELECT id FROM repos WHERE id = ? FOR UPDATE", repo.ID).Error; err != nil {
			return err
		}
		now := time.Now()
		var row RepoSecret
		err := tx.Where("repo_id = ? AND name = ?", repo.ID, name).First(&row).Error
		switch {
		case errors.Is(err, gorm.ErrRecordNotFound):
			action = "created"
			row = RepoSecret{RepoID: repo.ID, Name: name, ValueEnc: &sealed, CreatedAt: now, UpdatedAt: now}
			if err := tx.Create(&row).Error; err != nil {
				return err
			}
		case err != nil:
			return err
		case row.DeletedAt != nil:
			action = "created"
			if err := tx.Model(&RepoSecret{}).Where("id = ?", row.ID).Updates(map[string]any{
				"value_enc": sealed, "created_at": now, "updated_at": now, "deleted_at": nil,
			}).Error; err != nil {
				return err
			}
		default:
			action = "rotated"
			if err := tx.Model(&RepoSecret{}).Where("id = ?", row.ID).Updates(map[string]any{
				"value_enc": sealed, "updated_at": now,
			}).Error; err != nil {
				return err
			}
		}
		if err := tx.Where("id = ?", row.ID).First(&out).Error; err != nil {
			return err
		}
		return s.writeEvents(tx, repo, s.repoPath(repo.Name), u.Name, []pendingEvent{{
			Type: "secret.updated", Text: u.Name + " " + action + " secret " + name + " in " + repo.Name,
			Data: secretEventData{Name: name},
		}})
	})
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not store secret"})
		return
	}
	status := http.StatusOK
	if action == "created" {
		status = http.StatusCreated
	}
	s.audit(AuditEvent{Event: "secret." + map[string]string{"created": "set", "rotated": "rotate"}[action],
		Actor: u.Name, Repo: repo.Name, Subject: name, Status: status, IP: clientAddr(c.Request)})
	v := secretView(out)
	c.JSON(status, gin.H{"name": v.Name, "action": action, "created_at": v.CreatedAt, "updated_at": v.UpdatedAt})
}

// showSecretValue returns one secret's value to the owner. The read is audited
// before the value is sent: if the audit entry cannot be written, no value is
// returned.
func (s *server) showSecretValue(c *gin.Context) {
	repo, u, ok := s.secretRepo(c, true)
	if !ok {
		return
	}
	name, ok := secretName(c)
	if !ok {
		return
	}
	if s.webhookBox == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "secrets are not configured on this server"})
		return
	}
	row, err := s.liveSecret(repo, name)
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "secret not found"})
		return
	}
	value, err := s.webhookBox.openBound(*row.ValueEnc, secretAAD(repo.ID, name))
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not read secret"})
		return
	}
	if err := s.auditStrict(AuditEvent{Event: "secret.read", Actor: u.Name, Repo: repo.Name, Subject: name,
		Status: http.StatusOK, IP: clientAddr(c.Request)}); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not read secret"})
		return
	}
	c.Header("Cache-Control", "no-store")
	c.JSON(http.StatusOK, gin.H{"name": name, "value": value})
}

// deleteSecret removes a secret's value and keeps a tombstone, so the removal
// is reported as secret.deleted (name only) and the name can be set again.
func (s *server) deleteSecret(c *gin.Context) {
	repo, u, ok := s.secretRepo(c, true)
	if !ok {
		return
	}
	name, ok := secretName(c)
	if !ok {
		return
	}
	row, err := s.liveSecret(repo, name)
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "secret not found"})
		return
	}
	err = s.db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Exec("SELECT id FROM repos WHERE id = ? FOR UPDATE", repo.ID).Error; err != nil {
			return err
		}
		now := time.Now()
		if err := tx.Model(&RepoSecret{}).Where("id = ?", row.ID).Updates(map[string]any{
			"value_enc": nil, "deleted_at": now, "updated_at": now,
		}).Error; err != nil {
			return err
		}
		return s.writeEvents(tx, repo, s.repoPath(repo.Name), u.Name, []pendingEvent{{
			Type: "secret.deleted", Text: u.Name + " deleted secret " + name + " from " + repo.Name,
			Data: secretEventData{Name: name},
		}})
	})
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not delete secret"})
		return
	}
	s.audit(AuditEvent{Event: "secret.delete", Actor: u.Name, Repo: repo.Name, Subject: name,
		Status: http.StatusNoContent, IP: clientAddr(c.Request)})
	c.Status(http.StatusNoContent)
}
