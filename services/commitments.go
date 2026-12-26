package services

import (
	"context"
	"fmt"
	"time"

	"message-consolidator/logger"
	"message-consolidator/store"
)

// Commitment views accepted by ListCommitments; any other value returns both categories.
const (
	CommitmentViewMine    = "mine"
	CommitmentViewWaiting = "waiting"
)

const commitmentStalledDays = 3

// CommitmentBoard groups a user's open commitments by deadline state, plus stalled tasks.
type CommitmentBoard struct {
	Overdue []store.Commitment
	Undated []store.Commitment
	Active  []store.Commitment
	Stalled store.StalledBuckets
}

// ListCommitments builds the board for userEmail as of the UTC day today.
func ListCommitments(ctx context.Context, userEmail, view string, today time.Time) (CommitmentBoard, error) {
	rows, err := store.SelectCommitments(ctx, userEmail)
	if err != nil {
		return CommitmentBoard{}, fmt.Errorf("list commitments: %w", err)
	}

	var board CommitmentBoard
	for _, row := range rows {
		if !matchesCommitmentView(view, row.Category) {
			continue
		}
		switch {
		case !row.DeadlineDate.Valid:
			board.Undated = append(board.Undated, row)
		case row.DeadlineDate.Time.Before(today):
			board.Overdue = append(board.Overdue, row)
		default:
			board.Active = append(board.Active, row)
		}
	}

	// Why: stalled rows are supplementary -- a failure must not hide the commitments themselves.
	stalled, err := store.SelectStalled(ctx, userEmail, commitmentStalledDays)
	if err != nil {
		logger.Warnf("[COMMITMENTS] select stalled for %s: %v", userEmail, err)
		return board, nil
	}
	board.Stalled = stalled
	return board, nil
}

func matchesCommitmentView(view, category string) bool {
	switch view {
	case CommitmentViewMine:
		return category == "PROMISE"
	case CommitmentViewWaiting:
		return category == "WAITING"
	}
	return true
}
