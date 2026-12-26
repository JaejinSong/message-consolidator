package store

import (
	"context"
	"database/sql"
	"errors"
	"testing"
)

func TestGetMessageByIDEnforcesOwner(t *testing.T) {
	db := setupSubtaskDB(t)
	id := MessageID(seedSubtaskRow(t, db, "owner@example.com", twoOpenSubtasks))
	for _, email := range []string{"", "other@example.com"} {
		msg, err := GetMessageByID(context.Background(), db, email, id)
		if !errors.Is(err, sql.ErrNoRows) || msg.ID != 0 {
			t.Errorf("email %q: got %+v, %v", email, msg, err)
		}
	}
	msg, err := GetMessageByID(context.Background(), db, "owner@example.com", id)
	if err != nil || msg.ID != id {
		t.Fatalf("owner: %+v, %v", msg, err)
	}
}

func TestUpdateSubtaskDoesNotCompleteParent(t *testing.T) {
	db := setupSubtaskDB(t)
	id := seedSubtaskRow(t, db, "owner@example.com", twoOpenSubtasks)
	for i := 0; i < 2; i++ {
		if err := UpdateSubtaskStatus(context.Background(), db, "owner@example.com", MessageID(id), i, true); err != nil {
			t.Fatal(err)
		}
	}
	if state := readSubtaskRow(t, db, id); state.done != 0 {
		t.Fatalf("store completed parent: %+v", state)
	}
}

func TestGetMessageByIDRejectsMismatchedCachedOwner(t *testing.T) {
	db := setupSubtaskDB(t)
	id := MessageID(seedSubtaskRow(t, db, "owner@example.com", twoOpenSubtasks))
	cacheMu.Lock()
	messageCache["other@example.com"] = []ConsolidatedMessage{{ID: id, UserEmail: "owner@example.com"}}
	cacheMu.Unlock()
	msg, err := GetMessageByID(context.Background(), db, "other@example.com", id)
	if !errors.Is(err, sql.ErrNoRows) || msg.ID != 0 {
		t.Fatalf("got %+v, %v", msg, err)
	}
}

func TestSubtaskUpdateInvalidatesArchive(t *testing.T) {
	db := setupSubtaskDB(t)
	id := MessageID(seedSubtaskRow(t, db, "owner@example.com", twoOpenSubtasks))
	if _, err := db.Exec(`UPDATE messages SET done=1 WHERE id=?`, id); err != nil {
		t.Fatal(err)
	}
	original, err := GetMessageByID(context.Background(), db, "owner@example.com", id)
	if err != nil {
		t.Fatal(err)
	}
	cacheMu.Lock()
	archiveCache["owner@example.com"] = []ConsolidatedMessage{original}
	cacheMu.Unlock()
	if err := UpdateSubtaskStatus(context.Background(), db, "owner@example.com", id, 0, true); err != nil {
		t.Fatal(err)
	}
	updated, err := GetMessageByID(context.Background(), db, "owner@example.com", id)
	if err != nil {
		t.Fatal(err)
	}
	if !updated.Done || len(updated.Subtasks) != 2 || !updated.Subtasks[0].Done {
		t.Fatalf("stale archived task: %+v", updated)
	}
}
