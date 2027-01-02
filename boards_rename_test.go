package main

import (
	"os"
	"strings"
	"testing"

	"github.com/pressly/goose/v3"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

// TestRenameScheduledColumn checks that the migration renames existing
// "Scheduled" columns, and leaves a board alone that already uses the new name.
func TestRenameScheduledColumn(t *testing.T) {
	dsn := os.Getenv("FORGE_TEST_DSN")
	if dsn == "" {
		t.Skip("FORGE_TEST_DSN not set")
	}
	db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := migrate(db); err != nil {
		t.Fatal(err)
	}
	sqlDB, _ := db.DB()
	if err := goose.DownTo(sqlDB, "migrations", 21); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := migrate(db); err != nil {
			t.Error(err)
		}
	})
	for _, q := range []string{
		"TRUNCATE repos, users RESTART IDENTITY CASCADE",
		"INSERT INTO users (id, name) VALUES (1, 'alice')",
		"INSERT INTO repos (id, name, owner_id) VALUES (1, 'a', 1), (2, 'b', 1)",
		"INSERT INTO boards (id, repo_id) VALUES (101, 1), (102, 2)",
		`INSERT INTO board_columns (board_id, name, position) VALUES
			(101, 'Scheduled', 0), (102, 'Scheduled', 0), (102, 'To be scheduled', 1)`,
	} {
		if err := db.Exec(q).Error; err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	if err := migrate(db); err != nil {
		t.Fatal(err)
	}
	var names []string
	if err := db.Raw("SELECT name FROM board_columns ORDER BY board_id, position").Scan(&names).Error; err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(names, ", "); got != "To be scheduled, Scheduled, To be scheduled" {
		t.Fatalf("columns: %s", got)
	}
}
