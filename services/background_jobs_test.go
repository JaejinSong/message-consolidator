package services

import (
	"context"
	"errors"
	"testing"
	"time"

	"message-consolidator/internal/lifecycle"
	"message-consolidator/internal/testutil"
	"message-consolidator/store"
)

func installTestOwner(t *testing.T) *lifecycle.Owner {
	t.Helper()
	owner := lifecycle.New(context.Background())
	previous := lifecycle.Install(lifecycle.Jobs{Interruptible: owner, Drained: owner})
	t.Cleanup(func() { lifecycle.Install(previous) })
	return owner
}

func assertOwnerDone(t *testing.T, owner *lifecycle.Owner) {
	t.Helper()
	select {
	case <-owner.Done():
	case <-time.After(3 * time.Second):
		t.Fatal("job did not finish")
	}
}

func TestLearningJobs_AreJoinedAndNotLostOnShutdown(t *testing.T) {
	msg := func(id store.MessageID) store.ConsolidatedMessage {
		return store.ConsolidatedMessage{ID: id, Source: "slack", Room: "general", Task: "Ship it", OriginalText: "please ship the release today"}
	}
	edited := "Ship v2"
	cases := map[string]struct {
		start func(email string)
		table string
	}{
		"edit":       {func(e string) { RecordTaskEdit(t.Context(), e, msg(1), EditFields{Task: &edited}) }, "learned_examples"},
		"delete":     {func(e string) { RecordTaskDeletion(t.Context(), e, []store.ConsolidatedMessage{msg(2)}) }, "correction_observations"},
		"manual add": {func(e string) { RecordManualAdd(t.Context(), e, msg(3), "please ship") }, "learned_examples"},
		"completion": {func(e string) {
			m := msg(4)
			m.Metadata = []byte(`{"ai_original":{"assignee":"bob"}}`)
			RecordUneditedCompletion(t.Context(), e, m)
		}, "learned_examples"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			defer setupCorrectionLearningTestDB(t)()
			owner := installTestOwner(t)
			email := testutil.RandomEmail("learning-job")
			// Why: the test pool has one connection, so holding it parks the job on its first query.
			held, err := store.GetDB().Conn(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			tc.start(email)
			owner.Close()
			select {
			case <-owner.Done():
				t.Error("owner finished while the job was blocked")
			case <-time.After(20 * time.Millisecond):
			}
			_ = held.Close()
			assertOwnerDone(t, owner)

			var rows int
			if err := store.GetDB().QueryRow("SELECT COUNT(*) FROM "+tc.table+" WHERE user_email = ?", email).Scan(&rows); err != nil {
				t.Fatal(err)
			}
			if rows == 0 {
				t.Error("learning signal was lost")
			}
		})
	}
}

func TestTriggerJITTranslation_IsCancelledByOwner(t *testing.T) {
	defer setupCorrectionLearningTestDB(t)()
	root, cancel := context.WithCancel(context.Background())
	owner := lifecycle.New(root)
	defer lifecycle.Install(lifecycle.Install(lifecycle.Jobs{Interruptible: owner, Drained: owner}))
	held, err := store.GetDB().Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = held.Close() }()

	NewTasksService(NewTranslationService(nil), nil).triggerJITTranslation("u@example.com", "ko", []store.MessageID{1})
	select {
	case <-owner.Done():
		t.Fatal("owner finished before cancellation")
	case <-time.After(20 * time.Millisecond):
	}
	cancel()
	assertOwnerDone(t, owner)
}

func TestGenerateReport_ShutdownCancelsAndFailsReport(t *testing.T) {
	entered := make(chan struct{})
	svc, email := newRecoveryService(t, func(ctx context.Context) (string, error) {
		close(entered)
		<-ctx.Done()
		return "", ctx.Err()
	})
	root, cancel := context.WithCancel(context.Background())
	owner := lifecycle.New(root)
	defer lifecycle.Install(lifecycle.Install(lifecycle.Jobs{Interruptible: owner, Drained: owner}))

	report := generateRecoveryReport(t, svc, email)
	<-entered
	cancel()
	assertOwnerDone(t, owner)
	// Why: checked without polling -- once Done closes the database may close too.
	stored, err := store.GetReportByID(t.Context(), report.ID, email)
	if err != nil || stored.Status != store.ReportStatusFailed {
		t.Fatalf("report = %+v err = %v, want failed", stored, err)
	}

	if _, err := svc.GenerateReport(t.Context(), email, recoveryDate, recoveryDate, "en", nil, nil); !errors.Is(err, errShuttingDown) {
		t.Fatalf("err = %v, want errShuttingDown", err)
	}
	var processing int
	if err := store.GetDB().QueryRow("SELECT COUNT(*) FROM reports WHERE status = 'processing'").Scan(&processing); err != nil || processing != 0 {
		t.Fatalf("processing rows = %d err = %v, want none", processing, err)
	}
}

func TestGenerateReport_StaleProcessingIsRegeneratedAfterRestart(t *testing.T) {
	svc, email := newRecoveryService(t, func(context.Context) (string, error) { return "summary", nil })
	staleID, err := store.SaveReport(t.Context(), &store.Report{
		UserEmail: email, StartDate: recoveryDate, EndDate: recoveryDate, Visualization: "{}", Status: store.ReportStatusProcessing,
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := generateRecoveryReport(t, svc, email); got.ID != staleID {
		t.Fatal("a live processing report must be reused")
	}

	if n, err := store.FailInterruptedReports(t.Context()); err != nil || n != 1 {
		t.Fatalf("FailInterruptedReports = %d, %v; want 1", n, err)
	}

	fresh := generateRecoveryReport(t, svc, email)
	if fresh.ID == staleID {
		t.Fatal("stale report still blocks regeneration")
	}
	waitReportStatus(t, fresh.ID, email, store.ReportStatusCompleted)
}
