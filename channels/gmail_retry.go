package channels

import (
	"context"
	"time"

	"message-consolidator/internal/ingestretry"
	"message-consolidator/logger"
	"message-consolidator/store"
	"message-consolidator/types"
)

const gmailMarkTimeout = 7 * time.Second

// gmailRetryLedger remembers what earlier passes of a held cursor already did with a message.
var gmailRetryLedger = ingestretry.New()

func gmailRetryKey(email, msgID string) ingestretry.Key {
	return ingestretry.Key{Email: email, Source: store.SourceGmail, MessageID: msgID}
}

// markGmailHandled durably closes a message so no later scan re-extracts it.
// Why detached from ctx: work finished just before the scan deadline must not be repeated.
func markGmailHandled(ctx context.Context, email, msgID string) {
	gmailRetryLedger.MarkHandled(gmailRetryKey(email, msgID))
	markCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), gmailMarkTimeout)
	defer cancel()
	if err := store.MarkAsProcessed(markCtx, store.GetDB(), email, msgID); err != nil {
		logger.Warnf("[GMAIL] MarkAsProcessed failed for %s msgID=%s: %v", email, msgID, err)
	}
}

type gmailRouteResult struct {
	newIDs  []store.MessageID
	created map[string]bool // by stored source_ts ("gmail-" prefix)
	failed  map[string]bool // by raw message id
}

// routeExtractedItems dispatches each guarded item/message pair to route in order.
func routeExtractedItems(ctx context.Context, email string, routed []routedExtractedItem, route taskStateRouter) gmailRouteResult {
	res := gmailRouteResult{created: map[string]bool{}, failed: map[string]bool{}}
	resultIDs := make([]store.MessageID, len(routed))
	succeeded := make([]bool, len(routed))
	for i, entry := range routed {
		msgID := entry.Item.SourceTS
		if gmailRetryLedger.IsApplied(gmailRetryKey(email, msgID), entry.Item) {
			res.created[entry.Msg.SourceTS] = true
			continue
		}
		id, err := route(ctx, store.GetDB(), email, entry.Item, entry.Msg)
		if err != nil {
			isRetryable := ingestretry.IsPersistFailure(entry.Item, err)
			logger.Errorf("[GMAIL] persist failed user=%s msgID=%s state=%s task=%q retryable=%v: %v",
				email, msgID, entry.Item.State, entry.Item.Task, isRetryable, err)
			res.failed[msgID] = res.failed[msgID] || isRetryable
			continue
		}
		resultIDs[i], succeeded[i] = id, true
		if id > 0 {
			res.newIDs = append(res.newIDs, id)
			res.created[entry.Msg.SourceTS] = true
		}
	}
	// Why after the loop: recording during it would skip a second item of the same pass aimed at the same task.
	for i, entry := range routed {
		if succeeded[i] && res.failed[entry.Item.SourceTS] {
			gmailRetryLedger.RecordApplied(gmailRetryKey(email, entry.Item.SourceTS), entry.Item, resultIDs[i])
		}
	}
	return res
}

// settleGmailBatch marks every finished message and returns them; ok=false means a failed one still
// needs a retry, so the scan cursor must hold.
func settleGmailBatch(ctx context.Context, email string, msgs []types.RawMessage, failed map[string]bool) (handled []types.RawMessage, ok bool) {
	ok = true
	for _, m := range msgs {
		if failed[m.ID] {
			// Why: an expired scan window says nothing about the item, so it must not consume the retry budget.
			if ctx.Err() != nil || !gmailRetryLedger.RecordFailure(gmailRetryKey(email, m.ID)) {
				ok = false
				continue
			}
			logger.Errorf("[GMAIL] giving up on message %s of %s after repeated persistence failures", m.ID, email)
		}
		markGmailHandled(ctx, email, m.ID)
		handled = append(handled, m)
	}
	return handled, ok
}

type gmailListedState int

const (
	gmailNeedsScan gmailListedState = iota
	gmailDone
	gmailHeld
)

// listedState classifies a listed message before the Get.
func listedState(ctx context.Context, email, msgID string) gmailListedState {
	key := gmailRetryKey(email, msgID)
	processed, err := store.IsProcessed(ctx, store.GetDB(), email, msgID)
	switch {
	case err != nil:
		logger.Warnf("[GMAIL] processed lookup failed for %s msgID=%s: %v", email, msgID, err)
		return gmailHeld
	case processed:
		return gmailDone
	case gmailRetryLedger.IsHandled(key):
		// Why: handled but unmarked means the earlier durable mark failed; repeat only the mark.
		markGmailHandled(ctx, email, msgID)
		return gmailDone
	case gmailRetryLedger.InBackoff(key):
		return gmailHeld
	}
	return gmailNeedsScan
}
