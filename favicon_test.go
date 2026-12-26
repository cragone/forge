package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestFaviconServed(t *testing.T) {
	s := &server{}
	r := s.routes()
	for _, p := range []string{"/favicon.svg", "/favicon.ico"} {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, p, nil))
		if w.Code != http.StatusOK {
			t.Fatalf("%s: status %d", p, w.Code)
		}
		if ct := w.Header().Get("Content-Type"); ct != "image/svg+xml" {
			t.Errorf("%s: content type %q", p, ct)
		}
		if !bytes.Contains(w.Body.Bytes(), []byte("<svg")) {
			t.Errorf("%s: body is not an SVG", p)
		}
	}
}

func TestFaviconIsSmallAndMonochromePalette(t *testing.T) {
	allowed := []string{"#1c1c1e", "#f2efe9", "#e8602c"}
	s := string(faviconSVG)
	if len(faviconSVG) > 2048 {
		t.Errorf("favicon is %d bytes, want <= 2048", len(faviconSVG))
	}
	for _, f := range strings.Split(s, "fill=\"")[1:] {
		c := f[:strings.Index(f, "\"")]
		ok := false
		for _, a := range allowed {
			ok = ok || c == a
		}
		if !ok {
			t.Errorf("fill %q is outside the forge palette", c)
		}
	}
}
