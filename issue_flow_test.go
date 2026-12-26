package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

// TestIssueFlow checks that issues and their cards stay in step: new issues
// land in Future, closing moves the card to the done column, and moving a card
// into or out of done opens or closes the issue. It needs FORGE_TEST_DSN and is
// skipped otherwise.
func TestIssueFlow(t *testing.T) {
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
	alice, _ := newUser(db, "alice")
	if code, body := apiDo(t, http.MethodPost, srv.URL+"/api/repos", alice, `{"name":"flow"}`); code != http.StatusCreated {
		t.Fatalf("create repo: %d %s", code, body)
	}
	base := srv.URL + "/api/repos/flow"

	// cardColumn returns the column name of the card for issue number n.
	cardColumn := func(n int) (string, uint) {
		var row struct {
			Name string
			ID   uint
		}
		err := db.Raw(`SELECT c.name, card.id FROM board_cards card
			JOIN issues i ON i.id = card.issue_id
			JOIN board_columns c ON c.id = card.column_id
			WHERE i.repo_id = (SELECT id FROM repos WHERE name = 'flow') AND i.number = ?`, n).Scan(&row).Error
		if err != nil {
			t.Fatal(err)
		}
		return row.Name, row.ID
	}
	issueState := func(n int) string {
		var is Issue
		db.Joins("JOIN repos r ON r.id = issues.repo_id").Where("r.name = ? AND issues.number = ?", "flow", n).First(&is)
		return is.State
	}
	columnID := func(name string) uint {
		var col BoardColumn
		db.Joins("JOIN boards b ON b.id = board_columns.board_id").
			Joins("JOIN repos r ON r.id = b.repo_id").
			Where("r.name = ? AND board_columns.name = ?", "flow", name).First(&col)
		return col.ID
	}
	doneID := func() uint {
		var col BoardColumn
		db.Joins("JOIN boards b ON b.id = board_columns.board_id").
			Joins("JOIN repos r ON r.id = b.repo_id").
			Where("r.name = ? AND board_columns.is_done", "flow").First(&col)
		return col.ID
	}

	if code, body := apiDo(t, http.MethodPost, base+"/issues", alice, `{"title":"one"}`); code != http.StatusCreated {
		t.Fatalf("create issue: %d %s", code, body)
	}

	t.Run("a new issue lands in Future", func(t *testing.T) {
		if col, _ := cardColumn(1); col != "Future" {
			t.Fatalf("new card in %q, want Future", col)
		}
	})

	t.Run("moving into done closes, moving out reopens", func(t *testing.T) {
		_, card := cardColumn(1)
		if code, body := apiDo(t, http.MethodPatch, base+"/board/cards/"+itoa(card), alice, `{"column_id":`+itoa(doneID())+`}`); code != http.StatusOK {
			t.Fatalf("move to done: %d %s", code, body)
		}
		if issueState(1) != "closed" {
			t.Fatal("issue not closed after moving card to done")
		}
		if code, body := apiDo(t, http.MethodPatch, base+"/board/cards/"+itoa(card), alice, `{"column_id":`+itoa(columnID("Now"))+`}`); code != http.StatusOK {
			t.Fatalf("move out: %d %s", code, body)
		}
		if issueState(1) != "open" {
			t.Fatal("issue not reopened after moving card out of done")
		}
	})

	t.Run("closing the issue moves its card to done, reopening moves it to Future", func(t *testing.T) {
		if code, body := apiDo(t, http.MethodPatch, base+"/issues/1", alice, `{"state":"closed"}`); code != http.StatusOK {
			t.Fatalf("close: %d %s", code, body)
		}
		if col, _ := cardColumn(1); col != "Done" {
			t.Fatalf("card after close in %q, want Done", col)
		}
		if code, body := apiDo(t, http.MethodPatch, base+"/issues/1", alice, `{"state":"open"}`); code != http.StatusOK {
			t.Fatalf("reopen: %d %s", code, body)
		}
		if col, _ := cardColumn(1); col != "Future" {
			t.Fatalf("card after reopen in %q, want Future", col)
		}
	})

	t.Run("done follows the flag, not the name", func(t *testing.T) {
		if code, body := apiDo(t, http.MethodPatch, base+"/board/columns/"+itoa(doneID()), alice, `{"name":"Shipped"}`); code != http.StatusOK {
			t.Fatalf("rename done: %d %s", code, body)
		}
		_, card := cardColumn(1)
		if code, body := apiDo(t, http.MethodPatch, base+"/board/cards/"+itoa(card), alice, `{"column_id":`+itoa(doneID())+`}`); code != http.StatusOK {
			t.Fatalf("move to renamed done: %d %s", code, body)
		}
		if issueState(1) != "closed" {
			t.Fatal("moving into the renamed done column did not close the issue")
		}
	})

	t.Run("only one done column per board", func(t *testing.T) {
		if code, _ := apiDo(t, http.MethodPost, base+"/board/columns", alice, `{"name":"Archive","is_done":true}`); code != http.StatusConflict {
			t.Fatalf("second done column: %d, want 409", code)
		}
	})

	t.Run("clearing the done flag reopens the issues in it", func(t *testing.T) {
		if code, body := apiDo(t, http.MethodPatch, base+"/board/columns/"+itoa(doneID()), alice, `{"is_done":false}`); code != http.StatusOK {
			t.Fatalf("clear done: %d %s", code, body)
		}
		if issueState(1) != "open" {
			t.Fatal("issue still closed after its column stopped being done")
		}
	})
}
