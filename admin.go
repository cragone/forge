package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"
	"time"

	"gorm.io/gorm"
)

// Admin operations run only from the forge binary's command line, as the
// service user. There is no HTTP API for them.

// findUser returns the user with the given name.
func findUser(db *gorm.DB, name string) (User, error) {
	var u User
	if err := db.Where("name = ?", name).First(&u).Error; err != nil {
		return User{}, fmt.Errorf("user %q not found", name)
	}
	return u, nil
}

// listUsers prints every user, whether they are an admin, their state, and
// how many tokens still work for them.
func listUsers(db *gorm.DB, w io.Writer) error {
	var users []User
	if err := db.Order("name").Find(&users).Error; err != nil {
		return err
	}
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "NAME\tADMIN\tSTATE\tACTIVE TOKENS")
	now := time.Now()
	for _, u := range users {
		var n int64
		db.Model(&Token{}).
			Where("user_id = ? AND revoked_at IS NULL AND (expires_at IS NULL OR expires_at > ?)", u.ID, now).
			Count(&n)
		state := "active"
		if u.DisabledAt != nil {
			state = "disabled"
		}
		fmt.Fprintf(tw, "%s\t%t\t%s\t%d\n", u.Name, u.IsAdmin, state, n)
	}
	return tw.Flush()
}

// setDisabled disables or enables a user. A disabled user's tokens stop
// working at once, because every request checks the user's state.
func setDisabled(db *gorm.DB, name string, disabled bool) error {
	u, err := findUser(db, name)
	if err != nil {
		return err
	}
	var at *time.Time
	if disabled {
		now := time.Now()
		at = &now
	}
	return db.Model(&User{}).Where("id = ?", u.ID).Update("disabled_at", at).Error
}

// setAdmin grants or removes the admin flag. The flag is informational for now.
func setAdmin(db *gorm.DB, name string, admin bool) error {
	u, err := findUser(db, name)
	if err != nil {
		return err
	}
	return db.Model(&User{}).Where("id = ?", u.ID).Update("is_admin", admin).Error
}

// newTokenFor issues another token for a user. A nil expiry means none.
func newTokenFor(db *gorm.DB, name, label string, expires *time.Time) (string, error) {
	u, err := findUser(db, name)
	if err != nil {
		return "", err
	}
	return issueToken(db, u.ID, label, expires)
}

// tokenStatus describes a token as of now: active, revoked, or expired.
func tokenStatus(t Token, now time.Time) string {
	switch {
	case t.RevokedAt != nil:
		return "revoked"
	case t.ExpiresAt != nil && !t.ExpiresAt.After(now):
		return "expired"
	default:
		return "active"
	}
}

// listTokens prints a user's tokens. Hashes are never printed.
func listTokens(db *gorm.DB, name string, w io.Writer) error {
	u, err := findUser(db, name)
	if err != nil {
		return err
	}
	var tokens []Token
	if err := db.Where("user_id = ?", u.ID).Order("id").Find(&tokens).Error; err != nil {
		return err
	}
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tLABEL\tCREATED\tEXPIRES\tSTATUS")
	now := time.Now()
	for _, t := range tokens {
		expires := "never"
		if t.ExpiresAt != nil {
			expires = t.ExpiresAt.Format("2006-01-02")
		}
		fmt.Fprintf(tw, "%d\t%s\t%s\t%s\t%s\n", t.ID, t.Label, t.CreatedAt.Format("2006-01-02"), expires, tokenStatus(t, now))
	}
	return tw.Flush()
}

// revokeToken stops one token from working. Revoking twice is an error.
func revokeToken(db *gorm.DB, id uint) error {
	res := db.Model(&Token{}).Where("id = ? AND revoked_at IS NULL", id).Update("revoked_at", time.Now())
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return fmt.Errorf("token %d not found or already revoked", id)
	}
	return nil
}

// rotateToken revokes an active token and issues a replacement for the same
// user, with the same label and expiry. The new plain token is returned once.
func rotateToken(db *gorm.DB, id uint) (string, error) {
	var newToken string
	err := db.Transaction(func(tx *gorm.DB) error {
		var old Token
		if err := tx.Where("id = ? AND revoked_at IS NULL", id).First(&old).Error; err != nil {
			return errors.New("token not found or already revoked")
		}
		if err := tx.Model(&Token{}).Where("id = ?", old.ID).Update("revoked_at", time.Now()).Error; err != nil {
			return err
		}
		t, err := issueToken(tx, old.UserID, old.Label, old.ExpiresAt)
		newToken = t
		return err
	})
	if err != nil {
		return "", err
	}
	return newToken, nil
}

// parseExpiry reads a YYYY-MM-DD date. The token expires at the start of that
// day, UTC. An empty string means no expiry.
func parseExpiry(s string) (*time.Time, error) {
	if s == "" {
		return nil, nil
	}
	t, err := time.Parse("2006-01-02", s)
	if err != nil {
		return nil, errors.New("expiry must be a date, YYYY-MM-DD")
	}
	return &t, nil
}

// adminOptions holds the admin command-line flags. Exactly one may be set.
type adminOptions struct {
	ListUsers    bool
	Disable      string
	Enable       string
	MakeAdmin    string
	RemoveAdmin  string
	NewToken     string
	ListTokens   string
	RevokeToken  uint
	RotateToken  uint
	TokenLabel   string
	TokenExpires string

	EmbedOriginAdd    string
	EmbedOriginRemove string
	EmbedOriginList   bool
	JSON              bool
}

// any reports whether a user, token or admin-flag command was requested.
func (o adminOptions) any() bool {
	return o.ListUsers || o.Disable != "" || o.Enable != "" || o.MakeAdmin != "" ||
		o.RemoveAdmin != "" || o.NewToken != "" || o.ListTokens != "" ||
		o.RevokeToken != 0 || o.RotateToken != 0
}

// anyEmbedOrigin reports whether an embed allow-list command was requested.
func (o adminOptions) anyEmbedOrigin() bool {
	return o.EmbedOriginAdd != "" || o.EmbedOriginRemove != "" || o.EmbedOriginList
}

// Exit codes for the embed allow-list commands.
const (
	exitOK    = 0
	exitFail  = 1 // the command ran and failed: refused, not found, database error
	exitUsage = 2 // bad flags: none or more than one command
)

// runEmbedOriginAdmin performs one of -embed-origin-add, -embed-origin-remove
// or -embed-origin-list. With --json the answer, or the error, is a JSON
// object or array on stdout. Otherwise errors go to stderr as text.
func runEmbedOriginAdmin(db *gorm.DB, o adminOptions, stdout, stderr io.Writer) int {
	n := 0
	for _, set := range []bool{o.EmbedOriginAdd != "", o.EmbedOriginRemove != "", o.EmbedOriginList} {
		if set {
			n++
		}
	}
	if n != 1 {
		fmt.Fprintln(stderr, "give exactly one of -embed-origin-add, -embed-origin-remove, -embed-origin-list")
		return exitUsage
	}

	var (
		answer any
		text   string
		err    error
	)
	switch {
	case o.EmbedOriginAdd != "":
		var row EmbedOrigin
		row, err = addEmbedOrigin(db, o.EmbedOriginAdd)
		answer, text = row, fmt.Sprintf("embed origin %s added\n", row.Origin)
	case o.EmbedOriginRemove != "":
		var origin string
		origin, err = removeEmbedOrigin(db, o.EmbedOriginRemove)
		answer = map[string]string{"removed": origin}
		text = fmt.Sprintf("embed origin %s removed\n", origin)
	default:
		var rows []EmbedOrigin
		rows, err = listEmbedOrigins(db)
		answer = rows
		if err == nil {
			var b strings.Builder
			for _, r := range rows {
				fmt.Fprintf(&b, "%s\t%s\n", r.Origin, r.CreatedAt.Format(time.RFC3339))
			}
			text = b.String()
		}
	}

	if err != nil {
		if o.JSON {
			b, _ := json.Marshal(map[string]string{"error": err.Error()})
			fmt.Fprintln(stdout, string(b))
		} else {
			fmt.Fprintln(stderr, err)
		}
		return exitFail
	}
	if o.JSON {
		b, err := json.Marshal(answer)
		if err != nil {
			fmt.Fprintln(stderr, "could not encode the answer")
			return exitFail
		}
		fmt.Fprintln(stdout, string(b))
		return exitOK
	}
	fmt.Fprint(stdout, text)
	return exitOK
}

// runAdmin performs the one admin command in o and writes its output to out.
func runAdmin(db *gorm.DB, o adminOptions, out io.Writer) error {
	n := 0
	for _, set := range []bool{o.ListUsers, o.Disable != "", o.Enable != "", o.MakeAdmin != "",
		o.RemoveAdmin != "", o.NewToken != "", o.ListTokens != "", o.RevokeToken != 0, o.RotateToken != 0} {
		if set {
			n++
		}
	}
	if n != 1 {
		return errors.New("give exactly one admin command")
	}
	switch {
	case o.ListUsers:
		return listUsers(db, out)
	case o.Disable != "":
		return setDisabled(db, o.Disable, true)
	case o.Enable != "":
		return setDisabled(db, o.Enable, false)
	case o.MakeAdmin != "":
		return setAdmin(db, o.MakeAdmin, true)
	case o.RemoveAdmin != "":
		return setAdmin(db, o.RemoveAdmin, false)
	case o.ListTokens != "":
		return listTokens(db, o.ListTokens, out)
	case o.RevokeToken != 0:
		return revokeToken(db, o.RevokeToken)
	case o.RotateToken != 0:
		token, err := rotateToken(db, o.RotateToken)
		if err != nil {
			return err
		}
		fmt.Fprintf(out, "token rotated. new token (shown once):\n%s\n", token)
		return nil
	default: // o.NewToken
		expires, err := parseExpiry(o.TokenExpires)
		if err != nil {
			return err
		}
		token, err := newTokenFor(db, o.NewToken, o.TokenLabel, expires)
		if err != nil {
			return err
		}
		fmt.Fprintf(out, "token issued for %q. token (shown once):\n%s\n", o.NewToken, token)
		return nil
	}
}
