package main

// `forge embed` subcommands: list, add and remove the runner pages that a
// repo's Runners tab shows. Writes are owner-only on the server.
//
//	forge embed list <repo> [--json]
//	forge embed add <repo> --title TEXT --url https://... [--json]
//	forge embed remove <repo> <id> [--json]
//
// The URL's origin must be on the server's FORGE_EMBED_ORIGINS allow-list. The
// server refuses any other origin and says so. Exit codes: 0 success, 1 failure
// (server error or network), 2 usage.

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

const embedUsage = `usage: forge embed list <repo> [--json]
       forge embed add <repo> --title TEXT --url https://... [--json]
       forge embed remove <repo> <id> [--json]`

// embedRecord is one embed as the server returns it.
type embedRecord struct {
	ID    uint   `json:"id"`
	Title string `json:"title"`
	URL   string `json:"url"`
}

// runEmbed handles `forge embed ...` and returns the exit code.
func runEmbed(args []string, stdout, stderr io.Writer) int {
	if len(args) < 1 {
		fmt.Fprintln(stderr, embedUsage)
		return 2
	}
	var err error
	switch args[0] {
	case "list":
		err = embedList(args[1:], stdout)
	case "add":
		err = embedAdd(args[1:], stdout)
	case "remove":
		err = embedRemove(args[1:], stdout)
	default:
		fmt.Fprintln(stderr, embedUsage)
		return 2
	}
	if err == nil {
		return 0
	}
	var u usageErr
	if errors.As(err, &u) {
		fmt.Fprintln(stderr, u.msg)
		fmt.Fprintln(stderr, embedUsage)
		return 2
	}
	fmt.Fprintln(stderr, err)
	return 1
}

// embedsPath is /api/repos/<repo>/embeds with the repo escaped.
func embedsPath(repo string) string {
	return "/api/repos/" + url.PathEscape(repo) + "/embeds"
}

// embedList prints the repo's embeds, one per line: id, title, url.
func embedList(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("forge embed list", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "print the server's JSON")
	pos, err := parseBoardArgs("forge embed list", fs, args, 1)
	if err != nil {
		return err
	}
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	var raw json.RawMessage
	if err := apiCall(cfg, http.MethodGet, embedsPath(pos[0]), nil, &raw); err != nil {
		return err
	}
	if *asJSON {
		printJSON(stdout, raw)
		return nil
	}
	var list []embedRecord
	if err := json.Unmarshal(raw, &list); err != nil {
		return errors.New("unexpected server answer")
	}
	for _, e := range list {
		fmt.Fprintf(stdout, "%d\t%s\t%s\n", e.ID, e.Title, e.URL)
	}
	return nil
}

// embedAdd adds one embed. Both --title and --url are required.
func embedAdd(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("forge embed add", flag.ContinueOnError)
	title := fs.String("title", "", "title shown above the frame (1 to 120 characters)")
	rawURL := fs.String("url", "", "https URL to show; its origin must be on FORGE_EMBED_ORIGINS")
	asJSON := fs.Bool("json", false, "print the server's JSON")
	pos, err := parseBoardArgs("forge embed add", fs, args, 1)
	if err != nil {
		return err
	}
	if *title == "" {
		return usageErr{msg: "--title is required"}
	}
	if *rawURL == "" {
		return usageErr{msg: "--url is required"}
	}
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	body := map[string]any{"title": *title, "url": *rawURL}
	var raw json.RawMessage
	if err := apiCall(cfg, http.MethodPost, embedsPath(pos[0]), body, &raw); err != nil {
		return err
	}
	if *asJSON {
		printJSON(stdout, raw)
		return nil
	}
	var e embedRecord
	if err := json.Unmarshal(raw, &e); err != nil {
		return errors.New("unexpected server answer")
	}
	fmt.Fprintf(stdout, "added embed %d to %s\n", e.ID, pos[0])
	return nil
}

// embedRemove deletes one embed by its id.
func embedRemove(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("forge embed remove", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "print the server's JSON")
	pos, err := parseBoardArgs("forge embed remove", fs, args, 2)
	if err != nil {
		return err
	}
	id, err := strconv.ParseUint(pos[1], 10, 63)
	if err != nil || id == 0 {
		return usageErr{msg: "embed id must be a positive number"}
	}
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	var raw json.RawMessage
	if err := apiCall(cfg, http.MethodDelete, embedsPath(pos[0])+"/"+strconv.FormatUint(id, 10), nil, &raw); err != nil {
		return err
	}
	if *asJSON {
		fmt.Fprintf(stdout, "{\"removed\":%d}\n", id)
		return nil
	}
	fmt.Fprintf(stdout, "removed embed %d from %s\n", id, pos[0])
	return nil
}
