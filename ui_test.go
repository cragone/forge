package main

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// TestUIRouting needs no database: the UI and the unknown-path rules are
// served without touching it.
func TestUIRouting(t *testing.T) {
	s := &server{}
	srv := httptest.NewServer(s.routes())
	defer srv.Close()

	for _, p := range []string{"/api/nope", "/api/repos/x/nothing"} {
		code, body := apiGet(t, srv.URL+p)
		if code != http.StatusNotFound || body == "" {
			t.Errorf("GET %s: %d %q, want a JSON 404", p, code, body)
		}
		if got := body; len(got) < 2 || got[0] != '{' {
			t.Errorf("GET %s: body %q is not JSON", p, body)
		}
	}

	if code, _ := apiPost(t, srv.URL+"/", "", "x"); code != http.StatusMethodNotAllowed && code != http.StatusNotFound {
		t.Errorf("POST /: %d, want 405 or 404", code)
	}
}
