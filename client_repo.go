package main

// `forge repo create`: creates a repo through the API. The API also creates
// its kanban board.
//
//	forge repo create <name> [--description TEXT] [--private] [--remote NAME] [--json]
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
	"os/exec"
	"strings"
)

const repoUsage = `usage: forge repo create <name> [--description TEXT] [--private] [--remote NAME] [--json]
       forge repo member list <name> [--json]
       forge repo member add <name> <user> [--json]
       forge repo member remove <name> <user> [--json]
       forge repo audit <name> [--json] [--limit N]   (owner only)`

// runRepo handles `forge repo ...` and returns the exit code.
func runRepo(args []string, stdout, stderr io.Writer) int {
	if len(args) >= 1 && (args[0] == "member" || args[0] == "audit") {
		return runRepoOwned(args, stdout, stderr)
	}
	if len(args) < 1 || args[0] != "create" {
		fmt.Fprintln(stderr, repoUsage)
		return 2
	}
	err := repoCreate(args[1:], stdout, stderr)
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
