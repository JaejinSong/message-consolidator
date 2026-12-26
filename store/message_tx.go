package store

import (
	"context"
	"database/sql"
)

// Why: a *sql.Tx stays the caller's to commit and then invalidate; nil or *sql.DB owns a retried tx here, so fn must be idempotent.
func RunMessageTx(ctx context.Context, q Querier, email string, fn func(Querier) error) error {
	if isCallerTx(q) {
		return fn(q)
	}
	if err := RunInTx(ctx, func(tx *sql.Tx) error { return fn(tx) }); err != nil {
		return err
	}
	InvalidateCache(email)
	return nil
}

func isCallerTx(q Querier) bool {
	_, ok := q.(*sql.Tx)
	return ok
}

// Why: single-statement writes are already committed when they return, unless the caller's tx is still open.
func invalidateAfterWrite(q Querier, email string) {
	if !isCallerTx(q) {
		InvalidateCache(email)
	}
}
