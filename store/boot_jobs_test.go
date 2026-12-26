package store

import (
	"context"
	"testing"
	"time"

	"message-consolidator/internal/lifecycle"
	"message-consolidator/internal/testutil"
)

func TestBootCacheRefresh_IsCancelledAndJoinedByOwner(t *testing.T) {
	root, cancel := context.WithCancel(context.Background())
	owner := lifecycle.New(root)
	defer lifecycle.Install(lifecycle.Install(lifecycle.Jobs{Interruptible: owner, Drained: owner}))
	cancelled, release := make(chan struct{}), make(chan struct{})
	startBootCacheRefresh(context.Background(), func(ctx context.Context) error {
		<-ctx.Done()
		close(cancelled)
		<-release
		return ctx.Err()
	})
	cancel()
	<-cancelled
	select {
	case <-owner.Done():
		t.Fatal("owner finished while the refresh was running")
	default:
	}
	close(release)
	select {
	case <-owner.Done():
	case <-time.After(3 * time.Second):
		t.Fatal("refresh was not joined")
	}
}

func TestFailInterruptedReports_OnlyTouchesProcessingRows(t *testing.T) {
	cleanup, err := testutil.SetupTestDB(InitDB, ResetForTest)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	want := map[string]string{
		ReportStatusProcessing: ReportStatusFailed,
		ReportStatusCompleted:  ReportStatusCompleted,
		ReportStatusFailed:     ReportStatusFailed,
	}
	ids := map[string]ReportID{}
	for status := range want {
		id, err := SaveReport(t.Context(), &Report{UserEmail: "u@example.com", StartDate: status, EndDate: status, Visualization: "{}", Status: status})
		if err != nil {
			t.Fatal(err)
		}
		ids[status] = id
	}
	if n, err := FailInterruptedReports(t.Context()); err != nil || n != 1 {
		t.Fatalf("FailInterruptedReports = %d, %v; want 1", n, err)
	}
	for status, id := range ids {
		r, err := GetReportByID(t.Context(), id, "u@example.com")
		if err != nil || r.Status != want[status] {
			t.Errorf("%s became %+v (err %v), want %s", status, r, err, want[status])
		}
	}
}
