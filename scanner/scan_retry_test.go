package scanner

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"message-consolidator/ai"
	"message-consolidator/channels"
	"message-consolidator/config"
	"message-consolidator/internal/ingestretry"
	"message-consolidator/internal/testutil"
	"message-consolidator/services"
	"message-consolidator/store"
	"message-consolidator/types"

	"github.com/slack-go/slack"
)

type retryFixture struct {
	user    *store.User
	gc      *ai.AIClient
	aiCalls atomic.Int32
	items   []map[string]any
	now     time.Time
}

// newRetryFixture wires the driver to a stub LLM, a real SQLite DB and a clock the test controls.
func newRetryFixture(t *testing.T, email string) *retryFixture {
	t.Helper()
	initTestDB(t)
	saveScannerGlobals(t)
	f := &retryFixture{now: time.Now()}
	origLedger := retryLedger
	t.Cleanup(func() { retryLedger = origLedger })
	retryLedger = ingestretry.NewWithClock(func() time.Time { return f.now })

	url := testutil.NewChatCompletionServer(t, func(*http.Request) (string, error) {
		f.aiCalls.Add(1)
		out, err := json.Marshal(f.items)
		return string(out), err
	})
	gc, err := ai.NewAIClient(ai.ProviderConfig{DeepSeekAPIKey: "test-key", DeepSeekBaseURL: url})
	if err != nil {
		t.Fatalf("NewAIClient: %v", err)
	}
	f.gc = gc
	cfg = &config.Config{MessageBatchWindow: time.Minute}
	deps = scanDeps{gClient: gc, tasksSvc: &services.TasksService{}, roomLockSvc: services.NewRoomLockService()}
	if f.user, err = store.GetOrCreateUser(context.Background(), email, "Retry User", ""); err != nil {
		t.Fatalf("GetOrCreateUser: %v", err)
	}
	return f
}

func (f *retryFixture) process(adapter ChannelAdapter, group []types.RawMessage) []store.MessageID {
	var wg sync.WaitGroup
	defer wg.Wait()
	return processChannelGroup(context.Background(), *f.user, nil, "room", "room", group, f.gc, "Korean", &wg, adapter)
}

func newAckRecorder() *ackRecorderAdapter {
	return &ackRecorderAdapter{whatsAppAdapter: whatsAppAdapter{ctx: context.Background()}}
}

func failTaskWrites(t *testing.T, op, pattern string) (repair func()) {
	t.Helper()
	exec := func(q string) {
		if _, err := store.GetDB().ExecContext(context.Background(), q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	exec(fmt.Sprintf(`CREATE TRIGGER fail_writes BEFORE %s ON messages WHEN NEW.task LIKE '%s' BEGIN SELECT RAISE(ABORT, 'disk full'); END`, op, pattern))
	return func() { exec(`DROP TRIGGER fail_writes`) }
}

func countTasks(t *testing.T, email string) int {
	t.Helper()
	var n int
	if err := store.GetDB().QueryRowContext(context.Background(), `SELECT COUNT(*) FROM messages WHERE user_email = ?`, email).Scan(&n); err != nil {
		t.Fatalf("count: %v", err)
	}
	return n
}

func newRawItem(sourceTS, task string) map[string]any {
	return map[string]any{"state": "new", "task": task, "source_ts": sourceTS, "category": "TASK", "requester": "Alice", "assignee": "Retry User"}
}

func retryGroup() []types.RawMessage {
	now := time.Now()
	return []types.RawMessage{
		{ID: "m-ok", ChannelID: "C1", Sender: "Alice", Text: "Please send the quarterly invoice to finance", Timestamp: now},
		{ID: "m-bad", ChannelID: "C1", Sender: "Alice", Text: "Please rotate the staging database credentials", Timestamp: now.Add(time.Second)},
	}
}

// openIDs returns the ids whose latest ack was negative.
func openIDs(a *ackRecorderAdapter) []string {
	latest := map[string]bool{}
	for _, c := range a.calls {
		for _, id := range c.ids {
			latest[id] = c.ok
		}
	}
	var out []string
	for id, ok := range latest {
		if !ok {
			out = append(out, id)
		}
	}
	slices.Sort(out)
	return out
}

func lastAck(t *testing.T, a *ackRecorderAdapter) bool {
	t.Helper()
	if len(a.calls) == 0 {
		t.Fatal("group was never acked")
	}
	return len(openIDs(a)) == 0
}

func TestPersistFailureHoldsAckThenRetriesWithoutDuplicates(t *testing.T) {
	f := newRetryFixture(t, "partial@example.com")
	f.items = []map[string]any{
		newRawItem("m-ok", "Send the quarterly invoice to finance"),
		newRawItem("m-bad", "Rotate the staging database credentials"),
	}
	adapter := newAckRecorder()
	group := retryGroup()
	repair := failTaskWrites(t, "INSERT", "Rotate%")

	if ids := f.process(adapter, group); len(ids) != 1 {
		t.Fatalf("first pass created %d tasks, want 1", len(ids))
	}
	if got := openIDs(adapter); !slices.Equal(got, []string{"m-bad"}) {
		t.Fatalf("unacked = %v, want only the message whose task was not saved", got)
	}

	f.process(adapter, group)
	if got := f.aiCalls.Load(); got != 1 {
		t.Errorf("AI calls during backoff = %d, want 1", got)
	}
	if lastAck(t, adapter) {
		t.Error("group acked while a message waits for its retry")
	}

	repair()
	f.now = f.now.Add(2 * time.Minute)
	if ids := f.process(adapter, group); len(ids) != 1 {
		t.Errorf("retry created %d tasks, want only the failed one", len(ids))
	}
	if !lastAck(t, adapter) {
		t.Error("group not acked after a successful retry")
	}
	if got := countTasks(t, f.user.Email); got != 2 {
		t.Errorf("tasks = %d, want 2", got)
	}

	f.process(adapter, group)
	if got := f.aiCalls.Load(); got != 2 {
		t.Errorf("AI calls after completion = %d, want 2 (handled group must not be re-analyzed)", got)
	}
}

func TestPersistFailureGivesUpAfterBudget(t *testing.T) {
	f := newRetryFixture(t, "giveup@example.com")
	f.items = []map[string]any{newRawItem("m-bad", "Rotate the staging database credentials")}
	adapter := newAckRecorder()
	group := retryGroup()[1:]
	failTaskWrites(t, "INSERT", "Rotate%")

	passes := 0
	for ; passes < 50; passes++ {
		f.process(adapter, group)
		if lastAck(t, adapter) {
			break
		}
		f.now = f.now.Add(2 * time.Hour)
	}
	if passes == 0 || passes == 50 {
		t.Fatalf("gave up after %d passes, want a bounded number above zero", passes)
	}
}

func TestNewMessageDuringBackoffDoesNotSpendRetryBudget(t *testing.T) {
	f := newRetryFixture(t, "busy@example.com")
	f.items = []map[string]any{newRawItem("m-bad", "Rotate the staging database credentials")}
	adapter := newAckRecorder()
	group := retryGroup()[1:]
	repair := failTaskWrites(t, "INSERT", "Rotate%")
	f.process(adapter, group)

	for i := range 20 {
		group = append(group, types.RawMessage{ID: fmt.Sprintf("m-new-%d", i), ChannelID: "C1", Sender: "Alice", Text: "Thanks for the update", Timestamp: time.Now()})
		f.process(adapter, group)
	}
	if got := openIDs(adapter); !slices.Equal(got, []string{"m-bad"}) {
		t.Fatalf("unacked = %v, want m-bad still waiting", got)
	}

	repair()
	f.now = f.now.Add(2 * time.Minute)
	if ids := f.process(adapter, group); len(ids) != 1 || !lastAck(t, adapter) {
		t.Errorf("created %d tasks acked=%v, want the held task saved and acked", len(ids), lastAck(t, adapter))
	}
}

func TestRetryDoesNotRepeatUpdateOfPartlyFailedMessage(t *testing.T) {
	f := newRetryFixture(t, "mixed@example.com")
	ctx := context.Background()
	res, err := store.GetDB().ExecContext(ctx,
		`INSERT INTO messages (user_email, source, room, task, requester, source_ts, original_text, done, is_deleted)
		 VALUES (?, ?, 'room', 'Send the quarterly invoice to finance', 'Alice', 'm-seed', 'orig', 0, 0)`, f.user.Email, store.SourceWhatsApp)
	if err != nil {
		t.Fatalf("seed: %v", err)
	}
	seedID, _ := res.LastInsertId()
	update := newRawItem("m-bad", "Send the quarterly invoice to finance with the tax sheet")
	update["state"], update["id"] = "update", seedID
	f.items = []map[string]any{update, newRawItem("m-bad", "Rotate the staging database credentials")}
	if _, err := store.GetDB().ExecContext(ctx, `CREATE TABLE write_log (id INTEGER)`); err != nil {
		t.Fatalf("log table: %v", err)
	}
	if _, err := store.GetDB().ExecContext(ctx, `CREATE TRIGGER log_updates AFTER UPDATE ON messages WHEN NEW.source_ts = 'm-seed' BEGIN INSERT INTO write_log VALUES (NEW.id); END`); err != nil {
		t.Fatalf("log trigger: %v", err)
	}
	updates := func() (n int) {
		if err := store.GetDB().QueryRowContext(ctx, `SELECT COUNT(*) FROM write_log`).Scan(&n); err != nil {
			t.Fatalf("count updates: %v", err)
		}
		return n
	}
	adapter := newAckRecorder()
	group := retryGroup()[1:]
	group[0].Text = "Please send the quarterly invoice to finance with the tax sheet and rotate the staging database credentials"
	repair := failTaskWrites(t, "INSERT", "Rotate%")

	f.process(adapter, group)
	first := updates()
	if first == 0 || lastAck(t, adapter) {
		t.Fatalf("updates=%d acked=%v, want the update applied and the message held", first, lastAck(t, adapter))
	}
	repair()
	f.now = f.now.Add(2 * time.Minute)
	f.process(adapter, group)
	if got := updates(); got != first {
		t.Errorf("updates after retry = %d, want %d (no repeated append)", got, first)
	}
	if got := countTasks(t, f.user.Email); got != 2 || !lastAck(t, adapter) {
		t.Errorf("tasks=%d acked=%v, want 2 and acked", got, lastAck(t, adapter))
	}
}

func TestLegitimateDropIsAcked(t *testing.T) {
	bogus := store.MessageID(987654)
	tests := []struct {
		name  string
		items []map[string]any
	}{
		{"no items", []map[string]any{}},
		{"none state", []map[string]any{{"state": "none", "task": "", "source_ts": "m-ok"}}},
		{"resolve without a matching task", []map[string]any{{"state": "resolve", "id": bogus, "task": "Send the invoice", "source_ts": "m-ok"}}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := newRetryFixture(t, "drop@example.com")
			f.items = tc.items
			adapter := newAckRecorder()
			f.process(adapter, retryGroup())
			if !lastAck(t, adapter) {
				t.Error("a legitimate drop must be acked")
			}
			if got := countTasks(t, f.user.Email); got != 0 {
				t.Errorf("tasks = %d, want 0", got)
			}
		})
	}
}

func TestSlackPersistFailureHoldsChannelCursor(t *testing.T) {
	f := newRetryFixture(t, "slack-hold@example.com")
	f.items = []map[string]any{newRawItem("m-bad", "Rotate the staging database credentials")}
	group := retryGroup()[1:]
	repair := failTaskWrites(t, "INSERT", "Rotate%")

	scan := func() string {
		tracker := newSlackHeldTracker()
		f.process(&slackAdapter{ctx: context.Background(), sc: channels.NewSlackClient("fake"), chanOf: map[string]string{"m-bad": "C1"}, rooms: map[string]string{"room": "C1"}, tracker: tracker}, group)
		applySlackScanResults(context.Background(), map[string]map[string]string{f.user.Email: {"C1": "1700000200.000000"}}, tracker)
		return store.GetLastScan(f.user.Email, store.SourceSlack, "C1")
	}
	if got := scan(); got != "" {
		t.Fatalf("cursor advanced to %q past an unsaved task", got)
	}
	repair()
	f.now = f.now.Add(2 * time.Minute)
	if got := scan(); got == "" {
		t.Error("cursor still held after the retry succeeded")
	}
	if got := countTasks(t, f.user.Email); got != 1 {
		t.Errorf("tasks = %d, want 1", got)
	}
}

func TestOpenTaskLookupFailureHoldsWithoutCallingAI(t *testing.T) {
	f := newRetryFixture(t, "lookup@example.com")
	if _, err := store.GetDB().ExecContext(context.Background(), `DROP VIEW v_messages`); err != nil {
		t.Fatalf("drop view: %v", err)
	}
	adapter := newAckRecorder()
	f.process(adapter, retryGroup())
	if lastAck(t, adapter) || f.aiCalls.Load() != 0 {
		t.Errorf("acked=%v aiCalls=%d, want held without paying for AI", lastAck(t, adapter), f.aiCalls.Load())
	}
}

func TestThreadSweepHoldsReplyCursorOnPersistFailure(t *testing.T) {
	f := newRetryFixture(t, "sweep@example.com")
	f.items = []map[string]any{newRawItem("1700000100.000000", "Rotate the staging database credentials")}
	repair := failTaskWrites(t, "INSERT", "Rotate%")
	ctx := context.Background()
	const channel, thread, reply = "C1", "1700000000.000000", "1700000100.000000"
	if err := store.RegisterTargetedSlackThread(ctx, channel, thread, thread, f.user.Email); err != nil {
		t.Fatalf("register: %v", err)
	}
	orig := getConversationReplies
	t.Cleanup(func() { getConversationReplies = orig })
	getConversationReplies = func(*channels.SlackClient, *slack.GetConversationRepliesParameters) ([]slack.Message, error) {
		return []slack.Message{{Msg: slack.Msg{User: "U9", Timestamp: reply, Text: "Retry User please rotate the staging database credentials today"}}}, nil
	}
	lastTS := func() string {
		var ts string
		if err := store.GetDB().QueryRowContext(ctx, `SELECT last_reply_ts FROM slack_threads WHERE thread_ts = ?`, thread).Scan(&ts); err != nil {
			t.Fatalf("read cursor: %v", err)
		}
		return ts
	}
	meta := store.SlackThreadMeta{UserEmail: f.user.Email, ChannelID: channel, ThreadTS: thread, LastTS: thread, LastActivityTS: thread}
	idents := map[string]slackThreadIdentity{f.user.Email: {user: f.user, effAliases: []string{"Retry User"}}}
	sc := channels.NewSlackClient("fake")
	sweep := func() {
		var wg sync.WaitGroup
		defer wg.Wait()
		processSlackThreadGroup(ctx, sc, []store.SlackThreadMeta{meta}, "BOT", idents, &wg, newThreadReplyBudget())
	}

	sweep()
	if f.aiCalls.Load() == 0 {
		t.Fatal("reply never reached the AI; the test exercises nothing")
	}
	if got := lastTS(); got != thread {
		t.Fatalf("reply cursor = %q, want it held at %q", got, thread)
	}
	repair()
	f.now = f.now.Add(2 * time.Minute)
	sweep()
	if got := countTasks(t, f.user.Email); got != 1 {
		t.Errorf("tasks = %d, want 1", got)
	}
	if got := lastTS(); got != reply {
		t.Errorf("reply cursor = %q, want %q after a clean pass", got, reply)
	}
}
