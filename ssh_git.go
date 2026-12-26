package main

// Git over SSH. The system sshd does the transport and the login. forge does
// not run an SSH server. sshd runs two forge commands, and users never run
// them directly:
//
//	forge ssh-authorized-keys --login NAME --shell PATH <login> <keytype> <base64>
//	    AuthorizedKeysCommand. Prints one authorized_keys line for a known,
//	    enabled key, with a forced command that runs the shell at PATH and
//	    the key's ID. Prints nothing for anything else.
//
//	forge ssh-git-shell --key-id N --data DIR
//	    The forced command. sshd puts the client's command in
//	    SSH_ORIGINAL_COMMAND. Only git-upload-pack and git-receive-pack on a
//	    repo name that passes nameRe are run, with exec and no shell. The
//	    key's user must be allowed to read or push the repo.
//
// Both read FORGE_DSN, the same database as the server. Neither migrates.

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

// sshCommands are the first arguments that select the sshd helpers.
var sshCommands = map[string]bool{"ssh-authorized-keys": true, "ssh-git-shell": true}

// runSSHHelper runs one of the sshd helper commands and returns the exit code.
// args[0] is the command name.
func runSSHHelper(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	dsn := os.Getenv("FORGE_DSN")
	if dsn == "" {
		fmt.Fprintln(stderr, "forge: FORGE_DSN is not set")
		return 1
	}
	db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{})
	if err != nil {
		fmt.Fprintln(stderr, "forge: database unavailable")
		return 1
	}

	fs := flag.NewFlagSet("forge "+args[0], flag.ContinueOnError)
	fs.SetOutput(stderr)
	switch args[0] {
	case "ssh-authorized-keys":
		login := fs.String("login", "", "the only login name that gets keys")
		shell := fs.String("shell", "", "absolute path of the forced-command shell")
		if err := fs.Parse(args[1:]); err != nil {
			return 2
		}
		rest := fs.Args()
		if len(rest) != 3 {
			return 2
		}
		if err := sshAuthorizedKeys(db, *login, *shell, rest[0], rest[1], rest[2], stdout); err != nil {
			fmt.Fprintln(stderr, "forge: key lookup failed")
			return 1
		}
		return 0
	case "ssh-git-shell":
		keyID := fs.Uint("key-id", 0, "the key the connection authenticated with")
		data := fs.String("data", "", "directory holding the bare repositories")
		if err := fs.Parse(args[1:]); err != nil {
			return 2
		}
		if *keyID == 0 || *data == "" {
			return 2
		}
		return sshGitShell(db, *data, *keyID, os.Getenv("SSH_ORIGINAL_COMMAND"), sshClientAddr(), stdin, stdout, stderr)
	}
	return 2
}

// sshAuthorizedKeys writes the authorized_keys line for a known key. The key
// must belong to an enabled user, and sshd must be asking for the login name
// that forge serves. Anything else writes nothing and returns nil.
func sshAuthorizedKeys(db *gorm.DB, login, shell, user, keyType, keyB64 string, stdout io.Writer) error {
	if login == "" || user != login {
		return nil
	}
	// The shell path goes inside a quoted option, so it must not contain
	// anything that would end or split that quote.
	if !filepath.IsAbs(shell) || strings.ContainsAny(shell, "\"\\ \t\r\n") {
		return errors.New("shell path must be absolute with no spaces or quotes")
	}
	parsed, err := parseSSHPublicKey(keyType + " " + keyB64)
	if err != nil {
		return nil
	}
	var key SSHKey
	err = db.Where("fingerprint = ? AND user_id IN (SELECT id FROM users WHERE disabled_at IS NULL)", parsed.Fingerprint).
		First(&key).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(stdout, "restrict,command=\"%s --key-id %d\" %s\n", shell, key.ID, parsed.PublicKey)
	return err
}

// parseGitCommand accepts exactly "<verb> <path>", where verb is
// git-upload-pack or git-receive-pack and path is the repo name, with an
// optional leading slash, an optional .git suffix, and optional single quotes
// around it. Anything else is refused.
func parseGitCommand(orig string) (verb, repo string, err error) {
	fields := strings.Split(orig, " ")
	if len(fields) != 2 {
		return "", "", errors.New("unsupported command")
	}
	verb = fields[0]
	if verb != "git-upload-pack" && verb != "git-receive-pack" {
		return "", "", errors.New("unsupported command")
	}
	p := fields[1]
	if len(p) >= 2 && p[0] == '\'' && p[len(p)-1] == '\'' {
		p = p[1 : len(p)-1]
	}
	p = strings.TrimSuffix(strings.TrimPrefix(p, "/"), ".git")
	if !nameRe.MatchString(p) {
		return "", "", errors.New("invalid repo name")
	}
	return verb, p, nil
}

// sshGitShell authorizes one git command and runs it. It returns the exit
// code. Client-facing errors on stderr are generic, so they do not reveal
// whether a private repo exists.
func sshGitShell(db *gorm.DB, reposDir string, keyID uint, orig, ip string, stdin io.Reader, stdout, stderr io.Writer) int {
	fail := func(msg string) int {
		fmt.Fprintln(stderr, "forge: "+msg)
		return 1
	}
	if orig == "" {
		return fail("this server provides git access only, not a shell")
	}
	verb, name, err := parseGitCommand(orig)
	if err != nil {
		return fail(err.Error())
	}

	var key SSHKey
	if err := db.First(&key, keyID).Error; err != nil {
		return fail("access denied")
	}
	var user User
	if err := db.Where("id = ? AND disabled_at IS NULL", key.UserID).First(&user).Error; err != nil {
		return fail("access denied")
	}
	var repo Repo
	if err := db.Where("name = ?", name).First(&repo).Error; err != nil {
		return fail("repo not found")
	}
	s := &server{db: db, reposDir: reposDir}
	write := verb == "git-receive-pack"
	allowed := true
	if write || repo.Private {
		allowed, err = s.canPush(repo, user.ID)
		if err != nil {
			return fail("access check failed")
		}
	}
	if !allowed {
		if write {
			return fail("no push access to this repo")
		}
		return fail("repo not found")
	}

	gitBin, err := exec.LookPath("git")
	if err != nil {
		return fail("git not found")
	}
	if write {
		// The post-receive hook records the events of this push. Without it the
		// push would go unrecorded, so refuse the push if it cannot be installed.
		if err := installHooks(reposDir); err != nil {
			return fail("push hook unavailable")
		}
	}
	// git's own subcommand names are upload-pack and receive-pack. The path
	// is passed as an argument, never through a shell.
	sub := strings.TrimPrefix(verb, "git-")
	cmd := exec.Command(gitBin, sub, filepath.Join(reposDir, name+".git"))
	cmd.Stdin = stdin
	if write {
		hooks, err := hookDir(reposDir)
		if err != nil {
			return fail("push hook unavailable")
		}
		cmd.Env = append(os.Environ(), gitConfigEnv([][2]string{hookPair(hooks)})...)
		cmd.Env = append(cmd.Env, receiveHookVars(name, user.Name)...)
	}
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	runErr := cmd.Run()
	code := 0
	if runErr != nil {
		var exitErr *exec.ExitError
		if errors.As(runErr, &exitErr) {
			code = exitErr.ExitCode()
		} else {
			code = 1
		}
	}
	if write {
		status := http.StatusOK
		if code != 0 {
			status = http.StatusInternalServerError
		}
		s.audit(AuditEvent{Event: "git.push", Actor: user.Name, Repo: name, Status: status, IP: ip})
	}
	return code
}

// sshClientAddr is the client address from SSH_CONNECTION, or "" when unknown.
func sshClientAddr() string {
	f := strings.Fields(os.Getenv("SSH_CONNECTION"))
	if len(f) == 0 {
		return ""
	}
	return f[0]
}
