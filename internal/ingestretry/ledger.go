// Package ingestretry keeps scan retries from repeating work that already succeeded.
// Why: a held cursor or an unacked group is re-analyzed as a whole, so without a record of what
// was already applied a single failed write would re-append and re-resolve its neighbours.
package ingestretry

import (
	"database/sql"
	"errors"
	"fmt"
	"sync"
	"time"

	"message-consolidator/store"
)

const (
	// maxFailures and baseBackoff give a failing message about an hour of doubling retries.
	maxFailures = 7
	baseBackoff = 61 * time.Second
	entryTTL    = 24 * time.Hour
	pruneEvery  = 59 * time.Minute
)

// Key identifies one source message within one retry domain of one user.
type Key struct {
	Email     string
	Source    string
	Channel   string
	MessageID string
}

type entry struct {
	handled    bool
	dispatched bool
	failures   int
	retryAt    time.Time
	touched    time.Time
	applied    map[string]bool
}

// Ledger is process-local: after a restart only the DB-level guards (unique source_ts) remain.
type Ledger struct {
	mu        sync.Mutex
	entries   map[Key]*entry
	nextPrune time.Time
	now       func() time.Time
}

func New() *Ledger { return NewWithClock(time.Now) }

func NewWithClock(now func() time.Time) *Ledger {
	return &Ledger{entries: make(map[Key]*entry), nextPrune: now().Add(pruneEvery), now: now}
}

// lookup returns the entry or nil. Why it refreshes touched: a message still being retried must not age out.
func (l *Ledger) lookup(k Key) *entry {
	e := l.entries[k]
	if e != nil {
		e.touched = l.now()
	}
	return e
}

func (l *Ledger) ensure(k Key) *entry {
	if e := l.lookup(k); e != nil {
		return e
	}
	l.pruneLocked()
	e := &entry{touched: l.now(), applied: make(map[string]bool)}
	l.entries[k] = e
	return e
}

func (l *Ledger) pruneLocked() {
	now := l.now()
	if now.Before(l.nextPrune) {
		return
	}
	l.nextPrune = now.Add(pruneEvery)
	for k, e := range l.entries {
		if now.Sub(e.touched) > entryTTL {
			delete(l.entries, k)
		}
	}
}

// MarkHandled records that every item of the message reached a terminal state.
func (l *Ledger) MarkHandled(k Key) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.ensure(k).handled = true
}

func (l *Ledger) IsHandled(k Key) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	e := l.lookup(k)
	return e != nil && e.handled
}

// ClaimDispatch reports true only for the first caller per message.
func (l *Ledger) ClaimDispatch(k Key) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	e := l.ensure(k)
	if e.dispatched {
		return false
	}
	e.dispatched = true
	return true
}

// RecordFailure counts one failed pass and reports whether the retry budget is now spent.
func (l *Ledger) RecordFailure(k Key) (gaveUp bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	e := l.ensure(k)
	e.failures++
	if e.failures >= maxFailures {
		return true
	}
	e.retryAt = l.now().Add(baseBackoff << (e.failures - 1))
	return false
}

// HasFailed reports whether an earlier pass failed to persist part of the message.
func (l *Ledger) HasFailed(k Key) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	e := l.lookup(k)
	return e != nil && e.failures > 0
}

// InBackoff reports whether a failed message is still waiting for its next attempt.
func (l *Ledger) InBackoff(k Key) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	e := l.lookup(k)
	return e != nil && !e.handled && l.now().Before(e.retryAt)
}

// RecordApplied remembers an item that succeeded inside a message that failed as a whole.
func (l *Ledger) RecordApplied(k Key, item store.TodoItem, resultID store.MessageID) {
	l.mu.Lock()
	defer l.mu.Unlock()
	e := l.ensure(k)
	e.applied[appliedKey(item)] = true
	// Why: the created task is in the AI's context on retry, which then re-proposes it as an update.
	if stateOf(item) == "new" && resultID != 0 {
		e.applied[transitionKey("update", resultID)] = true
	}
}

func (l *Ledger) IsApplied(k Key, item store.TodoItem) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	e := l.lookup(k)
	return e != nil && e.applied[appliedKey(item)]
}

func stateOf(item store.TodoItem) string {
	if item.Status != "" {
		return item.Status
	}
	return item.State
}

func appliedKey(item store.TodoItem) string {
	if item.ID == nil || stateOf(item) == "new" {
		return stateOf(item)
	}
	return transitionKey(stateOf(item), *item.ID)
}

func transitionKey(state string, id store.MessageID) string {
	return fmt.Sprintf("%s:%d", state, id)
}

// IsPersistFailure separates a failed write from a proposal that can never be written.
// Why: a transition without a target, or onto a row that no longer exists, fails identically on every retry.
func IsPersistFailure(item store.TodoItem, err error) bool {
	if err == nil || errors.Is(err, sql.ErrNoRows) {
		return false
	}
	return stateOf(item) == "new" || item.ID != nil
}
