package store

import (
	"context"
	"database/sql"
	"fmt"
	"message-consolidator/db"
)

// Commitment is an open PROMISE/WAITING row visible to one user.
type Commitment struct {
	ID               MessageID
	Task             string
	Requester        string
	Assignee         string
	Category         string
	Deadline         string
	DeadlineDate     sql.NullTime
	DeadlineInferred bool
	Room             string
	Source           string
	Link             string
	CreatedAt        sql.NullTime
}

// SelectCommitments returns every open PROMISE/WAITING row for userEmail.
func SelectCommitments(ctx context.Context, userEmail string) ([]Commitment, error) {
	rows, err := db.New(GetDB()).SelectCommitments(ctx, db.SelectCommitmentsParams{
		UserEmail:          userEmail,
		AssigneeCanonical:  userEmail,
		RequesterCanonical: userEmail,
	})
	if err != nil {
		return nil, fmt.Errorf("select commitments: %w", err)
	}

	out := make([]Commitment, 0, len(rows))
	for _, r := range rows {
		out = append(out, Commitment{
			ID:               MessageID(r.ID),
			Task:             r.Task,
			Requester:        r.Requester,
			Assignee:         r.Assignee,
			Category:         r.Category,
			Deadline:         r.Deadline,
			DeadlineDate:     NullTimeFromInterface(r.DeadlineDate),
			DeadlineInferred: r.DeadlineInferred > 0,
			Room:             r.Room,
			Source:           r.Source,
			Link:             r.Link,
			CreatedAt:        r.CreatedAt,
		})
	}
	return out, nil
}
