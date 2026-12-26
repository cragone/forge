package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// fakeBoardAPI records every request and answers like the board API does for
// the calls the CLI makes. The board has columns Future (id 2) and Done (id 5),
// and card 9 is in Future for issue #4.
type fakeBoardAPI struct {
	mu   sync.Mutex
	reqs []string // "METHOD path?query body"
	fail map[string]int
}

func (f *fakeBoardAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	body, _ := io.ReadAll(r.Body)
	f.reqs = append(f.reqs, r.Method+" "+r.URL.RequestURI()+" "+strings.TrimSpace(string(body)))
	if r.Header.Get("Authorization") != "Bearer secret-token" {
		w.WriteHeader(http.StatusUnauthorized)
		w.Write([]byte(`{"error":"authentication required"}`))
		return
	}
	if code, ok := f.fail[r.Method+" "+r.URL.Path]; ok {
		w.WriteHeader(code)
		w.Write([]byte(`{"error":"refused by test"}`))
		return
	}
	switch {
	case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/board"):
		w.Write([]byte(`{"columns":[
			{"id":2,"name":"Future","position":0,"cards":[{"id":9,"position":0,"scheduled_for":null,"issue":{"number":4,"title":"x","labels":[]}}]},
			{"id":5,"name":"Done","position":1,"cards":[]}]}`))
	case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/issues"):
		w.WriteHeader(http.StatusCreated)
		w.Write([]byte(`{"number":4,"title":"Write docs","labels":[]}`))
	case r.Method == http.MethodPatch && strings.Contains(r.URL.Path, "/cards/"):
		w.Write([]byte(`{"id":9,"column_id":2,"position":0}`))
	case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/columns"):
		w.WriteHeader(http.StatusCreated)
		w.Write([]byte(`{"id":7,"name":"Review","position":1}`))
	case r.Method == http.MethodPatch && strings.Contains(r.URL.Path, "/columns/"):
		w.Write([]byte(`{"id":2,"name":"Renamed","position":0}`))
	case r.Method == http.MethodDelete:
		w.WriteHeader(http.StatusNoContent)
	default:
		w.WriteHeader(http.StatusNotFound)
		w.Write([]byte(`{"error":"no such route in test"}`))
	}
}

// setupFake starts the fake API and points the CLI at it.
func setupFake(t *testing.T, fail map[string]int) (*fakeBoardAPI, func()) {
	t.Helper()
	isolate(t)
	f := &fakeBoardAPI{fail: fail}
	srv := httptest.NewServer(f)
	t.Setenv("FORGE_URL", srv.URL)
	t.Setenv("FORGE_TOKEN", "secret-token")
	return f, srv.Close
}

func runCLI(args ...string) (int, string, string) {
	var out, errOut bytes.Buffer
	code := runClient(append([]string{"board"}, args...), &out, &errOut)
	return code, out.String(), errOut.String()
}

func TestCardAddWithColumnAndDate(t *testing.T) {
	f, done := setupFake(t, nil)
	defer done()
	code, out, errOut := runCLI("card", "add", "demo", "Write docs", "--column", "Done", "--date", "2027-01-04")
	if code != 0 {
		t.Fatalf("exit %d, stderr %q", code, errOut)
	}
	if !strings.Contains(out, "created #4 (card 9)") {
		t.Fatalf("output %q", out)
	}
	joined := strings.Join(f.reqs, "\n")
	for _, want := range []string{
		`POST /api/repos/demo/issues {"title":"Write docs"}`,
		`PATCH /api/repos/demo/board/cards/9 {"column_id":5}`,
		`PATCH /api/repos/demo/board/cards/9 {"scheduled_for":"2027-01-04"}`,
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("missing request %q in:\n%s", want, joined)
		}
	}
}

func TestCardAddFailureNamesTheStep(t *testing.T) {
	_, done := setupFake(t, map[string]int{"PATCH /api/repos/demo/board/cards/9": 403})
	defer done()
	code, _, errOut := runCLI("card", "add", "demo", "Write docs", "--date", "2027-01-04")
	if code != 1 || !strings.Contains(errOut, "set date") {
		t.Fatalf("exit %d, stderr %q; want 1 and a message naming the step", code, errOut)
	}
}

func TestCardAddBadDateIsUsageError(t *testing.T) {
	_, done := setupFake(t, nil)
	defer done()
	if code, _, _ := runCLI("card", "add", "demo", "x", "--date", "tomorrow"); code != 2 {
		t.Fatalf("bad date: exit %d, want 2", code)
	}
}

func TestCardMoveByColumnName(t *testing.T) {
	f, done := setupFake(t, nil)
	defer done()
	code, out, errOut := runCLI("card", "move", "demo", "9", "Done", "--position", "0", "--json")
	if code != 0 {
		t.Fatalf("exit %d, stderr %q", code, errOut)
	}
	if !strings.Contains(out, `"column_id"`) {
		t.Fatalf("--json output %q", out)
	}
	if !strings.Contains(strings.Join(f.reqs, "\n"), `PATCH /api/repos/demo/board/cards/9 {"column_id":5,"position":0}`) {
		t.Fatalf("requests %v", f.reqs)
	}
	if code, _, errOut := runCLI("card", "move", "demo", "9", "Nowhere"); code != 1 || !strings.Contains(errOut, "no column") {
		t.Fatalf("unknown column: exit %d, stderr %q", code, errOut)
	}
}

func TestColumnAddDoneFlag(t *testing.T) {
	f, done := setupFake(t, nil)
	defer done()
	if code, _, errOut := runCLI("column", "add", "demo", "Review", "--done"); code != 0 {
		t.Fatalf("exit %d, stderr %q", code, errOut)
	}
	if !strings.Contains(strings.Join(f.reqs, "\n"), `POST /api/repos/demo/board/columns {"is_done":true,"name":"Review"}`) {
		t.Fatalf("requests %v", f.reqs)
	}
}

func TestColumnRenameReorderRemove(t *testing.T) {
	f, done := setupFake(t, nil)
	defer done()
	if code, _, errOut := runCLI("column", "rename", "demo", "Future", "Renamed"); code != 0 {
		t.Fatalf("rename: exit %d, stderr %q", code, errOut)
	}
	if code, _, _ := runCLI("column", "reorder", "demo", "2"); code != 2 {
		t.Fatalf("reorder without --position: exit %d, want 2", code)
	}
	if code, _, errOut := runCLI("column", "reorder", "demo", "Future", "--position", "1"); code != 0 {
		t.Fatalf("reorder: exit %d, stderr %q", code, errOut)
	}
	if code, _, errOut := runCLI("column", "remove", "demo", "Future", "--move-to", "Done"); code != 0 {
		t.Fatalf("remove: exit %d, stderr %q", code, errOut)
	}
	joined := strings.Join(f.reqs, "\n")
	for _, want := range []string{
		`PATCH /api/repos/demo/board/columns/2 {"name":"Renamed"}`,
		`PATCH /api/repos/demo/board/columns/2 {"position":1}`,
		`DELETE /api/repos/demo/board/columns/2?move_to=5`,
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("missing %q in:\n%s", want, joined)
		}
	}
}

func TestBoardCommandsRefuseWithoutToken(t *testing.T) {
	_, done := setupFake(t, nil)
	defer done()
	t.Setenv("FORGE_TOKEN", "")
	if code, _, errOut := runCLI("column", "add", "demo", "Review"); code != 1 || !strings.Contains(errOut, "401") {
		t.Fatalf("no token: exit %d, stderr %q; want 1 with the 401", code, errOut)
	}
}

func TestBoardJSONIsValid(t *testing.T) {
	_, done := setupFake(t, nil)
	defer done()
	_, out, _ := runCLI("card", "add", "demo", "Write docs", "--json")
	var v map[string]any
	if err := json.Unmarshal([]byte(out), &v); err != nil {
		t.Fatalf("--json output %q is not JSON: %v", out, err)
	}
}
