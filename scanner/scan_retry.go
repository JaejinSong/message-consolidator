package scanner

import (
	"context"

	"message-consolidator/internal/ingestretry"
	"message-consolidator/logger"
	"message-consolidator/store"
	"message-consolidator/types"
)

// retryLedger remembers what earlier passes of a held cursor or replayed group already did.
var retryLedger = ingestretry.New()

// groupRetry scopes the ledger to one adapter and user. acker is nil on channels with no retry
// source (Telegram/LINE), where every method degrades to "first and only pass".
type groupRetry struct {
	acker  scanAcker
	source string
	email  string
}

func newGroupRetry(adapter ChannelAdapter, email string) groupRetry {
	acker, _ := adapter.(scanAcker)
	return groupRetry{acker: acker, source: adapter.Source(), email: email}
}

func (r groupRetry) enabled() bool { return r.acker != nil }

func (r groupRetry) key(m types.RawMessage) ingestretry.Key {
	return ingestretry.Key{Email: r.email, Source: r.source, Channel: r.acker.RetryChannel(m), MessageID: m.ID}
}

// takeOpen acks what needs no work now and returns the messages this pass must handle.
// Why: a held Slack cursor re-delivers the whole channel every cycle, and a message in backoff must
// keep waiting even when a new one arrives beside it.
func (r groupRetry) takeOpen(ctx context.Context, adapter ChannelAdapter, group []types.RawMessage) []types.RawMessage {
	if !r.enabled() {
		return group
	}
	var open, handled, waiting []types.RawMessage
	for _, m := range group {
		switch {
		case retryLedger.IsHandled(r.key(m)):
			handled = append(handled, m)
		case retryLedger.InBackoff(r.key(m)):
			waiting = append(waiting, m)
		default:
			open = append(open, m)
		}
	}
	r.ackSplit(ctx, adapter, handled, waiting)
	return open
}

// analysisGroup widens a due retry back to its whole group.
// Why: a short message may only read as a task next to its neighbours, so analyzing it alone could
// turn the retry into a silent drop; new messages alone need no such context.
func (r groupRetry) analysisGroup(group, open []types.RawMessage) []types.RawMessage {
	if r.hasFailed(open) {
		return group
	}
	return open
}

// openItems drops items of messages that were analyzed only as context.
func openItems(items []store.TodoItem, group, open []types.RawMessage) []store.TodoItem {
	isOpen := make(map[string]bool, len(open))
	for _, m := range open {
		isOpen[m.ID] = true
	}
	isContextOnly := make(map[string]bool)
	for _, m := range group {
		isContextOnly[m.ID] = !isOpen[m.ID]
	}
	out := make([]store.TodoItem, 0, len(items))
	for _, item := range items {
		if !isContextOnly[item.SourceTS] {
			out = append(out, item)
		}
	}
	return out
}

func (r groupRetry) ackSplit(ctx context.Context, adapter ChannelAdapter, done, pending []types.RawMessage) {
	if len(done) > 0 {
		ackGroup(ctx, adapter, r.email, done, true)
	}
	if len(pending) > 0 {
		ackGroup(ctx, adapter, r.email, pending, false)
	}
}

// hasFailed reports whether the group holds a message already proven actionable by an earlier pass.
func (r groupRetry) hasFailed(group []types.RawMessage) bool {
	if !r.enabled() {
		return false
	}
	for _, m := range group {
		if retryLedger.HasFailed(r.key(m)) {
			return true
		}
	}
	return false
}

// alreadyRouted reports whether an earlier pass persisted this item.
func (r groupRetry) alreadyRouted(m types.RawMessage, item store.TodoItem) bool {
	return r.enabled() && retryLedger.IsApplied(r.key(m), item)
}

// routedItem is one successfully persisted item of a scan pass.
type routedItem struct {
	msg  types.RawMessage
	item store.TodoItem
	id   store.MessageID
}

// rememberPartial records the items that succeeded inside messages that failed as a whole.
// Why after the loop: recording during it would skip a second item of the same pass aimed at the same task.
func (r groupRetry) rememberPartial(routed []routedItem, failed map[string]bool) {
	if !r.enabled() {
		return
	}
	for _, it := range routed {
		if failed[it.msg.ID] {
			retryLedger.RecordApplied(r.key(it.msg), it.item, it.id)
		}
	}
}

// settle acks a routed group message by message; a failed one stays unacked until its retry budget is spent.
func (r groupRetry) settle(ctx context.Context, adapter ChannelAdapter, group []types.RawMessage, failed map[string]bool) {
	if !r.enabled() {
		if len(failed) > 0 {
			logger.Errorf("[SCAN] %s: %d message(s) of %s lost, channel has no replay source", adapter.LogPrefix(), len(failed), r.email)
		}
		return
	}
	var done, pending []types.RawMessage
	for _, m := range group {
		switch {
		case !failed[m.ID]:
			done = append(done, m)
		case ctx.Err() != nil:
			// Why: an expired scan window says nothing about the item, so it must not consume the budget.
			pending = append(pending, m)
		case retryLedger.RecordFailure(r.key(m)):
			logger.Errorf("[SCAN] %s: giving up on message %s of %s after repeated persistence failures", adapter.LogPrefix(), m.ID, r.email)
			done = append(done, m)
		default:
			pending = append(pending, m)
		}
	}
	r.ackSplit(ctx, adapter, done, pending)
}
