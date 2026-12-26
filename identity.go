package main

// Identity links. A login-gate identity signs a browser in only when
// an admin has linked it to one forge user. Links are made on the server only,
// with the admin command below, the same way the other admin commands work
// (admin.go). There is no HTTP API for them and no linking by email.
//
//	forge identity link <identity> <user> [--json]
//	forge identity unlink <identity> [--json]
//	forge identity list [--json]
//
// Exit codes: 0 success, 1 failure, 2 usage. Errors go to stderr.

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"text/tabwriter"
	"time"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

const identityUsage = "usage: forge identity link <identity> <user> [--json] | unlink <identity> [--json] | list [--json]"

// AuthIdentity links one login-gate identity to one forge user. Both
// columns are unique, so each side has at most one link.
type AuthIdentity struct {
	ID       uint      `gorm:"primaryKey"`
	Identity string    `gorm:"uniqueIndex;not null"`
	UserID   uint      `gorm:"uniqueIndex;not null"`
	LinkedAt time.Time `gorm:"not null"`
}

// userForIdentity returns the enabled forge user linked to an identity.
func (s *server) userForIdentity(identity string) (User, bool) {
	if identity == "" {
		return User{}, false
	}
	var u User
	err := s.db.Model(&User{}).
		Joins("JOIN auth_identities ON auth_identities.user_id = users.id").
		Where("auth_identities.identity = ? AND users.disabled_at IS NULL", identity).
		First(&u).Error
	if err != nil {
		return User{}, false
	}
	return u, true
}

// validIdentity accepts a non-empty run of printable, non-space ASCII up to
// maxIdentityLen bytes. Anything else is refused at the boundary.
func validIdentity(s string) bool {
	if s == "" || len(s) > maxIdentityLen {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] <= ' ' || s[i] >= 0x7f {
			return false
		}
	}
	return true
}

// linkIdentity links an identity to a user. Both must be unlinked, and the
// user must be enabled.
func linkIdentity(db *gorm.DB, identity, userName string) (AuthIdentity, User, error) {
	if !validIdentity(identity) {
		return AuthIdentity{}, User{}, errors.New("identity must be 1 to 255 printable characters with no spaces")
	}
	u, err := findUser(db, userName)
	if err != nil {
		return AuthIdentity{}, User{}, err
	}
	if u.DisabledAt != nil {
		return AuthIdentity{}, User{}, fmt.Errorf("user %q is disabled", userName)
	}
	var link AuthIdentity
	err = db.Transaction(func(tx *gorm.DB) error {
		var existing AuthIdentity
		if err := tx.Where("identity = ?", identity).First(&existing).Error; err == nil {
			return fmt.Errorf("identity is already linked to a user")
		} else if !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
		if err := tx.Where("user_id = ?", u.ID).First(&existing).Error; err == nil {
			return fmt.Errorf("user %q already has a linked identity", userName)
		} else if !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
		link = AuthIdentity{Identity: identity, UserID: u.ID, LinkedAt: time.Now()}
		return tx.Create(&link).Error
	})
	if err != nil {
		return AuthIdentity{}, User{}, err
	}
	return link, u, nil
}

// unlinkIdentity removes an identity's link. Its user keeps their account and
// tokens, but the identity can no longer open a browser session.
func unlinkIdentity(db *gorm.DB, identity string) error {
	res := db.Where("identity = ?", identity).Delete(&AuthIdentity{})
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return fmt.Errorf("identity is not linked")
	}
	return nil
}

// identityRow is one link as the list command shows it.
type identityRow struct {
	Identity string    `json:"identity"`
	User     string    `json:"user"`
	LinkedAt time.Time `json:"linked_at"`
}

// listIdentities returns every link, ordered by identity.
func listIdentities(db *gorm.DB) ([]identityRow, error) {
	rows := []identityRow{}
	err := db.Table("auth_identities").
		Select("auth_identities.identity AS identity, users.name AS user, auth_identities.linked_at AS linked_at").
		Joins("JOIN users ON users.id = auth_identities.user_id").
		Order("auth_identities.identity").
		Scan(&rows).Error
	return rows, err
}

// runIdentity handles `forge identity ...` and returns the exit code. args[0]
// is "identity". db is opened by the caller.
func runIdentity(db *gorm.DB, args []string, stdout, stderr io.Writer) int {
	if len(args) < 2 {
		fmt.Fprintln(stderr, identityUsage)
		return 2
	}
	sub := args[1]
	fs := flag.NewFlagSet("identity "+sub, flag.ContinueOnError)
	fs.SetOutput(stderr)
	asJSON := fs.Bool("json", false, "print the answer as JSON")
	pos, err := parseInterleaved(fs, args[2:])
	if err != nil {
		return 2
	}
	var want int
	switch sub {
	case "link":
		want = 2
	case "unlink":
		want = 1
	case "list":
		want = 0
	default:
		fmt.Fprintln(stderr, identityUsage)
		return 2
	}
	if len(pos) != want {
		fmt.Fprintln(stderr, identityUsage)
		return 2
	}
	switch sub {
	case "link":
		link, u, err := linkIdentity(db, pos[0], pos[1])
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		if *asJSON {
			return writeJSON(stdout, stderr, identityRow{Identity: link.Identity, User: u.Name, LinkedAt: link.LinkedAt})
		}
		fmt.Fprintf(stdout, "linked %s to %s\n", link.Identity, u.Name)
	case "unlink":
		if err := unlinkIdentity(db, pos[0]); err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		if *asJSON {
			return writeJSON(stdout, stderr, map[string]any{"identity": pos[0], "unlinked": true})
		}
		fmt.Fprintf(stdout, "unlinked %s\n", pos[0])
	case "list":
		rows, err := listIdentities(db)
		if err != nil {
			fmt.Fprintln(stderr, "could not list identity links")
			return 1
		}
		if *asJSON {
			return writeJSON(stdout, stderr, rows)
		}
		tw := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
		fmt.Fprintln(tw, "IDENTITY\tUSER\tLINKED")
		for _, r := range rows {
			fmt.Fprintf(tw, "%s\t%s\t%s\n", r.Identity, r.User, r.LinkedAt.Format("2006-01-02"))
		}
		if err := tw.Flush(); err != nil {
			return 1
		}
	}
	return 0
}

// writeJSON prints v as one JSON line. It returns the exit code.
func writeJSON(stdout, stderr io.Writer, v any) int {
	b, err := json.Marshal(v)
	if err != nil {
		fmt.Fprintln(stderr, "unexpected output")
		return 1
	}
	fmt.Fprintln(stdout, string(b))
	return 0
}

// identityCommands are the first arguments that select the identity admin CLI.
var identityCommands = map[string]bool{"identity": true}

// runIdentityCLI opens the database from FORGE_DSN, applies migrations, and
// runs `forge identity ...`. It returns the exit code.
func runIdentityCLI(args []string, stdout, stderr io.Writer) int {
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
	return runIdentity(db, args, stdout, stderr)
}
