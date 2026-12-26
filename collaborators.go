package main

import (
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// RepoMember grants push access to a repo. The owner always has push access
// and has no row.
type RepoMember struct {
	RepoID    uint      `gorm:"primaryKey"`
	UserID    uint      `gorm:"primaryKey"`
	CreatedAt time.Time `gorm:"not null"`
}

// canPush reports whether the user owns the repo or is one of its members.
func (s *server) canPush(repo Repo, userID uint) (bool, error) {
	if repo.OwnerID == userID {
		return true, nil
	}
	var n int64
	err := s.db.Model(&RepoMember{}).Where("repo_id = ? AND user_id = ?", repo.ID, userID).Count(&n).Error
	return n > 0, err
}

// repoByName loads a repo by the :name route parameter.
func (s *server) repoByName(c *gin.Context) (Repo, bool) {
	name := c.Param("name")
	if !nameRe.MatchString(name) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid repo name"})
		return Repo{}, false
	}
	var repo Repo
	if err := s.db.Where("name = ?", name).First(&repo).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "repo not found"})
		return Repo{}, false
	}
	return repo, true
}

// ownedRepo loads the repo and requires the caller to be its owner. Only the
// owner may change membership.
func (s *server) ownedRepo(c *gin.Context) (Repo, bool) {
	repo, ok := s.repoByName(c)
	if !ok {
		return Repo{}, false
	}
	u := c.MustGet("user").(User)
	if repo.OwnerID != u.ID {
		c.JSON(http.StatusForbidden, gin.H{"error": "only the repo owner can manage members"})
		return Repo{}, false
	}
	return repo, true
}

// listMembers returns the usernames with push access, besides the owner.
// Owner only: the member list is not public.
func (s *server) listMembers(c *gin.Context) {
	repo, ok := s.ownedRepo(c)
	if !ok {
		return
	}
	names := []string{}
	err := s.db.Model(&RepoMember{}).
		Joins("JOIN users ON users.id = repo_members.user_id").
		Where("repo_members.repo_id = ?", repo.ID).
		Order("users.name").
		Pluck("users.name", &names).Error
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not list members"})
		return
	}
	c.JSON(http.StatusOK, names)
}

// addMember grants push access to the named user. Adding an existing member
// is a no-op.
func (s *server) addMember(c *gin.Context) {
	repo, ok := s.ownedRepo(c)
	if !ok {
		return
	}
	var in struct {
		User string `json:"user"`
	}
	if err := c.ShouldBindJSON(&in); err != nil || !nameRe.MatchString(in.User) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid user name"})
		return
	}
	var target User
	if err := s.db.Where("name = ?", in.User).First(&target).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "user not found"})
		return
	}
	if target.ID == repo.OwnerID {
		c.JSON(http.StatusBadRequest, gin.H{"error": "the owner already has push access"})
		return
	}
	actor := c.MustGet("user").(User).Name
	m := RepoMember{RepoID: repo.ID, UserID: target.ID, CreatedAt: time.Now()}
	err := s.db.Transaction(func(tx *gorm.DB) error {
		res := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&m)
		if res.Error != nil || res.RowsAffected == 0 {
			return res.Error // already a member: no event
		}
		return s.writeEvents(tx, repo, s.repoPath(repo.Name), actor, []pendingEvent{{
			Type: "member.added", Text: actor + " added " + target.Name + " to " + repo.Name,
			Data: memberEventData{User: target.Name},
		}})
	})
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not add member"})
		return
	}
	c.Status(http.StatusNoContent)
}

// removeMember revokes push access from the named user.
func (s *server) removeMember(c *gin.Context) {
	repo, ok := s.ownedRepo(c)
	if !ok {
		return
	}
	var target User
	if err := s.db.Where("name = ?", c.Param("user")).First(&target).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "member not found"})
		return
	}
	actor := c.MustGet("user").(User).Name
	var removed int64
	err := s.db.Transaction(func(tx *gorm.DB) error {
		res := tx.Where("repo_id = ? AND user_id = ?", repo.ID, target.ID).Delete(&RepoMember{})
		if res.Error != nil {
			return res.Error
		}
		removed = res.RowsAffected
		if removed == 0 {
			return nil
		}
		return s.writeEvents(tx, repo, s.repoPath(repo.Name), actor, []pendingEvent{{
			Type: "member.removed", Text: actor + " removed " + target.Name + " from " + repo.Name,
			Data: memberEventData{User: target.Name},
		}})
	})
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not remove member"})
		return
	}
	if removed == 0 {
		c.JSON(http.StatusNotFound, gin.H{"error": "member not found"})
		return
	}
	c.Status(http.StatusNoContent)
}
