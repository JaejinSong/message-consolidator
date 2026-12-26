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

func TestToggleSubtaskReturnsPersistedTask(t *testing.T) {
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
	api := &API{Tasks: &services.TasksService{}}
	req := httptest.NewRequest(http.MethodPost, "/", bytes.NewBufferString(fmt.Sprintf(`{"id":%d,"subtask_index":0,"done":true}`, id)))
	req = req.WithContext(WithMockUser(req.Context(), "owner@example.com"))
	rr := httptest.NewRecorder()
	api.HandleToggleSubtask(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rr.Code, rr.Body.String())
	}
	var response struct {
		Task store.ConsolidatedMessage `json:"task"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if response.Task.Done || len(response.Task.Subtasks) != 1 || !response.Task.Subtasks[0].Done {
		t.Fatalf("unexpected task: %+v", response.Task)
	}
}

func TestToggleSubtaskRequiresService(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/", bytes.NewBufferString(`{"id":1,"subtask_index":0,"done":true}`))
	req = req.WithContext(WithMockUser(req.Context(), "owner@example.com"))
	rr := httptest.NewRecorder()
	(&API{}).HandleToggleSubtask(rr, req)
	if rr.Code != http.StatusServiceUnavailable {
		t.Fatalf("status %d", rr.Code)
	}
}
