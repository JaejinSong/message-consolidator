package ingestretry

import (
	"database/sql"
	"errors"
	"fmt"
	"testing"
	"time"

	"message-consolidator/store"
)

func taskID(id store.MessageID) *store.MessageID { return &id }

func newTestLedger() (*Ledger, *time.Time) {
	now := time.Unix(1_800_000_000, 0)
	return NewWithClock(func() time.Time { return now }), &now
}

func TestLedger_FailureBacksOffThenGivesUp(t *testing.T) {
	l, now := newTestLedger()
	k := Key{Email: "u@x", Source: "slack", Channel: "C1", MessageID: "m1"}

	if l.HasFailed(k) || l.InBackoff(k) {
		t.Fatal("unknown message must be neither failed nor backing off")
	}
	for i := 1; i < maxFailures; i++ {
		if l.RecordFailure(k) {
			t.Fatalf("gave up after %d failures, want %d", i, maxFailures)
		}
		if !l.InBackoff(k) {
			t.Fatalf("failure %d: want backoff", i)
		}
		*now = now.Add(baseBackoff << (i - 1))
		if l.InBackoff(k) {
			t.Fatalf("failure %d: backoff should have elapsed", i)
		}
	}
	if !l.RecordFailure(k) {
		t.Fatal("want give-up once the retry budget is spent")
	}
}

func TestLedger_AppliedItems(t *testing.T) {
	l, _ := newTestLedger()
	k := Key{Email: "u@x", Source: "slack", MessageID: "m1"}
	l.RecordApplied(k, store.TodoItem{State: "new"}, 55)
	l.RecordApplied(k, store.TodoItem{State: "update", ID: taskID(12)}, 12)

	tests := []struct {
		name string
		item store.TodoItem
		want bool
	}{
		{"same new item", store.TodoItem{State: "new"}, true},
		{"created task re-proposed as update", store.TodoItem{State: "update", ID: taskID(55)}, true},
		{"same update", store.TodoItem{State: "update", ID: taskID(12)}, true},
		{"status overrides state", store.TodoItem{State: "x", Status: "update", ID: taskID(12)}, true},
		{"other transition of the same task", store.TodoItem{State: "resolve", ID: taskID(12)}, false},
		{"other task", store.TodoItem{State: "update", ID: taskID(13)}, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := l.IsApplied(k, tc.item); got != tc.want {
				t.Errorf("IsApplied = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestLedger_ClaimDispatchOnce(t *testing.T) {
	l, _ := newTestLedger()
	k := Key{MessageID: "m1"}
	if !l.ClaimDispatch(k) || l.ClaimDispatch(k) {
		t.Fatal("only the first claim must succeed")
	}
}

func TestLedger_PrunesOnlyIdleEntries(t *testing.T) {
	l, now := newTestLedger()
	idle, live := Key{MessageID: "idle"}, Key{MessageID: "live"}
	l.MarkHandled(idle)
	l.MarkHandled(live)

	*now = now.Add(entryTTL)
	if !l.IsHandled(live) {
		t.Fatal("live entry missing")
	}
	*now = now.Add(time.Hour)
	l.MarkHandled(Key{MessageID: "trigger"})

	if _, ok := l.entries[idle]; ok {
		t.Error("idle entry should be pruned")
	}
	if !l.IsHandled(live) {
		t.Error("recently consulted entry must survive")
	}
}

func TestIsPersistFailure(t *testing.T) {
	boom := errors.New("database is locked")
	tests := []struct {
		name string
		item store.TodoItem
		err  error
		want bool
	}{
		{"success", store.TodoItem{State: "new"}, nil, false},
		{"insert failed", store.TodoItem{State: "new"}, boom, true},
		{"transition failed", store.TodoItem{State: "resolve", ID: taskID(3)}, boom, true},
		{"transition without a target", store.TodoItem{State: "update"}, boom, false},
		{"target row gone", store.TodoItem{State: "update", ID: taskID(3)}, fmt.Errorf("tx: %w", sql.ErrNoRows), false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := IsPersistFailure(tc.item, tc.err); got != tc.want {
				t.Errorf("IsPersistFailure = %v, want %v", got, tc.want)
			}
		})
	}
}
