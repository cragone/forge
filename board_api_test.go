package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"testing"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

// TestBoardAPI covers the board endpoints: reads with the week filter, column
// add/rename/reorder/delete, and card moves with the Done rule. Cards are
// placed directly in the database, since issue creation does not add them yet.
// It needs FORGE_TEST_DSN and is skipped otherwise.
func TestBoardAPI(t *testing.T) {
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
	bob, _ := newUser(db, "bob")
	carol, _ := newUser(db, "carol")
	if code, body := apiDo(t, http.MethodPost, srv.URL+"/api/repos", alice, `{"name":"demo"}`); code != http.StatusCreated {
		t.Fatalf("create repo: %d %s", code, body)
	}
	if code, body := apiDo(t, http.MethodPost, srv.URL+"/api/repos", alice, `{"name":"priv","private":true}`); code != http.StatusCreated {
		t.Fatalf("create private repo: %d %s", code, body)
	}
	var repo Repo
	db.Where("name = ?", "demo").First(&repo)
	var bobU User
	db.Where("name = ?", "bob").First(&bobU)
	db.Create(&RepoMember{RepoID: repo.ID, UserID: bobU.ID})
	var board Board
	db.Where("repo_id = ?", repo.ID).First(&board)
	var aliceU User
	db.Where("name = ?", "alice").First(&aliceU)

	colID := func(name string) uint {
		var col BoardColumn
		if err := db.Where("board_id = ? AND name = ?", board.ID, name).First(&col).Error; err != nil {
			t.Fatalf("column %s: %v", name, err)
		}
		return col.ID
	}
	names := func() []string {
		var cols []BoardColumn
		db.Where("board_id = ?", board.ID).Order("position").Find(&cols)
		out := []string{}
		for _, c := range cols {
			out = append(out, c.Name)
		}
		return out
	}
	// Two issues, both open. Card 1 sits in Future, card 2 in Now.
	for n := uint(1); n <= 2; n++ {
		db.Create(&Issue{RepoID: repo.ID, Number: n, Title: "issue", State: "open", AuthorID: aliceU.ID})
	}
	var issue1, issue2 Issue
	db.Where("repo_id = ? AND number = 1", repo.ID).First(&issue1)
	db.Where("repo_id = ? AND number = 2", repo.ID).First(&issue2)
	day := "2027-01-04" // Monday of 2027-W01
	db.Exec("INSERT INTO board_cards (board_id, column_id, issue_id, position, scheduled_for) VALUES (?, ?, ?, 0, ?)",
		board.ID, colID("Future"), issue1.ID, day)
	db.Exec("INSERT INTO board_cards (board_id, column_id, issue_id, position) VALUES (?, ?, ?, 0)",
		board.ID, colID("Now"), issue2.ID)
	board1 := srv.URL + "/api/repos/demo/board"

	t.Run("read shows default columns and cards", func(t *testing.T) {
		code, body := apiDo(t, http.MethodGet, board1, "", "")
		if code != http.StatusOK {
			t.Fatalf("get board: %d %s", code, body)
		}
		var got struct {
			Columns []struct {
				Name  string `json:"name"`
				Cards []struct {
					ScheduledFor *string   `json:"scheduled_for"`
					Week         *string   `json:"week"`
					Issue        issueJSON `json:"issue"`
				} `json:"cards"`
			} `json:"columns"`
		}
		if err := json.Unmarshal([]byte(body), &got); err != nil {
			t.Fatal(err)
		}
		if len(got.Columns) != 5 || got.Columns[0].Name != "To be scheduled" || got.Columns[4].Name != "Done" {
			t.Fatalf("columns %+v", got.Columns)
		}
		fut := got.Columns[1].Cards
		if len(fut) != 1 || fut[0].ScheduledFor == nil || *fut[0].ScheduledFor != day || *fut[0].Week != "2027-W01" {
			t.Fatalf("future cards %+v", fut)
		}
	})

	t.Run("week filter", func(t *testing.T) {
		count := func(q string) int {
			_, body := apiDo(t, http.MethodGet, board1+q, "", "")
			var got struct {
				Columns []struct {
					Cards []any `json:"cards"`
				} `json:"columns"`
			}
			if err := json.Unmarshal([]byte(body), &got); err != nil {
				t.Fatal(err)
			}
			n := 0
			for _, c := range got.Columns {
				n += len(c.Cards)
			}
			return n
		}
		if n := count("?week=2027-W01"); n != 1 {
			t.Fatalf("week 2027-W01: %d cards, want 1", n)
		}
		if n := count("?week=2027-W02"); n != 0 {
			t.Fatalf("week 2027-W02: %d cards, want 0", n)
		}
		if n := count("?week=unscheduled"); n != 1 {
			t.Fatalf("unscheduled: %d cards, want 1", n)
		}
		if code, _ := apiDo(t, http.MethodGet, board1+"?week=2027-W53", "", ""); code != http.StatusBadRequest {
			t.Fatalf("W53 in 2027: %d, want 400", code)
		}
	})

	t.Run("private repo is hidden and writes need push access", func(t *testing.T) {
		if code, _ := apiDo(t, http.MethodGet, srv.URL+"/api/repos/priv/board", carol, ""); code != http.StatusNotFound {
			t.Fatalf("outsider read private board: %d, want 404", code)
		}
		if code, _ := apiDo(t, http.MethodGet, board1, "", ""); code != http.StatusOK {
			t.Fatalf("anonymous read public board: %d", code)
		}
		if code, _ := apiDo(t, http.MethodPost, board1+"/columns", carol, `{"name":"x"}`); code != http.StatusForbidden {
			t.Fatalf("reader add column: %d, want 403", code)
		}
		if code, _ := apiDo(t, http.MethodPost, board1+"/columns", "", `{"name":"x"}`); code != http.StatusUnauthorized {
			t.Fatalf("anonymous add column: %d, want 401", code)
		}
	})

	t.Run("columns: add, rename, reorder, delete", func(t *testing.T) {
		if code, body := apiDo(t, http.MethodPost, board1+"/columns", bob, `{"name":"Blocked","position":1}`); code != http.StatusCreated {
			t.Fatalf("add: %d %s", code, body)
		}
		if got := names(); !reflect.DeepEqual(got, []string{"To be scheduled", "Blocked", "Future", "Now", "In progress", "Done"}) {
			t.Fatalf("after add: %v", got)
		}
		if code, _ := apiDo(t, http.MethodPost, board1+"/columns", bob, `{"name":"Now"}`); code != http.StatusConflict {
			t.Fatalf("duplicate name: %d, want 409", code)
		}
		if code, _ := apiDo(t, http.MethodPatch, board1+"/columns/"+itoa(colID("Blocked")), bob, `{"name":"Waiting","position":5}`); code != http.StatusOK {
			t.Fatalf("rename and move: %d", code)
		}
		if got := names(); !reflect.DeepEqual(got, []string{"To be scheduled", "Future", "Now", "In progress", "Done", "Waiting"}) {
			t.Fatalf("after move: %v", got)
		}
		if code, _ := apiDo(t, http.MethodDelete, board1+"/columns/"+itoa(colID("Now")), bob, ""); code != http.StatusConflict {
			t.Fatalf("delete column with cards without move_to: %d, want 409", code)
		}
		if code, body := apiDo(t, http.MethodDelete, board1+"/columns/"+itoa(colID("Now"))+"?move_to="+itoa(colID("Future")), bob, ""); code != http.StatusNoContent {
			t.Fatalf("delete with move_to: %d %s", code, body)
		}
		var n int64
		db.Model(&BoardCard{}).Where("column_id = ?", colID("Future")).Count(&n)
		if n != 2 {
			t.Fatalf("cards in Future after move: %d, want 2", n)
		}
		if got := names(); !reflect.DeepEqual(got, []string{"To be scheduled", "Future", "In progress", "Done", "Waiting"}) {
			t.Fatalf("after delete: %v", got)
		}
	})

	t.Run("moving into Done closes the issue, out reopens it", func(t *testing.T) {
		var card BoardCard
		db.Where("issue_id = ?", issue1.ID).First(&card)
		if code, body := apiDo(t, http.MethodPatch, board1+"/cards/"+itoa(card.ID), bob, `{"column_id":`+itoa(colID("Done"))+`}`); code != http.StatusOK {
			t.Fatalf("move to Done: %d %s", code, body)
		}
		var is Issue
		db.First(&is, issue1.ID)
		if is.State != "closed" || is.ClosedAt == nil {
			t.Fatalf("issue after Done: %+v", is)
		}
		if code, _ := apiDo(t, http.MethodPatch, board1+"/cards/"+itoa(card.ID), bob, `{"column_id":`+itoa(colID("Future"))+`,"position":0}`); code != http.StatusOK {
			t.Fatalf("move out of Done: %d", code)
		}
		var reopened Issue
		db.First(&reopened, issue1.ID)
		if reopened.State != "open" || reopened.ClosedAt != nil {
			t.Fatalf("issue after leaving Done: %+v", reopened)
		}
	})

	t.Run("setting a date does not move the card, null clears it", func(t *testing.T) {
		var card BoardCard
		db.Where("issue_id = ?", issue2.ID).First(&card)
		before := card.ColumnID
		if code, body := apiDo(t, http.MethodPatch, board1+"/cards/"+itoa(card.ID), bob, `{"scheduled_for":"2027-02-01"}`); code != http.StatusOK {
			t.Fatalf("set date: %d %s", code, body)
		}
		db.First(&card, card.ID)
		if card.ColumnID != before || card.ScheduledFor == nil {
			t.Fatalf("after set date: column %d (was %d), date %v", card.ColumnID, before, card.ScheduledFor)
		}
		if code, _ := apiDo(t, http.MethodPatch, board1+"/cards/"+itoa(card.ID), bob, `{"scheduled_for":null}`); code != http.StatusOK {
			t.Fatalf("clear date: %d", code)
		}
		var cleared BoardCard
		db.First(&cleared, card.ID)
		if cleared.ScheduledFor != nil {
			t.Fatalf("date not cleared: %v", cleared.ScheduledFor)
		}
		if code, _ := apiDo(t, http.MethodPatch, board1+"/cards/"+itoa(card.ID), bob, `{"scheduled_for":"2027-02-30"}`); code != http.StatusBadRequest {
			t.Fatalf("bad date: %d, want 400", code)
		}
	})
}

// itoa is defined in issues_test.go.
var _ = json.Marshal
