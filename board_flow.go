package main

import (
	"errors"

	"gorm.io/gorm"
)

// errDoneTaken means the board already has a done column.
var errDoneTaken = errors.New("board already has a done column")

// futureColumn is where a new issue's card goes: the column named Future, or,
// if the board has none, the first column that is not done.
const futureColumn = "Future"

// ensureNoDone fails if another column on the board (other than skip) is done.
func ensureNoDone(tx *gorm.DB, boardID, skip uint) error {
	var n int64
	err := tx.Model(&BoardColumn{}).Where("board_id = ? AND is_done AND id <> ?", boardID, skip).Count(&n).Error
	if err != nil {
		return err
	}
	if n > 0 {
		return errDoneTaken
	}
	return nil
}

// syncColumnDone closes the issues of a column's cards when it becomes done,
// and reopens them when it stops being done.
func syncColumnDone(tx *gorm.DB, columnID uint, done bool) error {
	var cards []BoardCard
	if err := tx.Where("column_id = ?", columnID).Find(&cards).Error; err != nil {
		return err
	}
	for _, cd := range cards {
		if err := setIssueDone(tx, cd.IssueID, done); err != nil {
			return err
		}
	}
	return nil
}

// appendCard moves a card to the end of a column.
func appendCard(tx *gorm.DB, cardID, columnID uint) error {
	var pos int
	err := tx.Raw("SELECT COALESCE(MAX(position), -1) + 1 FROM board_cards WHERE column_id = ? AND id <> ?", columnID, cardID).Scan(&pos).Error
	if err != nil {
		return err
	}
	return tx.Model(&BoardCard{}).Where("id = ?", cardID).
		Updates(map[string]any{"column_id": columnID, "position": pos}).Error
}

// doneColumnOf returns the board's done column, if it has one.
func doneColumnOf(tx *gorm.DB, boardID uint) (BoardColumn, error) {
	var col BoardColumn
	err := tx.Where("board_id = ? AND is_done", boardID).First(&col).Error
	return col, err
}

// futureColumnOf returns the column a new card goes to.
func futureColumnOf(tx *gorm.DB, boardID uint) (BoardColumn, error) {
	var col BoardColumn
	err := tx.Where("board_id = ? AND name = ?", boardID, futureColumn).First(&col).Error
	if err == nil {
		return col, nil
	}
	if !errors.Is(err, gorm.ErrRecordNotFound) {
		return BoardColumn{}, err
	}
	err = tx.Where("board_id = ? AND NOT is_done", boardID).Order("position").First(&col).Error
	return col, err
}

// placeNewCard puts a new issue's card in the Future column, at its end.
func placeNewCard(tx *gorm.DB, repoID, issueID uint) error {
	var board Board
	if err := tx.Where("repo_id = ?", repoID).First(&board).Error; err != nil {
		return err
	}
	col, err := futureColumnOf(tx, board.ID)
	if err != nil {
		return err
	}
	card := BoardCard{BoardID: board.ID, ColumnID: col.ID, IssueID: issueID}
	if err := tx.Create(&card).Error; err != nil {
		return err
	}
	return appendCard(tx, card.ID, col.ID)
}

// syncIssueCard moves an issue's card to match a new issue state. Closing moves
// the card to the done column. Reopening moves a card out of done to Future.
// An issue with no card is left alone.
func syncIssueCard(tx *gorm.DB, issueID uint, state string) error {
	var card BoardCard
	err := tx.Where("issue_id = ?", issueID).First(&card).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	var cur BoardColumn
	if err := tx.First(&cur, card.ColumnID).Error; err != nil {
		return err
	}
	if state == "closed" {
		if cur.IsDone {
			return nil
		}
		done, err := doneColumnOf(tx, card.BoardID)
		if err != nil {
			// A board without a done column cannot close through its cards.
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return nil
			}
			return err
		}
		return appendCard(tx, card.ID, done.ID)
	}
	if !cur.IsDone {
		return nil
	}
	future, err := futureColumnOf(tx, card.BoardID)
	if err != nil {
		return err
	}
	return appendCard(tx, card.ID, future.ID)
}
