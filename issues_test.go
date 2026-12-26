package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strconv"
	"testing"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

// TestIssues covers issue and comment numbering, state, labels, assignees and
// permissions. It needs FORGE_TEST_DSN and is skipped otherwise.
func TestIssues(t *testing.T) {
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
	bob, err := newUser(db, "bob")
	if err != nil {
		t.Fatal(err)
	}
	carol, err := newUser(db, "carol")
	if err != nil {
		t.Fatal(err)
	}
	if code, body := apiDo(t, http.MethodPost, srv.URL+"/api/repos", alice, `{"name":"pub"}`); code != http.StatusCreated {
		t.Fatalf("create public repo: %d %s", code, body)
	}
	if code, body := apiDo(t, http.MethodPost, srv.URL+"/api/repos", alice, `{"name":"priv","private":true}`); code != http.StatusCreated {
		t.Fatalf("create private repo: %d %s", code, body)
	}
	// Bob is a member of pub, not of priv.
	var repoPub Repo
	if err := db.Where("name = ?", "pub").First(&repoPub).Error; err != nil {
		t.Fatal(err)
	}
	var bobUser User
	if err := db.Where("name = ?", "bob").First(&bobUser).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&RepoMember{RepoID: repoPub.ID, UserID: bobUser.ID}).Error; err != nil {
		t.Fatal(err)
	}

	issues := srv.URL + "/api/repos/pub/issues"

	t.Run("create needs a token", func(t *testing.T) {
		if code, _ := apiDo(t, http.MethodPost, issues, "", `{"title":"x"}`); code != http.StatusUnauthorized {
			t.Fatalf("anonymous create: %d, want 401", code)
		}
	})

	t.Run("create validates input", func(t *testing.T) {
		for _, body := range []string{
			`{"title":"   "}`,
			`{"title":"ok","labels":["bad\u0001"]}`,
			`{"title":"ok","assignees":["nobody"]}`,
			`{"title":"ok","body":"\u0001"}`,
		} {
			if code, _ := apiDo(t, http.MethodPost, issues, alice, body); code != http.StatusBadRequest {
				t.Fatalf("create %s: %d, want 400", body, code)
			}
		}
	})

	t.Run("numbers count up per repo", func(t *testing.T) {
		for want := uint(1); want <= 2; want++ {
			code, body := apiDo(t, http.MethodPost, issues, alice, `{"title":"first","labels":["bug","bug"," ui "],"assignees":["bob"]}`)
			if code != http.StatusCreated {
				t.Fatalf("create: %d %s", code, body)
			}
			var got issueJSON
			if err := json.Unmarshal([]byte(body), &got); err != nil {
				t.Fatal(err)
			}
			if got.Number != want || got.State != "open" || got.Author != "alice" {
				t.Fatalf("issue %+v, want number %d open by alice", got, want)
			}
		}
		// Labels are trimmed and de-duplicated; assignees are names.
		_, body := apiDo(t, http.MethodGet, issues+"/1", "", "")
		var got issueJSON
		if err := json.Unmarshal([]byte(body), &got); err != nil {
			t.Fatal(err)
		}
		if len(got.Labels) != 2 || got.Labels[0] != "bug" || got.Labels[1] != "ui" {
			t.Fatalf("labels %v, want [bug ui]", got.Labels)
		}
		if len(got.Assignees) != 1 || got.Assignees[0] != "bob" {
			t.Fatalf("assignees %v, want [bob]", got.Assignees)
		}
	})

	t.Run("list filters by state and newest first", func(t *testing.T) {
		if code, body := apiDo(t, http.MethodPatch, issues+"/1", alice, `{"state":"closed"}`); code != http.StatusOK {
			t.Fatalf("close: %d %s", code, body)
		}
		_, body := apiDo(t, http.MethodGet, issues, "", "")
		var open issuePage
		if err := json.Unmarshal([]byte(body), &open); err != nil {
			t.Fatal(err)
		}
		if len(open.Issues) != 1 || open.Issues[0].Number != 2 {
			t.Fatalf("open list %+v, want only #2", open.Issues)
		}
		_, body = apiDo(t, http.MethodGet, issues+"?state=closed", "", "")
		var closed issuePage
		_ = json.Unmarshal([]byte(body), &closed)
		if len(closed.Issues) != 1 || closed.Issues[0].Number != 1 || closed.Issues[0].ClosedAt == nil {
			t.Fatalf("closed list %+v, want #1 with closed_at", closed.Issues)
		}
		if code, _ := apiDo(t, http.MethodGet, issues+"?state=bogus", "", ""); code != http.StatusBadRequest {
			t.Fatalf("bad state filter: %d, want 400", code)
		}
	})

	t.Run("reopen clears closed_at", func(t *testing.T) {
		if code, body := apiDo(t, http.MethodPatch, issues+"/1", alice, `{"state":"open"}`); code != http.StatusOK {
			t.Fatalf("reopen: %d %s", code, body)
		}
		_, body := apiDo(t, http.MethodGet, issues+"/1", "", "")
		var got issueJSON
		_ = json.Unmarshal([]byte(body), &got)
		if got.State != "open" || got.ClosedAt != nil {
			t.Fatalf("after reopen: %+v", got)
		}
	})

	t.Run("only author or member may edit", func(t *testing.T) {
		if code, _ := apiDo(t, http.MethodPatch, issues+"/2", carol, `{"title":"hijack"}`); code != http.StatusForbidden {
			t.Fatalf("non-member edit: %d, want 403", code)
		}
		if code, _ := apiDo(t, http.MethodPatch, issues+"/2", bob, `{"title":"member edit"}`); code != http.StatusOK {
			t.Fatalf("member edit: %d, want 200", code)
		}
	})

	t.Run("member can label and assign, unknown names are refused", func(t *testing.T) {
		if code, _ := apiDo(t, http.MethodPatch, issues+"/2", bob, `{"assignees":["nobody"]}`); code != http.StatusBadRequest {
			t.Fatalf("unknown assignee: %d, want 400", code)
		}
		if code, _ := apiDo(t, http.MethodPatch, issues+"/2", bob, `{"labels":["p1"],"assignees":[]}`); code != http.StatusOK {
			t.Fatalf("labels: %d, want 200", code)
		}
	})

	t.Run("comments: create, edit, delete with permissions", func(t *testing.T) {
		comments := issues + "/2/comments"
		code, body := apiDo(t, http.MethodPost, comments, bob, `{"body":"hello"}`)
		if code != http.StatusCreated {
			t.Fatalf("comment: %d %s", code, body)
		}
		var cm commentJSON
		if err := json.Unmarshal([]byte(body), &cm); err != nil {
			t.Fatal(err)
		}
		if cm.Author != "bob" || cm.Body != "hello" {
			t.Fatalf("comment %+v", cm)
		}
		if code, _ := apiDo(t, http.MethodPost, comments, "", `{"body":"anon"}`); code != http.StatusUnauthorized {
			t.Fatalf("anonymous comment: %d, want 401", code)
		}
		// Carol is not a member of pub, but can read it; she may comment, not edit bob's.
		if code, _ := apiDo(t, http.MethodPost, comments, carol, `{"body":"from carol"}`); code != http.StatusCreated {
			t.Fatalf("reader comment: %d, want 201", code)
		}
		item := comments + "/" + itoa(cm.ID)
		if code, _ := apiDo(t, http.MethodPatch, item, carol, `{"body":"edit"}`); code != http.StatusForbidden {
			t.Fatalf("other user edit: %d, want 403", code)
		}
		if code, _ := apiDo(t, http.MethodPatch, item, bob, `{"body":"edited"}`); code != http.StatusOK {
			t.Fatalf("author edit: %d, want 200", code)
		}
		if code, _ := apiDo(t, http.MethodDelete, item, bob, ""); code != http.StatusNoContent {
			t.Fatalf("author delete: %d, want 204", code)
		}
		_, body = apiDo(t, http.MethodGet, comments, "", "")
		var list []commentJSON
		_ = json.Unmarshal([]byte(body), &list)
		if len(list) != 1 || list[0].Author != "carol" {
			t.Fatalf("comment list %+v, want only carol's", list)
		}
	})

	t.Run("private repo answers 404 to outsiders", func(t *testing.T) {
		priv := srv.URL + "/api/repos/priv/issues"
		if code, _ := apiDo(t, http.MethodPost, srv.URL+"/api/repos/priv/issues", alice, `{"title":"secret"}`); code != http.StatusCreated {
			t.Fatalf("owner create on private: %d", code)
		}
		if code, _ := apiDo(t, http.MethodGet, priv, "", ""); code != http.StatusNotFound {
			t.Fatalf("anonymous list private: %d, want 404", code)
		}
		if code, _ := apiDo(t, http.MethodGet, priv+"/1", carol, ""); code != http.StatusNotFound {
			t.Fatalf("outsider get private: %d, want 404", code)
		}
		if code, _ := apiDo(t, http.MethodPost, priv, carol, `{"title":"x"}`); code != http.StatusNotFound {
			t.Fatalf("outsider create private: %d, want 404", code)
		}
	})
}

// itoa formats a uint for a URL path.
func itoa(n uint) string {
	return strconv.FormatUint(uint64(n), 10)
}

// issuePage is the list response shape.
type issuePage struct {
	Issues []issueJSON `json:"issues"`
	Next   *uint       `json:"next"`
}

// TestIssueListPaging walks a list with limit and after. It needs
// FORGE_TEST_DSN and is skipped otherwise.
func TestIssueListPaging(t *testing.T) {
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
	if code, body := apiDo(t, http.MethodPost, srv.URL+"/api/repos", alice, `{"name":"pages"}`); code != http.StatusCreated {
		t.Fatalf("create repo: %d %s", code, body)
	}
	url := srv.URL + "/api/repos/pages/issues"
	for i := 0; i < 5; i++ {
		if code, body := apiDo(t, http.MethodPost, url, alice, `{"title":"t"}`); code != http.StatusCreated {
			t.Fatalf("create: %d %s", code, body)
		}
	}

	var seen []uint
	after := ""
	for pages := 0; pages < 10; pages++ {
		target := url + "?limit=2"
		if after != "" {
			target += "&after=" + after
		}
		code, body := apiDo(t, http.MethodGet, target, "", "")
		if code != http.StatusOK {
			t.Fatalf("page: %d %s", code, body)
		}
		var page issuePage
		if err := json.Unmarshal([]byte(body), &page); err != nil {
			t.Fatal(err)
		}
		for _, is := range page.Issues {
			seen = append(seen, is.Number)
		}
		if page.Next == nil {
			break
		}
		after = strconv.FormatUint(uint64(*page.Next), 10)
	}
	if !reflect.DeepEqual(seen, []uint{5, 4, 3, 2, 1}) {
		t.Fatalf("paged numbers %v, want [5 4 3 2 1]", seen)
	}
	if code, _ := apiDo(t, http.MethodGet, url+"?limit=0", "", ""); code != http.StatusBadRequest {
		t.Fatalf("limit=0: %d, want 400", code)
	}
	if code, _ := apiDo(t, http.MethodGet, url+"?limit=101", "", ""); code != http.StatusBadRequest {
		t.Fatalf("limit=101: %d, want 400", code)
	}
	if code, _ := apiDo(t, http.MethodGet, url+"?after=abc", "", ""); code != http.StatusBadRequest {
		t.Fatalf("after=abc: %d, want 400", code)
	}
}
