package channels

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"message-consolidator/ai"
	"message-consolidator/config"
	"message-consolidator/internal/ingestretry"
	"message-consolidator/internal/testutil"
	"message-consolidator/store"
)

const gmailRetryUser = "test@example.com"

type passFilter struct{}

func (passFilter) IsNoise(context.Context, ai.FilterInput) (bool, error) { return false, nil }

type gmailFixture struct {
	aiCalls atomic.Int32
	items   []map[string]any
	now     time.Time
	run     func(context.Context) []store.MessageID
}

// newGmailFixture serves count messages, newest first like Gmail, pageSize per list page.
func newGmailFixture(t *testing.T, count, pageSize int, baseTS int64) *gmailFixture {
	t.Helper()
	cleanup, err := testutil.SetupTestDB(store.InitDB, store.ResetForTest)
	if err != nil {
		t.Fatalf("SetupTestDB: %v", err)
	}
	t.Cleanup(cleanup)
	f := &gmailFixture{now: time.Now(), items: []map[string]any{}}
	origLedger := gmailRetryLedger
	t.Cleanup(func() { gmailRetryLedger = origLedger })
	gmailRetryLedger = ingestretry.NewWithClock(func() time.Time { return f.now })

	url := testutil.NewChatCompletionServer(t, func(*http.Request) (string, error) {
		f.aiCalls.Add(1)
		out, err := json.Marshal(f.items)
		return string(out), err
	})
	gc, err := ai.NewAIClient(ai.ProviderConfig{DeepSeekAPIKey: "test-key", DeepSeekBaseURL: url})
	if err != nil {
		t.Fatalf("NewAIClient: %v", err)
	}
	svc := newStubGmailService(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if _, id, ok := strings.Cut(r.URL.Path, "/messages/"); ok {
			n, _ := strconv.Atoi(strings.TrimPrefix(id, "m-"))
			body := stubFullMessageJSON(id, baseTS+int64(n))
			// Why: the default stub is one shared body, which envelope dedup would collapse.
			_, _ = w.Write([]byte(strings.Replace(body, "alice@example.com", fmt.Sprintf("alice%d@example.com", n), 1)))
			return
		}
		start, _ := strconv.Atoi(r.URL.Query().Get("pageToken"))
		end := min(start+pageSize, count)
		page := map[string]any{}
		var msgs []map[string]string
		for i := start; i < end; i++ {
			msgs = append(msgs, map[string]string{"id": fmt.Sprintf("m-%d", count-i)})
		}
		page["messages"] = msgs
		if end < count {
			page["nextPageToken"] = strconv.Itoa(end)
		}
		_ = json.NewEncoder(w).Encode(page)
	}))
	f.run = func(ctx context.Context) []store.MessageID {
		return scanGmailMailbox(ctx, svc, gmailRetryUser, "Korean", &config.Config{}, gc, passFilter{}, nil, nil)
	}
	return f
}

func gmailCursor() string { return store.GetLastScan(gmailRetryUser, store.SourceGmail, "inbox") }

func isMarked(t *testing.T, id string) bool {
	t.Helper()
	ok, err := store.IsProcessed(context.Background(), store.GetDB(), gmailRetryUser, id)
	if err != nil {
		t.Fatalf("IsProcessed: %v", err)
	}
	return ok
}

func gmailTaskCount(t *testing.T) int {
	t.Helper()
	var n int
	if err := store.GetDB().QueryRowContext(context.Background(), `SELECT COUNT(*) FROM messages WHERE user_email = ?`, gmailRetryUser).Scan(&n); err != nil {
		t.Fatalf("count: %v", err)
	}
	return n
}

func gmailItem(id, task string) map[string]any {
	return map[string]any{"state": "new", "task": task, "source_ts": id, "category": "TASK", "requester": "Alice"}
}

func execGmailSQL(t *testing.T, q string) {
	t.Helper()
	if _, err := store.GetDB().ExecContext(context.Background(), q); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
}

func TestGmailPersistFailureHoldsMessageAndCursor(t *testing.T) {
	const base = int64(1783500000)
	f := newGmailFixture(t, 2, 500, base)
	f.items = []map[string]any{gmailItem("m-1", "Review the staging report"), gmailItem("m-2", "Rotate the staging credentials")}
	execGmailSQL(t, `CREATE TRIGGER fail_writes BEFORE INSERT ON messages WHEN NEW.task LIKE 'Rotate%' BEGIN SELECT RAISE(ABORT, 'disk full'); END`)

	if ids := f.run(context.Background()); len(ids) != 1 {
		t.Fatalf("first pass created %d tasks, want 1", len(ids))
	}
	if !isMarked(t, "m-1") || isMarked(t, "m-2") {
		t.Fatalf("marked m-1=%v m-2=%v, want only the saved message marked", isMarked(t, "m-1"), isMarked(t, "m-2"))
	}
	if got := gmailCursor(); got != "" {
		t.Fatalf("cursor advanced to %q past an unsaved task", got)
	}

	f.run(context.Background())
	if got := f.aiCalls.Load(); got != 1 {
		t.Errorf("AI calls during backoff = %d, want 1", got)
	}

	execGmailSQL(t, `DROP TRIGGER fail_writes`)
	f.now = f.now.Add(2 * time.Minute)
	f.items = f.items[1:]
	if ids := f.run(context.Background()); len(ids) != 1 {
		t.Errorf("retry created %d tasks, want 1", len(ids))
	}
	if got := gmailTaskCount(t); got != 2 {
		t.Errorf("tasks = %d, want 2", got)
	}
	if got, want := gmailCursor(), strconv.FormatInt(base+2, 10); got != want {
		t.Errorf("cursor = %q, want %q", got, want)
	}
}

func TestGmailPermanentFailureIsBounded(t *testing.T) {
	f := newGmailFixture(t, 1, 500, 1783500000)
	f.items = []map[string]any{gmailItem("m-1", "Rotate the staging credentials")}
	execGmailSQL(t, `CREATE TRIGGER fail_writes BEFORE INSERT ON messages BEGIN SELECT RAISE(ABORT, 'disk full'); END`)
	for range 50 {
		f.run(context.Background())
		f.now = f.now.Add(2 * time.Hour)
	}
	if got := f.aiCalls.Load(); got < 2 || got > 10 {
		t.Errorf("AI calls = %d, want a few bounded retries", got)
	}
	if !isMarked(t, "m-1") || gmailCursor() == "" {
		t.Error("a message past its retry budget must be closed and release the cursor")
	}
}

func TestGmailLegitimateDropIsHandled(t *testing.T) {
	f := newGmailFixture(t, 1, 500, 1783500000)
	f.items = []map[string]any{{"state": "none", "task": "", "source_ts": "m-1"}}
	f.run(context.Background())
	if !isMarked(t, "m-1") || gmailCursor() == "" {
		t.Error("a message without a task must be marked and advance the cursor")
	}
}

func TestGmailBacklogIsDrainedOldestFirst(t *testing.T) {
	const count, base = 1200, int64(1783500000)
	f := newGmailFixture(t, count, 100, base)

	f.run(context.Background())
	if !isMarked(t, "m-1") {
		t.Error("the oldest message must be handled first")
	}
	if got := gmailCursor(); got != "" {
		t.Fatalf("cursor advanced to %q with a backlog left", got)
	}
	for i := 0; i < 20 && gmailCursor() == ""; i++ {
		f.run(context.Background())
	}
	for i := 1; i <= count; i++ {
		if !isMarked(t, fmt.Sprintf("m-%d", i)) {
			t.Fatalf("m-%d was skipped", i)
		}
	}
	if got, want := gmailCursor(), strconv.FormatInt(base+count, 10); got != want {
		t.Errorf("cursor = %q, want %q", got, want)
	}
}

func TestGmailCancelledContextHoldsCursor(t *testing.T) {
	f := newGmailFixture(t, 1, 500, 1783500000)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	f.run(ctx)
	if isMarked(t, "m-1") || gmailCursor() != "" {
		t.Error("a cancelled scan must leave the message and cursor untouched")
	}
}
