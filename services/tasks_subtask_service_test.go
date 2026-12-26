package services

import (
	"context"
	"message-consolidator/internal/testutil"
	"message-consolidator/store"
	"testing"
)

func TestToggleSubtaskOrderedConcurrentCallsPreserveClosedParent(t *testing.T) {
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
	s := &TasksService{}
	ctx := context.Background()
	completed := make(chan struct{})
	errs := make(chan error, 2)
	go func() {
		errs <- s.ToggleSubtask(ctx, "owner@example.com", store.MessageID(id), 0, true)
		close(completed)
	}()
	go func() { <-completed; errs <- s.ToggleSubtask(ctx, "owner@example.com", store.MessageID(id), 0, false) }()
	for i := 0; i < 2; i++ {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	var done, subtaskDone int
	if err := db.QueryRow(`SELECT done, json_extract(subtasks, '$[0].done') FROM messages WHERE id=?`, id).Scan(&done, &subtaskDone); err != nil || done != 1 || subtaskDone != 0 {
		t.Fatalf("done=%d subtask=%d err=%v", done, subtaskDone, err)
	}
}
