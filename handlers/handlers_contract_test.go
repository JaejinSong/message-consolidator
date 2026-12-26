package handlers

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"message-consolidator/internal/testutil"
	"message-consolidator/services"
	"message-consolidator/store"
)

// These tests pin the HTTP contracts of handlers whose use cases live below the handler layer.

func setupContractUser(t *testing.T) string {
	t.Helper()
	cleanup, err := testutil.SetupTestDB(store.InitDB, store.ResetForTest)
	if err != nil {
		t.Fatalf("setup db: %v", err)
	}
	t.Cleanup(cleanup)
	email := testutil.RandomEmail("contract")
	if _, err := store.GetOrCreateUser(t.Context(), email, "Owner", ""); err != nil {
		t.Fatalf("create user: %v", err)
	}
	return email
}

func seedContractTask(t *testing.T, email string, msg store.ConsolidatedMessage) store.MessageID {
	t.Helper()
	msg.UserEmail = email
	msg.Source = "slack"
	msg.SourceTS = testutil.RandomTS("contract")
	_, id, err := store.SaveMessage(t.Context(), store.GetDB(), msg)
	if err != nil {
		t.Fatalf("seed task: %v", err)
	}
	return id
}

func callContract(t *testing.T, h http.HandlerFunc, email, method, url, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, url, strings.NewReader(body))
	req = req.WithContext(WithMockUser(req.Context(), email))
	rr := httptest.NewRecorder()
	h(rr, req)
	return rr
}

func decodeObject(t *testing.T, raw []byte) map[string]json.RawMessage {
	t.Helper()
	out := map[string]json.RawMessage{}
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("decode %s: %v", raw, err)
	}
	return out
}

func assertKeys(t *testing.T, obj map[string]json.RawMessage, want ...string) {
	t.Helper()
	got := make([]string, 0, len(obj))
	for k := range obj {
		got = append(got, k)
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("keys = %v; want %v", got, want)
	}
}

func assertError(t *testing.T, rr *httptest.ResponseRecorder, status int, message string) {
	t.Helper()
	var payload struct {
		Error string `json:"error"`
	}
	_ = json.Unmarshal(rr.Body.Bytes(), &payload)
	if rr.Code != status || payload.Error != message {
		t.Errorf("got %d %q; want %d %q", rr.Code, rr.Body.String(), status, message)
	}
}

// waitForExample blocks until the fire-and-forget learning goroutine stores an example.
func waitForExample(t *testing.T, email, origin string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		var n int
		if err := store.GetDB().QueryRow(`SELECT COUNT(*) FROM learned_examples WHERE user_email = ? AND origin = ?`, email, origin).Scan(&n); err != nil {
			t.Fatalf("count examples: %v", err)
		}
		if n > 0 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Errorf("no %q learned example recorded", origin)
}

func TestContract_Commitments(t *testing.T) {
	email := setupContractUser(t)
	yesterday := time.Now().UTC().AddDate(0, 0, -1).Format("2006-01-02")
	seedCommitmentWithDeadline(t, email, "late", "PROMISE", email, "bob", yesterday, true)
	seedCommitmentWithDeadline(t, email, "soon", "PROMISE", email, "bob", "", false)
	seedCommitment(t, email, "someday", "PROMISE", email, "bob")
	seedCommitment(t, email, "theirs", "WAITING", "carol", email)
	if _, err := store.GetDB().Exec(
		`INSERT INTO messages (user_email, task, category, source, room, source_ts, done, is_deleted, metadata, assignee, requester, created_at, updated_at)
		 VALUES (?, 'stuck', 'TASK', 'slack', 'general', 'stuck-ts', 0, 0, '{}', 'dave', ?, datetime('now','-10 days'), datetime('now','-10 days'))`,
		email, email); err != nil {
		t.Fatalf("seed stalled: %v", err)
	}

	rr := callContract(t, (&API{}).HandleGetCommitments, email, http.MethodGet, "/api/commitments", "")
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rr.Code, rr.Body.String())
	}
	assertKeys(t, decodeObject(t, rr.Body.Bytes()), "overdue", "undated", "active", "stalled")

	var resp CommitmentsResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(resp.Overdue) != 1 || resp.Overdue[0].Task != "late" ||
		len(resp.Active) != 1 || resp.Active[0].Task != "soon" ||
		len(resp.Undated) != 1 || resp.Undated[0].Task != "someday" {
		t.Errorf("unexpected buckets: %s", rr.Body.String())
	}
	if len(resp.Stalled.Mine) != 1 || resp.Stalled.Mine[0].Task != "stuck" || resp.Stalled.Mine[0].DaysStalled < 9 {
		t.Errorf("unexpected stalled: %s", rr.Body.String())
	}
	if len(resp.Overdue) == 1 && resp.Overdue[0].DeadlineDate != yesterday {
		t.Errorf("deadline_date = %q", resp.Overdue[0].DeadlineDate)
	}

	rr = callContract(t, (&API{}).HandleGetCommitments, email, http.MethodGet, "/api/commitments?view=waiting", "")
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode waiting: %v", err)
	}
	if len(resp.Undated) != 1 || resp.Undated[0].Task != "theirs" || len(resp.Active)+len(resp.Overdue) != 0 {
		t.Errorf("unexpected waiting view: %s", rr.Body.String())
	}
}

func TestContract_CommitmentsEmptyArrays(t *testing.T) {
	email := setupContractUser(t)
	rr := callContract(t, (&API{}).HandleGetCommitments, email, http.MethodGet, "/api/commitments", "")
	want := `{"overdue":[],"undated":[],"active":[],"stalled":{"mine":[],"observed":[]}}`
	if rr.Code != http.StatusOK || rr.Body.String() != want {
		t.Errorf("got %d %s; want 200 %s", rr.Code, rr.Body.String(), want)
	}
}

func TestContract_ObservationsAndExamples(t *testing.T) {
	email := setupContractUser(t)
	api := &API{}
	for _, h := range []http.HandlerFunc{api.HandleListObservations, api.HandleListLearnedExamples} {
		rr := callContract(t, h, email, http.MethodGet, "/api/learning", "")
		if rr.Code != http.StatusOK || rr.Body.String() != "null" {
			t.Errorf("empty list: got %d %s; want 200 null", rr.Code, rr.Body.String())
		}
	}

	if _, err := store.GetDB().Exec(`INSERT INTO correction_observations (user_email, kind, from_value, to_value, scope, evidence_count, seen_message_ids, status)
		VALUES (?, 'assignee_alias', 'a', 'b', 'room', 2, '[]', 'promoted')`, email); err != nil {
		t.Fatalf("seed observation: %v", err)
	}
	if _, err := store.GetDB().Exec(`INSERT INTO learned_examples (user_email, source, lang, input, expected, origin)
		VALUES (?, 'slack', 'en', 'in', '[]', 'manual_add')`, email); err != nil {
		t.Fatalf("seed example: %v", err)
	}

	rr := callContract(t, api.HandleListObservations, email, http.MethodGet, "/api/learning", "")
	var rows []map[string]json.RawMessage
	if err := json.Unmarshal(rr.Body.Bytes(), &rows); err != nil || len(rows) != 1 {
		t.Fatalf("observations: %s err=%v", rr.Body.String(), err)
	}
	assertKeys(t, rows[0], "id", "user_email", "kind", "from_value", "to_value", "scope", "evidence_count", "seen_message_ids", "status", "created_at", "updated_at")

	rr = callContract(t, api.HandleListLearnedExamples, email, http.MethodGet, "/api/learning", "")
	rows = nil
	if err := json.Unmarshal(rr.Body.Bytes(), &rows); err != nil || len(rows) != 1 {
		t.Fatalf("examples: %s err=%v", rr.Body.String(), err)
	}
	assertKeys(t, rows[0], "id", "user_email", "source", "lang", "input", "expected", "origin", "message_id", "created_at")

	body := `{"id":` + string(rows[0]["id"]) + `}`
	callContract(t, api.HandleDeleteLearnedExample, "other@test.com", http.MethodPost, "/api/learning", body)
	if got := callContract(t, api.HandleListLearnedExamples, email, http.MethodGet, "/api/learning", "").Body.String(); got == "null" {
		t.Error("another user deleted the example")
	}
	rr = callContract(t, api.HandleDeleteLearnedExample, email, http.MethodPost, "/api/learning", body)
	if rr.Code != http.StatusOK || rr.Body.Len() != 0 {
		t.Errorf("delete: got %d %s", rr.Code, rr.Body.String())
	}
	if got := callContract(t, api.HandleListLearnedExamples, email, http.MethodGet, "/api/learning", "").Body.String(); got != "null" {
		t.Errorf("example not deleted: %s", got)
	}
}

func TestContract_PatchDetails(t *testing.T) {
	email := setupContractUser(t)
	id := seedContractTask(t, email, store.ConsolidatedMessage{Task: "before", Assignee: "Owner", Category: "TASK", OriginalText: "please do before"})
	h := (&API{}).HandlePatchMessageDetails
	patch := func(body string) *httptest.ResponseRecorder {
		return callContract(t, h, email, http.MethodPatch, "/api/messages/details", body)
	}
	idStr, _ := json.Marshal(id)

	assertError(t, patch(`{"id":0}`), http.StatusBadRequest, "Invalid Task ID")
	assertError(t, patch(`{"id":`+string(idStr)+`,"category":"nope"}`), http.StatusBadRequest, "Invalid category")
	assertError(t, patch(`{"id":`+string(idStr)+`}`), http.StatusBadRequest, "No fields to update")
	assertError(t, patch(`{"id":999999,"task":"x"}`), http.StatusInternalServerError, "Failed to fetch task")

	rr := patch(`{"id":` + string(idStr) + `,"task":"after","deadline":"2027-01-15","category":"promise"}`)
	if rr.Code != http.StatusOK || rr.Body.Len() != 0 {
		t.Fatalf("patch: got %d %s", rr.Code, rr.Body.String())
	}
	got, err := store.GetMessageByID(t.Context(), store.GetDB(), email, id)
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	if got.Task != "after" || got.Category != "PROMISE" || got.Deadline != "2027-01-15" ||
		!strings.HasPrefix(got.DeadlineDate, "2027-01-15") || got.DeadlineInferred || got.Assignee != "Owner" {
		t.Errorf("unexpected row: %+v", got)
	}
	var sources map[string]string
	if _, err := services.MetadataGet(got.Metadata, store.MetaKeyFieldSources, &sources); err != nil {
		t.Fatalf("field sources: %v", err)
	}
	if len(sources) != 3 || sources["task"] != "manual" || sources["deadline"] != "manual" || sources["category"] != "manual" {
		t.Errorf("field_sources = %v", sources)
	}
	waitForExample(t, email, "edit_confirm")
}

func TestContract_CreateMessage(t *testing.T) {
	email := setupContractUser(t)
	h := (&API{}).HandleCreateMessage
	create := func(body string) *httptest.ResponseRecorder {
		return callContract(t, h, email, http.MethodPost, "/api/messages", body)
	}
	assertError(t, create(`{"task":"  "}`), http.StatusBadRequest, "task is required")
	assertError(t, create(`{"task":"x","category":"nope"}`), http.StatusBadRequest, "Invalid category")

	rr := create(`{"task":" new task ","deadline":"2027-01-15","original_text":"please do the new task","room":"r"}`)
	if rr.Code != http.StatusOK {
		t.Fatalf("create: %d %s", rr.Code, rr.Body.String())
	}
	var msg store.ConsolidatedMessage
	if err := json.Unmarshal(rr.Body.Bytes(), &msg); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if msg.ID <= 0 || msg.Task != "new task" || msg.Assignee != "Owner" || msg.Category != "TASK" ||
		msg.Source != store.SourceManual || msg.Room != "r" || !strings.HasPrefix(msg.DeadlineDate, "2027-01-15") ||
		!strings.HasPrefix(msg.SourceTS, "manual-") {
		t.Errorf("unexpected message: %s", rr.Body.String())
	}
	var sources map[string]string
	if _, err := services.MetadataGet(msg.Metadata, store.MetaKeyFieldSources, &sources); err != nil {
		t.Fatalf("field sources: %v", err)
	}
	if len(sources) != 2 || sources["task"] != "manual" || sources["deadline"] != "manual" {
		t.Errorf("field_sources = %v", sources)
	}
	waitForExample(t, email, "manual_add")
}

func TestContract_DeleteRecordsLearning(t *testing.T) {
	email := setupContractUser(t)
	id := seedContractTask(t, email, store.ConsolidatedMessage{Task: "noise", Room: "r", OriginalText: "weekly newsletter digest unsubscribe"})
	body, _ := json.Marshal(map[string]any{"ids": []store.MessageID{id}})

	rr := callContract(t, (&API{}).HandleDelete, email, http.MethodPost, "/api/messages/delete", string(body))
	if rr.Code != http.StatusOK {
		t.Fatalf("delete: %d %s", rr.Code, rr.Body.String())
	}
	assertKeys(t, decodeObject(t, rr.Body.Bytes()), "user")

	deadline := time.Now().Add(5 * time.Second)
	var n int
	for n == 0 && time.Now().Before(deadline) {
		if err := store.GetDB().QueryRow(`SELECT COUNT(*) FROM correction_observations WHERE user_email = ? AND kind = 'suppress'`, email).Scan(&n); err != nil {
			t.Fatalf("count observations: %v", err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if n == 0 {
		t.Error("deletion recorded no suppress observation")
	}
}

func TestContract_MarkDone(t *testing.T) {
	email := setupContractUser(t)
	meta, err := json.Marshal(map[string]any{store.MetaKeyAIOriginal: map[string]string{"task": "finish"}})
	if err != nil {
		t.Fatalf("metadata: %v", err)
	}
	id := seedContractTask(t, email, store.ConsolidatedMessage{Task: "finish", OriginalText: "please finish", Metadata: meta})
	body, _ := json.Marshal(map[string]any{"id": id, "done": true})
	api := &API{Tasks: &services.TasksService{}}

	rr := callContract(t, api.HandleMarkDone, email, http.MethodPost, "/api/messages/done", string(body))
	if rr.Code != http.StatusOK {
		t.Fatalf("done: %d %s", rr.Code, rr.Body.String())
	}
	obj := decodeObject(t, rr.Body.Bytes())
	assertKeys(t, obj, "user", "task")
	var task store.ConsolidatedMessage
	if err := json.Unmarshal(obj["task"], &task); err != nil {
		t.Fatalf("decode task: %v", err)
	}
	if !task.Done || !task.HasOriginal || task.OriginalText != "" {
		t.Errorf("unexpected task: %s", obj["task"])
	}
	waitForExample(t, email, "completion")
}

// Why: only a dashboard completion feeds learning; reopening and the Slack bot's path must not.
func TestContract_CompletionLearningIsDashboardOnly(t *testing.T) {
	email := setupContractUser(t)
	meta, err := json.Marshal(map[string]any{store.MetaKeyAIOriginal: map[string]string{"task": "finish"}})
	if err != nil {
		t.Fatalf("metadata: %v", err)
	}
	id := seedContractTask(t, email, store.ConsolidatedMessage{Task: "finish", OriginalText: "please finish", Metadata: meta})
	tasks := &services.TasksService{}

	if err := tasks.HandleTaskCompletion(t.Context(), email, id, true); err != nil {
		t.Fatalf("slack-path completion: %v", err)
	}
	if err := tasks.CompleteTaskFromDashboard(t.Context(), email, id, false); err != nil {
		t.Fatalf("reopen: %v", err)
	}

	// Why: learning runs in a goroutine, so give a wrongly spawned one time to write.
	time.Sleep(211 * time.Millisecond)
	var n int
	if err := store.GetDB().QueryRow(`SELECT COUNT(*) FROM learned_examples WHERE user_email = ?`, email).Scan(&n); err != nil {
		t.Fatalf("count examples: %v", err)
	}
	if n != 0 {
		t.Errorf("recorded %d examples; want 0", n)
	}
}
