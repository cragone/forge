package main

// The issue CLI: forge subcommands for issues and their comments, over the
// JSON API.
//
//	forge issue list <repo> [--state open|closed|all] [--cursor N] [--limit N] [--json]
//	forge issue create <repo> <title> [--body TEXT] [--label NAME]... [--assignee USER]... [--json]
//	forge issue show <repo> <number> [--json]
//	forge issue edit <repo> <number> [--title T] [--body B] [--state open|closed]
//	    [--label NAME]... [--clear-labels] [--assignee USER]... [--clear-assignees] [--json]
//	forge issue comment list <repo> <number> [--json]
//	forge issue comment add <repo> <number> <body> [--json]
//	forge issue comment edit <repo> <number> <comment-id> <body> [--json]
//	forge issue comment delete <repo> <number> <comment-id>
//
// Text is passed as a flag or argument only; it is sent as JSON, never through
// a shell. A body that starts with "-" goes after "--". --label and --assignee
// repeat. On create they are the starting set. On edit they replace the whole
// set on the issue, as the API does; --clear-labels and --clear-assignees
// empty it. Only the fields given to edit are sent.

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const issueUsage = `usage:
  forge issue list <repo> [--state open|closed|all] [--cursor N] [--limit N] [--json]
  forge issue create <repo> <title> [--body TEXT] [--label NAME]... [--assignee USER]... [--json]
  forge issue show <repo> <number> [--json]
  forge issue edit <repo> <number> [--title T] [--body B] [--state open|closed] [--label NAME]... [--clear-labels] [--assignee USER]... [--clear-assignees] [--json]
  forge issue comment list <repo> <number> [--json]
  forge issue comment add <repo> <number> <body> [--json]
  forge issue comment edit <repo> <number> <comment-id> <body> [--json]
  forge issue comment delete <repo> <number> <comment-id>`

// repeated is a flag that can be given many times.
type repeated []string

func (r *repeated) String() string { return strings.Join(*r, ",") }

func (r *repeated) Set(v string) error {
	*r = append(*r, v)
	return nil
}

// runIssue handles `forge issue ...` and returns the exit code.
func runIssue(args []string, stdout, stderr io.Writer) int {
	if len(args) < 1 {
		fmt.Fprintln(stderr, issueUsage)
		return 2
	}
	var err error
	switch {
	case args[0] == "list":
		err = issueList(args[1:], stdout)
	case args[0] == "create":
		err = issueCreate(args[1:], stdout)
	case args[0] == "show":
		err = issueShow(args[1:], stdout)
	case args[0] == "edit":
		err = issueEdit(args[1:], stdout)
	case args[0] == "comment" && len(args) > 1 && args[1] == "list":
		err = commentList(args[2:], stdout)
	case args[0] == "comment" && len(args) > 1 && args[1] == "add":
		err = commentAdd(args[2:], stdout)
	case args[0] == "comment" && len(args) > 1 && args[1] == "edit":
		err = commentEdit(args[2:], stdout)
	case args[0] == "comment" && len(args) > 1 && args[1] == "delete":
		err = commentDelete(args[2:], stdout)
	default:
		fmt.Fprintln(stderr, issueUsage)
		return 2
	}
	if err == nil {
		return 0
	}
	var u usageErr
	if errors.As(err, &u) {
		fmt.Fprintln(stderr, u.msg)
		fmt.Fprintln(stderr, issueUsage)
		return 2
	}
	fmt.Fprintln(stderr, err)
	return 1
}

// issuePositive parses a positive number (an issue number or comment id).
func issuePositive(s, what string) (uint, error) {
	n, err := strconv.ParseUint(s, 10, 63)
	if err != nil || n == 0 {
		return 0, usageErr{msg: what + " must be a positive number"}
	}
	return uint(n), nil
}

// issueBase is /api/repos/<repo>/issues with the repo escaped.
func issueBase(repo string) string {
	return "/api/repos/" + url.PathEscape(repo) + "/issues"
}

// issueCall loads the config and runs one API call on an issue path.
func issueCall(method, path string, body, out any) error {
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	return apiCall(cfg, method, path, body, out)
}

// issueList prints one page of issues, newest first.
func issueList(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("forge issue list", flag.ContinueOnError)
	state := fs.String("state", "open", "open, closed or all")
	cursor := fs.Uint("cursor", 0, "list issues with a number below N (the next value from the last page)")
	limit := fs.Int("limit", 0, "issues per page, 1 to 100 (server default 30)")
	asJSON := fs.Bool("json", false, "print the server's JSON")
	pos, err := parseBoardArgs("forge issue list", fs, args, 1)
	if err != nil {
		return err
	}
	if *state != "open" && *state != "closed" && *state != "all" {
		return usageErr{msg: "--state must be open, closed or all"}
	}
	set := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })
	if set["limit"] && (*limit < 1 || *limit > 100) {
		return usageErr{msg: "--limit must be 1 to 100"}
	}
	if set["cursor"] && *cursor == 0 {
		return usageErr{msg: "--cursor must be a positive issue number"}
	}
	q := url.Values{"state": {*state}}
	if set["cursor"] {
		q.Set("after", strconv.FormatUint(uint64(*cursor), 10))
	}
	if set["limit"] {
		q.Set("limit", strconv.Itoa(*limit))
	}
	var raw json.RawMessage
	if err := issueCall(http.MethodGet, issueBase(pos[0])+"?"+q.Encode(), nil, &raw); err != nil {
		return err
	}
	if *asJSON {
		printJSON(stdout, raw)
		return nil
	}
	var page struct {
		Issues []issueJSON `json:"issues"`
		Next   *uint       `json:"next"`
	}
	if err := json.Unmarshal(raw, &page); err != nil {
		return fmt.Errorf("unexpected server answer: %w", err)
	}
	if len(page.Issues) == 0 {
		fmt.Fprintln(stdout, "no issues")
	}
	for _, is := range page.Issues {
		fmt.Fprintf(stdout, "#%d [%s] %s%s\n", is.Number, is.State, is.Title, labelSuffix(is.Labels))
	}
	if page.Next != nil {
		fmt.Fprintf(stdout, "next cursor: %d (pass --cursor %d for the next page)\n", *page.Next, *page.Next)
	}
	return nil
}

// labelSuffix is " [a, b]" for a non-empty label list, else "".
func labelSuffix(labels []string) string {
	if len(labels) == 0 {
		return ""
	}
	return " [" + strings.Join(labels, ", ") + "]"
}

// issueCreate creates an issue and prints its number.
func issueCreate(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("forge issue create", flag.ContinueOnError)
	body := fs.String("body", "", "issue body")
	var labels, assignees repeated
	fs.Var(&labels, "label", "label name, repeatable")
	fs.Var(&assignees, "assignee", "user name, repeatable")
	asJSON := fs.Bool("json", false, "print the server's JSON")
	pos, err := parseBoardArgs("forge issue create", fs, args, 2)
	if err != nil {
		return err
	}
	if strings.TrimSpace(pos[1]) == "" {
		return usageErr{msg: "title must not be empty"}
	}
	in := map[string]any{"title": pos[1], "body": *body}
	if len(labels) > 0 {
		in["labels"] = labels
	}
	if len(assignees) > 0 {
		in["assignees"] = assignees
	}
	var raw json.RawMessage
	if err := issueCall(http.MethodPost, issueBase(pos[0]), in, &raw); err != nil {
		return err
	}
	if *asJSON {
		printJSON(stdout, raw)
		return nil
	}
	var is issueJSON
	if err := json.Unmarshal(raw, &is); err != nil {
		return fmt.Errorf("unexpected server answer: %w", err)
	}
	fmt.Fprintf(stdout, "created issue #%d in %s\n", is.Number, pos[0])
	return nil
}

// issuePath is the API path of one issue, given its number text.
func issuePath(repo, number string) (string, uint, error) {
	n, err := issuePositive(number, "issue number")
	if err != nil {
		return "", 0, err
	}
	return issueBase(repo) + "/" + strconv.FormatUint(uint64(n), 10), n, nil
}

// issueShow prints one issue.
func issueShow(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("forge issue show", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "print the server's JSON")
	pos, err := parseBoardArgs("forge issue show", fs, args, 2)
	if err != nil {
		return err
	}
	path, _, err := issuePath(pos[0], pos[1])
	if err != nil {
		return err
	}
	var raw json.RawMessage
	if err := issueCall(http.MethodGet, path, nil, &raw); err != nil {
		return err
	}
	if *asJSON {
		printJSON(stdout, raw)
		return nil
	}
	var is issueJSON
	if err := json.Unmarshal(raw, &is); err != nil {
		return fmt.Errorf("unexpected server answer: %w", err)
	}
	fmt.Fprintf(stdout, "#%d %s\n", is.Number, is.Title)
	fmt.Fprintf(stdout, "state: %s  author: %s\n", is.State, is.Author)
	fmt.Fprintf(stdout, "labels: %s\n", joinOrDash(is.Labels))
	fmt.Fprintf(stdout, "assignees: %s\n", joinOrDash(is.Assignees))
	if is.Body != "" {
		fmt.Fprintf(stdout, "\n%s\n", is.Body)
	}
	return nil
}

// joinOrDash joins names with commas, or "-" when there are none.
func joinOrDash(names []string) string {
	if len(names) == 0 {
		return "-"
	}
	return strings.Join(names, ", ")
}

// issueEdit changes only the fields given. Labels and assignees given here
// replace the issue's whole set.
func issueEdit(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("forge issue edit", flag.ContinueOnError)
	title := fs.String("title", "", "new title")
	body := fs.String("body", "", "new body")
	state := fs.String("state", "", "open or closed")
	var labels, assignees repeated
	fs.Var(&labels, "label", "label name, repeatable; replaces all labels")
	fs.Var(&assignees, "assignee", "user name, repeatable; replaces all assignees")
	clearLabels := fs.Bool("clear-labels", false, "remove all labels")
	clearAssignees := fs.Bool("clear-assignees", false, "remove all assignees")
	asJSON := fs.Bool("json", false, "print the server's JSON")
	pos, err := parseBoardArgs("forge issue edit", fs, args, 2)
	if err != nil {
		return err
	}
	path, n, err := issuePath(pos[0], pos[1])
	if err != nil {
		return err
	}
	in := map[string]any{}
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "title":
			in["title"] = *title
		case "body":
			in["body"] = *body
		case "state":
			in["state"] = *state
		}
	})
	if _, ok := in["state"]; ok && *state != "open" && *state != "closed" {
		return usageErr{msg: "--state must be open or closed"}
	}
	if _, ok := in["title"]; ok && strings.TrimSpace(*title) == "" {
		return usageErr{msg: "--title must not be empty"}
	}
	if len(labels) > 0 && *clearLabels {
		return usageErr{msg: "--label and --clear-labels cannot be used together"}
	}
	if len(assignees) > 0 && *clearAssignees {
		return usageErr{msg: "--assignee and --clear-assignees cannot be used together"}
	}
	if len(labels) > 0 {
		in["labels"] = labels
	}
	if *clearLabels {
		in["labels"] = []string{}
	}
	if len(assignees) > 0 {
		in["assignees"] = assignees
	}
	if *clearAssignees {
		in["assignees"] = []string{}
	}
	if len(in) == 0 {
		return usageErr{msg: "nothing to change: give at least one field to edit"}
	}
	var raw json.RawMessage
	if err := issueCall(http.MethodPatch, path, in, &raw); err != nil {
		return err
	}
	if *asJSON {
		printJSON(stdout, raw)
		return nil
	}
	fmt.Fprintf(stdout, "updated issue #%d in %s\n", n, pos[0])
	return nil
}

// commentBase is the comments path of one issue.
func commentBase(repo, number string) (string, error) {
	path, _, err := issuePath(repo, number)
	if err != nil {
		return "", err
	}
	return path + "/comments", nil
}

// commentList prints an issue's comments, oldest first.
func commentList(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("forge issue comment list", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "print the server's JSON")
	pos, err := parseBoardArgs("forge issue comment list", fs, args, 2)
	if err != nil {
		return err
	}
	base, err := commentBase(pos[0], pos[1])
	if err != nil {
		return err
	}
	var raw json.RawMessage
	if err := issueCall(http.MethodGet, base, nil, &raw); err != nil {
		return err
	}
	if *asJSON {
		printJSON(stdout, raw)
		return nil
	}
	var cms []commentJSON
	if err := json.Unmarshal(raw, &cms); err != nil {
		return fmt.Errorf("unexpected server answer: %w", err)
	}
	if len(cms) == 0 {
		fmt.Fprintln(stdout, "no comments")
	}
	for _, cm := range cms {
		fmt.Fprintf(stdout, "comment %d by %s at %s\n%s\n\n", cm.ID, cm.Author, cm.CreatedAt.Format(time.RFC3339), cm.Body)
	}
	return nil
}

// commentAdd posts a comment and prints its id.
func commentAdd(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("forge issue comment add", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "print the server's JSON")
	pos, err := parseBoardArgs("forge issue comment add", fs, args, 3)
	if err != nil {
		return err
	}
	base, err := commentBase(pos[0], pos[1])
	if err != nil {
		return err
	}
	var raw json.RawMessage
	if err := issueCall(http.MethodPost, base, map[string]string{"body": pos[2]}, &raw); err != nil {
		return err
	}
	if *asJSON {
		printJSON(stdout, raw)
		return nil
	}
	var cm commentJSON
	if err := json.Unmarshal(raw, &cm); err != nil {
		return fmt.Errorf("unexpected server answer: %w", err)
	}
	fmt.Fprintf(stdout, "added comment %d to issue #%s\n", cm.ID, pos[1])
	return nil
}

// commentPath is the path of one comment: its id must be a positive number.
func commentPath(repo, number, id string) (string, uint, error) {
	base, err := commentBase(repo, number)
	if err != nil {
		return "", 0, err
	}
	cid, err := issuePositive(id, "comment id")
	if err != nil {
		return "", 0, err
	}
	return base + "/" + strconv.FormatUint(uint64(cid), 10), cid, nil
}

// commentEdit replaces a comment's body.
func commentEdit(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("forge issue comment edit", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "print the server's JSON")
	pos, err := parseBoardArgs("forge issue comment edit", fs, args, 4)
	if err != nil {
		return err
	}
	path, cid, err := commentPath(pos[0], pos[1], pos[2])
	if err != nil {
		return err
	}
	var raw json.RawMessage
	if err := issueCall(http.MethodPatch, path, map[string]string{"body": pos[3]}, &raw); err != nil {
		return err
	}
	if *asJSON {
		printJSON(stdout, raw)
		return nil
	}
	fmt.Fprintf(stdout, "updated comment %d on issue #%s\n", cid, pos[1])
	return nil
}

// commentDelete removes a comment.
func commentDelete(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("forge issue comment delete", flag.ContinueOnError)
	pos, err := parseBoardArgs("forge issue comment delete", fs, args, 3)
	if err != nil {
		return err
	}
	path, cid, err := commentPath(pos[0], pos[1], pos[2])
	if err != nil {
		return err
	}
	if err := issueCall(http.MethodDelete, path, nil, nil); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "deleted comment %d on issue #%s\n", cid, pos[1])
	return nil
}
