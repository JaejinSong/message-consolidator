package handlers

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"message-consolidator/ai"
	"message-consolidator/internal/testutil"
	"message-consolidator/store"
)

func currentProposalStatus(email string) string {
	proposalJobsMu.Lock()
	defer proposalJobsMu.Unlock()
	if job := proposalJobs[email]; job != nil {
		return job.Status
	}
	return ""
}

func TestHandleGenerateProposals_PanicEndsInErrorAndAllowsRetry(t *testing.T) {
	cleanup, err := testutil.SetupTestDB(store.InitDB, store.ResetForTest)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	email := testutil.RandomEmail("proposal-panic")
	for _, c := range [][2]string{{"a@example.com", "Alice Kim"}, {"b@example.com", "Alice Kim (Work)"}} {
		if _, err := store.AddContact(t.Context(), email, c[0], c[1], "", "slack"); err != nil {
			t.Fatal(err)
		}
	}
	// Why: a resolver without a client dereferences nil once it has two candidates to compare.
	api := &API{IdentityResolver: ai.NewIdentityResolver(nil)}

	for attempt := range 2 {
		rr := httptest.NewRecorder()
		api.HandleGenerateProposals(rr, NewMockRequest("POST", "/api/identity/proposals/generate", email))
		if rr.Code != http.StatusAccepted {
			t.Fatalf("attempt %d: status = %d, want 202", attempt, rr.Code)
		}
		deadline := time.Now().Add(3 * time.Second)
		for currentProposalStatus(email) == "running" && time.Now().Before(deadline) {
			time.Sleep(5 * time.Millisecond)
		}
		if got := currentProposalStatus(email); got != "error" {
			t.Fatalf("attempt %d: job status = %q, want error", attempt, got)
		}
	}
}
