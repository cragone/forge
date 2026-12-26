package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

// maxColumnNameRunes bounds a column name.
const maxColumnNameRunes = 50

// doneColumn is the name of the default done column. Only seeding uses it; the
// done rule itself follows the is_done flag.
const doneColumn = "Done"

var weekRe = regexp.MustCompile(`^(\d{4})-W(\d{2})$`)

// isoWeekLabel formats the ISO week of a day as YYYY-Www.
func isoWeekLabel(t time.Time) string {
	y, w := t.ISOWeek()
	return fmt.Sprintf("%04d-W%02d", y, w)
}

// weekRange returns the Monday that starts an ISO week (YYYY-Www) and the day
// after its Sunday. It rejects weeks that do not exist, such as W53 in a
// 52-week year.
func weekRange(s string) (time.Time, time.Time, bool) {
	m := weekRe.FindStringSubmatch(s)
	if m == nil {
		return time.Time{}, time.Time{}, false
	}
	y, _ := strconv.Atoi(m[1])
	w, _ := strconv.Atoi(m[2])
	// Jan 4 is always in ISO week 1.
	jan4 := time.Date(y, time.January, 4, 0, 0, 0, 0, time.UTC)
	wd := int(jan4.Weekday())
	if wd == 0 {
		wd = 7
	}
	start := jan4.AddDate(0, 0, 1-wd+7*(w-1))
	if iy, iw := start.ISOWeek(); iy != y || iw != w {
		return time.Time{}, time.Time{}, false
	}
	return start, start.AddDate(0, 0, 7), true
}

// parseDay parses a YYYY-MM-DD date in UTC.
func parseDay(s string) (time.Time, bool) {
	t, err := time.Parse("2006-01-02", s)
	return t, err == nil
}

// boardOf returns the repo's board. A repo always has one (see createBoard).
func (s *server) boardOf(repo Repo) (Board, error) {
	var b Board
	err := s.db.Where("repo_id = ?", repo.ID).First(&b).Error
	return b, err
}

// writableBoard loads the repo for a write: it must be readable by the caller
// (404 otherwise) and the caller must have push access (403 otherwise).
func (s *server) writableBoard(c *gin.Context) (Repo, Board, User, bool) {
	repo, ok := s.readableRepo(c)
	if !ok {
		return Repo{}, Board{}, User{}, false
	}
	u := c.MustGet("user").(User)
	allowed, err := s.canPush(repo, u.ID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "access check failed"})
		return Repo{}, Board{}, User{}, false
	}
	if !allowed {
		c.JSON(http.StatusForbidden, gin.H{"error": "only the repo owner or a member can change the board"})
		return Repo{}, Board{}, User{}, false
	}
	b, err := s.boardOf(repo)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not load board"})
		return Repo{}, Board{}, User{}, false
	}
	return repo, b, u, true
}

// columnFor loads a column by :id within the board.
func (s *server) columnFor(c *gin.Context, b Board, id uint) (BoardColumn, bool) {
	var col BoardColumn
	if err := s.db.Where("board_id = ? AND id = ?", b.ID, id).First(&col).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "column not found"})
		return BoardColumn{}, false
	}
	return col, true
}

// pathID parses a positive numeric route parameter.
func pathID(c *gin.Context, name string) (uint, bool) {
	n, err := strconv.ParseUint(c.Param(name), 10, 63)
	if err != nil || n == 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid id"})
		return 0, false
	}
	return uint(n), true
}

// reorderColumns sets the board's column positions to the given order. Positions
// are unique at commit, so the updates can pass through duplicate values.
func reorderColumns(tx *gorm.DB, ids []uint) error {
	for i, id := range ids {
		if err := tx.Model(&BoardColumn{}).Where("id = ?", id).Update("position", i).Error; err != nil {
			return err
		}
	}
	return nil
}

// columnIDsInOrder lists a board's column IDs by position, optionally without one.
func columnIDsInOrder(tx *gorm.DB, boardID uint, skip uint) ([]uint, error) {
	var cols []BoardColumn
	if err := tx.Where("board_id = ?", boardID).Order("position").Find(&cols).Error; err != nil {
		return nil, err
	}
	ids := make([]uint, 0, len(cols))
	for _, c := range cols {
		if c.ID != skip {
			ids = append(ids, c.ID)
		}
	}
	return ids, nil
}

// getBoard returns the board's columns with their cards. ?week=YYYY-Www shows
// only cards scheduled in that ISO week, ?week=unscheduled only cards with no
// date. Without week, all cards show.
func (s *server) getBoard(c *gin.Context) {
	repo, ok := s.readableRepo(c)
	if !ok {
		return
	}
	b, err := s.boardOf(repo)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not load board"})
		return
	}
	week := c.Query("week")
	q := s.db.Where("board_id = ?", b.ID)
	switch {
	case week == "":
	case week == "unscheduled":
		q = q.Where("scheduled_for IS NULL")
	default:
		start, end, ok := weekRange(week)
		if !ok {
			c.JSON(http.StatusBadRequest, gin.H{"error": "week must be YYYY-Www or unscheduled"})
			return
		}
		q = q.Where("scheduled_for >= ? AND scheduled_for < ?", start, end)
	}
	var cols []BoardColumn
	if err := s.db.Where("board_id = ?", b.ID).Order("position").Find(&cols).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not load board"})
		return
	}
	var cards []BoardCard
	if err := q.Order("position").Find(&cards).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not load board"})
		return
	}
	issueIDs := make([]uint, 0, len(cards))
	for _, cd := range cards {
		issueIDs = append(issueIDs, cd.IssueID)
	}
	var issues []Issue
	if len(issueIDs) > 0 {
		if err := s.db.Where("id IN ?", issueIDs).Find(&issues).Error; err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "could not load board"})
			return
		}
	}
	views, err := s.issueViews(issues)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not load board"})
		return
	}
	viewByIssue := map[uint]issueJSON{}
	for i, is := range issues {
		viewByIssue[is.ID] = views[i]
	}
	type cardJSON struct {
		ID           uint      `json:"id"`
		Position     int       `json:"position"`
		ScheduledFor *string   `json:"scheduled_for"`
		Week         *string   `json:"week"`
		Issue        issueJSON `json:"issue"`
	}
	type columnJSON struct {
		ID       uint       `json:"id"`
		Name     string     `json:"name"`
		Position int        `json:"position"`
		Cards    []cardJSON `json:"cards"`
	}
	out := make([]columnJSON, 0, len(cols))
	index := map[uint]int{}
	for i, col := range cols {
		index[col.ID] = i
		out = append(out, columnJSON{ID: col.ID, Name: col.Name, Position: col.Position, Cards: []cardJSON{}})
	}
	for _, cd := range cards {
		cj := cardJSON{ID: cd.ID, Position: cd.Position, Issue: viewByIssue[cd.IssueID]}
		if cd.ScheduledFor != nil {
			day := cd.ScheduledFor.Format("2006-01-02")
			wk := isoWeekLabel(*cd.ScheduledFor)
			cj.ScheduledFor = &day
			cj.Week = &wk
		}
		if i, ok := index[cd.ColumnID]; ok {
			out[i].Cards = append(out[i].Cards, cj)
		}
	}
	c.JSON(http.StatusOK, gin.H{"week": week, "columns": out})
}

// addColumn adds a column at the end, or at ?position in the order.
func (s *server) addColumn(c *gin.Context) {
	repo, b, u, ok := s.writableBoard(c)
	if !ok {
		return
	}
	var in struct {
		Name     string `json:"name"`
		Position *int   `json:"position"`
		IsDone   bool   `json:"is_done"`
	}
	if err := c.ShouldBindJSON(&in); err != nil || !validText(in.Name, maxColumnNameRunes, false) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid column name"})
		return
	}
	var col BoardColumn
	pos := 0
	err := s.db.Transaction(func(tx *gorm.DB) error {
		ids, err := columnIDsInOrder(tx, b.ID, 0)
		if err != nil {
			return err
		}
		at := len(ids)
		if in.Position != nil {
			if *in.Position < 0 || *in.Position > len(ids) {
				return errBadRequest
			}
			at = *in.Position
		}
		if in.IsDone {
			if err := ensureNoDone(tx, b.ID, 0); err != nil {
				return err
			}
		}
		col = BoardColumn{BoardID: b.ID, Name: in.Name, Position: len(ids), IsDone: in.IsDone}
		pos = at
		if err := tx.Create(&col).Error; err != nil {
			return err
		}
		order := append(append(append([]uint{}, ids[:at]...), col.ID), ids[at:]...)
		return reorderColumns(tx, order)
	})
	if errors.Is(err, errBadRequest) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid position"})
		return
	}
	if errors.Is(err, errDoneTaken) {
		c.JSON(http.StatusConflict, gin.H{"error": "the board already has a done column"})
		return
	}
	if err != nil {
		c.JSON(http.StatusConflict, gin.H{"error": "column name already exists"})
		return
	}
	s.audit(AuditEvent{Event: "board.column.add", Actor: u.Name, Repo: repo.Name, Status: http.StatusCreated, IP: clientAddr(c.Request)})
	c.JSON(http.StatusCreated, gin.H{"id": col.ID, "name": col.Name, "position": pos})
}

var errBadRequest = errors.New("bad request")

// updateColumn renames a column and/or moves it to ?position in the order.
func (s *server) updateColumn(c *gin.Context) {
	repo, b, u, ok := s.writableBoard(c)
	if !ok {
		return
	}
	id, ok := pathID(c, "id")
	if !ok {
		return
	}
	col, ok := s.columnFor(c, b, id)
	if !ok {
		return
	}
	var in struct {
		Name     *string `json:"name"`
		Position *int    `json:"position"`
		IsDone   *bool   `json:"is_done"`
	}
	if err := c.ShouldBindJSON(&in); err != nil || (in.Name != nil && !validText(*in.Name, maxColumnNameRunes, false)) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid column"})
		return
	}
	err := s.db.Transaction(func(tx *gorm.DB) error {
		if in.Name != nil {
			if err := tx.Model(&BoardColumn{}).Where("id = ?", col.ID).Update("name", *in.Name).Error; err != nil {
				return err
			}
		}
		if in.IsDone != nil && *in.IsDone != col.IsDone {
			if *in.IsDone {
				if err := ensureNoDone(tx, b.ID, col.ID); err != nil {
					return err
				}
			}
			if err := tx.Model(&BoardColumn{}).Where("id = ?", col.ID).Update("is_done", *in.IsDone).Error; err != nil {
				return err
			}
			if err := syncColumnDone(tx, col.ID, *in.IsDone); err != nil {
				return err
			}
		}
		if in.Position != nil {
			ids, err := columnIDsInOrder(tx, b.ID, col.ID)
			if err != nil {
				return err
			}
			if *in.Position < 0 || *in.Position > len(ids) {
				return errBadRequest
			}
			order := append(append(append([]uint{}, ids[:*in.Position]...), col.ID), ids[*in.Position:]...)
			return reorderColumns(tx, order)
		}
		return nil
	})
	if errors.Is(err, errBadRequest) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid position"})
		return
	}
	if errors.Is(err, errDoneTaken) {
		c.JSON(http.StatusConflict, gin.H{"error": "the board already has a done column"})
		return
	}
	if err != nil {
		c.JSON(http.StatusConflict, gin.H{"error": "column name already exists"})
		return
	}
	s.audit(AuditEvent{Event: "board.column.update", Actor: u.Name, Repo: repo.Name, Status: http.StatusOK, IP: clientAddr(c.Request)})
	var out BoardColumn
	if err := s.db.First(&out, col.ID).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not load column"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"id": out.ID, "name": out.Name, "position": out.Position})
}

// cardsInColumn lists a column's cards by position, leaving out skip.
func cardsInColumn(tx *gorm.DB, columnID, skip uint) ([]BoardCard, error) {
	var cards []BoardCard
	err := tx.Where("column_id = ? AND id <> ?", columnID, skip).Order("position").Find(&cards).Error
	return cards, err
}

// setCardOrder puts the cards in the column in the given order, positions 0..n-1.
func setCardOrder(tx *gorm.DB, cards []BoardCard, columnID uint) error {
	for i, cd := range cards {
		if err := tx.Model(&BoardCard{}).Where("id = ?", cd.ID).
			Updates(map[string]any{"column_id": columnID, "position": i}).Error; err != nil {
			return err
		}
	}
	return nil
}

// setIssueDone closes or reopens an issue to match a move into or out of Done.
func setIssueDone(tx *gorm.DB, issueID uint, done bool) error {
	now := time.Now()
	if done {
		return tx.Model(&Issue{}).Where("id = ?", issueID).
			Updates(map[string]any{"state": "closed", "closed_at": now, "updated_at": now}).Error
	}
	return tx.Model(&Issue{}).Where("id = ?", issueID).
		Updates(map[string]any{"state": "open", "closed_at": nil, "updated_at": now}).Error
}

// deleteColumn removes a column. A column with cards needs ?move_to=<column id>,
// and the cards move there, at the end. The last column cannot be removed.
func (s *server) deleteColumn(c *gin.Context) {
	repo, b, u, ok := s.writableBoard(c)
	if !ok {
		return
	}
	id, ok := pathID(c, "id")
	if !ok {
		return
	}
	col, ok := s.columnFor(c, b, id)
	if !ok {
		return
	}
	var moveTo uint
	if raw := c.Query("move_to"); raw != "" {
		n, err := strconv.ParseUint(raw, 10, 63)
		if err != nil || n == 0 {
			c.JSON(http.StatusBadRequest, gin.H{"error": "invalid move_to"})
			return
		}
		moveTo = uint(n)
	}
	var count int64
	if err := s.db.Model(&BoardColumn{}).Where("board_id = ?", b.ID).Count(&count).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not delete column"})
		return
	}
	if count <= 1 {
		c.JSON(http.StatusConflict, gin.H{"error": "a board needs at least one column"})
		return
	}
	var target BoardColumn
	var cards []BoardCard
	if err := s.db.Where("column_id = ?", col.ID).Order("position").Find(&cards).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not delete column"})
		return
	}
	if len(cards) > 0 {
		if moveTo == 0 || moveTo == col.ID {
			c.JSON(http.StatusConflict, gin.H{"error": "column has cards; pass move_to with another column id"})
			return
		}
		t, ok := s.columnFor(c, b, moveTo)
		if !ok {
			return
		}
		target = t
	}
	err := s.db.Transaction(func(tx *gorm.DB) error {
		if len(cards) > 0 {
			existing, err := cardsInColumn(tx, target.ID, 0)
			if err != nil {
				return err
			}
			moved := append(existing, cards...)
			if err := setCardOrder(tx, moved, target.ID); err != nil {
				return err
			}
			if col.IsDone != target.IsDone {
				for _, cd := range cards {
					if err := setIssueDone(tx, cd.IssueID, target.IsDone); err != nil {
						return err
					}
				}
			}
		}
		if err := tx.Delete(&BoardColumn{}, col.ID).Error; err != nil {
			return err
		}
		ids, err := columnIDsInOrder(tx, b.ID, 0)
		if err != nil {
			return err
		}
		return reorderColumns(tx, ids)
	})
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not delete column"})
		return
	}
	s.audit(AuditEvent{Event: "board.column.delete", Actor: u.Name, Repo: repo.Name, Status: http.StatusNoContent, IP: clientAddr(c.Request)})
	c.Status(http.StatusNoContent)
}

// updateCard moves a card to another column and/or position, and sets or
// clears its scheduled date. Moving into Done closes the issue; moving out of
// Done reopens it. Setting a date never moves a card.
func (s *server) updateCard(c *gin.Context) {
	repo, b, u, ok := s.writableBoard(c)
	if !ok {
		return
	}
	id, ok := pathID(c, "id")
	if !ok {
		return
	}
	var card BoardCard
	if err := s.db.Where("board_id = ? AND id = ?", b.ID, id).First(&card).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "card not found"})
		return
	}
	var in struct {
		ColumnID     *uint           `json:"column_id"`
		Position     *int            `json:"position"`
		ScheduledFor json.RawMessage `json:"scheduled_for"`
	}
	if err := c.ShouldBindJSON(&in); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request"})
		return
	}
	// scheduled_for: absent leaves it, null clears it, a date sets it.
	setDate := len(in.ScheduledFor) > 0
	var day *time.Time
	if setDate && string(in.ScheduledFor) != "null" {
		var str string
		if err := json.Unmarshal(in.ScheduledFor, &str); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "scheduled_for must be YYYY-MM-DD or null"})
			return
		}
		t, ok := parseDay(str)
		if !ok {
			c.JSON(http.StatusBadRequest, gin.H{"error": "scheduled_for must be YYYY-MM-DD or null"})
			return
		}
		day = &t
	}
	targetID := card.ColumnID
	if in.ColumnID != nil {
		targetID = *in.ColumnID
	}
	src, ok := s.columnFor(c, b, card.ColumnID)
	if !ok {
		return
	}
	tgt := src
	if targetID != src.ID {
		t, ok := s.columnFor(c, b, targetID)
		if !ok {
			return
		}
		tgt = t
	}
	err := s.db.Transaction(func(tx *gorm.DB) error {
		if tgt.ID != src.ID || in.Position != nil {
			if tgt.ID != src.ID {
				rest, err := cardsInColumn(tx, src.ID, card.ID)
				if err != nil {
					return err
				}
				if err := setCardOrder(tx, rest, src.ID); err != nil {
					return err
				}
			}
			others, err := cardsInColumn(tx, tgt.ID, card.ID)
			if err != nil {
				return err
			}
			at := len(others)
			if in.Position != nil {
				if *in.Position < 0 || *in.Position > len(others) {
					return errBadRequest
				}
				at = *in.Position
			} else {
				// No position given: keep the card's place in its column, or go to the end.
				if tgt.ID == src.ID {
					at = card.Position
				}
			}
			list := append(append(append([]BoardCard{}, others[:at]...), card), others[at:]...)
			if err := setCardOrder(tx, list, tgt.ID); err != nil {
				return err
			}
		}
		if tgt.IsDone != src.IsDone {
			if err := setIssueDone(tx, card.IssueID, tgt.IsDone); err != nil {
				return err
			}
		}
		if setDate {
			var val any
			if day != nil {
				val = *day
			}
			return tx.Model(&BoardCard{}).Where("id = ?", card.ID).Update("scheduled_for", val).Error
		}
		return nil
	})
	if errors.Is(err, errBadRequest) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid position"})
		return
	}
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not update card"})
		return
	}
	s.audit(AuditEvent{Event: "board.card.update", Actor: u.Name, Repo: repo.Name, Status: http.StatusOK, IP: clientAddr(c.Request)})
	var out BoardCard
	if err := s.db.First(&out, card.ID).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not load card"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"id": out.ID, "column_id": out.ColumnID, "position": out.Position})
}
