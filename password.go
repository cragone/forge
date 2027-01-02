package main

// Passwords for forge's own login (forge_auth.go). An admin sets a temporary
// one on the server, and the user replaces it at first sign-in. A user can
// change their password at any time by giving the current one, in the web UI or
// with the remote command "change".
//
//	forge password set <user> [--json]              # reads the password from stdin
//	forge password set <user> --generate [--json]   # makes one and prints it once
//	forge password clear <user> [--json]
//	forge password change <user> [--json]           # remote (FORGE_URL); stdin: current, then new
//
// Setting, clearing or changing a password ends the user's browser sessions. Exit codes:
// 0 success, 1 failure, 2 usage. Errors go to stderr.

import (
	"bufio"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const (
	minPasswordLen = 12
	maxPasswordLen = 256

	passwordScheme  = "pbkdf2-sha256"
	passwordIter    = 600_000
	passwordSaltLen = 16
	passwordKeyLen  = 32
)

const passwordUsage = "usage: forge password set <user> [--generate] [--json] (password on stdin) | clear <user> [--json] | change <user> [--json] (current and new password on stdin, one per line)"

// passwordCommands are the first arguments that select the password admin CLI.
var passwordCommands = map[string]bool{"password": true}

// UserPassword is one user's password hash (see hashPassword).
type UserPassword struct {
	UserID uint   `gorm:"primaryKey;autoIncrement:false"`
	Hash   string `gorm:"not null"`
	// MustChange marks a temporary password. It cannot open a session.
	MustChange bool      `gorm:"not null"`
	UpdatedAt  time.Time `gorm:"not null"`
}

// hashPassword returns "pbkdf2-sha256$<iterations>$<salt>$<key>". The
// parameters are stored so they can be raised later without breaking old rows.
func hashPassword(password string) (string, error) {
	salt := make([]byte, passwordSaltLen)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	key, err := pbkdf2.Key(sha256.New, password, salt, passwordIter, passwordKeyLen)
	if err != nil {
		return "", err
	}
	enc := base64.RawStdEncoding
	return fmt.Sprintf("%s$%d$%s$%s", passwordScheme, passwordIter, enc.EncodeToString(salt), enc.EncodeToString(key)), nil
}

// checkPassword reports whether password matches a stored hash. A hash it
// cannot read never matches.
func checkPassword(hash, password string) bool {
	parts := strings.Split(hash, "$")
	if len(parts) != 4 || parts[0] != passwordScheme {
		return false
	}
	iter, err := strconv.Atoi(parts[1])
	if err != nil || iter < 1 {
		return false
	}
	salt, err := base64.RawStdEncoding.DecodeString(parts[2])
	if err != nil {
		return false
	}
	want, err := base64.RawStdEncoding.DecodeString(parts[3])
	if err != nil || len(want) != passwordKeyLen {
		return false
	}
	got, err := pbkdf2.Key(sha256.New, password, salt, iter, passwordKeyLen)
	return err == nil && subtle.ConstantTimeCompare(got, want) == 1
}

// checkPasswordLen applies the length limits to a new password.
func checkPasswordLen(password string) error {
	if len(password) < minPasswordLen || len(password) > maxPasswordLen {
		return fmt.Errorf("password must be %d to %d bytes", minPasswordLen, maxPasswordLen)
	}
	return nil
}

// errPasswordChanged means the password was replaced while it was being used.
var errPasswordChanged = errors.New("the password has just been changed")

// changePassword replaces the password in row, which the user has just proved
// they know, with their own choice. It ends their browser sessions.
func changePassword(db *gorm.DB, row UserPassword, password string) (UserPassword, error) {
	hash, err := hashPassword(password)
	if err != nil {
		return UserPassword{}, err
	}
	next := UserPassword{UserID: row.UserID, Hash: hash, UpdatedAt: time.Now()}
	err = db.Transaction(func(tx *gorm.DB) error {
		// Matching the old hash keeps a reset by an admin from being undone.
		res := tx.Model(&UserPassword{}).Where("user_id = ? AND hash = ?", row.UserID, row.Hash).
			Updates(map[string]any{"hash": next.Hash, "must_change": false, "updated_at": next.UpdatedAt})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return errPasswordChanged
		}
		return revokeSessions(tx, row.UserID)
	})
	return next, err
}

// setPassword stores a temporary password for a user and ends their browser
// sessions.
func setPassword(db *gorm.DB, name, password string) error {
	if err := checkPasswordLen(password); err != nil {
		return err
	}
	u, err := findUser(db, name)
	if err != nil {
		return err
	}
	hash, err := hashPassword(password)
	if err != nil {
		return err
	}
	return db.Transaction(func(tx *gorm.DB) error {
		row := UserPassword{UserID: u.ID, Hash: hash, MustChange: true, UpdatedAt: time.Now()}
		if err := tx.Clauses(clause.OnConflict{UpdateAll: true}).Create(&row).Error; err != nil {
			return err
		}
		return revokeSessions(tx, u.ID)
	})
}

// clearPassword removes a user's password and ends their browser sessions.
func clearPassword(db *gorm.DB, name string) error {
	u, err := findUser(db, name)
	if err != nil {
		return err
	}
	return db.Transaction(func(tx *gorm.DB) error {
		res := tx.Where("user_id = ?", u.ID).Delete(&UserPassword{})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return fmt.Errorf("user %q has no password", name)
		}
		return revokeSessions(tx, u.ID)
	})
}

// revokeSessions ends every live browser session of a user.
func revokeSessions(db *gorm.DB, userID uint) error {
	return db.Model(&WebSession{}).Where("user_id = ? AND revoked_at IS NULL", userID).
		Update("revoked_at", time.Now()).Error
}

// readPassword reads one line. The line ending is not part of the password.
func readPassword(r *bufio.Reader) (string, error) {
	line, err := r.ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return "", errors.New("could not read the password from stdin")
	}
	return strings.TrimRight(line, "\r\n"), nil
}

// runPasswordChange handles `forge password change <user>`. It talks to the
// server like the other remote commands, and needs no token.
func runPasswordChange(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("password change", flag.ContinueOnError)
	fs.SetOutput(stderr)
	asJSON := fs.Bool("json", false, "print the answer as JSON")
	pos, err := parseInterleaved(fs, args)
	if err != nil {
		return 2
	}
	if len(pos) != 1 {
		fmt.Fprintln(stderr, passwordUsage)
		return 2
	}
	cfg, err := loadConfig()
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	cfg.Token = "" // the current password is the credential
	in := bufio.NewReader(io.LimitReader(stdin, 2*(maxPasswordLen+3)))
	current, err := readPassword(in)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	next, err := readPassword(in)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	body := map[string]string{"user": pos[0], "password": current, "new_password": next}
	if err := apiCall(cfg, http.MethodPost, "/api/session/password", body, nil); err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	if *asJSON {
		return writeJSON(stdout, stderr, map[string]any{"user": pos[0], "changed": true})
	}
	fmt.Fprintf(stdout, "password changed for %s\n", pos[0])
	return 0
}

// runPassword handles the admin commands of `forge password ...` and returns the exit code. args[0]
// is "password". db is opened by the caller.
func runPassword(db *gorm.DB, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) < 2 || (args[1] != "set" && args[1] != "clear") {
		fmt.Fprintln(stderr, passwordUsage)
		return 2
	}
	sub := args[1]
	fs := flag.NewFlagSet("password "+sub, flag.ContinueOnError)
	fs.SetOutput(stderr)
	asJSON := fs.Bool("json", false, "print the answer as JSON")
	generate := false
	if sub == "set" {
		fs.BoolVar(&generate, "generate", false, "make a random password and print it once")
	}
	pos, err := parseInterleaved(fs, args[2:])
	if err != nil {
		return 2
	}
	if len(pos) != 1 {
		fmt.Fprintln(stderr, passwordUsage)
		return 2
	}
	name := pos[0]
	answer := map[string]any{"user": name}

	if sub == "clear" {
		if err := clearPassword(db, name); err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		if *asJSON {
			answer["cleared"] = true
			return writeJSON(stdout, stderr, answer)
		}
		fmt.Fprintf(stdout, "password cleared for %s\n", name)
		return 0
	}

	var password string
	if generate {
		password = rand.Text()
	} else if password, err = readPassword(bufio.NewReader(io.LimitReader(stdin, maxPasswordLen+3))); err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	if err := setPassword(db, name, password); err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	if *asJSON {
		answer["set"] = true
		answer["must_change_password"] = true
		if generate {
			answer["password"] = password
		}
		return writeJSON(stdout, stderr, answer)
	}
	fmt.Fprintf(stdout, "temporary password set for %s. They choose a new one at sign-in.\n", name)
	if generate {
		fmt.Fprintf(stdout, "password (shown once):\n%s\n", password)
	}
	return 0
}

// runPasswordCLI runs `forge password ...`. The admin commands use the database
// from FORGE_DSN, with migrations applied. It returns the exit code.
func runPasswordCLI(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) > 1 && args[1] == "change" {
		return runPasswordChange(args[2:], stdin, stdout, stderr)
	}
	dsn := os.Getenv("FORGE_DSN")
	if dsn == "" {
		fmt.Fprintln(stderr, "FORGE_DSN is not set")
		return 1
	}
	db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{})
	if err != nil {
		fmt.Fprintln(stderr, "could not open the database")
		return 1
	}
	if err := migrate(db); err != nil {
		fmt.Fprintln(stderr, "could not apply migrations")
		return 1
	}
	return runPassword(db, args, stdin, stdout, stderr)
}
