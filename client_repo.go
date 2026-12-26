package main

// `forge repo` subcommands: list, create, update and delete repos through the
// API. The API also creates a repo's kanban board.
//
//	forge repo list [--json]
//	forge repo create <name> [--description TEXT] [--private] [--remote NAME] [--json]
//	forge repo update <name> [--name NEW] [--description TEXT] [--private | --public] [--json]
//	forge repo delete <name> [--json]
//
// update sends only the fields given. delete has no prompt: the command itself
// is the confirmation. --json on delete prints {"deleted":"NAME"}.
//
// --remote NAME adds a git remote NAME to the repo in the current directory,
// pointing at the server's URL with no credentials in it. The remote gets a
// credential helper that reads FORGE_TOKEN when git asks for it. The token
// itself is never written to .git/config.

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os/exec"
	"strings"
)

const repoUsage = `usage: forge repo list [--json]
       forge repo create <name> [--description TEXT] [--private] [--remote NAME] [--json]
       forge repo update <name> [--name NEW] [--description TEXT] [--private | --public] [--json]
       forge repo delete <name> [--json]   (deletes at once, no prompt: the command is the confirmation)
       forge repo member list <name> [--json]
       forge repo member add <name> <user> [--json]
       forge repo member remove <name> <user> [--json]
       forge repo audit <name> [--json] [--limit N]   (owner only)
       forge repo tree|blob|raw|commits|commit|branches|tags|readme <name> [...] [--ref REF] [--json]`

// runRepo handles `forge repo ...` and returns the exit code.
func runRepo(args []string, stdout, stderr io.Writer) int {
	if len(args) >= 1 && (args[0] == "member" || args[0] == "audit") {
		return runRepoOwned(args, stdout, stderr)
	}
	if len(args) >= 1 && repoBrowseCommands[args[0]] {
		return runRepoBrowse(args, stdout, stderr)
	}
	if len(args) < 1 {
		fmt.Fprintln(stderr, repoUsage)
		return 2
	}
	var err error
	switch args[0] {
	case "list":
		err = repoList(args[1:], stdout, stderr)
	case "create":
		err = repoCreate(args[1:], stdout, stderr)
	case "update":
		err = repoUpdate(args[1:], stdout, stderr)
	case "delete":
		err = repoDelete(args[1:], stdout, stderr)
	default:
		fmt.Fprintln(stderr, repoUsage)
		return 2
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

// repoCreate creates the repo, then sets the remote if asked.
func repoCreate(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("forge repo create", flag.ContinueOnError)
	description := fs.String("description", "", "description, up to 280 characters on one line")
	private := fs.Bool("private", false, "make the repo private")
	remote := fs.String("remote", "", "add this git remote to the repo in the current directory")
	asJSON := fs.Bool("json", false, "print the server's JSON")
	pos, err := parseBoardArgs("forge repo create", fs, args, 1)
	if err != nil {
		return err
	}
	name := pos[0]
	if *remote != "" && !nameRe.MatchString(*remote) {
		return usageErr{msg: "invalid remote name"}
	}
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	body := map[string]any{"name": name, "description": *description, "private": *private}
	var raw json.RawMessage
	if err := apiCall(cfg, http.MethodPost, "/api/repos", body, &raw); err != nil {
		return err
	}
	if *remote != "" {
		if err := addForgeRemote(cfg, *remote, name); err != nil {
			return fmt.Errorf("repo %s was created, but the remote was not set: %w", name, err)
		}
	}
	if *asJSON {
		printJSON(stdout, raw)
		return nil
	}
	visibility := "public"
	if *private {
		visibility = "private"
	}
	fmt.Fprintf(stdout, "created %s repo %s\n", visibility, name)
	if *remote != "" {
		fmt.Fprintf(stdout, "added remote %s\n", *remote)
	}
	return nil
}

// repoPath is the API path for one repo. Validate the name before calling it.
func repoPath(name string) string {
	return "/api/repos/" + url.PathEscape(name)
}

// repoInfo is the part of a repo that the human list output needs. The
// server's JSON has no tags, so the keys are the Go field names.
type repoInfo struct {
	Name        string
	Description string
	Private     bool
}

// visibility is "private" or "public".
func visibility(private bool) string {
	if private {
		return "private"
	}
	return "public"
}

// repoList prints the repos the token can see, one per line: name, visibility,
// description.
func repoList(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("forge repo list", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "print the server's JSON")
	fs.SetOutput(io.Discard)
	pos, err := parseInterleaved(fs, args)
	if err != nil {
		return usageErr{msg: "forge repo list: " + err.Error()}
	}
	if len(pos) != 0 {
		return usageErr{msg: "forge repo list takes no arguments"}
	}
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	var raw json.RawMessage
	if err := apiCall(cfg, http.MethodGet, "/api/repos", nil, &raw); err != nil {
		return err
	}
	if *asJSON {
		printJSON(stdout, raw)
		return nil
	}
	var repos []repoInfo
	if err := json.Unmarshal(raw, &repos); err != nil {
		return errors.New("unexpected server answer")
	}
	for _, r := range repos {
		fmt.Fprintf(stdout, "%s\t%s\t%s\n", r.Name, visibility(r.Private), r.Description)
	}
	return nil
}

// repoUpdate changes only the fields given as flags. At least one is required.
func repoUpdate(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("forge repo update", flag.ContinueOnError)
	newName := fs.String("name", "", "rename the repo to NEW")
	description := fs.String("description", "", "new description (--description \"\" clears it)")
	fs.Bool("private", false, "make the repo private")
	fs.Bool("public", false, "make the repo public")
	asJSON := fs.Bool("json", false, "print the server's JSON")
	pos, err := parseBoardArgs("forge repo update", fs, args, 1)
	if err != nil {
		return err
	}
	name := pos[0]
	given := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { given[f.Name] = true })
	if given["private"] && given["public"] {
		return usageErr{msg: "--private and --public cannot be used together"}
	}
	body := map[string]any{}
	if given["name"] {
		if !nameRe.MatchString(*newName) {
			return usageErr{msg: "invalid new repo name"}
		}
		body["name"] = *newName
	}
	if given["description"] {
		body["description"] = *description
	}
	if given["private"] {
		body["private"] = true
	}
	if given["public"] {
		body["private"] = false
	}
	if len(body) == 0 {
		return usageErr{msg: "forge repo update: give at least one of --name, --description, --private, --public"}
	}
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	var raw json.RawMessage
	if err := apiCall(cfg, http.MethodPatch, repoPath(name), body, &raw); err != nil {
		return err
	}
	if *asJSON {
		printJSON(stdout, raw)
		return nil
	}
	final := name
	if given["name"] {
		final = *newName
	}
	fmt.Fprintf(stdout, "updated repo %s\n", final)
	return nil
}

// repoDelete deletes the repo and its data. There is no prompt. The server
// answers 204 with no body, so --json prints {"deleted":"NAME"} instead.
func repoDelete(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("forge repo delete", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "print {\"deleted\":NAME} instead of text")
	pos, err := parseBoardArgs("forge repo delete", fs, args, 1)
	if err != nil {
		return err
	}
	name := pos[0]
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	if err := apiCall(cfg, http.MethodDelete, repoPath(name), nil, nil); err != nil {
		return err
	}
	if *asJSON {
		b, err := json.Marshal(map[string]string{"deleted": name})
		if err != nil {
			return err
		}
		printJSON(stdout, b)
		return nil
	}
	fmt.Fprintf(stdout, "deleted repo %s\n", name)
	return nil
}

// addForgeRemote adds a git remote for the repo in the current directory. It
// refuses to replace an existing remote. Git runs with argument lists, never
// through a shell.
func addForgeRemote(cfg clientConfig, remote, repo string) error {
	inside, err := gitOut("rev-parse", "--is-inside-work-tree")
	if err != nil || strings.TrimSpace(inside) != "true" {
		return errors.New("the current directory is not a git repository")
	}
	base := strings.TrimRight(cfg.URL, "/")
	remoteURL := base + "/git/" + repo + ".git"
	if _, err := gitOut("remote", "get-url", remote); err == nil {
		return fmt.Errorf("remote %q already exists", remote)
	}
	if _, err := gitOut("remote", "add", remote, remoteURL); err != nil {
		return err
	}
	// The helper prints the token from the environment at push time. Only the
	// name FORGE_TOKEN is stored in the config, never its value.
	helper := `!f() { echo username=forge; echo "password=$FORGE_TOKEN"; }; f`
	if _, err := gitOut("config", "--local", "credential."+base+".helper", helper); err != nil {
		return err
	}
	return nil
}

// gitOut runs git in the current directory and returns its stdout.
func gitOut(args ...string) (string, error) {
	cmd := exec.Command("git", args...)
	var out, errOut bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errOut
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("git %s: %s", args[0], strings.TrimSpace(errOut.String()))
	}
	return out.String(), nil
}
