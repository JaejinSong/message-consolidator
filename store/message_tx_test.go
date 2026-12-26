package store

import (
	"context"
	"database/sql"
	"errors"
	"message-consolidator/config"
	"message-consolidator/internal/testutil"
	"path/filepath"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	"modernc.org/sqlite"
)

var commitProbe atomic.Pointer[func()]

func init() {
	// Why: the commit hook is the only deterministic point after a write closure returned but before its commit is visible.
	sqlite.RegisterConnectionHook(func(c sqlite.ExecQuerierContext, _ string) error {
		hooker, ok := c.(sqlite.HookRegisterer)
		if !ok {
			return errors.New("sqlite connection does not support commit hooks")
		}
		hooker.RegisterCommitHook(func() int32 {
			if probe := commitProbe.Swap(nil); probe != nil {
				(*probe)()
			}
			return 0
		})
		return nil
	})
}

func armCommitProbe(t *testing.T, fn func()) {
	t.Helper()
	commitProbe.Store(&fn)
	t.Cleanup(func() { commitProbe.Store(nil) })
}

// Why: in-memory test mode has a single connection, so a refresh during a commit needs a file DB and a real pool.
func setupFileDB(t *testing.T) {
	t.Helper()
	ResetForTest()
	TestDSN = "file:" + filepath.Join(t.TempDir(), "tx.db") + "?_pragma=busy_timeout(10000)"
	if err := InitDB(context.Background(), &config.Config{}); err != nil {
		t.Fatalf("init: %v", err)
	}
	t.Cleanup(ResetForTest)
	GetDB().SetMaxOpenConns(4)
}

const txTestRoom = "Tx-Room"

type txFixture struct {
	email                        string
	active, other, done, deleted MessageID
	excluded, closable           MessageID
}

func seedTxFixture(t *testing.T) txFixture {
	t.Helper()
	f := txFixture{email: testutil.RandomEmail("tx")}
	insert := func(task, setSQL string) MessageID {
		res, err := GetDB().Exec(
			"INSERT INTO messages (user_email, source, room, task, original_text, source_ts, assignee, subtasks) VALUES (?, 'slack', ?, ?, 'orig', ?, 'someone', '[{\"task\":\"s\",\"done\":false}]')",
			f.email, txTestRoom, task, testutil.RandomTS(task))
		if err != nil {
			t.Fatalf("seed %s: %v", task, err)
		}
		id, _ := res.LastInsertId()
		if setSQL != "" {
			if _, err := GetDB().Exec("UPDATE messages SET "+setSQL+" WHERE id = ?", id); err != nil {
				t.Fatalf("seed state %s: %v", task, err)
			}
		}
		return MessageID(id)
	}
	const candidate = `metadata = '{"completion_candidate":{"status":"pending","source_link":"l"},"exclusion_candidate":{"status":"pending"}}'`
	f.active = insert("active", candidate)
	f.other = insert("other", "")
	f.done = insert("done", "done = 1, completed_at = '2020-01-01 00:00:00'")
	f.deleted = insert("deleted", "is_deleted = 1")
	f.excluded = insert("excluded", "excluded_at = CURRENT_TIMESTAMP")
	f.closable = insert("closable", `subtasks = '[{"task":"s","done":true}]'`)
	return f
}

func warmCaches(t *testing.T, email string) {
	t.Helper()
	ctx := context.Background()
	if err := RefreshCache(ctx, email); err != nil {
		t.Errorf("refresh active: %v", err)
	}
	if err := RefreshArchiveCache(ctx, email); err != nil {
		t.Errorf("refresh archive: %v", err)
	}
}

func readBothLists(t *testing.T, email string) (active, archived []ConsolidatedMessage) {
	t.Helper()
	ctx := context.Background()
	active, err := GetMessages(ctx, email)
	if err != nil {
		t.Fatalf("active: %v", err)
	}
	archived, _, err = GetArchivedMessagesFiltered(ctx, ArchiveFilter{Email: email, Limit: 50})
	if err != nil {
		t.Fatalf("archive: %v", err)
	}
	return active, archived
}

func assertListsMatchDB(t *testing.T, email string) {
	t.Helper()
	gotActive, gotArchived := readBothLists(t, email)
	InvalidateCache(email)
	wantActive, wantArchived := readBothLists(t, email)
	if !reflect.DeepEqual(gotActive, wantActive) {
		t.Errorf("stale active list:\n got %+v\nwant %+v", gotActive, wantActive)
	}
	if !reflect.DeepEqual(gotArchived, wantArchived) {
		t.Errorf("stale archive list:\n got %+v\nwant %+v", gotArchived, wantArchived)
	}
}

type messageWrite struct {
	name string
	run  func(ctx context.Context, q Querier, f txFixture) error
}

// querierWrites lists every exported messages write that accepts a Querier.
func querierWrites() []messageWrite {
	when := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	return []messageWrite{
		{"SaveMessage", func(ctx context.Context, q Querier, f txFixture) error {
			_, _, err := SaveMessage(ctx, q, ConsolidatedMessage{UserEmail: f.email, Source: "slack", Room: "Elsewhere", SourceTS: "save-1", Task: "brand new row"})
			return err
		}},
		{"UpdateTaskText", func(ctx context.Context, q Querier, f txFixture) error {
			return UpdateTaskText(ctx, q, f.email, f.active, "edited")
		}},
		{"UpdateMessageCorrection", func(ctx context.Context, q Querier, f txFixture) error {
			return UpdateMessageCorrection(ctx, q, f.email, f.active, UpdateMessageCorrectionFields{Task: nullString("corrected")})
		}},
		{"UpdateMessageCategory", func(ctx context.Context, q Querier, f txFixture) error {
			return UpdateMessageCategory(ctx, q, f.email, f.active, "PROMISE")
		}},
		{"UpdateTaskAssignee", func(ctx context.Context, q Querier, f txFixture) error {
			return UpdateTaskAssignee(ctx, q, f.email, f.active, "bob")
		}},
		{"UpdateTaskSourceChannels", func(ctx context.Context, q Querier, f txFixture) error {
			return UpdateTaskSourceChannels(ctx, q, f.email, f.active, []string{"slack", "gmail"})
		}},
		{"UpdateTaskAssigneeAndAssignedAt", func(ctx context.Context, q Querier, f txFixture) error {
			return UpdateTaskAssigneeAndAssignedAt(ctx, q, f.email, f.active, "bob", when)
		}},
		{"UpdateTaskFullAppend", func(ctx context.Context, q Querier, f txFixture) error {
			return UpdateTaskFullAppend(ctx, q, f.email, txTestRoom, f.active, "appended title", "more")
		}},
		{"UpdateTaskFullAppend on done task", func(ctx context.Context, q Querier, f txFixture) error {
			return UpdateTaskFullAppend(ctx, q, f.email, txTestRoom, f.done, "appended title", "more")
		}},
		{"AppendOriginalText", func(ctx context.Context, q Querier, f txFixture) error {
			return AppendOriginalText(ctx, q, f.email, txTestRoom, f.active, "more")
		}},
		{"AppendOriginalText on done task", func(ctx context.Context, q Querier, f txFixture) error {
			return AppendOriginalText(ctx, q, f.email, txTestRoom, f.done, "reminder")
		}},
		{"MarkMessageDone true", func(ctx context.Context, q Querier, f txFixture) error {
			return MarkMessageDone(ctx, q, f.email, f.active, true)
		}},
		{"MarkMessageDone false", func(ctx context.Context, q Querier, f txFixture) error {
			return MarkMessageDone(ctx, q, f.email, f.done, false)
		}},
		{"UpdateSubtaskStatus", func(ctx context.Context, q Querier, f txFixture) error {
			return UpdateSubtaskStatus(ctx, q, f.email, f.active, 0, true)
		}},
		{"MarkMessageDoneIfAllSubtasksDone", func(ctx context.Context, q Querier, f txFixture) error {
			return MarkMessageDoneIfAllSubtasksDone(ctx, q, f.email, f.closable)
		}},
		{"UpdateSubtasks on done task", func(ctx context.Context, q Querier, f txFixture) error {
			return UpdateSubtasks(ctx, q, f.email, f.done, []Subtask{{Task: "s", Done: true}})
		}},
		{"AddCompletionCandidate", func(ctx context.Context, q Querier, f txFixture) error {
			return AddCompletionCandidate(ctx, q, f.email, f.other, CompletionCandidate{Status: "pending"})
		}},
		{"DismissCompletionCandidate", func(ctx context.Context, q Querier, f txFixture) error {
			return DismissCompletionCandidate(ctx, q, f.email, f.active)
		}},
		{"DeleteMessages", func(ctx context.Context, q Querier, f txFixture) error {
			return DeleteMessages(ctx, q, f.email, []MessageID{f.active})
		}},
		{"HardDeleteMessages", func(ctx context.Context, q Querier, f txFixture) error {
			return HardDeleteMessages(ctx, q, f.email, []MessageID{f.deleted})
		}},
		{"RestoreMessages", func(ctx context.Context, q Querier, f txFixture) error {
			return RestoreMessages(ctx, q, f.email, []MessageID{f.deleted})
		}},
		{"ProposeExclusionCandidate", func(ctx context.Context, q Querier, f txFixture) error {
			return ProposeExclusionCandidate(ctx, q, f.email, f.other, ExclusionCandidate{Status: "pending"})
		}},
		{"DismissExclusionCandidate", func(ctx context.Context, q Querier, f txFixture) error {
			return DismissExclusionCandidate(ctx, q, f.email, f.active)
		}},
		{"ConfirmExclusion", func(ctx context.Context, q Querier, f txFixture) error {
			return ConfirmExclusion(ctx, q, f.email, f.active)
		}},
		{"RestoreExcluded", func(ctx context.Context, q Querier, f txFixture) error {
			return RestoreExcluded(ctx, q, f.email, f.excluded)
		}},
		{"AutoRestoreIfExcluded", func(ctx context.Context, q Querier, f txFixture) error {
			_, err := AutoRestoreIfExcluded(ctx, q, f.email, f.excluded)
			return err
		}},
	}
}

// globalWrites lists the messages writes that always use the global DB.
func globalWrites() []messageWrite {
	return []messageWrite{
		{"UpdateTaskAssigneesBatch", func(ctx context.Context, _ Querier, f txFixture) error {
			return UpdateTaskAssigneesBatch(ctx, f.email, map[MessageID]string{f.active: "bob", f.done: "bob"})
		}},
		{"MergeTasksWithTitle", func(ctx context.Context, _ Querier, f txFixture) error {
			return MergeTasksWithTitle(ctx, f.email, []MessageID{f.other}, f.active, "merged")
		}},
		{"MarkReminded", func(ctx context.Context, _ Querier, f txFixture) error {
			return MarkReminded(ctx, f.email, f.other, "{}", "24h", time.Now())
		}},
		{"RenameRoom", func(ctx context.Context, _ Querier, f txFixture) error {
			_, err := RenameRoom(ctx, f.email, "slack", txTestRoom, "Renamed")
			return err
		}},
		{"ArchiveOldTasks", func(ctx context.Context, _ Querier, _ txFixture) error {
			return ArchiveOldTasks(ctx)
		}},
	}
}

func TestMessageWrites_RefreshDuringCommitLeavesNoStaleData(t *testing.T) {
	setupFileDB(t)
	for _, w := range append(querierWrites(), globalWrites()...) {
		t.Run(w.name, func(t *testing.T) {
			// Arrange
			f := seedTxFixture(t)
			warmCaches(t, f.email)
			fired := false
			armCommitProbe(t, func() {
				fired = true
				warmCaches(t, f.email)
			})

			// Act
			if err := w.run(context.Background(), GetDB(), f); err != nil {
				t.Fatalf("write: %v", err)
			}

			// Assert
			if !fired {
				t.Fatal("commit probe never fired; the race was not exercised")
			}
			assertListsMatchDB(t, f.email)
		})
	}
}

func TestMessageWrites_CallerTxOwnsInvalidation(t *testing.T) {
	setupFileDB(t)
	for _, w := range querierWrites() {
		t.Run(w.name, func(t *testing.T) {
			// Arrange
			f := seedTxFixture(t)
			ctx := context.Background()
			tx, err := GetDB().BeginTx(ctx, nil)
			if err != nil {
				t.Fatalf("begin: %v", err)
			}
			defer func() { _ = tx.Rollback() }()
			warmCaches(t, f.email)

			// Act
			if err := w.run(ctx, tx, f); err != nil {
				t.Fatalf("write: %v", err)
			}
			if err := tx.Rollback(); err != nil {
				t.Fatalf("rollback: %v", err)
			}

			// Assert
			if active, archive := cacheState(f.email); !active || !archive {
				t.Errorf("rolled-back write dropped a valid cache: active=%v archive=%v", active, archive)
			}
			assertListsMatchDB(t, f.email)
		})
	}
}

func TestExclusion_SecondStatementFailureRollsBackBoth(t *testing.T) {
	tests := []struct {
		name         string
		run          func(ctx context.Context, f txFixture) error
		id           func(f txFixture) MessageID
		wantExcluded bool
	}{
		{"ConfirmExclusion", func(ctx context.Context, f txFixture) error {
			return ConfirmExclusion(ctx, GetDB(), f.email, f.active)
		}, func(f txFixture) MessageID { return f.active }, false},
		{"RestoreExcluded", func(ctx context.Context, f txFixture) error {
			return RestoreExcluded(ctx, GetDB(), f.email, f.excluded)
		}, func(f txFixture) MessageID { return f.excluded }, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			setupFileDB(t)
			f := seedTxFixture(t)
			// Why: only the second statement of each pair writes metadata.
			if _, err := GetDB().Exec(`CREATE TRIGGER test_fail_metadata BEFORE UPDATE OF metadata ON messages BEGIN SELECT RAISE(ABORT, 'second statement failed'); END`); err != nil {
				t.Fatalf("trigger: %v", err)
			}
			warmCaches(t, f.email)

			// Act
			err := tt.run(context.Background(), f)

			// Assert
			if err == nil {
				t.Fatal("expected the second statement to fail")
			}
			var excluded bool
			if err := GetDB().QueryRow("SELECT excluded_at IS NOT NULL FROM messages WHERE id = ?", int64(tt.id(f))).Scan(&excluded); err != nil {
				t.Fatalf("read: %v", err)
			}
			if excluded != tt.wantExcluded {
				t.Errorf("excluded = %v, want %v (first statement must roll back)", excluded, tt.wantExcluded)
			}
			if active, archive := cacheState(f.email); !active || !archive {
				t.Errorf("rollback dropped a valid cache: active=%v archive=%v", active, archive)
			}
		})
	}
}

func TestRunMessageTx_OwnedTxRetriesLockError(t *testing.T) {
	for name, q := range map[string]func() Querier{
		"nil querier": func() Querier { return nil },
		"db querier":  func() Querier { return GetDB() },
	} {
		t.Run(name, func(t *testing.T) {
			// Arrange
			setupFileDB(t)
			f := seedTxFixture(t)
			armLockOnceTrigger(t, `CREATE TRIGGER test_lock_task BEFORE UPDATE OF task ON messages BEGIN SELECT test_lock_once(); END`)

			// Act
			err := UpdateTaskText(context.Background(), q(), f.email, f.active, "after retry")

			// Assert
			if err != nil {
				t.Fatalf("UpdateTaskText: %v", err)
			}
			if got := lockOnceCalls.Load(); got != 1 {
				t.Fatalf("injected lock errors = %d, want 1", got)
			}
			var task string
			if err := GetDB().QueryRow("SELECT task FROM messages WHERE id = ?", int64(f.active)).Scan(&task); err != nil {
				t.Fatalf("read: %v", err)
			}
			if task != "after retry" {
				t.Errorf("task = %q, want %q", task, "after retry")
			}
		})
	}
}

func TestRenameRoom_VisibleInCachesAndNoOpKeepsThem(t *testing.T) {
	// Arrange
	setupFileDB(t)
	f := seedTxFixture(t)
	ctx := context.Background()
	warmCaches(t, f.email)

	// Act + Assert: no matching rows leaves the caches valid
	if moved, err := RenameRoom(ctx, f.email, "slack", "No-Such-Room", "X"); err != nil || moved != 0 {
		t.Fatalf("no-op rename: moved=%d err=%v", moved, err)
	}
	if active, archive := cacheState(f.email); !active || !archive {
		t.Errorf("no-op rename dropped caches: active=%v archive=%v", active, archive)
	}

	// Act + Assert: a real rename shows in both lists
	if moved, err := RenameRoom(ctx, f.email, "slack", txTestRoom, "Renamed"); err != nil || moved == 0 {
		t.Fatalf("rename: moved=%d err=%v", moved, err)
	}
	active, archived := readBothLists(t, f.email)
	if len(active) == 0 || len(archived) == 0 {
		t.Fatalf("lists empty: active=%d archived=%d", len(active), len(archived))
	}
	for _, m := range append(active, archived...) {
		if m.Room != "Renamed" {
			t.Errorf("task %d room = %q, want Renamed", m.ID, m.Room)
		}
	}
}

func isDeletedInArchive(t *testing.T, f txFixture) bool {
	t.Helper()
	_, archived := readBothLists(t, f.email)
	for _, m := range archived {
		if m.ID == f.done {
			return m.IsDeleted
		}
	}
	t.Fatalf("task %d missing from archive list", f.done)
	return false
}

func TestArchiveOldTasks_InvalidatesEveryCachedUser(t *testing.T) {
	t.Run("initialised archive cache of a user absent from the users table", func(t *testing.T) {
		setupFileDB(t)
		f := seedTxFixture(t)
		warmCaches(t, f.email)

		if err := ArchiveOldTasks(context.Background()); err != nil {
			t.Fatalf("archive: %v", err)
		}
		if !isDeletedInArchive(t, f) {
			t.Error("archive cache still shows the pre-archive row")
		}
	})

	t.Run("refresh in flight for a user that was never invalidated", func(t *testing.T) {
		setupFileDB(t)
		f := seedTxFixture(t)
		ctx := context.Background()
		setPublishHook(t, func() {
			refreshPublishHook = nil
			if err := ArchiveOldTasks(ctx); err != nil {
				t.Errorf("archive: %v", err)
			}
		})

		if err := RefreshArchiveCache(ctx, f.email); err != nil {
			t.Fatalf("refresh: %v", err)
		}
		if !isDeletedInArchive(t, f) {
			t.Error("in-flight refresh published the pre-archive row")
		}
	})
}

func TestRunMessageTx_RollbackKeepsCache(t *testing.T) {
	// Arrange
	setupFileDB(t)
	f := seedTxFixture(t)
	ctx := context.Background()
	warmCaches(t, f.email)
	sentinel := errors.New("rollback")

	// Act
	err := RunMessageTx(ctx, GetDB(), f.email, func(q Querier) error {
		if _, ok := q.(*sql.Tx); !ok {
			t.Errorf("closure got %T, want *sql.Tx", q)
		}
		if err := MarkMessageDone(ctx, q, f.email, f.active, true); err != nil {
			return err
		}
		return sentinel
	})

	// Assert
	if !errors.Is(err, sentinel) {
		t.Fatalf("err = %v, want sentinel", err)
	}
	if active, archive := cacheState(f.email); !active || !archive {
		t.Errorf("rollback dropped a valid cache: active=%v archive=%v", active, archive)
	}
}

func TestRunMessageTx_PanicReleasesConnection(t *testing.T) {
	// Arrange: one connection, so a leaked tx blocks every later query
	setupStoreTestDB(t)
	f := seedTxFixture(t)
	GetDB().SetMaxOpenConns(1)
	warmCaches(t, f.email)
	// Why: the tx context never expires, otherwise its cancellation would hide the leak.
	txCtx := context.Background()
	ctx, cancel := context.WithTimeout(txCtx, 5*time.Second)
	defer cancel()

	// Act
	recovered := func() (r any) { // any: recover's own type
		defer func() { r = recover() }()
		_ = RunMessageTx(txCtx, GetDB(), f.email, func(q Querier) error {
			if err := MarkMessageDone(txCtx, q, f.email, f.active, true); err != nil {
				t.Errorf("mark done: %v", err)
			}
			var none []error
			return none[len(f.email)]
		})
		return nil
	}()

	// Assert
	if recovered == nil {
		t.Fatal("the panic must reach the caller")
	}
	var done bool
	if err := GetDB().QueryRowContext(ctx, "SELECT done FROM messages WHERE id = ?", int64(f.active)).Scan(&done); err != nil {
		t.Fatalf("connection unusable after panic: %v", err)
	}
	if done {
		t.Error("write from the panicked tx must roll back")
	}
	if active, archive := cacheState(f.email); !active || !archive {
		t.Errorf("rollback dropped a valid cache: active=%v archive=%v", active, archive)
	}
}

func TestCloseTargetedThread_ResolvedFlagVisibleInCaches(t *testing.T) {
	// Arrange
	setupFileDB(t)
	f := seedTxFixture(t)
	const threadTS = "thread-close-1"
	if _, err := GetDB().Exec("UPDATE messages SET source_ts = ? WHERE id = ?", threadTS, int64(f.other)); err != nil {
		t.Fatalf("seed thread: %v", err)
	}
	warmCaches(t, f.email)

	// Act
	if err := CloseTargetedThread(context.Background(), "C1", threadTS, f.email); err != nil {
		t.Fatalf("close: %v", err)
	}

	// Assert
	active, _ := readBothLists(t, f.email)
	found := false
	for _, m := range active {
		if m.ID == f.other {
			found = true
			if !ParseMetadata(string(m.Metadata)).Has("slack_thread_resolved") {
				t.Errorf("active list metadata = %s, want slack_thread_resolved", m.Metadata)
			}
		}
	}
	if !found {
		t.Fatalf("task %d missing from active list", f.other)
	}
	assertListsMatchDB(t, f.email)
}
