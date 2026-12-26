package main

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestSameOrigin(t *testing.T) {
	s := &server{publicHostname: "forge.example.test"}
	cases := []struct {
		name   string
		host   string
		origin string
		fetch  string
		want   bool
	}{
		{"origin matches host", "forge.example.test", "https://forge.example.test", "", true},
		{"origin matches public hostname", "127.0.0.1:8080", "https://forge.example.test", "", true},
		{"other origin refused", "forge.example.test", "https://evil.example", "", false},
		{"null origin refused", "forge.example.test", "null", "", false},
		{"no origin, same-origin fetch", "forge.example.test", "", "same-origin", true},
		{"no origin, cross-site fetch refused", "forge.example.test", "", "cross-site", false},
		{"no origin and no fetch metadata refused", "forge.example.test", "", "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodPost, "/api/session", nil)
			r.Host = tc.host
			if tc.origin != "" {
				r.Header.Set("Origin", tc.origin)
			}
			if tc.fetch != "" {
				r.Header.Set("Sec-Fetch-Site", tc.fetch)
			}
			if got := s.sameOrigin(r); got != tc.want {
				t.Errorf("sameOrigin = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestCSRFTokenIsDerivedFromCookie(t *testing.T) {
	a := csrfToken("cookie-one")
	if a != csrfToken("cookie-one") {
		t.Fatal("csrf token not deterministic")
	}
	if a == csrfToken("cookie-two") {
		t.Fatal("different sessions share a csrf token")
	}
	if a == "cookie-one" || len(a) != 64 {
		t.Fatalf("unexpected csrf token shape: %q", a)
	}
}
