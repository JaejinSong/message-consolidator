package services

import (
	"context"
	"database/sql"
	"errors"
	"message-consolidator/internal/testutil"
	"message-consolidator/store"
	"testing"
)

func TestTaskCompletionOwnershipAndSubtaskPolicy(t *testing.T) {
	cleanup, err := testutil.SetupTestDB(store.InitDB, store.ResetForTest)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	db := store.GetDB()
	res, err := db.Exec(`INSERT INTO messages (user_email, task, source, subtasks, done) VALUES (?, ?, ?, ?, 0)`, "owner@example.com", "task", "gmail", `[{"task":"one","done":false},{"task":"two","done":false}]`)
	if err != nil {
		t.Fatal(err)
	}
	n, err := res.LastInsertId()
	if err != nil {
		t.Fatal(err)
	}
	id := store.MessageID(n)
	s := &TasksService{}
	ctx := context.Background()
	for _, email := range []string{"other@example.com", ""} {
		if err := s.HandleTaskCompletion(ctx, email, id, true); !errors.Is(err, sql.ErrNoRows) {
			t.Fatalf("email %q: %v", email, err)
		}
	}
	if err := s.HandleTaskCompletion(ctx, "owner@example.com", id+1000, true); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("missing: %v", err)
	}
	if err := s.ToggleSubtask(ctx, "owner@example.com", id, 0, true); err != nil {
		t.Fatal(err)
	}
	var done int
	if err := db.QueryRow(`SELECT done FROM messages WHERE id=?`, id).Scan(&done); err != nil || done != 0 {
		t.Fatalf("partial done=%d err=%v", done, err)
	}
	if err := s.ToggleSubtask(ctx, "owner@example.com", id, 1, true); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT done FROM messages WHERE id=?`, id).Scan(&done); err != nil || done != 1 {
		t.Fatalf("complete done=%d err=%v", done, err)
	}
	if err := s.ToggleSubtask(ctx, "owner@example.com", id, 0, false); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT done FROM messages WHERE id=?`, id).Scan(&done); err != nil || done != 1 {
		t.Fatalf("uncheck done=%d err=%v", done, err)
	}
}

func TestToggleSubtaskKeepsSaveOnParentFailure(t *testing.T) {
	cleanup, err := testutil.SetupTestDB(store.InitDB, store.ResetForTest)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	db := store.GetDB()
	res, err := db.Exec(`INSERT INTO messages (user_email, task, source, subtasks, done) VALUES ('owner@example.com', 'task', 'gmail', '[{"task":"one","done":false}]', 0)`)
	if err != nil {
		t.Fatal(err)
	}
	id, _ := res.LastInsertId()
	_, err = db.Exec(`CREATE TRIGGER fail_parent BEFORE UPDATE OF done ON messages BEGIN SELECT RAISE(FAIL, 'parent failure'); END`)
	if err != nil {
		t.Fatal(err)
	}
	if err := (&TasksService{}).ToggleSubtask(context.Background(), "owner@example.com", store.MessageID(id), 0, true); err != nil {
		t.Fatal(err)
	}
	var done, subtaskDone int
	if err := db.QueryRow(`SELECT done, json_extract(subtasks, '$[0].done') FROM messages WHERE id=?`, id).Scan(&done, &subtaskDone); err != nil || done != 0 || subtaskDone != 1 {
		t.Fatalf("done=%d subtask=%d err=%v", done, subtaskDone, err)
	}
}
