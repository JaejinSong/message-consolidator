package services

import (
	"context"
	"testing"
	"time"

	"message-consolidator/internal/testutil"
	"message-consolidator/store"
)

const recoveryDate = "2026-04-01"

type summarizerFunc func(ctx context.Context) (string, error)

func (f summarizerFunc) Generate(ctx context.Context, _, _, _ string, _ store.ReportID) (string, error) {
	return f(ctx)
}

func newRecoveryService(t *testing.T, generate summarizerFunc) (*ReportsService, string) {
	t.Helper()
	cleanup, err := testutil.SetupTestDB(store.InitDB, store.ResetForTest)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cleanup)
	email := testutil.RandomEmail("report-recovery")
	at, _ := time.Parse("2006-01-02", recoveryDate)
	if _, err := store.GetDB().Exec("INSERT INTO messages (user_email, source, task, created_at, updated_at, requester, assignee) VALUES (?, 'slack', 'Task', ?, ?, 'alice', 'bob')", email, at, at); err != nil {
		t.Fatal(err)
	}
	return NewReportsService(generate, nil, nil, ReportConfig{CutoffSize: DefaultReportCutoffSize}), email
}

func generateRecoveryReport(t *testing.T, svc *ReportsService, email string) *store.Report {
	t.Helper()
	report, err := svc.GenerateReport(t.Context(), email, recoveryDate, recoveryDate, "en", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	return report
}

func waitReportStatus(t *testing.T, id store.ReportID, email, want string) {
	t.Helper()
	var got string
	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		r, err := store.GetReportByID(t.Context(), id, email)
		if err != nil {
			t.Fatal(err)
		}
		if got = r.Status; got == want {
			return
		}
	}
	t.Fatalf("report status = %q, want %q", got, want)
}

func TestGenerateReport_PanicFailsReportAndRegenerationIsReused(t *testing.T) {
	calls := 0
	svc, email := newRecoveryService(t, func(context.Context) (string, error) {
		calls++
		if calls == 1 {
			panic("boom")
		}
		return "summary", nil
	})

	first := generateRecoveryReport(t, svc, email)
	waitReportStatus(t, first.ID, email, store.ReportStatusFailed)

	second := generateRecoveryReport(t, svc, email)
	if second.ID == first.ID {
		t.Fatal("failed report was returned instead of a new one")
	}
	waitReportStatus(t, second.ID, email, store.ReportStatusCompleted)

	// Why: the older failed row for the same dates used to hide the completed one forever.
	if third := generateRecoveryReport(t, svc, email); third.ID != second.ID || calls != 2 {
		t.Fatalf("completed report not reused: id=%d want=%d calls=%d", third.ID, second.ID, calls)
	}
}
