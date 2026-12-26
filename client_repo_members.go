package main

// `forge repo member` and `forge repo audit`: the collaborator list and the
// audit log of one repo. Both are owner-only on the server.
//
//	forge repo member list <name> [--json]
//	forge repo member add <name> <user> [--json]
//	forge repo member remove <name> <user> [--json]
//	forge repo audit <name> [--json] [--limit N]
//
// The audit log has no cursor on the server, so there is no paging beyond
// --limit. The server returns the newest events first.

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
)

// runRepoOwned handles `forge repo member ...` and `forge repo audit ...`.
func runRepoOwned(args []string, stdout, stderr io.Writer) int {
	var err error
	switch {
	case args[0] == "audit":
		err = repoAudit(args[1:], stdout)
	case args[0] == "member" && len(args) >= 2:
		err = repoMember(args[1], args[2:], stdout, stderr)
	default:
		err = usageErr{msg: "unknown command"}
	}
	if err == nil {
		return 0
	}
	var u usageErr
	if errors.As(err, &u) {
		fmt.Fprintln(stderr, u.msg)
		fmt.Fprintln(stderr, repoUsage)
		return 2
	}
	fmt.Fprintln(stderr, err)
	return 1
}

// repoMember runs one of list, add or remove.
func repoMember(sub string, args []string, stdout, stderr io.Writer) error {
	switch sub {
	case "list":
		return memberList(args, stdout)
	case "add":
		return memberChange(http.MethodPost, args, stdout)
	case "remove":
		return memberChange(http.MethodDelete, args, stdout)
	}
	return usageErr{msg: "forge repo member: want list, add or remove"}
}

// parseMemberArgs parses `<name> [--json]` (want 1) or `<name> <user> [--json]`
// (want 2). The repo name is checked by parseBoardArgs; the user name here.
func parseMemberArgs(cmd string, args []string, want int) ([]string, bool, error) {
	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "print the server's JSON")
	pos, err := parseBoardArgs(cmd, fs, args, want)
	if err != nil {
		return nil, false, err
	}
	if want == 2 && !nameRe.MatchString(pos[1]) {
		return nil, false, usageErr{msg: "invalid user name"}
	}
	return pos, *asJSON, nil
}

// memberList prints the users with push access, besides the owner.
func memberList(args []string, stdout io.Writer) error {
	pos, asJSON, err := parseMemberArgs("forge repo member list", args, 1)
	if err != nil {
		return err
	}
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	var raw json.RawMessage
	if err := apiCall(cfg, http.MethodGet, repoMembersPath(pos[0]), nil, &raw); err != nil {
		return err
	}
	if asJSON {
		printJSON(stdout, raw)
		return nil
	}
	var names []string
	if err := json.Unmarshal(raw, &names); err != nil {
		return errors.New("unexpected server answer")
	}
	for _, n := range names {
		fmt.Fprintln(stdout, n)
	}
	return nil
}

// memberChange adds (POST) or removes (DELETE) one collaborator. The server
// answers 204 with no body, so --json prints the body only when there is one.
func memberChange(method string, args []string, stdout io.Writer) error {
	cmd := "forge repo member add"
	if method == http.MethodDelete {
		cmd = "forge repo member remove"
	}
	pos, asJSON, err := parseMemberArgs(cmd, args, 2)
	if err != nil {
		return err
	}
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	repo, user := pos[0], pos[1]
	var raw json.RawMessage
	if method == http.MethodPost {
		body := map[string]any{"user": user}
		err = apiCall(cfg, method, repoMembersPath(repo), body, &raw)
	} else {
		err = apiCall(cfg, method, repoMembersPath(repo)+"/"+url.PathEscape(user), nil, &raw)
	}
	if err != nil {
		return err
	}
	if asJSON {
		if len(raw) > 0 {
			printJSON(stdout, raw)
		}
		return nil
	}
	if method == http.MethodPost {
		fmt.Fprintf(stdout, "added %s to %s\n", user, repo)
	} else {
		fmt.Fprintf(stdout, "removed %s from %s\n", user, repo)
	}
	return nil
}

// auditEvent is one audit log line. The server's AuditEvent has no json tags,
// so the keys are the Go field names; decoding is case-insensitive.
type auditEvent struct {
	At     string `json:"At"`
	Event  string `json:"Event"`
	Actor  string `json:"Actor"`
	Status int    `json:"Status"`
	IP     string `json:"IP"`
}

// repoAudit prints the newest audit events for a repo (owner only).
func repoAudit(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("forge repo audit", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "print the server's JSON")
	limit := fs.Int("limit", 0, "most events to return (the server caps it)")
	pos, err := parseBoardArgs("forge repo audit", fs, args, 1)
	if err != nil {
		return err
	}
	limitSet := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "limit" {
			limitSet = true
		}
	})
	query := url.Values{}
	if limitSet {
		if *limit < 1 {
			return usageErr{msg: "--limit must be at least 1"}
		}
		query.Set("limit", strconv.Itoa(*limit))
	}
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	path := "/api/repos/" + url.PathEscape(pos[0]) + "/audit"
	if enc := query.Encode(); enc != "" {
		path += "?" + enc
	}
	var raw json.RawMessage
	if err := apiCall(cfg, http.MethodGet, path, nil, &raw); err != nil {
		return err
	}
	if *asJSON {
		printJSON(stdout, raw)
		return nil
	}
	var events []auditEvent
	if err := json.Unmarshal(raw, &events); err != nil {
		return errors.New("unexpected server answer")
	}
	for _, ev := range events {
		fmt.Fprintf(stdout, "%s  %s  %s  %d  %s\n", ev.At, ev.Event, ev.Actor, ev.Status, ev.IP)
	}
	return nil
}

// repoMembersPath is /api/repos/<repo>/members with the repo escaped.
func repoMembersPath(repo string) string {
	return "/api/repos/" + url.PathEscape(repo) + "/members"
}
