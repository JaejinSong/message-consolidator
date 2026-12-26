package services

import (
	"context"
	"database/sql"
	"errors"
	"message-consolidator/config"
	"message-consolidator/store"
	"path/filepath"
	"testing"
)

func TestRunMessageTx_CommitFailurePreservesDataAndCache(t *testing.T) {
	ctx := context.Background()
	store.ResetForTest()
	store.TestDSN = "file:" + filepath.Join(t.TempDir(), "commit-failure.db") + "?_pragma=busy_timeout(10000)"
	if err := store.InitDB(ctx, &config.Config{}); err != nil {
		t.Fatalf("init: %v", err)
	}
	t.Cleanup(store.ResetForTest)
	store.GetDB().SetMaxOpenConns(4)

	email := "commit-failure@example.com"
	_, id, err := store.SaveMessage(ctx, store.GetDB(), store.ConsolidatedMessage{
		UserEmail: email, Source: "test", SourceTS: "commit-failure", Task: "cached task",
	})
	if err != nil {
		t.Fatalf("seed: %v", err)
	}
	err = store.RunMessageTx(ctx, store.GetDB(), email, func(q store.Querier) error {
		if err := store.MarkMessageDone(ctx, q, email, id, true); err != nil {
			return err
		}
		if err := store.RefreshCache(ctx, email); err != nil {
			return err
		}
		if err := store.RefreshArchiveCache(ctx, email); err != nil {
			return err
		}
		if err := q.(*sql.Tx).Rollback(); err != nil {
			return err
		}
		// Why: Direct SQL makes a cache reload observable without invalidating it.
		_, err := store.GetDB().ExecContext(ctx, "UPDATE messages SET task = ? WHERE id = ?", "database task", id)
		return err
	})
	if !errors.Is(err, sql.ErrTxDone) {
		t.Fatalf("commit error = %v, want sql.ErrTxDone", err)
	}
	var done bool
	var task string
	if err := store.GetDB().QueryRowContext(ctx, "SELECT done, task FROM messages WHERE id = ?", id).Scan(&done, &task); err != nil {
		t.Fatalf("read database: %v", err)
	}
	if done || task != "database task" {
		t.Fatalf("database after failed commit: done=%v task=%q", done, task)
	}
	active, err := store.GetMessages(ctx, email)
	if err != nil || len(active) != 1 || active[0].Done || active[0].Task != "cached task" {
		t.Fatalf("cache after failed commit: active=%+v err=%v", active, err)
	}
	archive, _, err := store.GetArchivedMessagesFiltered(ctx, store.ArchiveFilter{Email: email, Limit: 50})
	if err != nil || len(archive) != 0 {
		t.Fatalf("archive after failed commit: archive=%+v err=%v", archive, err)
	}
}
