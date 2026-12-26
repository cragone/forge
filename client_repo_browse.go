package main

// Repo browsing: `forge repo` subcommands that read a repo's files, commits,
// refs and README through the API. Each one maps to one GET endpoint.
//
//	forge repo tree    <name> [PATH] [--ref REF] [--json]
//	forge repo blob    <name> <PATH> [--ref REF] [--json]
//	forge repo raw     <name> <PATH> [--ref REF]
//	forge repo commits <name> [--ref REF] [--json]
//	forge repo commit  <name> <SHA> [--json]
//	forge repo branches <name> [--json]
//	forge repo tags    <name> [--json]
//	forge repo readme  <name> [--ref REF] [--json]
//
// Human output:
//   - tree: one entry per line, directories with a trailing "/".
//   - blob: the file's text, as the server returns it.
//   - raw: the file's bytes exactly as stored, nothing added.
//   - commits: "hash  author  subject", newest first.
//   - commit: the patch text (the server's diff field), nothing else.
//   - branches, tags: "name  commit".
//   - readme: the sanitized HTML the server returns, printed as-is (not
//     rendered, not converted to text).
//
// --json prints the server's JSON. The exception is blob: the server answers
// blob as plain text, so --json prints a client-built object instead:
// {"ref": REF, "path": PATH, "content": TEXT}. Invalid UTF-8 in the file is
// replaced in that JSON. Use raw for exact bytes.
//
// REF defaults to HEAD. Names, refs, paths and SHAs are checked here with the
// same rules the server uses, so bad input is a usage error (exit 2). Values
// go into URLs with escaping, and nothing is passed through a shell.

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
)

// repoBrowseCommands are the `forge repo` subcommands handled here.
var repoBrowseCommands = map[string]bool{
	"tree": true, "blob": true, "raw": true, "commits": true, "commit": true,
	"branches": true, "tags": true, "readme": true,
}

// errUnexpectedAnswer is returned when the server's JSON does not have the
// expected shape.
var errUnexpectedAnswer = errors.New("unexpected server answer")

// runRepoBrowse runs one browse subcommand and returns the exit code.
func runRepoBrowse(args []string, stdout, stderr io.Writer) int {
	err := repoBrowse(args[0], args[1:], stdout, stderr)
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

// repoBrowse dispatches one browse subcommand by name.
func repoBrowse(cmd string, args []string, stdout, stderr io.Writer) error {
	switch cmd {
	case "tree":
		return repoTree(args, stdout)
	case "blob":
		return repoBlob(args, stdout)
	case "raw":
		return repoRaw(args, stdout)
	case "commits":
		return repoCommits(args, stdout)
	case "commit":
		return repoCommit(args, stdout)
	case "branches":
		return repoRefs(cmd, args, stdout)
	case "tags":
		return repoRefs(cmd, args, stdout)
	case "readme":
		return repoReadme(args, stdout)
	}
	return usageErr{msg: fmt.Sprintf("unknown repo command %q", cmd)}
}

// parseBrowseArgs parses flags and positional arguments for a browse command.
// The number of positional arguments must be between lo and hi, and the
// first one is the repo name.
func parseBrowseArgs(cmd string, fs *flag.FlagSet, args []string, lo, hi int) ([]string, error) {
	fs.SetOutput(io.Discard)
	pos, err := parseInterleaved(fs, args)
	if err != nil {
		return nil, usageErr{msg: "forge repo " + cmd + ": " + err.Error()}
	}
	if len(pos) < lo || len(pos) > hi {
		return nil, usageErr{msg: fmt.Sprintf("forge repo %s: wrong number of arguments", cmd)}
	}
	if !nameRe.MatchString(pos[0]) {
		return nil, usageErr{msg: "invalid repo name"}
	}
	return pos, nil
}

// browseQuery checks ref and path and returns the query values. An empty ref
// or path is left out, so the server uses its default (HEAD, or the root).
func browseQuery(ref, path string) (url.Values, error) {
	q := url.Values{}
	if ref != "" {
		if !refRe.MatchString(ref) {
			return nil, usageErr{msg: "invalid ref"}
		}
		q.Set("ref", ref)
	}
	if path != "" {
		if !validRepoPath(path) {
			return nil, usageErr{msg: "invalid path"}
		}
		q.Set("path", path)
	}
	return q, nil
}

// validRepoPath mirrors the server's cleanPath check: no absolute paths, no
// "..", no colon, no NUL.
func validRepoPath(p string) bool {
	return !(strings.HasPrefix(p, "/") || strings.Contains(p, "..") || strings.ContainsAny(p, "\x00:"))
}

// browseGet sends GET /api/repos/<repo><sub>?<q> and decodes the answer into
// out. Pass *[]byte to get the raw answer bytes.
func browseGet(cfg clientConfig, repo, sub string, q url.Values, out any) error {
	path := "/api/repos/" + url.PathEscape(repo) + sub
	if len(q) > 0 {
		path += "?" + q.Encode()
	}
	return apiCall(cfg, http.MethodGet, path, nil, out)
}

// repoTree lists a directory at a ref.
func repoTree(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("forge repo tree", flag.ContinueOnError)
	ref := fs.String("ref", "", "ref to read (default HEAD)")
	asJSON := fs.Bool("json", false, "print the server's JSON")
	pos, err := parseBrowseArgs("tree", fs, args, 1, 2)
	if err != nil {
		return err
	}
	path := ""
	if len(pos) == 2 {
		path = pos[1]
	}
	q, err := browseQuery(*ref, path)
	if err != nil {
		return err
	}
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	var raw json.RawMessage
	if err := browseGet(cfg, pos[0], "/tree", q, &raw); err != nil {
		return err
	}
	if *asJSON {
		printJSON(stdout, raw)
		return nil
	}
	var list []struct {
		Type string `json:"type"`
		Name string `json:"name"`
	}
	if err := json.Unmarshal(raw, &list); err != nil {
		return errUnexpectedAnswer
	}
	for _, e := range list {
		name := e.Name
		if e.Type == "tree" {
			name += "/"
		}
		fmt.Fprintln(stdout, name)
	}
	return nil
}

// repoBlob prints one file as text.
func repoBlob(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("forge repo blob", flag.ContinueOnError)
	ref := fs.String("ref", "", "ref to read (default HEAD)")
	asJSON := fs.Bool("json", false, "print a JSON object with the content")
	pos, err := parseBrowseArgs("blob", fs, args, 2, 2)
	if err != nil {
		return err
	}
	path := pos[1]
	if path == "" {
		return usageErr{msg: "forge repo blob: a path is required"}
	}
	q, err := browseQuery(*ref, path)
	if err != nil {
		return err
	}
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	var data []byte
	if err := browseGet(cfg, pos[0], "/blob", q, &data); err != nil {
		return err
	}
	if *asJSON {
		r := *ref
		if r == "" {
			r = "HEAD"
		}
		out, err := json.Marshal(map[string]string{"ref": r, "path": path, "content": string(data)})
		if err != nil {
			return err
		}
		fmt.Fprintln(stdout, string(out))
		return nil
	}
	_, err = stdout.Write(data)
	return err
}

// repoRaw writes one file's bytes exactly as the server returns them.
func repoRaw(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("forge repo raw", flag.ContinueOnError)
	ref := fs.String("ref", "", "ref to read (default HEAD)")
	pos, err := parseBrowseArgs("raw", fs, args, 2, 2)
	if err != nil {
		return err
	}
	path := pos[1]
	if path == "" {
		return usageErr{msg: "forge repo raw: a path is required"}
	}
	q, err := browseQuery(*ref, path)
	if err != nil {
		return err
	}
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	var data []byte
	if err := browseGet(cfg, pos[0], "/raw", q, &data); err != nil {
		return err
	}
	_, err = stdout.Write(data)
	return err
}

// repoCommits lists recent commits on a ref.
func repoCommits(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("forge repo commits", flag.ContinueOnError)
	ref := fs.String("ref", "", "ref to list (default HEAD)")
	asJSON := fs.Bool("json", false, "print the server's JSON")
	pos, err := parseBrowseArgs("commits", fs, args, 1, 1)
	if err != nil {
		return err
	}
	q, err := browseQuery(*ref, "")
	if err != nil {
		return err
	}
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	var raw json.RawMessage
	if err := browseGet(cfg, pos[0], "/commits", q, &raw); err != nil {
		return err
	}
	if *asJSON {
		printJSON(stdout, raw)
		return nil
	}
	var list []struct {
		Hash    string `json:"hash"`
		Author  string `json:"author"`
		Subject string `json:"subject"`
	}
	if err := json.Unmarshal(raw, &list); err != nil {
		return errUnexpectedAnswer
	}
	for _, c := range list {
		fmt.Fprintf(stdout, "%s  %s  %s\n", c.Hash, c.Author, c.Subject)
	}
	return nil
}

// repoCommit shows one commit. Human output is the patch text.
func repoCommit(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("forge repo commit", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "print the server's JSON")
	pos, err := parseBrowseArgs("commit", fs, args, 2, 2)
	if err != nil {
		return err
	}
	sha := pos[1]
	if !shaRe.MatchString(sha) {
		return usageErr{msg: "invalid commit SHA"}
	}
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	var raw json.RawMessage
	if err := browseGet(cfg, pos[0], "/commits/"+url.PathEscape(sha), nil, &raw); err != nil {
		return err
	}
	if *asJSON {
		printJSON(stdout, raw)
		return nil
	}
	var c struct {
		Diff string `json:"diff"`
	}
	if err := json.Unmarshal(raw, &c); err != nil {
		return errUnexpectedAnswer
	}
	_, err = io.WriteString(stdout, c.Diff)
	return err
}

// repoRefs lists branches or tags. cmd is "branches" or "tags".
func repoRefs(cmd string, args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("forge repo "+cmd, flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "print the server's JSON")
	pos, err := parseBrowseArgs(cmd, fs, args, 1, 1)
	if err != nil {
		return err
	}
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	var raw json.RawMessage
	if err := browseGet(cfg, pos[0], "/"+cmd, nil, &raw); err != nil {
		return err
	}
	if *asJSON {
		printJSON(stdout, raw)
		return nil
	}
	var list []struct {
		Name   string `json:"name"`
		Commit string `json:"commit"`
	}
	if err := json.Unmarshal(raw, &list); err != nil {
		return errUnexpectedAnswer
	}
	for _, r := range list {
		fmt.Fprintf(stdout, "%s  %s\n", r.Name, r.Commit)
	}
	return nil
}

// repoReadme prints the README's sanitized HTML, as the server returns it.
func repoReadme(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("forge repo readme", flag.ContinueOnError)
	ref := fs.String("ref", "", "ref to read (default HEAD)")
	asJSON := fs.Bool("json", false, "print the server's JSON")
	pos, err := parseBrowseArgs("readme", fs, args, 1, 1)
	if err != nil {
		return err
	}
	q, err := browseQuery(*ref, "")
	if err != nil {
		return err
	}
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	var raw json.RawMessage
	if err := browseGet(cfg, pos[0], "/readme", q, &raw); err != nil {
		return err
	}
	if *asJSON {
		printJSON(stdout, raw)
		return nil
	}
	var r struct {
		HTML string `json:"html"`
	}
	if err := json.Unmarshal(raw, &r); err != nil {
		return errUnexpectedAnswer
	}
	_, err = io.WriteString(stdout, r.HTML)
	return err
}
