package main

// `forge notify`, `forge report`, `forge report-key` and `forge reminders`.
//
//	forge report <repo> --state success|failure [--context NAME] [--message TEXT] [--url URL] [--sha SHA]
//	forge report-key list <repo> | create <repo> <name> | delete <repo> <id>
//	forge reminders show <repo>
//	forge reminders set <repo> [--days 3,1,0] [--overdue=true] [--hour 9] [--timezone America/New_York]
//	forge notify list | read | rules | devices | test
//	forge notify add <repo> --events a,b [--context GLOB]
//	forge notify remove <rule-id> | remove-device <id>
//
// `forge report` is what a runner calls. It authenticates with the report key
// in FORGE_REPORT_KEY and needs no forge token. Adding a device needs a
// browser, so it is done on the Notifications page. Exit codes: 0 success, 1
// failure, 2 usage.

import (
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
)

const notifyUsage = `usage: forge report <repo> --state success|failure [--context NAME] [--message TEXT] [--url URL] [--sha SHA]
       forge report-key list <repo> [--json] | create <repo> <name> [--json] | delete <repo> <id>
       forge reminders show <repo> [--json] | set <repo> [--days 3,1,0] [--overdue=false] [--hour H] [--timezone NAME]
       forge notify list|rules|devices [--json] | read | test
       forge notify add <repo> --events a,b [--context GLOB] | remove <rule-id> | remove-device <id>`

// runNotify handles the four notification commands and returns the exit code.
func runNotify(command string, args []string, stdout, stderr io.Writer) int {
	var err error
	sub := ""
	if command != "report" && len(args) > 0 {
		sub, args = args[0], args[1:]
	}
	switch command {
	case "report":
		err = reportCLI(args)
	case "report-key":
		err = reportKeyCLI(sub, args, stdout)
	case "reminders":
		err = remindersCLI(sub, args, stdout)
	case "notify":
		err = notifyCLI(sub, args, stdout)
	}
	if err == nil {
		return 0
	}
	var u usageErr
	if errors.As(err, &u) {
		fmt.Fprintln(stderr, u.msg)
		fmt.Fprintln(stderr, notifyUsage)
		return 2
	}
	fmt.Fprintln(stderr, err)
	return 1
}

// notifyArgs parses flags and exactly want positional arguments.
func notifyArgs(fs *flag.FlagSet, args []string, want int) ([]string, error) {
	fs.SetOutput(io.Discard)
	pos, err := parseInterleaved(fs, args)
	if err != nil {
		return nil, usageErr{msg: err.Error()}
	}
	if len(pos) != want {
		return nil, usageErr{msg: fmt.Sprintf("%s takes %d arguments", fs.Name(), want)}
	}
	return pos, nil
}

func notifyAPI(repo, rest string) (string, error) {
	if !nameRe.MatchString(repo) {
		return "", usageErr{msg: "invalid repo name"}
	}
	return "/api/repos/" + url.PathEscape(repo) + "/" + rest, nil
}

func positiveID(v string) (string, error) {
	n, err := strconv.ParseUint(v, 10, 63)
	if err != nil || n == 0 {
		return "", usageErr{msg: "id must be a positive number"}
	}
	return strconv.FormatUint(n, 10), nil
}

// call loads the config and makes one request.
func call(method, path string, body, out any) error {
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	return apiCall(cfg, method, path, body, out)
}

func reportCLI(args []string) error {
	fs := flag.NewFlagSet("forge report", flag.ContinueOnError)
	var in statusEventData
	fs.StringVar(&in.State, "state", "", "success or failure")
	fs.StringVar(&in.Context, "context", "", "what ran, such as deploy (default build)")
	fs.StringVar(&in.Description, "message", "", "one line shown in the notification")
	fs.StringVar(&in.URL, "url", "", "page with the details")
	fs.StringVar(&in.SHA, "sha", "", "commit that was run")
	pos, err := notifyArgs(fs, args, 1)
	if err != nil {
		return err
	}
	if in.State != "success" && in.State != "failure" {
		return usageErr{msg: "--state must be success or failure"}
	}
	path, err := notifyAPI(pos[0], "report")
	if err != nil {
		return err
	}
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	// Only the report key is sent, never the user's token.
	cfg.Token = os.Getenv("FORGE_REPORT_KEY")
	if cfg.Token == "" {
		return errors.New("set FORGE_REPORT_KEY to the repo's report key")
	}
	return apiCall(cfg, http.MethodPost, path, in, nil)
}

func reportKeyCLI(sub string, args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("forge report-key "+sub, flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "print the server's JSON")
	want := map[string]int{"list": 1, "create": 2, "delete": 2}[sub]
	if want == 0 {
		return usageErr{msg: "unknown report-key command"}
	}
	pos, err := notifyArgs(fs, args, want)
	if err != nil {
		return err
	}
	path, err := notifyAPI(pos[0], "report-keys")
	if err != nil {
		return err
	}
	var raw json.RawMessage
	switch sub {
	case "list":
		if err := call(http.MethodGet, path, nil, &raw); err != nil {
			return err
		}
		if *asJSON {
			printJSON(stdout, raw)
			return nil
		}
		var keys []reportKey
		if err := json.Unmarshal(raw, &keys); err != nil {
			return errors.New("unexpected server answer")
		}
		for _, k := range keys {
			used := "never used"
			if k.LastUsedAt != nil {
				used = "last used " + k.LastUsedAt.Format("2006-01-02 15:04")
			}
			fmt.Fprintf(stdout, "%d\t%s\t%s\n", k.ID, k.Name, used)
		}
	case "create":
		if err := call(http.MethodPost, path, map[string]string{"name": pos[1]}, &raw); err != nil {
			return err
		}
		if *asJSON {
			printJSON(stdout, raw)
			return nil
		}
		var made struct {
			Key string `json:"key"`
		}
		if err := json.Unmarshal(raw, &made); err != nil {
			return errors.New("unexpected server answer")
		}
		fmt.Fprintf(stdout, "report key (shown once, store it now): %s\n", made.Key)
	case "delete":
		id, err := positiveID(pos[1])
		if err != nil {
			return err
		}
		return call(http.MethodDelete, path+"/"+id, nil, nil)
	}
	return nil
}

func remindersCLI(sub string, args []string, stdout io.Writer) error {
	if sub != "show" && sub != "set" {
		return usageErr{msg: "unknown reminders command"}
	}
	fs := flag.NewFlagSet("forge reminders "+sub, flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "print the server's JSON")
	days := fs.String("days", "", "days before a card's date, such as 3,1,0")
	overdue := fs.Bool("overdue", true, "remind once when a date has passed")
	hour := fs.Int("hour", 9, "hour of the day to send, 0 to 23")
	zone := fs.String("timezone", "", "time zone name, such as America/New_York")
	pos, err := notifyArgs(fs, args, 1)
	if err != nil {
		return err
	}
	path, err := notifyAPI(pos[0], "reminders")
	if err != nil {
		return err
	}
	var cur reminderJSON
	if err := call(http.MethodGet, path, nil, &cur); err != nil {
		return err
	}
	if sub == "set" {
		// Only the flags that were given change.
		var bad error
		fs.Visit(func(f *flag.Flag) {
			switch f.Name {
			case "days":
				cur.Days = []int{}
				for _, v := range splitList(*days) {
					n, err := strconv.Atoi(strings.TrimSpace(v))
					if err != nil {
						bad = usageErr{msg: "--days must be numbers"}
					}
					cur.Days = append(cur.Days, n)
				}
			case "overdue":
				cur.Overdue = *overdue
			case "hour":
				cur.Hour = *hour
			case "timezone":
				cur.Timezone = *zone
			}
		})
		if bad != nil {
			return bad
		}
		if err := call(http.MethodPut, path, cur, &cur); err != nil {
			return err
		}
	}
	if *asJSON {
		return json.NewEncoder(stdout).Encode(cur)
	}
	fmt.Fprintf(stdout, "days before: %v\noverdue: %v\nsend at: %02d:00 %s\n", cur.Days, cur.Overdue, cur.Hour, cur.Timezone)
	return nil
}

func notifyCLI(sub string, args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("forge notify "+sub, flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "print the server's JSON")
	events := fs.String("events", "", "comma-separated event types")
	context := fs.String("context", "", "only status events whose context matches")
	want, known := map[string]int{"list": 0, "read": 0, "rules": 0, "devices": 0, "test": 0, "add": 1, "remove": 1, "remove-device": 1}[sub]
	if !known {
		return usageErr{msg: "unknown notify command"}
	}
	pos, err := notifyArgs(fs, args, want)
	if err != nil {
		return err
	}
	var raw json.RawMessage
	get := func(path string, out any, print func()) error {
		if err := call(http.MethodGet, path, nil, &raw); err != nil {
			return err
		}
		if *asJSON {
			printJSON(stdout, raw)
			return nil
		}
		if err := json.Unmarshal(raw, out); err != nil {
			return errors.New("unexpected server answer")
		}
		print()
		return nil
	}
	switch sub {
	case "list":
		var out struct {
			Notifications []notification `json:"notifications"`
		}
		return get("/api/notifications", &out, func() {
			for _, n := range out.Notifications {
				mark := " "
				if n.ReadAt == nil {
					mark = "*"
				}
				fmt.Fprintf(stdout, "%s %s  %s: %s\n", mark, n.CreatedAt.Format("2006-01-02 15:04"), n.Title, n.Body)
			}
		})
	case "rules":
		var rules []ruleJSON
		return get("/api/notify/rules", &rules, func() {
			for _, r := range rules {
				fmt.Fprintf(stdout, "%d\t%s\t%s\t%s\n", r.ID, r.Repo, strings.Join(r.Events, ","), r.Context)
			}
		})
	case "devices":
		var subs []pushSubscription
		return get("/api/push/subscriptions", &subs, func() {
			for _, d := range subs {
				fmt.Fprintf(stdout, "%d\t%s\n", d.ID, d.Label)
			}
		})
	case "read":
		return call(http.MethodPost, "/api/notifications/read", struct{}{}, nil)
	case "test":
		var out struct {
			Sent int `json:"sent"`
		}
		if err := call(http.MethodPost, "/api/push/test", struct{}{}, &out); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "sent to %d device(s)\n", out.Sent)
	case "add":
		if *events == "" {
			return usageErr{msg: "--events is required"}
		}
		body := map[string]any{"repo": pos[0], "events": strings.Split(*events, ","), "context": *context}
		if err := call(http.MethodPost, "/api/notify/rules", body, &raw); err != nil {
			return err
		}
		if *asJSON {
			printJSON(stdout, raw)
			return nil
		}
		var r ruleJSON
		if err := json.Unmarshal(raw, &r); err != nil {
			return errors.New("unexpected server answer")
		}
		fmt.Fprintf(stdout, "added rule %d\n", r.ID)
	case "remove", "remove-device":
		id, err := positiveID(pos[0])
		if err != nil {
			return err
		}
		path := "/api/notify/rules/"
		if sub == "remove-device" {
			path = "/api/push/subscriptions/"
		}
		return call(http.MethodDelete, path+id, nil, nil)
	}
	return nil
}
