package handlers

import (
	"bytes"
	"encoding/json"
	"fmt"
	"message-consolidator/internal/testutil"
	"message-consolidator/services"
	"message-consolidator/store"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestCompletionResponseUsesServerTaskWithoutOriginal(t *testing.T) {
	cleanup, err := testutil.SetupTestDB(store.InitDB, store.ResetForTest)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	db := store.GetDB()
	res, err := db.Exec(`INSERT INTO messages (user_email, task, source, original_text, metadata, done) VALUES (?, ?, ?, ?, ?, 0)`, "owner@example.com", "task", "gmail", "private original", `{"keep":"value"}`)
	if err != nil {
		t.Fatal(err)
	}
	id, _ := res.LastInsertId()
	req := httptest.NewRequest(http.MethodPost, "/", bytes.NewBufferString(fmt.Sprintf(`{"id":%d,"done":true}`, id)))
	req = req.WithContext(WithMockUser(req.Context(), "owner@example.com"))
	rr := httptest.NewRecorder()
	(&API{Tasks: &services.TasksService{}}).HandleMarkDone(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rr.Code, rr.Body.String())
	}
	var response struct {
		User *store.User               `json:"user"`
		Task store.ConsolidatedMessage `json:"task"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if response.User == nil || !response.Task.Done || response.Task.CompletedAt == nil || string(response.Task.Metadata) != `{"keep":"value"}` {
		t.Fatalf("unexpected response: %+v", response)
	}
	var storedTime string
	if err := db.QueryRow(`SELECT completed_at FROM messages WHERE id=?`, id).Scan(&storedTime); err != nil {
		t.Fatal(err)
	}
	stored, err := store.GetMessageByID(req.Context(), db, "owner@example.com", store.MessageID(id))
	if err != nil || stored.CompletedAt == nil || !stored.CompletedAt.Equal(*response.Task.CompletedAt) {
		t.Fatalf("timestamp mismatch: stored=%s task=%+v err=%v", storedTime, response.Task.CompletedAt, err)
	}
	if response.Task.OriginalText != "" || !response.Task.HasOriginal {
		t.Fatalf("original leaked or missing flag: %+v", response.Task)
	}
}

func TestCompletionRejectsOtherOwnerAndMissingTaskWithoutSideEffects(t *testing.T) {
	cleanup, err := testutil.SetupTestDB(store.InitDB, store.ResetForTest)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	db := store.GetDB()
	res, err := db.Exec(`INSERT INTO messages (user_email, task, source, original_text, metadata, done) VALUES ('owner@example.com', 'task', 'gmail', 'private', '{"ai_original":{"task":"task"}}', 0)`)
	if err != nil {
		t.Fatal(err)
	}
	id, _ := res.LastInsertId()
	api := &API{Tasks: &services.TasksService{}}
	for _, tc := range []struct {
		email string
		id    int64
	}{{"other@example.com", id}, {"owner@example.com", id + 1000}} {
		req := httptest.NewRequest(http.MethodPost, "/", bytes.NewBufferString(fmt.Sprintf(`{"id":%d,"done":true}`, tc.id)))
		req = req.WithContext(WithMockUser(req.Context(), tc.email))
		rr := httptest.NewRecorder()
		api.HandleMarkDone(rr, req)
		if rr.Code == http.StatusOK {
			t.Fatalf("unexpected success for %+v: %s", tc, rr.Body.String())
		}
	}
	var done int
	if err := db.QueryRow(`SELECT done FROM messages WHERE id=?`, id).Scan(&done); err != nil || done != 0 {
		t.Fatalf("done=%d err=%v", done, err)
	}
	var count int
	if err := db.QueryRow(`SELECT count(*) FROM learned_examples`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("learned=%d err=%v", count, err)
	}
}
