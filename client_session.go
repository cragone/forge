package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
)

// forge whoami [--json]
//
// The CLI signs in with its token on every request, so it has no browser
// session. Browser sign-in and sign-out (POST /api/session, POST
// /api/session/logout) stay in the web UI and the API; the CLI's counterpart
// is this read of the identity behind the token.
func runWhoami(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("whoami", flag.ContinueOnError)
	fs.SetOutput(stderr)
	asJSON := fs.Bool("json", false, "print the answer as JSON")
	if _, err := parseInterleaved(fs, args); err != nil {
		return 2
	}
	cfg, err := loadConfig()
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	var who struct {
		User    string `json:"user"`
		IsAdmin bool   `json:"is_admin"`
	}
	if err := apiCall(cfg, http.MethodGet, "/api/session", nil, &who); err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	if *asJSON {
		b, err := json.Marshal(who)
		if err != nil {
			fmt.Fprintln(stderr, "unexpected server answer")
			return 1
		}
		fmt.Fprintln(stdout, string(b))
		return 0
	}
	if who.IsAdmin {
		fmt.Fprintf(stdout, "%s (admin)\n", who.User)
	} else {
		fmt.Fprintln(stdout, who.User)
	}
	return 0
}
