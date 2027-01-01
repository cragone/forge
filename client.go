package main

// The remote CLI: forge subcommands that talk to a running server over its
// JSON API. Subcommands run before the server flags are parsed, and never
// open the database.
//
//	forge board show <repo> [--week YYYY-Www|unscheduled] [--json]
//	forge whoami [--json]
//	forge pr <create|list|view|diff|close|reopen|merge|comments|comment|files|threads|reply|resolve|...> ... (see the usage text)
//
// Configuration comes from FORGE_URL and FORGE_TOKEN, or from
// ~/.config/forge/config.toml (or $XDG_CONFIG_HOME/forge/config.toml). The
// environment wins over the file. The token is never a command-line argument.
// Config file format: top-level `url = "..."` and `token = "..."` lines.
// Exit codes: 0 success, 1 failure (server error or network), 2 usage.

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// clientCommands are the first arguments that select the remote CLI.
var clientCommands = map[string]bool{"board": true, "repo": true, "ssh-key": true, "whoami": true, "issue": true, "pr": true,
	"webhook": true, "events": true, "compare": true, "embed": true, "secret": true,
	"notify": true, "report": true, "report-key": true, "reminders": true}

// clientConfig is where the server is and how to authenticate.
type clientConfig struct {
	URL   string
	Token string
}

// configPath is the config file location, or "" if no home directory is known.
func configPath() string {
	if dir := os.Getenv("XDG_CONFIG_HOME"); dir != "" {
		return filepath.Join(dir, "forge", "config.toml")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".config", "forge", "config.toml")
}

// parseConfig reads top-level key = "value" lines. Blank lines, comments and
// [section] headers are skipped. Other lines are an error.
func parseConfig(r io.Reader) (map[string]string, error) {
	out := map[string]string{}
	sc := bufio.NewScanner(r)
	for n := 1; sc.Scan(); n++ {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, "[") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		v = strings.TrimSpace(v)
		if !ok || len(v) < 2 || v[0] != '"' || v[len(v)-1] != '"' {
			return nil, fmt.Errorf("config line %d: want key = \"value\"", n)
		}
		out[strings.TrimSpace(k)] = v[1 : len(v)-1]
	}
	return out, sc.Err()
}

// loadConfig merges the config file and the environment.
func loadConfig() (clientConfig, error) {
	var cfg clientConfig
	if p := configPath(); p != "" {
		if f, err := os.Open(p); err == nil {
			vals, perr := parseConfig(f)
			f.Close()
			if perr != nil {
				return cfg, perr
			}
			cfg.URL = vals["url"]
			cfg.Token = vals["token"]
		}
	}
	if v := os.Getenv("FORGE_URL"); v != "" {
		cfg.URL = v
	}
	if v := os.Getenv("FORGE_TOKEN"); v != "" {
		cfg.Token = v
	}
	if cfg.URL == "" {
		return cfg, errors.New("no server URL: set FORGE_URL or url in the config file")
	}
	u, err := url.Parse(cfg.URL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return cfg, errors.New("server URL must be an http or https URL")
	}
	return cfg, nil
}

// apiCall sends a request and decodes the JSON answer into out (nil to skip).
// A non-2xx answer returns the server's error text. Token is sent only as a
// Bearer header.
func apiCall(cfg clientConfig, method, path string, body any, out any) error {
	var rdr io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rdr = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, strings.TrimRight(cfg.URL, "/")+path, rdr)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if cfg.Token != "" {
		req.Header.Set("Authorization", "Bearer "+cfg.Token)
	}
	client := &http.Client{Timeout: 30 * time.Second}
	res, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("request failed: %w", err)
	}
	defer res.Body.Close()
	data, err := io.ReadAll(io.LimitReader(res.Body, 8<<20))
	if err != nil {
		return err
	}
	if res.StatusCode < 200 || res.StatusCode > 299 {
		var e struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(data, &e) == nil && e.Error != "" {
			return fmt.Errorf("server answered %d: %s", res.StatusCode, e.Error)
		}
		return fmt.Errorf("server answered %d", res.StatusCode)
	}
	if b, ok := out.(*[]byte); ok {
		// Non-JSON answers (raw file bytes) are passed through unchanged.
		*b = data
		return nil
	}
	if out != nil && len(data) > 0 {
		if err := json.Unmarshal(data, out); err != nil {
			return fmt.Errorf("unexpected server answer: %w", err)
		}
	}
	return nil
}

// parseInterleaved parses flags that may come before or after positional
// arguments, such as "board show <repo> --json".
func parseInterleaved(fs *flag.FlagSet, args []string) ([]string, error) {
	var pos []string
	for {
		if err := fs.Parse(args); err != nil {
			return nil, err
		}
		if fs.NArg() == 0 {
			return pos, nil
		}
		pos = append(pos, fs.Arg(0))
		args = fs.Args()[1:]
	}
}

// runClient runs a remote CLI command and returns the exit code.
func runClient(args []string, stdout, stderr io.Writer) int {
	if len(args) < 1 {
		fmt.Fprintln(stderr, "usage: forge board ... | forge repo create <name> [--description TEXT] [--private] [--remote NAME] [--json] | forge whoami [--json]")
		return 2
	}
	switch args[0] {
	case "whoami":
		return runWhoami(args[1:], stdout, stderr)
	case "notify", "report", "report-key", "reminders":
		return runNotify(args[0], args[1:], stdout, stderr)
	}
	if len(args) < 2 {
		if len(args) == 1 && args[0] == "pr" {
			return runPR(nil, stdout, stderr)
		}
		fmt.Fprintln(stderr, "usage: forge board ... | forge repo list|create|update|delete|member|audit|tree|blob|raw|commits|commit|branches|tags|readme ... (see forge repo) | forge ssh-key ... | forge pr ... | forge whoami [--json]")
		return 2
	}
	switch args[0] {
	case "board":
		return runBoard(args[1:], stdout, stderr)
	case "repo":
		return runRepo(args[1:], stdout, stderr)
	case "ssh-key":
		return runSSHKey(args[1:], stdout, stderr)
	case "issue":
		return runIssue(args[1:], stdout, stderr)
	case "pr":
		return runPR(args[1:], stdout, stderr)
	case "webhook":
		return runWebhook(args[1:], stdout, stderr)
	case "events":
		return runEventsCLI(args[1:], stdout, stderr)
	case "compare":
		return runCompareCLI(args[1:], stdout, stderr)
	case "embed":
		return runEmbed(args[1:], stdout, stderr)
	case "secret":
		return runSecret(args[1:], os.Stdin, stdout, stderr)
	}
	fmt.Fprintf(stderr, "unknown command %q\n", args[0])
	return 2
}

// printBoard writes the board as plain text: one block per column.
func printBoard(raw json.RawMessage, stdout, stderr io.Writer) int {
	var board struct {
		Columns []struct {
			Name  string `json:"name"`
			Cards []struct {
				Issue struct {
					Number uint     `json:"number"`
					Title  string   `json:"title"`
					Labels []string `json:"labels"`
				} `json:"issue"`
				ScheduledFor *string `json:"scheduled_for"`
			} `json:"cards"`
		} `json:"columns"`
	}
	if err := json.Unmarshal(raw, &board); err != nil {
		fmt.Fprintln(stderr, "unexpected server answer")
		return 1
	}
	for _, col := range board.Columns {
		fmt.Fprintf(stdout, "%s (%d)\n", col.Name, len(col.Cards))
		for _, cd := range col.Cards {
			date := "-"
			if cd.ScheduledFor != nil {
				date = *cd.ScheduledFor
			}
			labels := ""
			if len(cd.Issue.Labels) > 0 {
				labels = " [" + strings.Join(cd.Issue.Labels, ", ") + "]"
			}
			fmt.Fprintf(stdout, "  #%d %s  %s%s\n", cd.Issue.Number, cd.Issue.Title, date, labels)
		}
	}
	return 0
}
