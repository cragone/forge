package main

import (
	"time"

	"gorm.io/gorm"
)

// Board is a repo's kanban board. Each repo has exactly one, created with it.
type Board struct {
	ID        uint `gorm:"primaryKey"`
	RepoID    uint `gorm:"uniqueIndex;not null"`
	CreatedAt time.Time
}

// BoardColumn is one ordered column of a board.
type BoardColumn struct {
	ID       uint   `gorm:"primaryKey"`
	BoardID  uint   `gorm:"not null"`
	Name     string `gorm:"not null"`
	Position int    `gorm:"not null"`
	// IsDone marks the column whose cards are closed issues.
	IsDone bool `gorm:"column:is_done;not null"`
}

// BoardCard places one issue on a column. ScheduledFor is an optional day; its
// ISO week is derived from it when filtering.
type BoardCard struct {
	ID           uint       `gorm:"primaryKey"`
	BoardID      uint       `gorm:"not null"`
	ColumnID     uint       `gorm:"not null"`
	IssueID      uint       `gorm:"not null;uniqueIndex"`
	Position     int        `gorm:"not null"`
	ScheduledFor *time.Time `gorm:"type:date"`
}

// defaultColumns is the column set of every new board, in order.
var defaultColumns = []string{"To be scheduled", "Future", "Now", "In progress", "Done"}

// createBoard makes the board for a repo with the default columns. It runs
// inside the caller's transaction, so a repo never exists without its board.
func createBoard(tx *gorm.DB, repoID uint) (Board, error) {
	b := Board{RepoID: repoID, CreatedAt: time.Now()}
	if err := tx.Create(&b).Error; err != nil {
		return Board{}, err
	}
	for i, name := range defaultColumns {
		col := BoardColumn{BoardID: b.ID, Name: name, Position: i, IsDone: name == doneColumn}
		if err := tx.Create(&col).Error; err != nil {
			return Board{}, err
		}
	}
	return b, nil
}
