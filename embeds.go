package main

// Repo embeds: external pages (for example a CI runner's run list) that the
// repo's Runners tab shows in an iframe. Forge stores the title and URL only.
// It never fetches the page, never calls it, and never receives anything from
// it. The origin of each URL must be on the server's allow-list
// (FORGE_EMBED_ORIGINS), which is empty by default, so embedding is off.
//
//	GET    /api/repos/:name/embeds            anyone who can read the repo
//	POST   /api/repos/:name/embeds            owner only: {"title": "...", "url": "https://..."}
//	DELETE /api/repos/:name/embeds/:id        owner only

import (
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
)

const (
	maxEmbedTitleRunes = 120
	maxEmbedURLBytes   = 2048
	maxEmbedsPerRepo   = 20
)

// RepoEmbed is one external page listed on a repo's Runners tab.
type RepoEmbed struct {
	ID        uint      `gorm:"primaryKey" json:"id"`
	RepoID    uint      `gorm:"not null" json:"-"`
	Title     string    `gorm:"not null" json:"title"`
	URL       string    `gorm:"not null" json:"url"`
	CreatedAt time.Time `gorm:"not null" json:"created_at"`
}

// parseEmbedOrigins reads FORGE_EMBED_ORIGINS: a comma-separated list of
// origins such as "https://runner.example.com". Each entry must be a bare
// https origin (no path, query, fragment or user info). Empty input gives an
// empty list. The result is normalized and de-duplicated.
func parseEmbedOrigins(raw string) ([]string, error) {
	var out []string
	seen := map[string]bool{}
	for _, part := range strings.Split(raw, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		origin, err := normalizeOrigin(part)
		if err != nil {
			return nil, errors.New("FORGE_EMBED_ORIGINS entry " + strconv.Quote(part) + ": " + err.Error())
		}
		if !seen[origin] {
			seen[origin] = true
			out = append(out, origin)
		}
	}
	return out, nil
}

// normalizeOrigin accepts a bare https origin and returns it normalized.
func normalizeOrigin(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return "", errors.New("not a URL")
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return "", errors.New("must be a bare origin with no path, query or user info")
	}
	return urlOrigin(u)
}

// urlOrigin is the origin of an https URL: "https://host[:port]", in lower
// case, with the default port 443 dropped.
func urlOrigin(u *url.URL) (string, error) {
	if u.Scheme != "https" {
		return "", errors.New("must be https")
	}
	host := strings.TrimSuffix(strings.ToLower(u.Host), ":443")
	if host == "" {
		return "", errors.New("missing host")
	}
	return "https://" + host, nil
}

// embedOriginAllowed reports whether origin is on the server's allow-list.
func (s *server) embedOriginAllowed(origin string) bool {
	for _, o := range s.embedOrigins {
		if o == origin {
			return true
		}
	}
	return false
}

// validEmbedTitle accepts 1 to maxEmbedTitleRunes characters with no control
// characters.
func validEmbedTitle(t string) bool {
	n := utf8.RuneCountInString(t)
	if n < 1 || n > maxEmbedTitleRunes {
		return false
	}
	for _, r := range t {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}

// checkEmbedURL returns a user-facing error if raw cannot be embedded: it must
// be an https URL whose origin is on the allow-list. An empty allow-list means
// embedding is off.
func (s *server) checkEmbedURL(raw string) error {
	if len(raw) > maxEmbedURLBytes {
		return errors.New("url is too long")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return errors.New("url is not valid")
	}
	if u.Scheme != "https" {
		return errors.New("embed url must be https")
	}
	if u.User != nil {
		return errors.New("embed url must not carry user info")
	}
	origin, err := urlOrigin(u)
	if err != nil {
		return errors.New("embed url is not valid: " + err.Error())
	}
	if len(s.embedOrigins) == 0 {
		return errors.New("embeds are off: the server has no FORGE_EMBED_ORIGINS")
	}
	if !s.embedOriginAllowed(origin) {
		return errors.New("origin " + origin + " is not on the server's FORGE_EMBED_ORIGINS allow-list")
	}
	return nil
}

// embedReadableRepo loads the repo and checks the caller may read it. A repo
// the caller may not read is 404, as elsewhere.
func (s *server) embedReadableRepo(c *gin.Context) (Repo, bool) {
	repo, ok := s.repoByName(c)
	if !ok {
		return Repo{}, false
	}
	readable, err := s.canRead(c.Request, repo)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "access check failed"})
		return Repo{}, false
	}
	if !readable {
		c.JSON(http.StatusNotFound, gin.H{"error": "repo not found"})
		return Repo{}, false
	}
	return repo, true
}

// ownedEmbedRepo loads a repo for an embed write. Only the owner may write. A
// repo the caller cannot read is 404, and a readable repo the caller does not
// own is 403.
func (s *server) ownedEmbedRepo(c *gin.Context) (Repo, bool) {
	repo, ok := s.embedReadableRepo(c)
	if !ok {
		return Repo{}, false
	}
	if repo.OwnerID != c.MustGet("user").(User).ID {
		c.JSON(http.StatusForbidden, gin.H{"error": "only the repo owner can change embeds"})
		return Repo{}, false
	}
	return repo, true
}

// listEmbeds returns the repo's embeds, oldest first.
func (s *server) listEmbeds(c *gin.Context) {
	repo, ok := s.embedReadableRepo(c)
	if !ok {
		return
	}
	var embeds []RepoEmbed
	if err := s.db.Where("repo_id = ?", repo.ID).Order("id").Find(&embeds).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not list embeds"})
		return
	}
	if embeds == nil {
		embeds = []RepoEmbed{}
	}
	c.JSON(http.StatusOK, embeds)
}

// addEmbed adds an embed to a repo. Owner only.
func (s *server) addEmbed(c *gin.Context) {
	repo, ok := s.ownedEmbedRepo(c)
	if !ok {
		return
	}
	var in struct {
		Title string `json:"title"`
		URL   string `json:"url"`
	}
	if err := c.ShouldBindJSON(&in); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request body"})
		return
	}
	if !validEmbedTitle(in.Title) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "title must be 1 to 120 characters on one line"})
		return
	}
	if err := s.checkEmbedURL(in.URL); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	var n int64
	if err := s.db.Model(&RepoEmbed{}).Where("repo_id = ?", repo.ID).Count(&n).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not add embed"})
		return
	}
	if n >= maxEmbedsPerRepo {
		c.JSON(http.StatusBadRequest, gin.H{"error": "a repo can have at most 20 embeds"})
		return
	}
	e := RepoEmbed{RepoID: repo.ID, Title: in.Title, URL: in.URL, CreatedAt: time.Now()}
	if err := s.db.Create(&e).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not add embed"})
		return
	}
	s.audit(AuditEvent{Event: "embed.add", Actor: c.MustGet("user").(User).Name, Repo: repo.Name, Status: http.StatusCreated, IP: clientAddr(c.Request)})
	c.JSON(http.StatusCreated, e)
}

// removeEmbed deletes one embed of a repo. Owner only.
func (s *server) removeEmbed(c *gin.Context) {
	repo, ok := s.ownedEmbedRepo(c)
	if !ok {
		return
	}
	id, err := strconv.ParseUint(c.Param("id"), 10, 63)
	if err != nil || id == 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid embed id"})
		return
	}
	res := s.db.Where("id = ? AND repo_id = ?", id, repo.ID).Delete(&RepoEmbed{})
	if res.Error != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not remove embed"})
		return
	}
	if res.RowsAffected == 0 {
		c.JSON(http.StatusNotFound, gin.H{"error": "embed not found"})
		return
	}
	s.audit(AuditEvent{Event: "embed.remove", Actor: c.MustGet("user").(User).Name, Repo: repo.Name, Status: http.StatusNoContent, IP: clientAddr(c.Request)})
	c.Status(http.StatusNoContent)
}
