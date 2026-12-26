package handlers

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"message-consolidator/ai"
	"message-consolidator/internal/lifecycle"
	"message-consolidator/internal/testutil"
)

func TestHandleGenerateProposals_RejectedDuringShutdown(t *testing.T) {
	closed := lifecycle.New(context.Background())
	closed.Close()
	defer lifecycle.Install(lifecycle.Install(lifecycle.Jobs{Interruptible: closed, Drained: closed}))

	email := testutil.RandomEmail("proposal-shutdown")
	rr := httptest.NewRecorder()
	api := &API{IdentityResolver: ai.NewIdentityResolver(nil)}
	api.HandleGenerateProposals(rr, NewMockRequest("POST", "/api/identity/proposals/generate", email))

	if rr.Code != http.StatusServiceUnavailable {
		t.Errorf("status = %d, want 503", rr.Code)
	}
	if got := currentProposalStatus(email); got != "error" {
		t.Errorf("job status = %q, want error", got)
	}
}

func TestStartSlackDispatch_IsOwnedByDrainedJobs(t *testing.T) {
	drained := lifecycle.New(context.Background())
	defer lifecycle.Install(lifecycle.Install(lifecycle.Jobs{Interruptible: drained, Drained: drained}))

	entered, release := make(chan context.Context, 1), make(chan struct{})
	startSlackDispatch("test", func(ctx context.Context) { entered <- ctx; <-release })
	job := <-entered
	if _, hasDeadline := job.Deadline(); !hasDeadline {
		t.Error("slack dispatch must be bounded")
	}
	drained.Close()
	select {
	case <-drained.Done():
		t.Fatal("owner finished while the dispatch was running")
	default:
	}
	close(release)
	<-drained.Done()
}
