package main

import (
	"net/http"
	"os"
	"path/filepath"
	"unicode"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

// maxDescriptionRunes bounds a repo description.
const maxDescriptionRunes = 280

// validDescription accepts up to maxDescriptionRunes characters with no
// control characters (so no newlines).
func validDescription(d string) bool {
	if utf8.RuneCountInString(d) > maxDescriptionRunes {
		return false
	}
	for _, r := range d {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}

// repoPath is the bare repository path for a repo name.
func (s *server) repoPath(name string) string {
	return filepath.Join(s.reposDir, name+".git")
}

// canRead reports whether the request may read the repo. Public repos are
// readable by anyone. Private repos are readable only by the owner and members,
// and anyone else gets the same answer as for a missing repo.
func (s *server) canRead(r *http.Request, repo Repo) (bool, error) {
	if !repo.Private {
		return true, nil
	}
	u, ok := s.optionalUser(r)
	if !ok {
		return false, nil
	}
	return s.canPush(repo, u.ID)
}

// deleteRepo removes the repo row (its members go with it) and the bare
// directory. The row delete is rolled back if the directory cannot be removed.
func (s *server) deleteRepo(c *gin.Context) {
	repo, ok := s.ownedRepo(c)
	if !ok {
		return
	}
	err := s.db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Delete(&Repo{}, repo.ID).Error; err != nil {
			return err
		}
		return os.RemoveAll(s.repoPath(repo.Name))
	})
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not delete repo"})
		return
	}
	s.audit(AuditEvent{Event: "repo.delete", Actor: c.MustGet("user").(User).Name, Repo: repo.Name, Status: http.StatusNoContent, IP: clientAddr(c.Request)})
	c.Status(http.StatusNoContent)
}

// updateRepo changes the name, description and visibility. Omitted fields are
// left alone. A rename also moves the bare directory, and is undone if the
// database change does not commit.
func (s *server) updateRepo(c *gin.Context) {
	repo, ok := s.ownedRepo(c)
	if !ok {
		return
	}
	var in struct {
		Name        *string `json:"name"`
		Description *string `json:"description"`
		Private     *bool   `json:"private"`
	}
	if err := c.ShouldBindJSON(&in); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request body"})
		return
	}
	updates := map[string]any{}
	actor := c.MustGet("user").(User).Name
	var changes []string
	if in.Description != nil && *in.Description != repo.Description {
		changes = append(changes, "description")
	}
	if in.Private != nil && *in.Private != repo.Private {
		changes = append(changes, "private")
	}
	newName := repo.Name
	if in.Name != nil {
		if !nameRe.MatchString(*in.Name) {
			c.JSON(http.StatusBadRequest, gin.H{"error": "invalid repo name"})
			return
		}
		newName = *in.Name
		if newName != repo.Name {
			updates["name"] = newName
		}
	}
	if in.Description != nil {
		if !validDescription(*in.Description) {
			c.JSON(http.StatusBadRequest, gin.H{"error": "invalid description"})
			return
		}
		updates["description"] = *in.Description
	}
	if in.Private != nil {
		updates["is_private"] = *in.Private
	}
	if len(updates) == 0 {
		c.JSON(http.StatusOK, repo)
		return
	}

	renamed := newName != repo.Name
	if renamed {
		var n int64
		if err := s.db.Model(&Repo{}).Where("name = ?", newName).Count(&n).Error; err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "could not update repo"})
			return
		}
		if _, err := os.Stat(s.repoPath(newName)); n > 0 || err == nil {
			c.JSON(http.StatusConflict, gin.H{"error": "repo already exists"})
			return
		}
	}

	moved := false
	err := s.db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Model(&Repo{}).Where("id = ?", repo.ID).Updates(updates).Error; err != nil {
			return err
		}
		if renamed {
			if err := os.Rename(s.repoPath(repo.Name), s.repoPath(newName)); err != nil {
				return err
			}
			moved = true
		}
		if len(changes) == 0 {
			return nil
		}
		after := repo
		after.Name = newName
		if in.Description != nil {
			after.Description = *in.Description
		}
		if in.Private != nil {
			after.Private = *in.Private
		}
		return s.writeEvents(tx, after, s.repoPath(newName), actor, []pendingEvent{{
			Type: "repo.updated", Text: actor + " updated repo " + newName,
			Data: repoEventData{Description: after.Description, Changes: changes},
		}})
	})
	if err != nil {
		if moved {
			_ = os.Rename(s.repoPath(newName), s.repoPath(repo.Name))
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not update repo"})
		return
	}

	var out Repo
	if err := s.db.First(&out, repo.ID).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not load repo"})
		return
	}
	c.JSON(http.StatusOK, out)
}
