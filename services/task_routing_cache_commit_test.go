package services

import (
	"context"
	"errors"
	"message-consolidator/config"
	"message-consolidator/store"
	"path/filepath"
	"testing"
)

func TestRunMessageTx_CommitInvalidatesPreCommitRefresh(t *testing.T) {
	ctx := context.Background()
	store.ResetForTest()
	store.TestDSN = "file:" + filepath.Join(t.TempDir(), "cache.db") + "?_pragma=busy_timeout(10000)"
	if err := store.InitDB(ctx, &config.Config{}); err != nil {
		t.Fatalf("init: %v", err)
	}
	t.Cleanup(store.ResetForTest)
	store.GetDB().SetMaxOpenConns(4)
	email := "commit-cache@example.com"
	_, id, err := store.SaveMessage(ctx, store.GetDB(), store.ConsolidatedMessage{UserEmail: email, Source: "test", SourceTS: "cache-commit", Task: "task"})
	if err != nil {
		t.Fatalf("seed: %v", err)
	}
	other := "other-cache@example.com"
	_, otherID, err := store.SaveMessage(ctx, store.GetDB(), store.ConsolidatedMessage{UserEmail: other, Source: "test", SourceTS: "other", Task: "other"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.GetMessages(ctx, other); err != nil {
		t.Fatal(err)
	}
	// Why: Direct SQL preserves the other user's cached value so global invalidation is detectable.
	if _, err := store.GetDB().ExecContext(ctx, "UPDATE messages SET task = ? WHERE id = ?", "changed", otherID); err != nil {
		t.Fatal(err)
	}
	err = store.RunMessageTx(ctx, store.GetDB(), email, func(q store.Querier) error {
		if err := store.MarkMessageDone(ctx, q, email, id, true); err != nil {
			return err
		}
		if err := store.RefreshCache(ctx, email); err != nil {
			return err
		}
		return store.RefreshArchiveCache(ctx, email)
	})
	if err != nil {
		t.Fatalf("transaction: %v", err)
	}
	active, err := store.GetMessages(ctx, email)
	if err != nil {
		t.Fatalf("active: %v", err)
	}
	archive, _, err := store.GetArchivedMessagesFiltered(ctx, store.ArchiveFilter{Email: email, Limit: 50})
	if err != nil {
		t.Fatalf("archive: %v", err)
	}
	otherActive, err := store.GetMessages(ctx, other)
	if err != nil || len(otherActive) != 1 || otherActive[0].Task != "other" {
		t.Fatalf("other cache: %+v err=%v", otherActive, err)
	}
	if len(active) != 0 || len(archive) != 1 || !archive[0].Done {
		t.Fatalf("after commit: active=%+v archive=%+v", active, archive)
	}
}

func TestRunMessageTx_RollbackPreservesData(t *testing.T) {
	ctx := context.Background()
	store.ResetForTest()
	store.TestDSN = "file:" + filepath.Join(t.TempDir(), "rollback.db") + "?_pragma=busy_timeout(10000)"
	if err := store.InitDB(ctx, &config.Config{}); err != nil {
		t.Fatalf("init: %v", err)
	}
	t.Cleanup(store.ResetForTest)
	store.GetDB().SetMaxOpenConns(4)
	email := "rollback-cache@example.com"
	_, id, err := store.SaveMessage(ctx, store.GetDB(), store.ConsolidatedMessage{UserEmail: email, Source: "test", SourceTS: "rollback", Task: "task"})
	if err != nil {
		t.Fatalf("seed: %v", err)
	}
	sentinel := errors.New("rollback")
	err = store.RunMessageTx(ctx, store.GetDB(), email, func(q store.Querier) error {
		if err := store.MarkMessageDone(ctx, q, email, id, true); err != nil {
			return err
		}
		return sentinel
	})
	if !errors.Is(err, sentinel) {
		t.Fatalf("got %v, want rollback error", err)
	}
	active, err := store.GetMessages(ctx, email)
	if err != nil || len(active) != 1 || active[0].Done {
		t.Fatalf("after rollback: active=%+v err=%v", active, err)
	}
	tx, err := store.GetDB().BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.RunMessageTx(ctx, tx, email, func(q store.Querier) error { return store.MarkMessageDone(ctx, q, email, id, true) }); err != nil {
		t.Fatal(err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	active, err = store.GetMessages(ctx, email)
	if err != nil || len(active) != 1 || active[0].Done {
		t.Fatalf("after external rollback: active=%+v err=%v", active, err)
	}
}
