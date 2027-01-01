package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// forge pr <command> ... talks to the server's pull request API. Every command
// takes --json, which prints the server's answer unchanged. Without it the
// output is plain text. Exit codes: 0 success, 1 failure (server error or
// network), 2 usage.
const prUsage = `usage:
  forge pr create <repo> --head BRANCH --base BRANCH --title TEXT [--body TEXT] [--json]
  forge pr list <repo> [--state open|closed|merged|all] [--limit N] [--after N] [--json]
  forge pr view <repo> <number> [--json]
  forge pr diff <repo> <number> [--path FILE [--context N] [--ignore-whitespace]] [--json]
  forge pr files <repo> <number> [--json]
  forge pr viewed <repo> <number> <path> [--json]
  forge pr unviewed <repo> <number> <path> [--json]
  forge pr close <repo> <number> [--json]
  forge pr reopen <repo> <number> [--json]
  forge pr merge <repo> <number> [--strategy merge|squash|ff-only] [--head SHA] [--json]
  forge pr comments <repo> <number> [--json]
  forge pr comment <repo> <number> --body TEXT [--path FILE --line N [--start-line N] [--side old|new]] [--json]
  forge pr comment-edit <repo> <number> <comment-id> --body TEXT [--json]
  forge pr comment-delete <repo> <number> <comment-id> [--json]
  forge pr threads <repo> <number> [--unresolved] [--json]
  forge pr reply <repo> <number> <thread> --body TEXT [--json]
  forge pr resolve <repo> <number> <thread> [--json]
  forge pr unresolve <repo> <number> <thread> [--json]`

// runPR runs a forge pr command and returns the exit code.
func runPR(args []string, stdout, stderr io.Writer) int {
	if len(args) < 1 {
		fmt.Fprintln(stderr, prUsage)
		return 2
	}
	cmds := map[string]func([]string, io.Writer, io.Writer) int{
		"create":   prCreate,
		"list":     prList,
		"view":     prView,
		"diff":     prDiff,
		"close":    prClose,
		"reopen":   prReopen,
		"merge":    prMerge,
		"comments": prComments,
		"comment":  prComment,

		"files":          prFiles,
		"viewed":         prViewed,
		"unviewed":       prUnviewed,
		"threads":        prThreads,
		"reply":          prReply,
		"resolve":        prResolve,
		"unresolve":      prUnresolve,
		"comment-edit":   prCommentEdit,
		"comment-delete": prCommentDelete,
	}
	run, ok := cmds[args[0]]
	if !ok {
		fmt.Fprintf(stderr, "unknown pr command %q\n%s\n", args[0], prUsage)
		return 2
	}
	return run(args[1:], stdout, stderr)
}

// prFlags parses a command's flags and positional arguments. It returns the
// positionals, the --json setting, and false when the arguments are a usage error.
func prFlags(name string, args []string, stderr io.Writer, want int, define func(*flag.FlagSet)) ([]string, bool, bool) {
	fs := flag.NewFlagSet("pr "+name, flag.ContinueOnError)
	fs.SetOutput(stderr)
	asJSON := fs.Bool("json", false, "print the server's answer as JSON")
	if define != nil {
		define(fs)
	}
	pos, err := parseInterleaved(fs, args)
	if err != nil || len(pos) != want || !nameRe.MatchString(pos[0]) {
		fmt.Fprintf(stderr, "usage: forge pr %s ... (see the usage text)\n", name)
		return nil, false, false
	}
	return pos, *asJSON, true
}

// prNumber parses a pull request number argument.
func prNumber(s string) (string, bool) {
	n, err := strconv.ParseUint(s, 10, 63)
	if err != nil || n == 0 {
		return "", false
	}
	return strconv.FormatUint(n, 10), true
}

// prSend calls the API and prints the answer, as JSON or through text.
func prSend(stdout, stderr io.Writer, asJSON bool, method, path string, body any, text func(json.RawMessage) (string, error)) int {
	cfg, err := loadConfig()
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	var raw json.RawMessage
	if err := apiCall(cfg, method, path, body, &raw); err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	if asJSON {
		var buf bytes.Buffer
		if err := json.Compact(&buf, raw); err != nil {
			fmt.Fprintln(stderr, "unexpected server answer")
			return 1
		}
		fmt.Fprintln(stdout, buf.String())
		return 0
	}
	s, err := text(raw)
	if err != nil {
		fmt.Fprintln(stderr, "unexpected server answer")
		return 1
	}
	fmt.Fprint(stdout, s)
	return 0
}

// prPathFor builds /api/repos/<repo>/pulls[/<n>[/<rest>]].
func prPathFor(repo, number, rest string) string {
	p := "/api/repos/" + url.PathEscape(repo) + "/pulls"
	if number != "" {
		p += "/" + number
	}
	if rest != "" {
		p += "/" + rest
	}
	return p
}

// prLine is the one-line text form of a pull request.
func prLine(p pullJSON) string {
	return fmt.Sprintf("#%d %s [%s] %s -> %s (by %s)\n", p.Number, p.Title, p.State, p.Head, p.Base, p.Author)
}

func prOne(raw json.RawMessage) (string, error) {
	var p pullJSON
	if err := json.Unmarshal(raw, &p); err != nil {
		return "", err
	}
	return prLine(p), nil
}

func prCreate(args []string, stdout, stderr io.Writer) int {
	var head, base, title, body string
	pos, asJSON, ok := prFlags("create", args, stderr, 1, func(fs *flag.FlagSet) {
		fs.StringVar(&head, "head", "", "branch with the changes")
		fs.StringVar(&base, "base", "", "branch to merge into")
		fs.StringVar(&title, "title", "", "pull request title")
		fs.StringVar(&body, "body", "", "pull request description")
	})
	if !ok {
		return 2
	}
	if head == "" || base == "" || strings.TrimSpace(title) == "" {
		fmt.Fprintln(stderr, "usage: forge pr create <repo> --head BRANCH --base BRANCH --title TEXT [--body TEXT] [--json]")
		return 2
	}
	in := map[string]string{"title": title, "body": body, "head": head, "base": base}
	return prSend(stdout, stderr, asJSON, http.MethodPost, prPathFor(pos[0], "", ""), in, prOne)
}

func prList(args []string, stdout, stderr io.Writer) int {
	var state string
	var limit, after string
	pos, asJSON, ok := prFlags("list", args, stderr, 1, func(fs *flag.FlagSet) {
		fs.StringVar(&state, "state", "open", "open, closed, merged or all")
		fs.StringVar(&limit, "limit", "", "page size, 1 to 100")
		fs.StringVar(&after, "after", "", "list pull requests numbered below this one")
	})
	if !ok {
		return 2
	}
	q := url.Values{"state": {state}}
	if limit != "" {
		q.Set("limit", limit)
	}
	if after != "" {
		q.Set("after", after)
	}
	path := prPathFor(pos[0], "", "") + "?" + q.Encode()
	return prSend(stdout, stderr, asJSON, http.MethodGet, path, nil, func(raw json.RawMessage) (string, error) {
		var page struct {
			Pulls []pullJSON `json:"pulls"`
			Next  *uint      `json:"next"`
		}
		if err := json.Unmarshal(raw, &page); err != nil {
			return "", err
		}
		var b strings.Builder
		for _, p := range page.Pulls {
			b.WriteString(prLine(p))
		}
		if page.Next != nil {
			fmt.Fprintf(&b, "more: --after %d\n", *page.Next)
		}
		return b.String(), nil
	})
}

// prByNumber parses <repo> <number> and returns the API path for it.
func prByNumber(name string, args []string, stderr io.Writer, define func(*flag.FlagSet)) (string, string, bool, bool) {
	pos, asJSON, ok := prFlags(name, args, stderr, 2, define)
	if !ok {
		return "", "", false, false
	}
	n, ok := prNumber(pos[1])
	if !ok {
		fmt.Fprintln(stderr, "pull request number must be a positive integer")
		return "", "", false, false
	}
	return pos[0], n, asJSON, true
}

func prView(args []string, stdout, stderr io.Writer) int {
	repo, n, asJSON, ok := prByNumber("view", args, stderr, nil)
	if !ok {
		return 2
	}
	return prSend(stdout, stderr, asJSON, http.MethodGet, prPathFor(repo, n, ""), nil, prOne)
}

func prDiff(args []string, stdout, stderr io.Writer) int {
	var path, lines string
	var ignoreSpace bool
	repo, n, asJSON, ok := prByNumber("diff", args, stderr, func(fs *flag.FlagSet) {
		fs.StringVar(&path, "path", "", "show one changed file")
		fs.StringVar(&lines, "context", "", "lines around each change, with --path")
		fs.BoolVar(&ignoreSpace, "ignore-whitespace", false, "ignore whitespace changes, with --path")
	})
	if !ok {
		return 2
	}
	if path == "" && (lines != "" || ignoreSpace) {
		fmt.Fprintln(stderr, "--context and --ignore-whitespace need --path")
		return 2
	}
	if path != "" {
		q := url.Values{"path": {path}}
		if lines != "" {
			q.Set("context", lines)
		}
		if ignoreSpace {
			q.Set("w", "1")
		}
		return prSend(stdout, stderr, asJSON, http.MethodGet, prPathFor(repo, n, "files/diff")+"?"+q.Encode(), nil, prFileDiffText)
	}
	return prSend(stdout, stderr, asJSON, http.MethodGet, prPathFor(repo, n, "diff"), nil, func(raw json.RawMessage) (string, error) {
		var d struct {
			Diff string `json:"diff"`
		}
		if err := json.Unmarshal(raw, &d); err != nil {
			return "", err
		}
		return d.Diff, nil
	})
}

func prClose(args []string, stdout, stderr io.Writer) int {
	repo, n, asJSON, ok := prByNumber("close", args, stderr, nil)
	if !ok {
		return 2
	}
	return prSend(stdout, stderr, asJSON, http.MethodPost, prPathFor(repo, n, "close"), nil, prOne)
}

func prReopen(args []string, stdout, stderr io.Writer) int {
	repo, n, asJSON, ok := prByNumber("reopen", args, stderr, nil)
	if !ok {
		return 2
	}
	return prSend(stdout, stderr, asJSON, http.MethodPost, prPathFor(repo, n, "reopen"), nil, prOne)
}

func prMerge(args []string, stdout, stderr io.Writer) int {
	var strategy, head string
	repo, n, asJSON, ok := prByNumber("merge", args, stderr, func(fs *flag.FlagSet) {
		fs.StringVar(&strategy, "strategy", "merge", "merge, squash or ff-only")
		fs.StringVar(&head, "head", "", "merge only if the head branch is still at this commit")
	})
	if !ok {
		return 2
	}
	in := map[string]string{"strategy": strategy}
	if head != "" {
		in["head_sha"] = head
	}
	return prSend(stdout, stderr, asJSON, http.MethodPost, prPathFor(repo, n, "merge"), in, prOne)
}

func prComments(args []string, stdout, stderr io.Writer) int {
	repo, n, asJSON, ok := prByNumber("comments", args, stderr, nil)
	if !ok {
		return 2
	}
	return prSend(stdout, stderr, asJSON, http.MethodGet, prPathFor(repo, n, "comments"), nil, prCommentsText)
}

// prCommentsText formats a comment list, oldest first.
func prCommentsText(raw json.RawMessage) (string, error) {
	var list []struct {
		ID     uint   `json:"id"`
		Author string `json:"author"`
		Body   string `json:"body"`
	}
	if err := json.Unmarshal(raw, &list); err != nil {
		return "", err
	}
	var b strings.Builder
	for _, c := range list {
		fmt.Fprintf(&b, "[%d] %s: %s\n", c.ID, c.Author, c.Body)
	}
	return b.String(), nil
}

func prComment(args []string, stdout, stderr io.Writer) int {
	var body string
	var anchor anchorInput
	repo, n, asJSON, ok := prByNumber("comment", args, stderr, func(fs *flag.FlagSet) {
		fs.StringVar(&body, "body", "", "comment text")
		fs.StringVar(&anchor.Path, "path", "", "file to comment on")
		fs.IntVar(&anchor.Line, "line", 0, "line to comment on, or the last of a range")
		fs.IntVar(&anchor.StartLine, "start-line", 0, "first line of a range")
		fs.StringVar(&anchor.Side, "side", "", "old or new (default new)")
	})
	if !ok {
		return 2
	}
	if strings.TrimSpace(body) == "" {
		fmt.Fprintln(stderr, "usage: forge pr comment <repo> <number> --body TEXT [--json]")
		return 2
	}
	if anchor != (anchorInput{}) {
		if anchor.Path == "" || anchor.Line < 1 {
			fmt.Fprintln(stderr, "a line comment needs --path and --line")
			return 2
		}
		in := map[string]any{"body": body, "path": anchor.Path, "line": anchor.Line, "start_line": anchor.StartLine, "side": anchor.Side}
		return prSend(stdout, stderr, asJSON, http.MethodPost, prPathFor(repo, n, "threads"), in, prThreadOne)
	}
	in := map[string]string{"body": body}
	return prSend(stdout, stderr, asJSON, http.MethodPost, prPathFor(repo, n, "comments"), in, func(raw json.RawMessage) (string, error) {
		var c struct {
			ID uint `json:"id"`
		}
		if err := json.Unmarshal(raw, &c); err != nil {
			return "", err
		}
		return fmt.Sprintf("comment %d added\n", c.ID), nil
	})
}
