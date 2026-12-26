package main

// Remote CLI for webhooks, the event feed and compare. Each command calls the
// API of the same name (docs/webhooks/README.md, Management API).
//
//	forge webhook list <repo> [--json]
//	forge webhook create <repo> --url URL --events LIST [--branch GLOB] [--path GLOB] [--inactive] [--json]
//	forge webhook show <repo> <id> [--json]
//	forge webhook update <repo> <id> [--url URL] [--events LIST] [--branch GLOB] [--path GLOB] [--active=true|false] [--json]
//	forge webhook delete <repo> <id> [--json]
//	forge webhook ping <repo> <id> [--json]
//	forge webhook rotate-secret <repo> <id> [--json]
//	forge webhook deliveries <repo> <id> [--status pending|delivered|failed] [--limit N] [--json]
//	forge webhook redeliver <repo> <id> <delivery-id> [--json]
//	forge webhook verify --secret-env NAME --header VALUE --body-file FILE [--tolerance SECONDS] [--json]
//	forge events <repo> [--after SEQ] [--type LIST] [--limit N] [--follow] [--json]
//	forge compare <repo> BASE HEAD [--json]
//
// The signing secret is printed once, by create and rotate-secret. Secrets and
// tokens never come from arguments: verify reads the secret from the environment
// variable named by --secret-env, and the token from FORGE_TOKEN or the config
// file. Exit codes: 0 success (verify: valid), 1 failure (verify: invalid), 2 usage.

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

const webhookUsage = `usage: forge webhook list <repo> [--json]
       forge webhook create <repo> --url URL --events LIST [--branch GLOB] [--path GLOB] [--inactive] [--json]
       forge webhook show <repo> <id> [--json]
       forge webhook update <repo> <id> [--url URL] [--events LIST] [--branch GLOB] [--path GLOB] [--active=true|false] [--json]
       forge webhook delete <repo> <id> [--json]
       forge webhook ping <repo> <id> [--json]
       forge webhook rotate-secret <repo> <id> [--json]
       forge webhook deliveries <repo> <id> [--status S] [--limit N] [--json]
       forge webhook redeliver <repo> <id> <delivery-id> [--json]
       forge webhook verify --secret-env NAME --header VALUE --body-file FILE [--tolerance SECONDS] [--json]
       forge events <repo> [--after SEQ] [--type LIST] [--limit N] [--follow] [--json]
       forge compare <repo> BASE HEAD [--json]`

// multiFlag collects a repeatable flag, and splits each value on commas.
// It records whether the flag was given, so an empty value can clear a field.
type multiFlag struct {
	values []string
	set    bool
}

func (m *multiFlag) String() string { return strings.Join(m.values, ",") }

func (m *multiFlag) Set(v string) error {
	m.set = true
	for _, part := range strings.Split(v, ",") {
		if p := strings.TrimSpace(part); p != "" {
			m.values = append(m.values, p)
		}
	}
	return nil
}

// list returns the collected values as a non-nil slice.
func (m *multiFlag) list() []string {
	if m.values == nil {
		return []string{}
	}
	return m.values
}

// runWebhook handles `forge webhook ...` and returns the exit code.
func runWebhook(args []string, stdout, stderr io.Writer) int {
	if len(args) < 1 {
		fmt.Fprintln(stderr, webhookUsage)
		return 2
	}
	var err error
	switch args[0] {
	case "list":
		err = webhookList(args[1:], stdout)
	case "create":
		err = webhookCreate(args[1:], stdout)
	case "show":
		err = webhookShow(args[1:], stdout)
	case "update":
		err = webhookUpdate(args[1:], stdout)
	case "delete":
		err = webhookDelete(args[1:], stdout)
	case "ping":
		err = webhookPing(args[1:], stdout)
	case "rotate-secret":
		err = webhookRotate(args[1:], stdout)
	case "deliveries":
		err = webhookDeliveries(args[1:], stdout)
	case "redeliver":
		err = webhookRedeliver(args[1:], stdout)
	case "verify":
		return webhookVerify(args[1:], stdout, stderr)
	default:
		fmt.Fprintf(stderr, "unknown webhook command %q\n", args[0])
		fmt.Fprintln(stderr, webhookUsage)
		return 2
	}
	return cliExit(err, webhookUsage, stderr)
}

// cliExit maps a command's error to an exit code: usage errors 2, others 1.
func cliExit(err error, usage string, stderr io.Writer) int {
	if err == nil {
		return 0
	}
	var u usageErr
	if errors.As(err, &u) {
		fmt.Fprintln(stderr, u.msg)
		fmt.Fprintln(stderr, usage)
		return 2
	}
	fmt.Fprintln(stderr, err)
	return 1
}

// cliArgs parses flags that may follow positional arguments and checks the
// number of positional arguments.
func cliArgs(name string, fs *flag.FlagSet, args []string, want int) ([]string, error) {
	fs.SetOutput(io.Discard)
	pos, err := parseInterleaved(fs, args)
	if err != nil {
		return nil, usageErr{msg: name + ": " + err.Error()}
	}
	if len(pos) != want {
		return nil, usageErr{msg: fmt.Sprintf("%s takes %d argument(s)", name, want)}
	}
	return pos, nil
}

// checkRepoName rejects names the server would reject anyway.
func checkRepoName(name string) error {
	if !nameRe.MatchString(name) {
		return usageErr{msg: "invalid repo name"}
	}
	return nil
}

// parseHookID parses a webhook or delivery id argument.
func parseHookID(v, what string) (uint64, error) {
	id, err := strconv.ParseUint(v, 10, 63)
	if err != nil || id == 0 {
		return 0, usageErr{msg: "invalid " + what + " id"}
	}
	return id, nil
}

func webhooksPath(repo string) string {
	return "/api/repos/" + url.PathEscape(repo) + "/webhooks"
}

// webhookRow is the API shape of a hook, as the CLI prints it.
type webhookRow struct {
	ID       uint     `json:"id"`
	URL      string   `json:"url"`
	Events   []string `json:"events"`
	Branches []string `json:"branches"`
	Paths    []string `json:"paths"`
	Active   bool     `json:"active"`
}

func printWebhook(w io.Writer, h webhookRow) {
	fmt.Fprintf(w, "%d\t%s\tactive=%v\tevents=%s\tbranches=%s\tpaths=%s\n", h.ID, h.URL, h.Active,
		strings.Join(h.Events, ","), strings.Join(h.Branches, ","), strings.Join(h.Paths, ","))
}

func webhookList(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("forge webhook list", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "print the server's JSON")
	pos, err := cliArgs("forge webhook list", fs, args, 1)
	if err != nil {
		return err
	}
	if err := checkRepoName(pos[0]); err != nil {
		return err
	}
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	var raw json.RawMessage
	if err := apiCall(cfg, http.MethodGet, webhooksPath(pos[0]), nil, &raw); err != nil {
		return err
	}
	if *asJSON {
		printJSON(stdout, raw)
		return nil
	}
	var hooks []webhookRow
	if err := json.Unmarshal(raw, &hooks); err != nil {
		return fmt.Errorf("unexpected server answer: %w", err)
	}
	for _, h := range hooks {
		printWebhook(stdout, h)
	}
	return nil
}

// webhookRef is the shared "<repo> <id>" argument pair.
func webhookRef(name string, args []string, fs *flag.FlagSet, extra int) (repo string, id uint64, rest []string, err error) {
	pos, err := cliArgs(name, fs, args, 2+extra)
	if err != nil {
		return "", 0, nil, err
	}
	if err := checkRepoName(pos[0]); err != nil {
		return "", 0, nil, err
	}
	id, err = parseHookID(pos[1], "webhook")
	if err != nil {
		return "", 0, nil, err
	}
	return pos[0], id, pos[2:], nil
}

func webhookPath(repo string, id uint64) string {
	return webhooksPath(repo) + "/" + strconv.FormatUint(id, 10)
}

func webhookCreate(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("forge webhook create", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "print the server's JSON")
	var events, branches, paths multiFlag
	fs.String("url", "", "https URL that receives the events")
	fs.Var(&events, "events", "comma-separated event types")
	fs.Var(&branches, "branch", "branch glob to match (repeatable)")
	fs.Var(&paths, "path", "changed-path glob to match (repeatable)")
	inactive := fs.Bool("inactive", false, "create the hook paused")
	pos, err := cliArgs("forge webhook create", fs, args, 1)
	if err != nil {
		return err
	}
	if err := checkRepoName(pos[0]); err != nil {
		return err
	}
	hookURL := fs.Lookup("url").Value.String()
	if hookURL == "" || !events.set {
		return usageErr{msg: "--url and --events are required"}
	}
	body := map[string]any{
		"url": hookURL, "events": events.list(), "branches": branches.list(), "paths": paths.list(),
		"active": !*inactive,
	}
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	var raw json.RawMessage
	if err := apiCall(cfg, http.MethodPost, webhooksPath(pos[0]), body, &raw); err != nil {
		return err
	}
	if *asJSON {
		printJSON(stdout, raw)
		return nil
	}
	var made struct {
		ID     uint   `json:"id"`
		Secret string `json:"secret"`
	}
	if err := json.Unmarshal(raw, &made); err != nil {
		return fmt.Errorf("unexpected server answer: %w", err)
	}
	fmt.Fprintf(stdout, "created webhook %d\nsecret (shown once, store it now): %s\n", made.ID, made.Secret)
	return nil
}

func webhookShow(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("forge webhook show", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "print the server's JSON")
	repo, id, _, err := webhookRef("forge webhook show", args, fs, 0)
	if err != nil {
		return err
	}
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	var raw json.RawMessage
	if err := apiCall(cfg, http.MethodGet, webhookPath(repo, id), nil, &raw); err != nil {
		return err
	}
	if *asJSON {
		printJSON(stdout, raw)
		return nil
	}
	var h webhookRow
	if err := json.Unmarshal(raw, &h); err != nil {
		return fmt.Errorf("unexpected server answer: %w", err)
	}
	printWebhook(stdout, h)
	return nil
}

func webhookUpdate(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("forge webhook update", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "print the server's JSON")
	var events, branches, paths multiFlag
	fs.String("url", "", "new https URL")
	fs.Var(&events, "events", "comma-separated event types")
	fs.Var(&branches, "branch", "branch globs (an empty value clears them)")
	fs.Var(&paths, "path", "path globs (an empty value clears them)")
	fs.Bool("active", true, "true or false")
	repo, id, _, err := webhookRef("forge webhook update", args, fs, 0)
	if err != nil {
		return err
	}
	body := map[string]any{}
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "url":
			body["url"] = f.Value.String()
		case "events":
			body["events"] = events.list()
		case "branch":
			body["branches"] = branches.list()
		case "path":
			body["paths"] = paths.list()
		case "active":
			body["active"] = f.Value.String() == "true"
		}
	})
	if len(body) == 0 {
		return usageErr{msg: "nothing to update: give at least one field"}
	}
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	var raw json.RawMessage
	if err := apiCall(cfg, http.MethodPatch, webhookPath(repo, id), body, &raw); err != nil {
		return err
	}
	if *asJSON {
		printJSON(stdout, raw)
		return nil
	}
	var h webhookRow
	if err := json.Unmarshal(raw, &h); err != nil {
		return fmt.Errorf("unexpected server answer: %w", err)
	}
	printWebhook(stdout, h)
	return nil
}

func webhookDelete(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("forge webhook delete", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "print {\"deleted\": ID} as JSON")
	repo, id, _, err := webhookRef("forge webhook delete", args, fs, 0)
	if err != nil {
		return err
	}
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	if err := apiCall(cfg, http.MethodDelete, webhookPath(repo, id), nil, nil); err != nil {
		return err
	}
	if *asJSON {
		fmt.Fprintf(stdout, "{\"deleted\":%d}\n", id)
		return nil
	}
	fmt.Fprintf(stdout, "deleted webhook %d\n", id)
	return nil
}

// webhookPost runs a POST that answers with raw JSON, and prints it as JSON or
// through show.
func webhookPost(name, suffix string, args []string, stdout io.Writer, show func(json.RawMessage) error) error {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "print the server's JSON")
	repo, id, _, err := webhookRef(name, args, fs, 0)
	if err != nil {
		return err
	}
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	var raw json.RawMessage
	if err := apiCall(cfg, http.MethodPost, webhookPath(repo, id)+suffix, nil, &raw); err != nil {
		return err
	}
	if *asJSON {
		printJSON(stdout, raw)
		return nil
	}
	return show(raw)
}

func webhookPing(args []string, stdout io.Writer) error {
	return webhookPost("forge webhook ping", "/ping", args, stdout, func(raw json.RawMessage) error {
		var r struct {
			DeliveryID uint `json:"delivery_id"`
		}
		if err := json.Unmarshal(raw, &r); err != nil {
			return fmt.Errorf("unexpected server answer: %w", err)
		}
		fmt.Fprintf(stdout, "ping queued as delivery %d\n", r.DeliveryID)
		return nil
	})
}

func webhookRotate(args []string, stdout io.Writer) error {
	return webhookPost("forge webhook rotate-secret", "/rotate-secret", args, stdout, func(raw json.RawMessage) error {
		var r struct {
			Secret string `json:"secret"`
			Until  string `json:"previous_secret_valid_until"`
		}
		if err := json.Unmarshal(raw, &r); err != nil {
			return fmt.Errorf("unexpected server answer: %w", err)
		}
		fmt.Fprintf(stdout, "new secret (shown once, store it now): %s\nold secret valid until %s\n", r.Secret, r.Until)
		return nil
	})
}

func webhookDeliveries(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("forge webhook deliveries", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "print the server's JSON")
	status := fs.String("status", "", "pending, delivered or failed")
	limit := fs.Int("limit", 100, "most deliveries to list (1-500)")
	repo, id, _, err := webhookRef("forge webhook deliveries", args, fs, 0)
	if err != nil {
		return err
	}
	if *limit < 1 || *limit > 500 {
		return usageErr{msg: "--limit must be between 1 and 500"}
	}
	q := url.Values{"limit": {strconv.Itoa(*limit)}}
	if *status != "" {
		q.Set("status", *status)
	}
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	var raw json.RawMessage
	if err := apiCall(cfg, http.MethodGet, webhookPath(repo, id)+"/deliveries?"+q.Encode(), nil, &raw); err != nil {
		return err
	}
	if *asJSON {
		printJSON(stdout, raw)
		return nil
	}
	var rows []struct {
		ID        uint   `json:"id"`
		EventID   string `json:"event_id"`
		EventType string `json:"event_type"`
		Seq       int64  `json:"seq"`
		State     string `json:"state"`
		Attempts  int    `json:"attempt_count"`
		Last      *int   `json:"last_status"`
	}
	if err := json.Unmarshal(raw, &rows); err != nil {
		return fmt.Errorf("unexpected server answer: %w", err)
	}
	for _, r := range rows {
		last := "-"
		if r.Last != nil {
			last = strconv.Itoa(*r.Last)
		}
		fmt.Fprintf(stdout, "%d\t%s\tseq=%d\t%s\tattempts=%d\tlast_status=%s\t%s\n", r.ID, r.EventType, r.Seq, r.State, r.Attempts, last, r.EventID)
	}
	return nil
}

func webhookRedeliver(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("forge webhook redeliver", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "print the server's JSON")
	repo, id, rest, err := webhookRef("forge webhook redeliver", args, fs, 1)
	if err != nil {
		return err
	}
	did, err := parseHookID(rest[0], "delivery")
	if err != nil {
		return err
	}
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	var raw json.RawMessage
	path := webhookPath(repo, id) + "/deliveries/" + strconv.FormatUint(did, 10) + "/redeliver"
	if err := apiCall(cfg, http.MethodPost, path, nil, &raw); err != nil {
		return err
	}
	if *asJSON {
		printJSON(stdout, raw)
		return nil
	}
	fmt.Fprintf(stdout, "redelivery queued for delivery %d\n", did)
	return nil
}

// webhookVerify checks a signature offline, as a receiver does: the timestamp
// must be within the tolerance, and one v1 value must match the HMAC of
// "t.body" under the secret. Exit 0 when valid, 1 when not, 2 on usage errors.
func webhookVerify(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("forge webhook verify", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "print {\"valid\": ..., \"reason\": ...}")
	secretEnv := fs.String("secret-env", "", "name of the environment variable holding the secret")
	header := fs.String("header", "", "the X-Forge-Signature-256 value")
	bodyFile := fs.String("body-file", "", "file with the raw request body")
	tolerance := fs.Int("tolerance", 300, "allowed clock skew in seconds")
	if _, err := cliArgs("forge webhook verify", fs, args, 0); err != nil {
		return cliExit(err, webhookUsage, stderr)
	}
	if *secretEnv == "" || *header == "" || *bodyFile == "" {
		return cliExit(usageErr{msg: "--secret-env, --header and --body-file are required"}, webhookUsage, stderr)
	}
	secret := os.Getenv(*secretEnv)
	if secret == "" {
		return cliExit(usageErr{msg: "the secret environment variable is unset or empty"}, webhookUsage, stderr)
	}
	body, err := os.ReadFile(*bodyFile)
	if err != nil {
		fmt.Fprintln(stderr, "cannot read body file")
		return 1
	}
	reason := verifySignatureHeader(secret, *header, body, *tolerance, time.Now())
	valid := reason == ""
	if *asJSON {
		out, _ := json.Marshal(map[string]any{"valid": valid, "reason": reason})
		fmt.Fprintln(stdout, string(out))
	} else if valid {
		fmt.Fprintln(stdout, "valid")
	} else {
		fmt.Fprintf(stdout, "invalid: %s\n", reason)
	}
	if valid {
		return 0
	}
	return 1
}

// verifySignatureHeader returns "" when the header is valid for body, or the reason it is not.
func verifySignatureHeader(secret, header string, body []byte, tolerance int, now time.Time) string {
	var ts int64
	var sigs []string
	haveTS := false
	for _, f := range strings.Split(header, ",") {
		k, v, ok := strings.Cut(strings.TrimSpace(f), "=")
		if !ok {
			continue
		}
		switch k {
		case "t":
			n, err := strconv.ParseInt(v, 10, 64)
			if err != nil {
				return "malformed timestamp"
			}
			ts, haveTS = n, true
		case "v1":
			sigs = append(sigs, v)
		}
	}
	if !haveTS || len(sigs) == 0 {
		return "header has no timestamp or signature"
	}
	skew := now.Unix() - ts
	if skew < 0 {
		skew = -skew
	}
	if skew > int64(tolerance) {
		return "timestamp outside the tolerance (stale or replayed)"
	}
	mac := hmac.New(sha256.New, []byte(secret))
	fmt.Fprintf(mac, "%d.", ts)
	mac.Write(body)
	want := mac.Sum(nil)
	for _, s := range sigs {
		got, err := hex.DecodeString(s)
		if err == nil && hmac.Equal(got, want) {
			return ""
		}
	}
	return "signature does not match"
}

// runEvents prints the event feed. With --follow it keeps long-polling.
func runEvents(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("forge events", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "one JSON envelope per line")
	after := fs.Int64("after", 0, "print events after this seq")
	typ := fs.String("type", "", "comma-separated event types")
	limit := fs.Int("limit", 100, "events per request (1-500)")
	follow := fs.Bool("follow", false, "keep waiting for new events")
	pos, err := cliArgs("forge events", fs, args, 1)
	if err != nil {
		return err
	}
	if err := checkRepoName(pos[0]); err != nil {
		return err
	}
	if *limit < 1 || *limit > 500 || *after < 0 {
		return usageErr{msg: "--limit must be 1-500 and --after 0 or more"}
	}
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	cursor := *after
	for {
		q := url.Values{"after": {strconv.FormatInt(cursor, 10)}, "limit": {strconv.Itoa(*limit)}}
		if *typ != "" {
			q.Set("type", *typ)
		}
		if *follow {
			q.Set("wait", "20")
		}
		var feed struct {
			Events    []json.RawMessage `json:"events"`
			NextAfter int64             `json:"next_after"`
			OldestSeq int64             `json:"oldest_seq"`
		}
		if err := apiCall(cfg, http.MethodGet, "/api/repos/"+url.PathEscape(pos[0])+"/events?"+q.Encode(), nil, &feed); err != nil {
			return err
		}
		// A cursor older than the oldest kept event means events were pruned.
		// A first read with no cursor starts from the oldest event instead.
		if cursor > 0 && cursor < feed.OldestSeq-1 {
			return fmt.Errorf("events before seq %d were pruned: resync from seq %d", feed.OldestSeq, feed.OldestSeq-1)
		}
		for _, raw := range feed.Events {
			if *asJSON {
				var line bytes.Buffer
				if err := json.Compact(&line, raw); err != nil {
					return err
				}
				fmt.Fprintln(stdout, line.String())
				continue
			}
			var ev struct {
				Seq  int64  `json:"seq"`
				Type string `json:"type"`
				Text string `json:"text"`
			}
			if err := json.Unmarshal(raw, &ev); err != nil {
				return fmt.Errorf("unexpected server answer: %w", err)
			}
			fmt.Fprintf(stdout, "%d\t%s\t%s\n", ev.Seq, ev.Type, ev.Text)
		}
		cursor = feed.NextAfter
		if !*follow {
			return nil
		}
	}
}

const eventsUsage = `usage: forge events <repo> [--after SEQ] [--type LIST] [--limit N] [--follow] [--json]`

const compareUsage = `usage: forge compare <repo> BASE HEAD [--json]`

// runEventsCLI and runCompareCLI are the entry points from runClient.
func runEventsCLI(args []string, stdout, stderr io.Writer) int {
	return cliExit(runEvents(args, stdout, stderr), eventsUsage, stderr)
}

func runCompareCLI(args []string, stdout, stderr io.Writer) int {
	return cliExit(runCompare(args, stdout), compareUsage, stderr)
}

// runCompare prints the commits and files from base to head.
func runCompare(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("forge compare", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "print the server's JSON")
	pos, err := cliArgs("forge compare", fs, args, 3)
	if err != nil {
		return err
	}
	if err := checkRepoName(pos[0]); err != nil {
		return err
	}
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	q := url.Values{"base": {pos[1]}, "head": {pos[2]}}
	var raw json.RawMessage
	if err := apiCall(cfg, http.MethodGet, "/api/repos/"+url.PathEscape(pos[0])+"/compare?"+q.Encode(), nil, &raw); err != nil {
		return err
	}
	if *asJSON {
		printJSON(stdout, raw)
		return nil
	}
	var c struct {
		CommitCount int `json:"commit_count"`
		Files       []struct {
			Status string `json:"status"`
			Path   string `json:"path"`
		} `json:"files"`
	}
	if err := json.Unmarshal(raw, &c); err != nil {
		return fmt.Errorf("unexpected server answer: %w", err)
	}
	fmt.Fprintf(stdout, "%d commit(s), %d file(s) changed\n", c.CommitCount, len(c.Files))
	for _, f := range c.Files {
		fmt.Fprintf(stdout, "%s\t%s\n", f.Status, f.Path)
	}
	return nil
}
