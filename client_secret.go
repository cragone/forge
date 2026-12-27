package main

// Remote CLI for repo secrets. Each command calls the API of the same name
// (secrets.go). A value never comes from an argument: set reads it from stdin,
// and get prints it to stdout only. Only the repo owner can get or set a value.
//
//	forge secret list <repo> [--json]
//	forge secret get <repo> <name> [--json]
//	forge secret set <repo> <name> [--json]     (value on stdin, one trailing newline removed)
//	forge secret delete <repo> <name> [--json]
//
// Exit codes: 0 success, 1 failure (server or network), 2 usage.

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
)

const secretUsage = `usage: forge secret list <repo> [--json]
       forge secret get <repo> <name> [--json]
       forge secret set <repo> <name> [--json]   (value on stdin)
       forge secret delete <repo> <name> [--json]`

// runSecret handles `forge secret ...` and returns the exit code.
func runSecret(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) < 1 {
		fmt.Fprintln(stderr, secretUsage)
		return 2
	}
	var err error
	switch args[0] {
	case "list":
		err = secretList(args[1:], stdout)
	case "get":
		err = secretGet(args[1:], stdout)
	case "set":
		err = secretSet(args[1:], stdin, stdout)
	case "delete":
		err = secretDelete(args[1:], stdout)
	default:
		fmt.Fprintf(stderr, "unknown secret command %q\n", args[0])
		fmt.Fprintln(stderr, secretUsage)
		return 2
	}
	return cliExit(err, secretUsage, stderr)
}

func secretsPath(repo string) string {
	return "/api/repos/" + url.PathEscape(repo) + "/secrets"
}

func secretPath(repo, name string) string {
	return secretsPath(repo) + "/" + url.PathEscape(name)
}

// checkSecretName rejects names the server would reject anyway.
func checkSecretName(name string) error {
	if !secretNameRe.MatchString(name) {
		return usageErr{msg: "invalid secret name: letters, digits and underscores, not starting with a digit"}
	}
	return nil
}

// secretRow is one secret as the CLI reads it from the list or set answer.
type secretRow struct {
	Name      string `json:"name"`
	CreatedAt string `json:"created_at"`
	UpdatedAt string `json:"updated_at"`
}

func secretList(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("forge secret list", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "print the server's JSON")
	pos, err := cliArgs("forge secret list", fs, args, 1)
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
	if err := apiCall(cfg, http.MethodGet, secretsPath(pos[0]), nil, &raw); err != nil {
		return err
	}
	if *asJSON {
		printJSON(stdout, raw)
		return nil
	}
	var list struct {
		Secrets []secretRow `json:"secrets"`
	}
	if err := json.Unmarshal(raw, &list); err != nil {
		return fmt.Errorf("unexpected server answer: %w", err)
	}
	for _, s := range list.Secrets {
		fmt.Fprintf(stdout, "%s\t%s\t%s\n", s.Name, s.CreatedAt, s.UpdatedAt)
	}
	return nil
}

// secretGet prints the value, followed by a newline. The value is shown only
// to the owner, and the server writes an audit entry for the read.
func secretGet(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("forge secret get", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "print the server's JSON (contains the value)")
	pos, err := cliArgs("forge secret get", fs, args, 2)
	if err != nil {
		return err
	}
	if err := checkRepoName(pos[0]); err != nil {
		return err
	}
	if err := checkSecretName(pos[1]); err != nil {
		return err
	}
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	var raw json.RawMessage
	if err := apiCall(cfg, http.MethodGet, secretPath(pos[0], pos[1])+"/value", nil, &raw); err != nil {
		return err
	}
	if *asJSON {
		printJSON(stdout, raw)
		return nil
	}
	var got struct {
		Value string `json:"value"`
	}
	if err := json.Unmarshal(raw, &got); err != nil {
		return fmt.Errorf("unexpected server answer: %w", err)
	}
	fmt.Fprintln(stdout, got.Value)
	return nil
}

// secretSet stores or rotates a value read from stdin. It is never read from
// an argument, and never prompts.
func secretSet(args []string, stdin io.Reader, stdout io.Writer) error {
	fs := flag.NewFlagSet("forge secret set", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "print the server's JSON")
	pos, err := cliArgs("forge secret set", fs, args, 2)
	if err != nil {
		return err
	}
	if err := checkRepoName(pos[0]); err != nil {
		return err
	}
	if err := checkSecretName(pos[1]); err != nil {
		return err
	}
	value, err := readSecretValue(stdin)
	if err != nil {
		return err
	}
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	var raw json.RawMessage
	if err := apiCall(cfg, http.MethodPut, secretPath(pos[0], pos[1]), map[string]string{"value": value}, &raw); err != nil {
		return err
	}
	if *asJSON {
		printJSON(stdout, raw)
		return nil
	}
	var made struct {
		Name      string `json:"name"`
		Action    string `json:"action"`
		UpdatedAt string `json:"updated_at"`
	}
	if err := json.Unmarshal(raw, &made); err != nil {
		return fmt.Errorf("unexpected server answer: %w", err)
	}
	fmt.Fprintf(stdout, "%s\t%s\t%s\n", made.Name, made.Action, made.UpdatedAt)
	return nil
}

// readSecretValue reads the whole value from stdin. One trailing newline (LF
// or CRLF) is removed, so `echo token | forge secret set` stores "token".
// The value is never echoed in an error.
func readSecretValue(stdin io.Reader) (string, error) {
	if f, ok := stdin.(*os.File); ok {
		if fi, err := f.Stat(); err == nil && fi.Mode()&os.ModeCharDevice != 0 {
			return "", usageErr{msg: "forge secret set reads the value from stdin: pipe it in, for example `printf %s \"$TOKEN\" | forge secret set REPO NAME`"}
		}
	}
	b, err := io.ReadAll(io.LimitReader(stdin, maxSecretValueBytes+2))
	if err != nil {
		return "", errors.New("could not read the value from stdin")
	}
	v := string(b)
	if strings.HasSuffix(v, "\n") {
		v = strings.TrimSuffix(v[:len(v)-1], "\r")
	}
	if v == "" {
		return "", usageErr{msg: "the value on stdin is empty"}
	}
	if len(v) > maxSecretValueBytes {
		return "", usageErr{msg: "the value is larger than 65536 bytes"}
	}
	return v, nil
}

func secretDelete(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("forge secret delete", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "print the result as JSON")
	pos, err := cliArgs("forge secret delete", fs, args, 2)
	if err != nil {
		return err
	}
	if err := checkRepoName(pos[0]); err != nil {
		return err
	}
	if err := checkSecretName(pos[1]); err != nil {
		return err
	}
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	if err := apiCall(cfg, http.MethodDelete, secretPath(pos[0], pos[1]), nil, nil); err != nil {
		return err
	}
	if *asJSON {
		out, _ := json.Marshal(map[string]any{"name": pos[1], "deleted": true})
		printJSON(stdout, out)
	}
	return nil
}
