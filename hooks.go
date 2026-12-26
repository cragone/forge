package main

// The post-receive hook. git runs it after every accepted push, over HTTP and
// over SSH. The hook is a small script that runs this binary with fixed
// arguments (`forge hook post-receive`). The binary reads "old new ref" lines
// on stdin and writes events. A failure here never changes the push: git has
// already updated the refs when the hook runs, and the hook's exit status is
// only reported to the pusher.
//
// The hook directory sits next to the repositories under a name that does not
// pass nameRe, so git over HTTP can never serve it. The pusher's name and the
// repo name reach the hook through FORGE_ACTOR and FORGE_REPO, which forge sets
// from the authenticated request. Nothing from the client is passed to a shell.

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

const hookDirName = ".forge-hooks"

// hookDir is the absolute path of the hook directory for a repos directory.
func hookDir(reposDir string) (string, error) {
	abs, err := filepath.Abs(reposDir)
	if err != nil {
		return "", err
	}
	return filepath.Join(abs, hookDirName), nil
}

// installHooks writes the post-receive script. It runs this binary, so it
// must be rerun if the binary moves. The write is atomic.
func installHooks(reposDir string) error {
	bin, err := os.Executable()
	if err != nil {
		return err
	}
	if strings.ContainsAny(bin, "'\n") {
		return errors.New("binary path contains a quote or newline")
	}
	dir, err := hookDir(reposDir)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".post-receive-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	script := "#!/bin/sh\nexec '" + bin + "' hook post-receive\n"
	if _, err := tmp.WriteString(script); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmp.Name(), 0o755); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), filepath.Join(dir, "post-receive"))
}

// gitConfigEnv encodes git config pairs as GIT_CONFIG_COUNT/KEY_n/VALUE_n, the
// form git reads from the environment.
func gitConfigEnv(pairs [][2]string) []string {
	env := []string{fmt.Sprintf("GIT_CONFIG_COUNT=%d", len(pairs))}
	for i, p := range pairs {
		env = append(env, fmt.Sprintf("GIT_CONFIG_KEY_%d=%s", i, p[0]), fmt.Sprintf("GIT_CONFIG_VALUE_%d=%s", i, p[1]))
	}
	return env
}

// hookPair is the git config pair that points receive-pack at the forge hooks.
func hookPair(hooks string) [2]string {
	return [2]string{"core.hooksPath", hooks}
}

// receiveHookVars passes the pusher and repo name to the hook.
func receiveHookVars(repo, actor string) []string {
	return []string{"FORGE_REPO=" + repo, "FORGE_ACTOR=" + actor}
}

// runHook dispatches `forge hook <name>`. It returns the exit code.
func runHook(args []string, stdin io.Reader, stderr io.Writer) int {
	if len(args) != 1 || args[0] != "post-receive" {
		return 2
	}
	if err := postReceive(stdin); err != nil {
		fmt.Fprintln(stderr, "forge: could not record events for this push")
		return 1
	}
	return 0
}

// postReceive reads the ref updates git passes and records their events.
func postReceive(stdin io.Reader) error {
	dsn := os.Getenv("FORGE_DSN")
	if dsn == "" {
		return errors.New("FORGE_DSN is not set")
	}
	name := os.Getenv("FORGE_REPO")
	actor := os.Getenv("FORGE_ACTOR")
	if !nameRe.MatchString(name) || actor == "" {
		return errors.New("hook environment is incomplete")
	}
	dir, err := os.Getwd()
	if err != nil {
		return err
	}
	if filepath.Base(dir) != name+".git" {
		return errors.New("hook runs in an unexpected directory")
	}
	updates, err := parseReceiveLines(stdin)
	if err != nil {
		return err
	}
	if len(updates) == 0 {
		return nil
	}
	db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{})
	if err != nil {
		return err
	}
	var repo Repo
	if err := db.Where("name = ?", name).First(&repo).Error; err != nil {
		return err
	}
	s := &server{db: db, publicHostname: os.Getenv("FORGE_PUBLIC_HOSTNAME")}
	return s.recordRefUpdates(repo, dir, actor, updates)
}

// parseReceiveLines parses the "old new ref" lines git gives a post-receive
// hook. Each line is checked before it is used.
func parseReceiveLines(r io.Reader) ([]refUpdate, error) {
	var updates []refUpdate
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) != 3 {
			return nil, errors.New("malformed hook input")
		}
		if !sha40Re.MatchString(f[0]) && f[0] != zeroSHA || !sha40Re.MatchString(f[1]) && f[1] != zeroSHA {
			return nil, errors.New("malformed hook input")
		}
		if !strings.HasPrefix(f[2], "refs/heads/") && !strings.HasPrefix(f[2], "refs/tags/") {
			continue
		}
		updates = append(updates, refUpdate{Ref: f[2], Old: f[0], New: f[1]})
	}
	return updates, sc.Err()
}
