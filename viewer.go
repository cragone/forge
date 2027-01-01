package main

import (
	"net/http"
	"strings"
)

// viewer is the user a read is answered for. A token decides when one is sent.
// Without one, a GET or HEAD under /api/ is answered for the browser session,
// so the web UI shows the signed-in user's private repos. Git and every write
// still need what they needed before.
func (s *server) viewer(r *http.Request) (User, bool) {
	if requestToken(r) != "" {
		return s.optionalUser(r)
	}
	if (r.Method == http.MethodGet || r.Method == http.MethodHead) && strings.HasPrefix(r.URL.Path, "/api/") {
		_, u, ok := s.sessionFor(r)
		return u, ok
	}
	return User{}, false
}
