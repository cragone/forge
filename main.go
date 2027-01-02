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
//	forge                       # no args: print the banner and usage
//	forge board show <repo> [--week YYYY-Www|unscheduled] [--json]   # remote CLI, see client.go
//	                            # (reads FORGE_URL and FORGE_TOKEN or the config file)
//	forge ssh-key add <user> <key-file|-> [--json] | list <user> [--json] | remove <user> <id> [--json]
//	forge ssh-authorized-keys / forge ssh-git-shell: run by sshd, see ssh_git.go
//	forge repo list|create|update|delete ...   # remote CLI, see client_repo.go
//	forge webhook list|create|show|update|delete|ping|rotate-secret|deliveries|redeliver ...
//	forge webhook verify ...                   # offline signature check; see client_webhook.go
//	forge events <repo> [--follow] ...         # event feed, see client_webhook.go
//	forge embed list|add|remove ...            # runner pages on a repo's Runners tab, see embeds.go
//	forge compare <repo> BASE HEAD             # commits and files between refs
//	forge secret list|get|set|delete <repo> [name]   # repo secrets, owner reads values; see client_secret.go
//	forge hook post-receive                     run by git after a push (see hooks.go), not by users
//	forge identity link <identity> <user> | unlink <identity> | list [--json]
//	                                           # admin, server only, see identity.go
//	forge password set <user> [--generate] | clear <user> [--json]
//	                                           # admin, server only, see password.go
//	forge password change <user> [--json]      # remote: current and new password on stdin
//
// Configuration:
//
//	FORGE_DSN                Postgres connection string, e.g.
//	                         postgres://forge:secret@localhost:5432/forge?sslmode=disable
//	FORGE_PUBLIC_HOSTNAME    public hostname users reach forge at (bare hostname)
//	FORGE_AUTH_MODE          login mode, also set with -auth: "external" (default) uses the
//	                         provider below; "forge" uses forge's own user names and passwords
//	                         and ignores the other FORGE_AUTH_ variables
//	FORGE_SESSION_TTL        how long a browser stays signed in, also set with -session-ttl:
//	                         days ("365d") or a duration ("12h"), from 5m to 400d. Default
//	                         365d with "forge", 12h with "external"
//	FORGE_AUTH_VALIDATE_URL  forward-auth endpoint. Set, every request except /healthz
//	                         needs a valid login or forge token. Unset disables the gate.
//	FORGE_AUTH_COOKIES       session cookie name(s) sent to the validate URL (required with it)
//	FORGE_AUTH_LOGIN_URL     login page for browsers (default: root of the validate URL's origin)
//	FORGE_AUTH_IDENTITY_HEADER  validate response header with the stable user id. Browser sign-in
//	                         needs it, then the id must be linked (forge identity link)
//	FORGE_WEBHOOK_KEY_FILE   file holding the 32-byte key (base64) that seals webhook secrets and repo secret values.
//	                         Without it, webhooks cannot be created.
//	FORGE_WEBHOOK_ALLOWED_NETS  CIDRs that hooks may reach even when private, e.g. "192.168.10.0/24".
//	                         Empty allows no private network.
//	-data                    directory holding the bare git repositories (default ./data/repos)
//
// The embed allow-list is not configured by environment. It is a database
// table, managed on the server with these admin commands (exit 0 on success,
// 1 on failure, 2 on bad flags; --json prints the answer as JSON):
//
//	forge -embed-origin-add https://runner.example.com [--json]
//	forge -embed-origin-remove https://runner.example.com [--json]
//	forge -embed-origin-list [--json]
//
// With the login gate on, everything but /healthz needs either a login session
// (browsers) or a forge token (Bearer for the API, or the password for git over
// HTTP). Without it, git clone/fetch is anonymous and only writes need a token.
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
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/pressly/goose/v3"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

//go:embed migrations/*.sql
var migrationFS embed.FS

func main() {
	if len(os.Args) == 1 {
		printBanner(os.Stdout)
		return
	}
	if clientCommands[os.Args[1]] {
		os.Exit(runClient(os.Args[1:], os.Stdout, os.Stderr))
	}
	if len(os.Args) > 1 && sshCommands[os.Args[1]] {
		os.Exit(runSSHHelper(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
	}
	if len(os.Args) > 1 && identityCommands[os.Args[1]] {
		os.Exit(runIdentityCLI(os.Args[1:], os.Stdout, os.Stderr))
	}
	if passwordCommands[os.Args[1]] {
		os.Exit(runPasswordCLI(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
	}
	if os.Args[1] == "hook" {
		os.Exit(runHook(os.Args[2:], os.Stdin, os.Stderr))
	}
	addr := flag.String("addr", ":8080", "listen address")
	dataDir := flag.String("data", "./data/repos", "directory for bare git repositories")
	authFlag := flag.String("auth", os.Getenv("FORGE_AUTH_MODE"), "login mode: external (default) or forge")
	ttlFlag := flag.String("session-ttl", os.Getenv("FORGE_SESSION_TTL"), "how long a browser stays signed in, such as 365d or 12h (default 365d with -auth forge, 12h with external)")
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
	flag.StringVar(&ao.EmbedOriginAdd, "embed-origin-add", "", "add an https origin to the embed allow-list, then exit")
	flag.StringVar(&ao.EmbedOriginRemove, "embed-origin-remove", "", "remove an origin from the embed allow-list, then exit")
	flag.BoolVar(&ao.EmbedOriginList, "embed-origin-list", false, "list the embed allow-list, then exit")
	flag.BoolVar(&ao.JSON, "json", false, "with the embed-origin commands: print the answer as JSON")
	flag.Parse()

	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stderr, nil)))

	authMode, err := parseAuthMode(*authFlag)
	if err != nil {
		fatal("auth config", err)
	}
	sessionTTL, err := parseSessionTTL(*ttlFlag, authMode)
	if err != nil {
		fatal("session config", err)
	}

	dsn := os.Getenv("FORGE_DSN")
	if dsn == "" {
		fatal("FORGE_DSN is not set (e.g. postgres://forge:secret@localhost:5432/forge?sslmode=disable)", nil)
	}

	if err := os.MkdirAll(*dataDir, 0o755); err != nil {
		fatal("create data directory", err)
	}
	if err := installHooks(*dataDir); err != nil {
		fatal("install git hooks", err)
	}

	db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{})
	if err != nil {
		fatal("open database", err)
	}
	if err := migrate(db); err != nil {
		fatal("apply migrations", err)
	}

	if ao.anyEmbedOrigin() {
		if ao.any() || *createUser != "" {
			fmt.Fprintln(os.Stderr, "give one admin command at a time")
			os.Exit(exitUsage)
		}
		os.Exit(runEmbedOriginAdmin(db, ao, os.Stdout, os.Stderr))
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

	s := &server{db: db, reposDir: *dataDir, sessionTTL: sessionTTL, publicHostname: os.Getenv("FORGE_PUBLIC_HOSTNAME")}
	if keyFile := os.Getenv("FORGE_WEBHOOK_KEY_FILE"); keyFile != "" {
		box, err := loadSecretBox(keyFile)
		if err != nil {
			fatal("webhook key", err)
		}
		s.webhookBox = box
	}
	nets, err := parseAllowedNets(os.Getenv("FORGE_WEBHOOK_ALLOWED_NETS"))
	if err != nil {
		fatal("webhook allow-list", err)
	}
	s.webhookNets = nets
	go s.auditRetentionLoop()
	go s.eventRetentionLoop()
	go s.deliveryLoop()
	go s.reminderLoop()
	go s.pushLoop()
	if authMode == authForge {
		s.authn = newForgeAuth(s)
		slog.Info("login gate enabled", "auth", authForge)
	} else if raw := os.Getenv("FORGE_AUTH_VALIDATE_URL"); raw != "" {
		cookies := strings.Fields(strings.ReplaceAll(os.Getenv("FORGE_AUTH_COOKIES"), ",", " "))
		authn, err := newForwardAuthIdentity(raw, os.Getenv("FORGE_AUTH_LOGIN_URL"), cookies, os.Getenv("FORGE_AUTH_IDENTITY_HEADER"))
		if err != nil {
			fatal("auth config", err)
		}
		s.authn = authn
		slog.Info("login gate enabled", "validate", raw)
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
