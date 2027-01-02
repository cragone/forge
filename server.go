package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"net/http/cgi"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

// User is a forge account. Its access tokens live in the tokens table.
type User struct {
	ID         uint   `gorm:"primaryKey"`
	Name       string `gorm:"uniqueIndex;not null"`
	IsAdmin    bool   `gorm:"not null"`
	DisabledAt *time.Time
	CreatedAt  time.Time `gorm:"not null"`
}

// Token is one access token of a user. Only its SHA-256 hash is stored. A
// token works until it is revoked, expires, or its user is disabled.
type Token struct {
	ID        uint       `gorm:"primaryKey"`
	UserID    uint       `gorm:"not null"`
	TokenHash string     `gorm:"uniqueIndex;not null"`
	Label     string     `gorm:"not null"`
	CreatedAt time.Time  `gorm:"not null"`
	ExpiresAt *time.Time // nil means no expiry
	RevokedAt *time.Time
}

// Repo is a bare git repository stored under reposDir as <name>.git.
type Repo struct {
	ID          uint      `gorm:"primaryKey"`
	Name        string    `gorm:"uniqueIndex;not null"`
	OwnerID     uint      `gorm:"not null"`
	Description string    `gorm:"not null"`
	Private     bool      `gorm:"column:is_private;not null"`
	CreatedAt   time.Time `gorm:"not null"`
}

type server struct {
	db       *gorm.DB
	reposDir string

	// Login gate in front of everything but /healthz (auth.go). A nil authn
	// disables it.
	authn Authenticator
	// sessionTTL is how long a browser session lasts. Zero means defaultSessionTTL.
	sessionTTL     time.Duration
	publicHostname string // public hostname used for the rd= return URL
	// tokenCheck replaces the database token lookup in the gate. Tests only.
	tokenCheck func(token string) bool

	// Failed token attempts per client address (security.go). Zero value is ready.
	tokenFails attemptLimiter

	// webhookBox seals webhook secrets (webhook_secret.go). Nil means webhooks cannot be created.
	webhookBox *secretBox
	// webhookNets are networks a hook may reach even when they are private (webhook_config.go).
	webhookNets []*net.IPNet
	// originCache holds the embed allow-list for the UI's CSP (embeds.go). The
	// allow-list itself is the embed_origins table.
	originCache embedOriginCache
	// reports limits how often a report key may post (notify.go).
	reports reportLimiter
	// clock and jitter are replaceable in tests. clientOnce guards the HTTP client used for deliveries.
	clock      func() time.Time
	jitter     func(n int64) int64
	clientOnce sync.Once
	client     *http.Client
}

var (
	nameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,99}$`)
	refRe  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]{0,199}$`)
)

// newUser creates a user with one token and returns the token, shown once.
func newUser(db *gorm.DB, name string) (string, error) {
	if !nameRe.MatchString(name) {
		return "", errors.New("invalid user name")
	}
	var token string
	err := db.Transaction(func(tx *gorm.DB) error {
		u := User{Name: name, CreatedAt: time.Now()}
		if err := tx.Create(&u).Error; err != nil {
			return err
		}
		t, err := issueToken(tx, u.ID, "initial", nil)
		token = t
		return err
	})
	if err != nil {
		return "", err
	}
	return token, nil
}

// issueToken makes a random token for the user and stores its hash. The
// plain token is returned once and never stored.
func issueToken(db *gorm.DB, userID uint, label string, expires *time.Time) (string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	token := hex.EncodeToString(buf)
	t := Token{UserID: userID, TokenHash: hashToken(token), Label: label, CreatedAt: time.Now(), ExpiresAt: expires}
	if err := db.Create(&t).Error; err != nil {
		return "", err
	}
	return token, nil
}

// userForToken returns the user behind a plain token. The token must be
// unrevoked and unexpired, and its user must not be disabled.
func (s *server) userForToken(token string) (User, bool) {
	if token == "" {
		return User{}, false
	}
	var u User
	err := s.db.Model(&User{}).
		Joins("JOIN tokens ON tokens.user_id = users.id").
		Where("tokens.token_hash = ? AND tokens.revoked_at IS NULL AND (tokens.expires_at IS NULL OR tokens.expires_at > ?) AND users.disabled_at IS NULL",
			hashToken(token), time.Now()).
		First(&u).Error
	if err != nil {
		return User{}, false
	}
	return u, true
}

func hashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// requestToken returns the token from "Authorization: Bearer <token>" or from
// Basic auth with the token as the password (what git sends), or "".
func requestToken(r *http.Request) string {
	if h := r.Header.Get("Authorization"); strings.HasPrefix(h, "Bearer ") {
		return strings.TrimPrefix(h, "Bearer ")
	}
	if _, pass, ok := r.BasicAuth(); ok {
		return pass
	}
	return ""
}

// optionalUser returns the user behind the request's token, if it has a valid
// one. It never writes a response.
func (s *server) optionalUser(r *http.Request) (User, bool) {
	return s.userForToken(requestToken(r))
}

// authenticate requires a valid token. On failure it writes the response and
// reports false.
func (s *server) authenticate(c *gin.Context) (User, bool) {
	token := requestToken(c.Request)
	if token == "" {
		c.Header("WWW-Authenticate", `Basic realm="forge"`)
		c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "authentication required"})
		return User{}, false
	}
	ip := clientAddr(c.Request)
	if s.tokenFails.locked(ip) {
		c.AbortWithStatusJSON(http.StatusTooManyRequests, gin.H{"error": "too many failed attempts, try later"})
		return User{}, false
	}
	u, ok := s.userForToken(token)
	if !ok {
		s.tokenFails.fail(ip)
		c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "invalid token"})
		return User{}, false
	}
	return u, true
}

// requireAuth stores the authenticated user in the context for API handlers.
func (s *server) requireAuth() gin.HandlerFunc {
	return func(c *gin.Context) {
		u, ok := s.authenticate(c)
		if !ok {
			return
		}
		c.Set("user", u)
		c.Next()
	}
}

func (s *server) routes() *gin.Engine {
	r := gin.New()
	r.Use(requestLogger(), recoverPanic(), s.loginGate())
	r.GET("/healthz", s.healthz)
	r.GET("/favicon.svg", favicon)
	r.GET("/favicon.ico", favicon)
	r.NoRoute(s.serveUI())

	api := r.Group("/api", limitAPIBody())
	api.GET("/auth", s.getAuth)
	api.GET("/session", s.getSession)
	api.POST("/session", s.createSession)
	api.POST("/session/password", s.changePasswordAPI)
	api.POST("/session/logout", s.requireSession(), s.logoutSession)
	api.GET("/repos", s.listRepos)
	api.POST("/repos", s.requireAuth(), s.createRepo)
	api.PATCH("/repos/:name", s.requireAuth(), s.updateRepo)
	api.DELETE("/repos/:name", s.requireAuth(), s.deleteRepo)
	api.GET("/repos/:name/commits", s.commits)
	api.GET("/repos/:name/commits/:sha", s.commitDetail)
	api.GET("/repos/:name/branches", s.branches)
	api.GET("/repos/:name/tags", s.tags)
	api.GET("/repos/:name/events", s.eventFeed)
	api.GET("/repos/:name/compare", s.compareRefs)
	api.GET("/repos/:name/webhooks", s.requireAuth(), s.listWebhooks)
	api.POST("/repos/:name/webhooks", s.requireAuth(), s.createWebhook)
	api.GET("/repos/:name/webhooks/:id", s.requireAuth(), s.showWebhook)
	api.PATCH("/repos/:name/webhooks/:id", s.requireAuth(), s.updateWebhook)
	api.DELETE("/repos/:name/webhooks/:id", s.requireAuth(), s.deleteWebhook)
	api.POST("/repos/:name/webhooks/:id/rotate-secret", s.requireAuth(), s.rotateWebhookSecret)
	api.POST("/repos/:name/webhooks/:id/ping", s.requireAuth(), s.pingWebhook)
	api.GET("/repos/:name/webhooks/:id/deliveries", s.requireAuth(), s.listDeliveries)
	api.POST("/repos/:name/webhooks/:id/deliveries/:did/redeliver", s.requireAuth(), s.redeliver)
	api.GET("/repos/:name/embeds", s.listEmbeds)
	api.POST("/repos/:name/embeds", s.requireAuth(), s.addEmbed)
	api.DELETE("/repos/:name/embeds/:id", s.requireAuth(), s.removeEmbed)
	api.GET("/repos/:name/secrets", s.requireUser(), s.listSecrets)
	api.PUT("/repos/:name/secrets/:secret", s.requireUser(), s.setSecret)
	api.GET("/repos/:name/secrets/:secret/value", s.requireUser(), s.showSecretValue)
	api.DELETE("/repos/:name/secrets/:secret", s.requireUser(), s.deleteSecret)
	api.GET("/repos/:name/raw", s.raw)
	api.GET("/repos/:name/readme", s.readme)
	api.GET("/repos/:name/tree", s.tree)
	api.GET("/repos/:name/blob", s.blob)
	api.GET("/repos/:name/members", s.requireAuth(), s.listMembers)
	api.POST("/repos/:name/members", s.requireAuth(), s.addMember)
	api.DELETE("/repos/:name/members/:user", s.requireAuth(), s.removeMember)
	api.GET("/repos/:name/audit", s.requireAuth(), s.listAudit)
	api.GET("/repos/:name/board", s.getBoard)
	api.POST("/repos/:name/board/columns", s.requireAuth(), s.addColumn)
	api.PATCH("/repos/:name/board/columns/:id", s.requireAuth(), s.updateColumn)
	api.DELETE("/repos/:name/board/columns/:id", s.requireAuth(), s.deleteColumn)
	api.PATCH("/repos/:name/board/cards/:id", s.requireAuth(), s.updateCard)
	api.GET("/repos/:name/issues", s.listIssues)
	api.POST("/repos/:name/issues", s.requireAuth(), s.createIssue)
	api.GET("/repos/:name/issues/:number", s.getIssue)
	api.PATCH("/repos/:name/issues/:number", s.requireAuth(), s.updateIssue)
	api.GET("/repos/:name/issues/:number/comments", s.listComments)
	api.POST("/repos/:name/issues/:number/comments", s.requireAuth(), s.createComment)
	api.PATCH("/repos/:name/issues/:number/comments/:id", s.requireAuth(), s.updateComment)
	api.DELETE("/repos/:name/issues/:number/comments/:id", s.requireAuth(), s.deleteComment)
	api.GET("/repos/:name/pulls", s.listPulls)
	api.POST("/repos/:name/pulls", s.requireAuth(), s.createPull)
	api.GET("/repos/:name/pulls/:number", s.getPull)
	api.POST("/repos/:name/pulls/:number/close", s.requireAuth(), s.closePull)
	api.POST("/repos/:name/pulls/:number/reopen", s.requireAuth(), s.reopenPull)
	api.POST("/repos/:name/pulls/:number/merge", s.requireUser(), s.mergePull)
	api.GET("/repos/:name/pulls/:number/diff", s.pullDiff)
	// A pull request's comments are its issue's comments.
	api.GET("/repos/:name/pulls/:number/comments", s.listComments)
	api.POST("/repos/:name/pulls/:number/comments", s.requireUser(), s.createComment)
	api.PATCH("/repos/:name/pulls/:number/comments/:id", s.requireUser(), s.updateComment)
	api.DELETE("/repos/:name/pulls/:number/comments/:id", s.requireUser(), s.deleteComment)
	// Review: changed files, threads and viewed marks (pull_files.go, review.go).
	api.GET("/repos/:name/pulls/:number/files", s.pullFileList)
	api.GET("/repos/:name/pulls/:number/files/diff", s.pullFileDiff)
	api.GET("/repos/:name/pulls/:number/threads", s.listThreads)
	api.POST("/repos/:name/pulls/:number/threads", s.requireUser(), s.createThread)
	api.POST("/repos/:name/pulls/:number/threads/:thread/comments", s.requireUser(), s.replyThread)
	api.POST("/repos/:name/pulls/:number/threads/:thread/resolve", s.requireUser(), s.resolveThread)
	api.POST("/repos/:name/pulls/:number/threads/:thread/unresolve", s.requireUser(), s.unresolveThread)
	api.PUT("/repos/:name/pulls/:number/viewed", s.requireUser(), s.markViewed)
	api.DELETE("/repos/:name/pulls/:number/viewed", s.requireUser(), s.unmarkViewed)

	api.GET("/users/:name/ssh-keys", s.requireAuth(), s.listSSHKeys)
	api.POST("/users/:name/ssh-keys", s.requireAuth(), s.addSSHKey)
	api.DELETE("/users/:name/ssh-keys/:id", s.requireAuth(), s.removeSSHKey)

	s.notifyRoutes(api)

	// Git over smart HTTP. Access is checked by gitAccess.
	r.Any("/git/*path", s.gitAccess(), limitGitBody(), bufferGitBody(), s.gitServe())
	return r
}

// repoFromGitPath extracts the repo name from a git HTTP path such as
// "/demo.git/info/refs". It accepts only names that pass nameRe.
func repoFromGitPath(p string) (string, bool) {
	seg := strings.SplitN(strings.TrimPrefix(p, "/"), "/", 2)[0]
	if !strings.HasSuffix(seg, ".git") {
		return "", false
	}
	name := strings.TrimSuffix(seg, ".git")
	if !nameRe.MatchString(name) {
		return "", false
	}
	return name, true
}

// gitAccess gates every git HTTP request:
//   - the repo must be registered in the database, so directories created by
//     hand under the repos path are never served (issue #4);
//   - pushes need a valid token, and the caller must own the repo or be a
//     member of it (issue #3).
func (s *server) gitAccess() gin.HandlerFunc {
	return func(c *gin.Context) {
		name, ok := repoFromGitPath(c.Param("path"))
		if !ok {
			c.AbortWithStatusJSON(http.StatusNotFound, gin.H{"error": "repo not found"})
			return
		}
		c.Set("git_repo", name)
		var repo Repo
		if err := s.db.Where("name = ?", name).First(&repo).Error; err != nil {
			c.AbortWithStatusJSON(http.StatusNotFound, gin.H{"error": "repo not found"})
			return
		}
		// A private repo answers 404 to everyone outside it, so its
		// existence is not revealed.
		readable, err := s.canRead(c.Request, repo)
		if err != nil {
			c.AbortWithStatusJSON(http.StatusInternalServerError, gin.H{"error": "access check failed"})
			return
		}
		if !readable {
			c.AbortWithStatusJSON(http.StatusNotFound, gin.H{"error": "repo not found"})
			return
		}
		actor := ""
		if isPush(c.Request) {
			u, ok := s.authenticate(c)
			if !ok {
				return
			}
			allowed, err := s.canPush(repo, u.ID)
			if err != nil {
				c.AbortWithStatusJSON(http.StatusInternalServerError, gin.H{"error": "access check failed"})
				return
			}
			if !allowed {
				c.AbortWithStatusJSON(http.StatusForbidden, gin.H{"error": "no push access to this repo"})
				return
			}
			actor = u.Name
			c.Set("git_actor", actor)
			// A push gets pushTimeout to send its pack and to get the answer.
			// The deadlines end a stalled upload, so git stops reading.
			rc := http.NewResponseController(c.Writer)
			deadline := time.Now().Add(pushTimeout)
			_ = rc.SetReadDeadline(deadline)
			_ = rc.SetWriteDeadline(deadline)
		}
		c.Next()
		// Audit the push once git has answered it: the POST that carries the
		// pack is the push itself. The status shows whether it was accepted.
		if actor != "" && c.Request.Method == http.MethodPost && strings.HasSuffix(c.Request.URL.Path, "/git-receive-pack") {
			s.audit(AuditEvent{Event: "git.push", Actor: actor, Repo: name, Status: c.Writer.Status(), IP: clientAddr(c.Request)})
		}
	}
}

func isPush(r *http.Request) bool {
	return strings.Contains(r.URL.Path, "git-receive-pack") ||
		r.URL.Query().Get("service") == "git-receive-pack"
}

// gitServe runs git http-backend for the repo and pusher that gitAccess checked.
func (s *server) gitServe() gin.HandlerFunc {
	return func(c *gin.Context) {
		s.gitHTTP(c.GetString("git_repo"), c.GetString("git_actor")).ServeHTTP(c.Writer, c.Request)
	}
}

// gitHTTP serves the repos with git's own http-backend CGI program. repo and
// actor are set for pushes, so the post-receive hook can record events.
func (s *server) gitHTTP(repo, actor string) http.Handler {
	gitBin, err := exec.LookPath("git")
	if err != nil {
		panic("git not found in PATH: " + err.Error())
	}
	absRepos, err := filepath.Abs(s.reposDir)
	if err != nil {
		panic(err)
	}
	hooks, err := hookDir(s.reposDir)
	if err != nil {
		panic(err)
	}
	env := gitConfigEnv([][2]string{
		{"http.receivepack", "true"},
		{"receive.maxInputSize", strconv.Itoa(maxGitBodyBytes)},
		hookPair(hooks),
	})
	env = append(env, "GIT_PROJECT_ROOT="+absRepos, "GIT_HTTP_EXPORT_ALL=1")
	env = append(env, receiveHookVars(repo, actor)...)
	return &cgi.Handler{
		Path:       gitBin,
		Args:       []string{"http-backend"},
		Root:       "/git",
		Env:        env,
		InheritEnv: []string{"FORGE_DSN", "FORGE_PUBLIC_HOSTNAME", "PATH"},
	}
}

func (s *server) listRepos(c *gin.Context) {
	q := s.db.Order("name")
	if u, ok := s.viewer(c.Request); ok {
		q = q.Where("is_private = false OR owner_id = ? OR id IN (SELECT repo_id FROM repo_members WHERE user_id = ?)", u.ID, u.ID)
	} else {
		q = q.Where("is_private = false")
	}
	var repos []Repo
	if err := q.Find(&repos).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, repos)
}

func (s *server) createRepo(c *gin.Context) {
	var in struct {
		Name        string `json:"name"`
		Description string `json:"description"`
		Private     bool   `json:"private"`
	}
	if err := c.ShouldBindJSON(&in); err != nil || !nameRe.MatchString(in.Name) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid repo name"})
		return
	}
	if !validDescription(in.Description) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid description"})
		return
	}
	u := c.MustGet("user").(User)

	dir := s.repoPath(in.Name)
	if out, err := exec.Command("git", "init", "--bare", "-q", "--initial-branch=main", dir).CombinedOutput(); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "git init failed: " + string(out)})
		return
	}
	repo := Repo{Name: in.Name, OwnerID: u.ID, Description: in.Description, Private: in.Private, CreatedAt: time.Now()}
	// The repo and its kanban board are created together.
	err := s.db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(&repo).Error; err != nil {
			return err
		}
		if _, err := createBoard(tx, repo.ID); err != nil {
			return err
		}
		return s.writeEvents(tx, repo, s.repoPath(repo.Name), u.Name, []pendingEvent{{
			Type: "repo.created", Text: u.Name + " created repo " + repo.Name,
			Data: repoEventData{Description: repo.Description},
		}})
	})
	if err != nil {
		c.JSON(http.StatusConflict, gin.H{"error": "repo already exists"})
		return
	}
	s.audit(AuditEvent{Event: "repo.create", Actor: u.Name, Repo: in.Name, Status: http.StatusCreated, IP: clientAddr(c.Request)})
	c.JSON(http.StatusCreated, repo)
}

// repoDir looks the repo up in the database and returns its bare path.
func (s *server) repoDir(c *gin.Context) (string, bool) {
	name := c.Param("name")
	if !nameRe.MatchString(name) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid repo name"})
		return "", false
	}
	var repo Repo
	if err := s.db.Where("name = ?", name).First(&repo).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "repo not found"})
		return "", false
	}
	readable, err := s.canRead(c.Request, repo)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "access check failed"})
		return "", false
	}
	if !readable {
		c.JSON(http.StatusNotFound, gin.H{"error": "repo not found"})
		return "", false
	}
	return s.repoPath(name), true
}

// gitIn runs git against a bare repo. Arguments are passed directly, never
// through a shell.
func gitIn(dir string, args ...string) ([]byte, error) {
	return exec.Command("git", append([]string{"-C", dir}, args...)...).Output()
}

// ref returns the requested ref or HEAD, rejecting anything that could be
// read as a git option.
func ref(c *gin.Context) (string, bool) {
	r := c.DefaultQuery("ref", "HEAD")
	if !refRe.MatchString(r) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid ref"})
		return "", false
	}
	return r, true
}

// cleanPath rejects absolute paths and any traversal.
func cleanPath(c *gin.Context) (string, bool) {
	p := c.DefaultQuery("path", "")
	if p == "" {
		return "", true
	}
	if strings.HasPrefix(p, "/") || strings.Contains(p, "..") || strings.ContainsAny(p, "\x00:") {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid path"})
		return "", false
	}
	return filepath.ToSlash(filepath.Clean(p)), true
}

func (s *server) commits(c *gin.Context) {
	dir, ok := s.repoDir(c)
	if !ok {
		return
	}
	r, ok := ref(c)
	if !ok {
		return
	}
	out, err := gitIn(dir, "log", "--format=%H%x1f%an%x1f%at%x1f%s", "-n", "50", r, "--")
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "ref not found"})
		return
	}
	type commit struct {
		Hash    string `json:"hash"`
		Author  string `json:"author"`
		Time    int64  `json:"time"`
		Subject string `json:"subject"`
	}
	var list []commit
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if line == "" {
			continue
		}
		f := strings.SplitN(line, "\x1f", 4)
		if len(f) != 4 {
			continue
		}
		var t int64
		for _, ch := range f[2] {
			t = t*10 + int64(ch-'0')
		}
		list = append(list, commit{Hash: f[0], Author: f[1], Time: t, Subject: f[3]})
	}
	c.JSON(http.StatusOK, list)
}

func (s *server) tree(c *gin.Context) {
	dir, ok := s.repoDir(c)
	if !ok {
		return
	}
	r, ok := ref(c)
	if !ok {
		return
	}
	p, ok := cleanPath(c)
	if !ok {
		return
	}
	target := r
	if p != "" {
		target = r + ":" + p
	}
	out, err := gitIn(dir, "ls-tree", "--format=%(objecttype)%x1f%(path)", target)
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "path not found"})
		return
	}
	type entry struct {
		Type string `json:"type"`
		Name string `json:"name"`
	}
	list := []entry{}
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		f := strings.SplitN(line, "\x1f", 2)
		if len(f) != 2 {
			continue
		}
		kind := "blob"
		if f[0] == "tree" {
			kind = "tree"
		}
		list = append(list, entry{Type: kind, Name: f[1]})
	}
	c.JSON(http.StatusOK, list)
}

const maxBlobBytes = 1 << 20 // 1 MiB

func (s *server) blob(c *gin.Context) {
	dir, ok := s.repoDir(c)
	if !ok {
		return
	}
	r, ok := ref(c)
	if !ok {
		return
	}
	p, ok := cleanPath(c)
	if !ok || p == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "path is required"})
		return
	}
	spec := r + ":" + p
	size, err := gitIn(dir, "cat-file", "-s", spec)
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "file not found"})
		return
	}
	var n int64
	for _, ch := range strings.TrimSpace(string(size)) {
		n = n*10 + int64(ch-'0')
	}
	if n > maxBlobBytes {
		c.JSON(http.StatusRequestEntityTooLarge, gin.H{"error": "file too large to display"})
		return
	}
	data, err := gitIn(dir, "cat-file", "blob", spec)
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "file not found"})
		return
	}
	c.Data(http.StatusOK, "text/plain; charset=utf-8", data)
}

// healthz reports whether the database answers a ping. It is unauthenticated,
// so the response carries no error details.
func (s *server) healthz(c *gin.Context) {
	ctx, cancel := context.WithTimeout(c.Request.Context(), 2*time.Second)
	defer cancel()
	sqlDB, err := s.db.DB()
	if err == nil {
		err = sqlDB.PingContext(ctx)
	}
	if err != nil {
		slog.Warn("health check failed", "error", err)
		c.JSON(http.StatusServiceUnavailable, gin.H{"status": "unavailable"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"status": "ok"})
}
