// forge: a self-hosted git server with a JSON API and a React UI.
//
// Usage:
//
//	forge -create-user alice    # create a user, print their access token once
//	forge -addr :8080           # run the server
//
// Configuration:
//
//	FORGE_DSN   Postgres connection string, e.g.
//	            postgres://forge:secret@localhost:5432/forge?sslmode=disable
//	-data       directory holding the bare git repositories (default ./data/repos)
//
// Git clone/fetch is anonymous; push and repo creation need a token (Bearer
// for the API, or the password for git over HTTP).
package main

import (
	"embed"
	"flag"
	"fmt"
	"log"
	"os"
	"path/filepath"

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
	flag.Parse()

	dsn := os.Getenv("FORGE_DSN")
	if dsn == "" {
		log.Fatal("FORGE_DSN is not set (e.g. postgres://forge:secret@localhost:5432/forge?sslmode=disable)")
	}

	if err := os.MkdirAll(*dataDir, 0o755); err != nil {
		log.Fatal(err)
	}

	db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{})
	if err != nil {
		log.Fatal(err)
	}
	if err := migrate(db); err != nil {
		log.Fatal(err)
	}

	if *createUser != "" {
		token, err := newUser(db, *createUser)
		if err != nil {
			log.Fatal(err)
		}
		fmt.Printf("user %q created. token (shown once):\n%s\n", *createUser, token)
		return
	}

	s := &server{db: db, reposDir: *dataDir}
	gin.SetMode(gin.ReleaseMode)
	r := s.routes()
	log.Printf("forge listening on %s (repos: %s)", *addr, *dataDir)
	log.Fatal(r.Run(*addr))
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

// filepath is kept for callers that build repo paths.
var _ = filepath.Join
