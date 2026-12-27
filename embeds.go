package main

// Repo embeds: external pages (for example a CI runner's run list) that the
// repo's Runners tab shows in an iframe. Forge stores the title and URL only.
// It never fetches the page, never calls it, and never receives anything from
// it. The origin of each URL must be on the server's allow-list, which is a
// database table (embed_origins) managed with `forge -embed-origin-add`,
// `-embed-origin-remove` and `-embed-origin-list`. The list starts empty, so
// embedding is off until an origin is added.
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
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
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

// EmbedOrigin is one origin on the server's embed allow-list (table embed_origins).
type EmbedOrigin struct {
	ID        uint      `gorm:"primaryKey" json:"id"`
	Origin    string    `gorm:"not null;uniqueIndex" json:"origin"`
	CreatedAt time.Time `gorm:"not null" json:"created_at"`
}

// TableName pins the table the migration creates.
func (EmbedOrigin) TableName() string { return "embed_origins" }

// embedOriginCacheTTL bounds how old the frame-src list in the UI's CSP can be.
// The admin commands run in their own process, so the server sees a change
// when its cached copy expires. No restart is needed.
const embedOriginCacheTTL = 10 * time.Second

// embedOriginCache holds the allow-list the UI's CSP is built from. The zero
// value is empty and expired.
type embedOriginCache struct {
	mu      sync.Mutex
	origins []string
	loaded  time.Time
}

// cspEmbedOrigins returns the allow-list for frame-src, read from the database
// and cached for embedOriginCacheTTL.
func (s *server) cspEmbedOrigins() ([]string, error) {
	c := &s.originCache
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.loaded.IsZero() && time.Since(c.loaded) < embedOriginCacheTTL {
		return c.origins, nil
	}
	var rows []EmbedOrigin
	if err := s.db.Order("origin").Find(&rows).Error; err != nil {
		return nil, err
	}
	origins := make([]string, 0, len(rows))
	for _, r := range rows {
		origins = append(origins, r.Origin)
	}
	c.origins, c.loaded = origins, time.Now()
	return origins, nil
}

// embedRefusal says why origin may not be embedded, or "" if it may. It reads
// the database directly, never the cache, so a refusal is always current.
func (s *server) embedRefusal(origin string) (string, error) {
	var rows []EmbedOrigin
	if err := s.db.Order("origin").Find(&rows).Error; err != nil {
		return "", err
	}
	if len(rows) == 0 {
		return "embeds are off: the server has no embed origins (forge -embed-origin-add)", nil
	}
	for _, r := range rows {
		if r.Origin == origin {
			return "", nil
		}
	}
	return "origin " + origin + " is not on the server's embed allow-list", nil
}

// addEmbedOrigin validates raw as a bare https origin and adds it to the
// allow-list. An origin already on the list is an error.
func addEmbedOrigin(db *gorm.DB, raw string) (EmbedOrigin, error) {
	origin, err := normalizeOrigin(strings.TrimSpace(raw))
	if err != nil {
		return EmbedOrigin{}, errors.New("invalid embed origin " + strconv.Quote(raw) + ": " + err.Error())
	}
	row := EmbedOrigin{Origin: origin, CreatedAt: time.Now()}
	if err := db.Create(&row).Error; err != nil {
		var n int64
		if db.Model(&EmbedOrigin{}).Where("origin = ?", origin).Count(&n).Error == nil && n > 0 {
			return EmbedOrigin{}, errors.New(origin + " is already on the embed allow-list")
		}
		return EmbedOrigin{}, err
	}
	return row, nil
}

// removeEmbedOrigin deletes raw's origin from the allow-list. An origin not on
// the list is an error. Embeds already listed on repos keep their URLs, but
// new embeds for that origin are refused.
func removeEmbedOrigin(db *gorm.DB, raw string) (string, error) {
	origin, err := normalizeOrigin(strings.TrimSpace(raw))
	if err != nil {
		return "", errors.New("invalid embed origin " + strconv.Quote(raw) + ": " + err.Error())
	}
	res := db.Where("origin = ?", origin).Delete(&EmbedOrigin{})
	if res.Error != nil {
		return "", res.Error
	}
	if res.RowsAffected == 0 {
		return "", errors.New(origin + " is not on the embed allow-list")
	}
	return origin, nil
}

// listEmbedOrigins returns the allow-list, sorted by origin.
func listEmbedOrigins(db *gorm.DB) ([]EmbedOrigin, error) {
	rows := []EmbedOrigin{}
	if err := db.Order("origin").Find(&rows).Error; err != nil {
		return nil, err
	}
	return rows, nil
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

// embedURLOrigin returns the origin of raw if raw is shaped like an embed URL:
// an https URL with no user info, at most maxEmbedURLBytes long. It does not
// check the allow-list; addEmbed does that against the database.
func embedURLOrigin(raw string) (string, error) {
	if len(raw) > maxEmbedURLBytes {
		return "", errors.New("url is too long")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", errors.New("url is not valid")
	}
	if u.Scheme != "https" {
		return "", errors.New("embed url must be https")
	}
	if u.User != nil {
		return "", errors.New("embed url must not carry user info")
	}
	origin, err := urlOrigin(u)
	if err != nil {
		return "", errors.New("embed url is not valid: " + err.Error())
	}
	return origin, nil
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
	origin, err := embedURLOrigin(in.URL)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	refusal, err := s.embedRefusal(origin)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not check the embed allow-list"})
		return
	}
	if refusal != "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": refusal})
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
