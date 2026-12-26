package store

import (
	"context"
	"fmt"
	"message-consolidator/db"
)

// ListCorrectionObservations returns userEmail's learned correction observations in one status.
func ListCorrectionObservations(ctx context.Context, userEmail, status string) ([]db.CorrectionObservation, error) {
	rows, err := db.New(GetDB()).ListCorrectionObservationsByStatus(ctx, db.ListCorrectionObservationsByStatusParams{
		UserEmail: userEmail, Status: status,
	})
	if err != nil {
		return nil, fmt.Errorf("list correction observations: %w", err)
	}
	// Why: a nil slice encodes as JSON null, which the client cannot iterate.
	if rows == nil {
		return []db.CorrectionObservation{}, nil
	}
	return rows, nil
}

// ListLearnedExamples returns the newest learned few-shot examples for userEmail.
func ListLearnedExamples(ctx context.Context, userEmail string, limit int64) ([]db.LearnedExample, error) {
	rows, err := db.New(GetDB()).ListLearnedExamples(ctx, db.ListLearnedExamplesParams{
		UserEmail: userEmail, Limit: limit,
	})
	if err != nil {
		return nil, fmt.Errorf("list learned examples: %w", err)
	}
	// Why: a nil slice encodes as JSON null, which the client cannot iterate.
	if rows == nil {
		return []db.LearnedExample{}, nil
	}
	return rows, nil
}

// DeleteLearnedExample removes one example owned by userEmail.
func DeleteLearnedExample(ctx context.Context, userEmail string, id int64) error {
	if err := db.New(GetDB()).DeleteLearnedExample(ctx, db.DeleteLearnedExampleParams{
		ID: id, UserEmail: userEmail,
	}); err != nil {
		return fmt.Errorf("delete learned example: %w", err)
	}
	return nil
}
