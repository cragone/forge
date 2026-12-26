package main

// `forge board ...` subcommands. Each one calls the JSON API. Reads print a
// table or, with --json, the server's JSON. Writes print a short result, or the
// result JSON with --json. Any failure exits 1 with the server's message on
// stderr. Usage errors exit 2.
//
//	forge board show <repo> [--week YYYY-Www|unscheduled] [--json]
//	forge board card add <repo> <title> [--column NAME] [--date YYYY-MM-DD] [--json]
//	forge board card move <repo> <card-id> <column> [--position N] [--json]
//	forge board column add <repo> <name> [--position N] [--done] [--json]
//	forge board column rename <repo> <column> <new-name> [--json]
//	forge board column reorder <repo> <column> --position N [--json]
//	forge board column remove <repo> <column> [--move-to COLUMN] [--json]
//
// A <column> is a column name or its numeric id.

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
)

const boardUsage = `usage:
  forge board show <repo> [--week YYYY-Www|unscheduled] [--json]
  forge board card add <repo> <title> [--column NAME] [--date YYYY-MM-DD] [--json]
  forge board card move <repo> <card-id> <column> [--position N] [--json]
  forge board column add <repo> <name> [--position N] [--done] [--json]
  forge board column rename <repo> <column> <new-name> [--json]
  forge board column reorder <repo> <column> --position N [--json]
  forge board column remove <repo> <column> [--move-to COLUMN] [--json]`

var dayRe = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)

// boardColumn and boardCard are the parts of the board the CLI reads.
type boardColumn struct {
	ID    uint        `json:"id"`
	Name  string      `json:"name"`
	Cards []boardCard `json:"cards"`
}

type boardCard struct {
	ID           uint      `json:"id"`
	ScheduledFor *string   `json:"scheduled_for"`
	Issue        issueJSON `json:"issue"`
}

type boardResponse struct {
	Columns []boardColumn `json:"columns"`
}

// usageErr marks a bad command line (exit 2). Other errors exit 1.
type usageErr struct{ msg string }

func (e usageErr) Error() string { return e.msg }

// runBoard handles `forge board ...` and returns the exit code.
func runBoard(args []string, stdout, stderr io.Writer) int {
	if len(args) < 2 {
		fmt.Fprintln(stderr, boardUsage)
		return 2
	}
	var err error
	switch {
	case args[0] == "show":
		err = boardShow(args[1:], stdout, stderr)
	case args[0] == "card" && args[1] == "add":
		err = boardCardAdd(args[2:], stdout, stderr)
	case args[0] == "card" && args[1] == "move":
		err = boardCardMove(args[2:], stdout, stderr)
	case args[0] == "column" && args[1] == "add":
		err = boardColumnAdd(args[2:], stdout, stderr)
	case args[0] == "column" && args[1] == "rename":
		err = boardColumnRename(args[2:], stdout, stderr)
	case args[0] == "column" && args[1] == "reorder":
		err = boardColumnReorder(args[2:], stdout, stderr)
	case args[0] == "column" && args[1] == "remove":
		err = boardColumnRemove(args[2:], stdout, stderr)
	default:
		fmt.Fprintln(stderr, boardUsage)
		return 2
	}
	if err == nil {
		return 0
	}
	var u usageErr
	if errors.As(err, &u) {
		fmt.Fprintln(stderr, u.msg)
		fmt.Fprintln(stderr, boardUsage)
		return 2
	}
	fmt.Fprintln(stderr, err)
	return 1
}

// parseBoardArgs parses flags (before or after positionals) and checks the
// positional count.
func parseBoardArgs(name string, fs *flag.FlagSet, args []string, want int) ([]string, error) {
	fs.SetOutput(io.Discard)
	pos, err := parseInterleaved(fs, args)
	if err != nil {
		return nil, usageErr{msg: name + ": " + err.Error()}
	}
	if len(pos) != want {
		return nil, usageErr{msg: fmt.Sprintf("%s takes %d arguments", name, want)}
	}
	if !nameRe.MatchString(pos[0]) {
		return nil, usageErr{msg: "invalid repo name"}
	}
	return pos, nil
}

// repoBoardPath is /api/repos/<repo>/board with the repo escaped.
func repoBoardPath(repo string) string {
	return "/api/repos/" + url.PathEscape(repo) + "/board"
}

// fetchBoard reads the whole board, all weeks.
func fetchBoard(cfg clientConfig, repo string) (boardResponse, error) {
	var b boardResponse
	err := apiCall(cfg, http.MethodGet, repoBoardPath(repo), nil, &b)
	return b, err
}

// resolveColumn finds a column by name, or by numeric id.
func resolveColumn(b boardResponse, ref string) (boardColumn, error) {
	if id, err := strconv.ParseUint(ref, 10, 63); err == nil {
		for _, c := range b.Columns {
			if c.ID == uint(id) {
				return c, nil
			}
		}
	}
	for _, c := range b.Columns {
		if c.Name == ref {
			return c, nil
		}
	}
	return boardColumn{}, fmt.Errorf("no column %q on this board", ref)
}

// printJSON writes the server's answer as it came back.
func printJSON(w io.Writer, raw json.RawMessage) {
	w.Write(raw)
	fmt.Fprintln(w)
}

// boardShow prints the board, optionally filtered by week.
func boardShow(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("forge board show", flag.ContinueOnError)
	week := fs.String("week", "", "YYYY-Www or 'unscheduled'")
	asJSON := fs.Bool("json", false, "print the server's JSON")
	pos, err := parseBoardArgs("forge board show", fs, args, 1)
	if err != nil {
		return err
	}
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	path := repoBoardPath(pos[0])
	if *week != "" {
		path += "?week=" + url.QueryEscape(*week)
	}
	var raw json.RawMessage
	if err := apiCall(cfg, http.MethodGet, path, nil, &raw); err != nil {
		return err
	}
	if *asJSON {
		printJSON(stdout, raw)
		return nil
	}
	if code := printBoard(raw, stdout, stderr); code != 0 {
		return errors.New("unexpected server answer")
	}
	return nil
}

// boardCardAdd opens an issue, then places its card in a column and sets a
// date. The steps are separate API calls, so a later failure leaves the earlier
// steps done, and the error says which step failed.
func boardCardAdd(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("forge board card add", flag.ContinueOnError)
	column := fs.String("column", "", "column name or id (default: the board's Future column)")
	date := fs.String("date", "", "scheduled day, YYYY-MM-DD")
	asJSON := fs.Bool("json", false, "print the result as JSON")
	pos, err := parseBoardArgs("forge board card add", fs, args, 2)
	if err != nil {
		return err
	}
	if *date != "" && !dayRe.MatchString(*date) {
		return usageErr{msg: "--date must be YYYY-MM-DD"}
	}
	repo, title := pos[0], pos[1]
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	var issue issueJSON
	if err := apiCall(cfg, http.MethodPost, "/api/repos/"+url.PathEscape(repo)+"/issues", map[string]any{"title": title}, &issue); err != nil {
		return fmt.Errorf("create issue: %w", err)
	}
	board, err := fetchBoard(cfg, repo)
	if err != nil {
		return fmt.Errorf("read board after creating issue #%d: %w", issue.Number, err)
	}
	cardID, err := findCard(board, issue.Number)
	if err != nil {
		return err
	}
	if *column != "" {
		col, err := resolveColumn(board, *column)
		if err != nil {
			return err
		}
		if err := apiCall(cfg, http.MethodPatch, repoBoardPath(repo)+"/cards/"+strconv.FormatUint(uint64(cardID), 10), map[string]any{"column_id": col.ID}, nil); err != nil {
			return fmt.Errorf("move card: %w", err)
		}
	}
	if *date != "" {
		if err := apiCall(cfg, http.MethodPatch, repoBoardPath(repo)+"/cards/"+strconv.FormatUint(uint64(cardID), 10), map[string]any{"scheduled_for": *date}, nil); err != nil {
			return fmt.Errorf("set date: %w", err)
		}
	}
	result := map[string]any{"number": issue.Number, "card_id": cardID, "title": issue.Title}
	if *asJSON {
		b, _ := json.Marshal(result)
		printJSON(stdout, b)
		return nil
	}
	fmt.Fprintf(stdout, "created #%d (card %d)\n", issue.Number, cardID)
	return nil
}

// findCard returns the card id of the issue with this number.
func findCard(b boardResponse, number uint) (uint, error) {
	for _, c := range b.Columns {
		for _, cd := range c.Cards {
			if cd.Issue.Number == number {
				return cd.ID, nil
			}
		}
	}
	return 0, fmt.Errorf("no card for issue #%d on the board", number)
}

// boardCardMove moves a card to a column, optionally at a position.
func boardCardMove(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("forge board card move", flag.ContinueOnError)
	position := fs.Int("position", -1, "index within the column (default: keep, or end when the column changes)")
	asJSON := fs.Bool("json", false, "print the result as JSON")
	pos, err := parseBoardArgs("forge board card move", fs, args, 3)
	if err != nil {
		return err
	}
	cardID, err := strconv.ParseUint(pos[1], 10, 63)
	if err != nil || cardID == 0 {
		return usageErr{msg: "card-id must be a positive number"}
	}
	repo := pos[0]
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	board, err := fetchBoard(cfg, repo)
	if err != nil {
		return err
	}
	col, err := resolveColumn(board, pos[2])
	if err != nil {
		return err
	}
	body := map[string]any{"column_id": col.ID}
	if *position >= 0 {
		body["position"] = *position
	}
	var raw json.RawMessage
	if err := apiCall(cfg, http.MethodPatch, repoBoardPath(repo)+"/cards/"+strconv.FormatUint(cardID, 10), body, &raw); err != nil {
		return err
	}
	if *asJSON {
		printJSON(stdout, raw)
		return nil
	}
	fmt.Fprintf(stdout, "card %d moved to %s\n", cardID, col.Name)
	return nil
}

// boardColumnAdd adds a column at the end, or at --position.
func boardColumnAdd(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("forge board column add", flag.ContinueOnError)
	position := fs.Int("position", -1, "index in the column order (default: end)")
	done := fs.Bool("done", false, "make this the board's done column (closes its cards' issues)")
	asJSON := fs.Bool("json", false, "print the result as JSON")
	pos, err := parseBoardArgs("forge board column add", fs, args, 2)
	if err != nil {
		return err
	}
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	body := map[string]any{"name": pos[1], "is_done": *done}
	if *position >= 0 {
		body["position"] = *position
	}
	var raw json.RawMessage
	if err := apiCall(cfg, http.MethodPost, repoBoardPath(pos[0])+"/columns", body, &raw); err != nil {
		return err
	}
	if *asJSON {
		printJSON(stdout, raw)
		return nil
	}
	fmt.Fprintf(stdout, "added column %s\n", pos[1])
	return nil
}

// boardColumnRename renames a column.
func boardColumnRename(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("forge board column rename", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "print the result as JSON")
	pos, err := parseBoardArgs("forge board column rename", fs, args, 3)
	if err != nil {
		return err
	}
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	col, err := columnFromRef(cfg, pos[0], pos[1])
	if err != nil {
		return err
	}
	var raw json.RawMessage
	if err := apiCall(cfg, http.MethodPatch, repoBoardPath(pos[0])+"/columns/"+strconv.FormatUint(uint64(col.ID), 10), map[string]any{"name": pos[2]}, &raw); err != nil {
		return err
	}
	if *asJSON {
		printJSON(stdout, raw)
		return nil
	}
	fmt.Fprintf(stdout, "renamed %s to %s\n", col.Name, pos[2])
	return nil
}

// boardColumnReorder moves a column to --position in the order.
func boardColumnReorder(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("forge board column reorder", flag.ContinueOnError)
	position := fs.Int("position", -1, "new index in the column order (required)")
	asJSON := fs.Bool("json", false, "print the result as JSON")
	pos, err := parseBoardArgs("forge board column reorder", fs, args, 2)
	if err != nil {
		return err
	}
	if *position < 0 {
		return usageErr{msg: "--position is required"}
	}
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	col, err := columnFromRef(cfg, pos[0], pos[1])
	if err != nil {
		return err
	}
	var raw json.RawMessage
	if err := apiCall(cfg, http.MethodPatch, repoBoardPath(pos[0])+"/columns/"+strconv.FormatUint(uint64(col.ID), 10), map[string]any{"position": *position}, &raw); err != nil {
		return err
	}
	if *asJSON {
		printJSON(stdout, raw)
		return nil
	}
	fmt.Fprintf(stdout, "moved %s to position %d\n", col.Name, *position)
	return nil
}

// boardColumnRemove deletes a column. Cards in it need --move-to.
func boardColumnRemove(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("forge board column remove", flag.ContinueOnError)
	moveTo := fs.String("move-to", "", "column that receives the column's cards")
	asJSON := fs.Bool("json", false, "print the result as JSON")
	pos, err := parseBoardArgs("forge board column remove", fs, args, 2)
	if err != nil {
		return err
	}
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	board, err := fetchBoard(cfg, pos[0])
	if err != nil {
		return err
	}
	col, err := resolveColumn(board, pos[1])
	if err != nil {
		return err
	}
	path := repoBoardPath(pos[0]) + "/columns/" + strconv.FormatUint(uint64(col.ID), 10)
	if *moveTo != "" {
		target, err := resolveColumn(board, *moveTo)
		if err != nil {
			return err
		}
		path += "?move_to=" + strconv.FormatUint(uint64(target.ID), 10)
	}
	if err := apiCall(cfg, http.MethodDelete, path, nil, nil); err != nil {
		return err
	}
	if *asJSON {
		printJSON(stdout, json.RawMessage(`{"removed":true}`))
		return nil
	}
	fmt.Fprintf(stdout, "removed column %s\n", col.Name)
	return nil
}

// columnFromRef resolves a column ref by fetching the board.
func columnFromRef(cfg clientConfig, repo, ref string) (boardColumn, error) {
	board, err := fetchBoard(cfg, repo)
	if err != nil {
		return boardColumn{}, err
	}
	return resolveColumn(board, ref)
}
