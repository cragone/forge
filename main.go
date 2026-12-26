// forge: a self-hosted git server with a JSON API and a React UI.
//
// Usage:
//
//	forge -create-user alice    # create a user, print their access token once
//	forge -new-token alice -token-label laptop -token-expires 2027-06-30
//	forge -list-users           # admin commands: -list-tokens, -revoke-token ID,
//	                            # -rotate-token ID, -disable-user, -enable-user,
//	                            # -make-admin, -remove-admin (see admin.go)
//	forge -addr :8080           # run the server
//
// Configuration:
//
//	FORGE_DSN                Postgres connection string, e.g.
//	                         postgres://forge:secret@localhost:5432/forge?sslmode=disable
//	FORGE_PUBLIC_HOSTNAME    public hostname users reach forge at (bare hostname)
//	FORGE_AUTH_VALIDATE_URL  charlesragone-auth validate endpoint. Set, it gates the
//	                         web UI behind the login. Unset disables the gate.
//	-data                    directory holding the bare git repositories (default ./data/repos)
//
// Git clone/fetch is anonymous; push and repo creation need a token (Bearer
// for the API, or the password for git over HTTP). The login gate does not
// cover /healthz, /api/ or /git/.
//
// Logs are JSON lines on stderr (log/slog). GET /healthz reports database
// reachability for load balancers and monitoring.
package main

import (
	"embed"
	"flag"
	"fmt"
	"log/slog"
	"os"

	"github.com/gin-gonic/gin"
	"github.com/pressly/goose/v3"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

//go:embed migrations/*.sql
var migrationFS embed.FS

func main() {
	addr := flag.String("addr", ":8080", "listen address")
	dataDir := flag.String("data", "./data/repos", "directory for bare git repositories")
	createUser := flag.String("create-user", "", "create a user with this name, print a token, then exit")
	var ao adminOptions
	flag.BoolVar(&ao.ListUsers, "list-users", false, "list users and their state, then exit")
	flag.StringVar(&ao.Disable, "disable-user", "", "disable a user; their tokens stop working at once, then exit")
	flag.StringVar(&ao.Enable, "enable-user", "", "re-enable a disabled user, then exit")
	flag.StringVar(&ao.MakeAdmin, "make-admin", "", "set the admin flag on a user, then exit")
	flag.StringVar(&ao.RemoveAdmin, "remove-admin", "", "clear the admin flag on a user, then exit")
	flag.StringVar(&ao.NewToken, "new-token", "", "issue another token for a user, print it once, then exit")
	flag.StringVar(&ao.TokenLabel, "token-label", "", "label for -new-token")
	flag.StringVar(&ao.TokenExpires, "token-expires", "", "expiry date YYYY-MM-DD for -new-token (default: never)")
	flag.StringVar(&ao.ListTokens, "list-tokens", "", "list a user's tokens without secrets, then exit")
	flag.UintVar(&ao.RevokeToken, "revoke-token", 0, "revoke a token by ID, then exit")
	flag.UintVar(&ao.RotateToken, "rotate-token", 0, "revoke a token by ID and print its replacement, then exit")
	flag.Parse()

	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stderr, nil)))

	dsn := os.Getenv("FORGE_DSN")
	if dsn == "" {
		fatal("FORGE_DSN is not set (e.g. postgres://forge:secret@localhost:5432/forge?sslmode=disable)", nil)
	}

	if err := os.MkdirAll(*dataDir, 0o755); err != nil {
		fatal("create data directory", err)
	}

	db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{})
	if err != nil {
		fatal("open database", err)
	}
	if err := migrate(db); err != nil {
		fatal("apply migrations", err)
	}

	if ao.any() {
		if err := runAdmin(db, ao, os.Stdout); err != nil {
			fatal("admin command", err)
		}
		return
	}

	if *createUser != "" {
		token, err := newUser(db, *createUser)
		if err != nil {
			fatal("create user", err)
		}
		fmt.Printf("user %q created. token (shown once):\n%s\n", *createUser, token)
		return
	}

	s := &server{db: db, reposDir: *dataDir, publicHostname: os.Getenv("FORGE_PUBLIC_HOSTNAME")}
	go s.auditRetentionLoop()
	if raw := os.Getenv("FORGE_AUTH_VALIDATE_URL"); raw != "" {
		validate, err := parseValidateURL(raw)
		if err != nil {
			fatal("FORGE_AUTH_VALIDATE_URL", err)
		}
		s.authValidate = validate
		s.loginPage = loginURL(validate)
		slog.Info("web login gate enabled", "validate", validate.String())
	}
	gin.SetMode(gin.ReleaseMode)
	r := s.routes()
	slog.Info("forge listening", "addr", *addr, "repos", *dataDir)
	fatal("server stopped", r.Run(*addr))
}

// fatal logs an error and exits non-zero.
func fatal(msg string, err error) {
	slog.Error(msg, "error", err)
	os.Exit(1)
}

// migrate applies the embedded goose migrations. Schema lives in migrations/,
// not in gorm AutoMigrate, so the database is changed only by reviewed SQL.
func migrate(db *gorm.DB) error {
	sqlDB, err := db.DB()
	if err != nil {
		return err
	}
	goose.SetBaseFS(migrationFS)
	if err := goose.SetDialect("postgres"); err != nil {
		return err
	}
	return goose.Up(sqlDB, "migrations")
}
