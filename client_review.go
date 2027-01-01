package main

// forge pr commands for reviewing: changed files, threads, resolving and viewed
// marks. They use the flags, output rules and exit codes of client_pr.go.

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

func prFiles(args []string, stdout, stderr io.Writer) int {
	repo, n, asJSON, ok := prByNumber("files", args, stderr, nil)
	if !ok {
		return 2
	}
	return prSend(stdout, stderr, asJSON, http.MethodGet, prPathFor(repo, n, "files"), nil, func(raw json.RawMessage) (string, error) {
		var d struct {
			Files     []reviewFile `json:"files"`
			Truncated bool         `json:"truncated"`
		}
		if err := json.Unmarshal(raw, &d); err != nil {
			return "", err
		}
		var b strings.Builder
		for _, f := range d.Files {
			mark := " "
			if f.Viewed {
				mark = "x"
			}
			name := f.Path
			if f.OldPath != "" {
				name = f.OldPath + " -> " + f.Path
			}
			counts := fmt.Sprintf("+%d -%d", f.Additions, f.Deletions)
			if f.Binary {
				counts = "binary"
			}
			fmt.Fprintf(&b, "[%s] %s %s (%s)\n", mark, f.Status, name, counts)
		}
		if d.Truncated {
			b.WriteString("the file list is truncated\n")
		}
		return b.String(), nil
	})
}

// prFileDiffText prints one file's hunks the way a patch reads.
func prFileDiffText(raw json.RawMessage) (string, error) {
	var d struct {
		Path     string     `json:"path"`
		Binary   bool       `json:"binary"`
		TooLarge bool       `json:"too_large"`
		Hunks    []diffHunk `json:"hunks"`
	}
	if err := json.Unmarshal(raw, &d); err != nil {
		return "", err
	}
	switch {
	case d.Binary:
		return d.Path + ": binary file\n", nil
	case d.TooLarge:
		return d.Path + ": diff is too large to show\n", nil
	}
	var b strings.Builder
	for _, h := range d.Hunks {
		b.WriteString(h.Header + "\n")
		for _, l := range h.Lines {
			b.WriteString(l.Type + l.Text + "\n")
			if l.NoNewline {
				b.WriteString("\\ No newline at end of file\n")
			}
		}
	}
	return b.String(), nil
}

// threadPlace says where a thread is, for text output.
func threadPlace(t threadJSON) string {
	if t.Path == "" {
		return "general"
	}
	path, start, end := t.Path, t.StartLine, t.Line
	if t.Current != nil {
		path, start, end = t.Current.Path, t.Current.StartLine, t.Current.Line
	}
	place := path + ":" + strconv.Itoa(start)
	if end != start {
		place += "-" + strconv.Itoa(end)
	}
	if t.Side == sideOld {
		place += " (old side)"
	}
	if t.Outdated {
		place += " (outdated)"
	}
	return place
}

func threadText(t threadJSON) string {
	var b strings.Builder
	state := "open"
	if t.Resolved {
		state = "resolved by " + t.ResolvedBy
	}
	fmt.Fprintf(&b, "thread %d [%s] %s\n", t.ID, state, threadPlace(t))
	for _, c := range t.Comments {
		fmt.Fprintf(&b, "  [%d] %s: %s\n", c.ID, c.Author, strings.ReplaceAll(c.Body, "\n", "\n      "))
	}
	return b.String()
}

func prThreadOne(raw json.RawMessage) (string, error) {
	var t threadJSON
	if err := json.Unmarshal(raw, &t); err != nil {
		return "", err
	}
	return threadText(t), nil
}

func prThreads(args []string, stdout, stderr io.Writer) int {
	var unresolved bool
	repo, n, asJSON, ok := prByNumber("threads", args, stderr, func(fs *flag.FlagSet) {
		fs.BoolVar(&unresolved, "unresolved", false, "only threads that are not resolved")
	})
	if !ok {
		return 2
	}
	cfg, err := loadConfig()
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	var d struct {
		HeadSHA   string       `json:"head_sha"`
		MergeBase string       `json:"merge_base"`
		Threads   []threadJSON `json:"threads"`
	}
	if err := apiCall(cfg, http.MethodGet, prPathFor(repo, n, "threads"), nil, &d); err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	if unresolved {
		open := []threadJSON{}
		for _, t := range d.Threads {
			if !t.Resolved {
				open = append(open, t)
			}
		}
		d.Threads = open
	}
	if asJSON {
		printJSONValue(stdout, d)
		return 0
	}
	for _, t := range d.Threads {
		fmt.Fprint(stdout, threadText(t))
	}
	return 0
}

// printJSONValue writes v as one line of JSON.
func printJSONValue(w io.Writer, v any) {
	b, err := json.Marshal(v)
	if err == nil {
		fmt.Fprintln(w, string(b))
	}
}

// prThreadArg parses <repo> <number> <id> for thread and comment commands.
func prThreadArg(name, what string, args []string, stderr io.Writer, define func(*flag.FlagSet)) (repo, n, id string, asJSON, ok bool) {
	pos, asJSON, ok := prFlags(name, args, stderr, 3, define)
	if !ok {
		return "", "", "", false, false
	}
	n, okN := prNumber(pos[1])
	id, okID := prNumber(pos[2])
	if !okN || !okID {
		fmt.Fprintf(stderr, "pull request number and %s id must be positive integers\n", what)
		return "", "", "", false, false
	}
	return pos[0], n, id, asJSON, true
}

func prReply(args []string, stdout, stderr io.Writer) int {
	var body string
	repo, n, id, asJSON, ok := prThreadArg("reply", "thread", args, stderr, func(fs *flag.FlagSet) {
		fs.StringVar(&body, "body", "", "reply text")
	})
	if !ok {
		return 2
	}
	if strings.TrimSpace(body) == "" {
		fmt.Fprintln(stderr, "usage: forge pr reply <repo> <number> <thread> --body TEXT [--json]")
		return 2
	}
	return prSend(stdout, stderr, asJSON, http.MethodPost, prPathFor(repo, n, "threads/"+id+"/comments"), map[string]string{"body": body}, func(raw json.RawMessage) (string, error) {
		var c commentJSON
		if err := json.Unmarshal(raw, &c); err != nil {
			return "", err
		}
		return fmt.Sprintf("comment %d added to thread %s\n", c.ID, id), nil
	})
}

func prSetResolved(name string, args []string, stdout, stderr io.Writer) int {
	repo, n, id, asJSON, ok := prThreadArg(name, "thread", args, stderr, nil)
	if !ok {
		return 2
	}
	return prSend(stdout, stderr, asJSON, http.MethodPost, prPathFor(repo, n, "threads/"+id+"/"+name), nil, prThreadOne)
}

func prResolve(args []string, stdout, stderr io.Writer) int {
	return prSetResolved("resolve", args, stdout, stderr)
}

func prUnresolve(args []string, stdout, stderr io.Writer) int {
	return prSetResolved("unresolve", args, stdout, stderr)
}

func prCommentEdit(args []string, stdout, stderr io.Writer) int {
	var body string
	repo, n, id, asJSON, ok := prThreadArg("comment-edit", "comment", args, stderr, func(fs *flag.FlagSet) {
		fs.StringVar(&body, "body", "", "new comment text")
	})
	if !ok {
		return 2
	}
	if strings.TrimSpace(body) == "" {
		fmt.Fprintln(stderr, "usage: forge pr comment-edit <repo> <number> <comment-id> --body TEXT [--json]")
		return 2
	}
	return prSend(stdout, stderr, asJSON, http.MethodPatch, prPathFor(repo, n, "comments/"+id), map[string]string{"body": body}, func(json.RawMessage) (string, error) {
		return "comment " + id + " updated\n", nil
	})
}

func prCommentDelete(args []string, stdout, stderr io.Writer) int {
	repo, n, id, asJSON, ok := prThreadArg("comment-delete", "comment", args, stderr, nil)
	if !ok {
		return 2
	}
	cfg, err := loadConfig()
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	if err := apiCall(cfg, http.MethodDelete, prPathFor(repo, n, "comments/"+id), nil, nil); err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	if asJSON {
		fmt.Fprintf(stdout, "{\"deleted\":%s}\n", id)
		return 0
	}
	fmt.Fprintf(stdout, "comment %s deleted\n", id)
	return 0
}

// prSetViewed marks or unmarks one file: <repo> <number> <path>.
func prSetViewed(name string, viewed bool, args []string, stdout, stderr io.Writer) int {
	pos, asJSON, ok := prFlags(name, args, stderr, 3, nil)
	if !ok {
		return 2
	}
	n, ok := prNumber(pos[1])
	if !ok || !validTreePath(pos[2]) {
		fmt.Fprintf(stderr, "usage: forge pr %s <repo> <number> <path> [--json]\n", name)
		return 2
	}
	method, apiPath, body := http.MethodPut, prPathFor(pos[0], n, "viewed"), any(map[string]string{"path": pos[2]})
	if !viewed {
		method, apiPath, body = http.MethodDelete, apiPath+"?"+url.Values{"path": {pos[2]}}.Encode(), nil
	}
	return prSend(stdout, stderr, asJSON, method, apiPath, body, func(json.RawMessage) (string, error) {
		return name + ": " + pos[2] + "\n", nil
	})
}

func prViewed(args []string, stdout, stderr io.Writer) int {
	return prSetViewed("viewed", true, args, stdout, stderr)
}

func prUnviewed(args []string, stdout, stderr io.Writer) int {
	return prSetViewed("unviewed", false, args, stdout, stderr)
}
