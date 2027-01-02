package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"testing"
	"time"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

// TestBoardData covers the kanban data model: a board per repo with default
// columns, cascade on repo delete, and the column/card constraints. It needs
// FORGE_TEST_DSN and is skipped otherwise.
func TestBoardData(t *testing.T) {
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
	if err := db.Exec("TRUNCATE repos, users RESTART IDENTITY CASCADE").Error; err != nil {
		t.Fatal(err)
	}
	s := &server{db: db, reposDir: t.TempDir()}
	srv := httptest.NewServer(s.routes())
	t.Cleanup(srv.Close)

	alice, err := newUser(db, "alice")
	if err != nil {
		t.Fatal(err)
	}
	if code, body := apiDo(t, http.MethodPost, srv.URL+"/api/repos", alice, `{"name":"demo"}`); code != http.StatusCreated {
		t.Fatalf("create repo: %d %s", code, body)
	}

	var repo Repo
	if err := db.Where("name = ?", "demo").First(&repo).Error; err != nil {
		t.Fatal(err)
	}
	var board Board
	if err := db.Where("repo_id = ?", repo.ID).First(&board).Error; err != nil {
		t.Fatalf("repo has no board: %v", err)
	}

	columnNames := func(boardID uint) []string {
		var cols []BoardColumn
		if err := db.Where("board_id = ?", boardID).Order("position").Find(&cols).Error; err != nil {
			t.Fatal(err)
		}
		names := make([]string, 0, len(cols))
		for _, c := range cols {
			names = append(names, c.Name)
		}
		return names
	}

	t.Run("new board has the default columns in order", func(t *testing.T) {
		want := []string{"To be scheduled", "Future", "Now", "In progress", "Done"}
		if got := columnNames(board.ID); !reflect.DeepEqual(got, want) {
			t.Fatalf("columns %v, want %v", got, want)
		}
	})

	var alicePtr User
	if err := db.Where("name = ?", "alice").First(&alicePtr).Error; err != nil {
		t.Fatal(err)
	}
	issue := Issue{RepoID: repo.ID, Number: 1, Title: "t", State: "open", AuthorID: alicePtr.ID}
	if err := db.Create(&issue).Error; err != nil {
		t.Fatal(err)
	}
	var future BoardColumn
	if err := db.Where("board_id = ? AND name = ?", board.ID, "Future").First(&future).Error; err != nil {
		t.Fatal(err)
	}

	t.Run("a card holds one issue with an optional date", func(t *testing.T) {
		day := time.Date(2027, 1, 4, 0, 0, 0, 0, time.UTC)
		card := BoardCard{BoardID: board.ID, ColumnID: future.ID, IssueID: issue.ID, Position: 0, ScheduledFor: &day}
		if err := db.Create(&card).Error; err != nil {
			t.Fatal(err)
		}
		var got BoardCard
		if err := db.First(&got, card.ID).Error; err != nil {
			t.Fatal(err)
		}
		if got.ScheduledFor == nil || !got.ScheduledFor.Equal(day) {
			t.Fatalf("scheduled_for %v, want %v", got.ScheduledFor, day)
		}
		if err := db.Create(&BoardCard{BoardID: board.ID, ColumnID: future.ID, IssueID: issue.ID, Position: 1}).Error; err == nil {
			t.Fatal("second card for the same issue was accepted")
		}
	})

	t.Run("a column with cards cannot be removed", func(t *testing.T) {
		if err := db.Delete(&BoardColumn{}, future.ID).Error; err == nil {
			t.Fatal("deleting a column with cards succeeded")
		}
	})

	t.Run("deleting the repo deletes its board", func(t *testing.T) {
		if err := db.Delete(&Repo{}, repo.ID).Error; err != nil {
			t.Fatal(err)
		}
		var n int64
		db.Model(&Board{}).Where("id = ?", board.ID).Count(&n)
		var cards int64
		db.Model(&BoardCard{}).Where("board_id = ?", board.ID).Count(&cards)
		if n != 0 || cards != 0 {
			t.Fatalf("board rows left after repo delete: boards %d, cards %d", n, cards)
		}
	})
}
