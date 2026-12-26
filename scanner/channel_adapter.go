// Package scanner — shared driver for real-time channel scanners (WhatsApp/Telegram).
// WhatsApp and Telegram run the same pipeline (buffer drain → per-room lock → AI batch
// extraction → item save → async translation); only payload formatting, sender
// resolution, and 1:1-vs-group detection differ per channel. ChannelAdapter is the
// seam that keeps channel-specific concerns out of the shared driver.
package scanner

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/errgroup"

	"message-consolidator/ai"
	"message-consolidator/ai/core"
	"message-consolidator/internal/ingestretry"
	"message-consolidator/internal/safego"
	"message-consolidator/logger"
	"message-consolidator/services"
	"message-consolidator/store"
	"message-consolidator/types"
)

// ChannelAdapter — 단일 channel 단위(WhatsApp/Telegram/Slack)로 작용하는 polymorphism 계약.
// 메서드 9개 사유: 공유 드라이버(scanChannel/processChannelRoom/processChannelGroup) 3단계가 각 단계마다
// 채널별 식별/조회/payload 빌드 메서드를 혼용해서 호출하므로 reader/writer 등으로 분할하면 모든 구현체가
// 결국 합쳐진 슈퍼셋을 구현하게 되어 분할이 실효 없음.
type ChannelAdapter interface {
	Source() string
	LogPrefix() string
	PopMessages(ctx context.Context, email string) map[string][]types.RawMessage
	GetGroupName(email, roomKey string) string
	Is1To1(roomKey string) bool
	BuildPayload(user store.User, aliases []string, msgs []types.RawMessage) (string, map[string]types.RawMessage)
	Enrich(roomKey, payload string, ts time.Time) (*types.EnrichedMessage, error)
	IsFromMe(m types.RawMessage, user store.User) bool
	Mentions(m types.RawMessage) []string
}

// errGClientUnavailable marks the room-level bail when deps.gClient never got initialized;
// every message in the room is unprocessed and must stay eligible for replay.
var errGClientUnavailable = errors.New("scanner: AI client unavailable")

// groupOutcome maps a scanned group's terminal state to the ack decision: ok=true is
// safe to mark processed (never replayed again), ok=false should stay eligible for
// replay. isNoise short-circuits true (filtered groups are a valid terminal state);
// otherwise an enrichment error is always ok=false, and an AI error is ok=true only
// when the envelope fallback produced at least one usable candidate.
func groupOutcome(isNoise bool, enrichErr error, aiErr error, fallbackCount int) bool {
	if isNoise {
		return true
	}
	if enrichErr != nil {
		return false
	}
	if aiErr != nil {
		return fallbackCount > 0
	}
	return true
}

// ackGroup reports a group's scan outcome to adapters that implement scanAcker. ok=true also marks
// the messages handled, so a cursor held for another group does not process them twice.
// Why: Telegram/other adapters have no durable log to reconcile against, so the
// type assertion keeps them unaffected.
func ackGroup(ctx context.Context, adapter ChannelAdapter, email string, msgs []types.RawMessage, ok bool) {
	acker, isAcker := adapter.(scanAcker)
	if !isAcker {
		return
	}
	ids := make([]string, len(msgs))
	retry := newGroupRetry(adapter, email)
	for i, m := range msgs {
		ids[i] = m.ID
		if ok {
			retryLedger.MarkHandled(retry.key(m))
		}
	}
	acker.AckScanned(ctx, email, ids, ok)
}

func scanChannel(ctx context.Context, user store.User, aliases []string, language string, wg *sync.WaitGroup, adapter ChannelAdapter) []store.MessageID {
	buffer := adapter.PopMessages(ctx, user.Email)
	if len(buffer) == 0 {
		return nil
	}

	var mu sync.Mutex
	var newIDs []store.MessageID
	var eg errgroup.Group

	for roomKey, msgs := range buffer {
		k, m := roomKey, msgs
		eg.Go(func() error {
			defer safego.Recover("scan-" + adapter.Source() + "-" + k)
			ids := processChannelRoom(ctx, user, aliases, k, m, language, wg, adapter)
			mu.Lock()
			newIDs = append(newIDs, ids...)
			mu.Unlock()
			return nil
		})
	}
	_ = eg.Wait()
	triggerAsyncTranslation(ctx, user.Email, newIDs, wg)
	return newIDs
}

func processChannelRoom(ctx context.Context, user store.User, aliases []string, roomKey string, msgs []types.RawMessage, language string, wg *sync.WaitGroup, adapter ChannelAdapter) []store.MessageID {
	lockKey := deps.roomLockSvc.GetRoomKey(user.Email, adapter.Source(), roomKey)
	lock := deps.roomLockSvc.AcquireLock(lockKey)
	lock.Lock()
	defer lock.Unlock()

	groupName := adapter.GetGroupName(user.Email, roomKey)
	repairLegacyRoomName(ctx, user.Email, adapter, roomKey, groupName)
	msgGroups := core.GroupMessagesByTime(msgs, cfg.MessageBatchWindow)

	if deps.gClient == nil {
		logger.Errorf("[SCAN] %s: deps.gClient not initialized; scanner.Init may have failed", adapter.LogPrefix())
		ackGroup(ctx, adapter, user.Email, msgs, groupOutcome(false, errGClientUnavailable, nil, 0))
		return nil
	}

	triggerOutgoingCompletions(ctx, msgs, user, adapter, groupName)

	var allIDs []store.MessageID
	for _, group := range msgGroups {
		ids := processChannelGroup(ctx, user, aliases, roomKey, groupName, group, deps.gClient, language, wg, adapter)
		if len(ids) > 0 {
			allIDs = append(allIDs, ids...)
		}
	}
	return allIDs
}

// repairLegacyRoomName migrates history off a resolved room's older label, once per room. Why
// here: the driver is the only place holding both the room key and the freshly resolved name,
// and doing it on the scan path means each conversation self-heals as soon as it is active
// again. Idempotent - the second pass matches no rows.
func repairLegacyRoomName(ctx context.Context, email string, adapter ChannelAdapter, roomKey, groupName string) {
	renamer, ok := adapter.(RoomRenamer)
	if !ok || groupName == "" {
		return
	}
	legacy := renamer.LegacyRoomName(roomKey)
	if legacy == "" || legacy == groupName {
		return
	}
	moved, err := store.RenameRoom(ctx, email, adapter.Source(), legacy, groupName)
	if err != nil {
		logger.Warnf("[SCAN] %s: room rename %q -> %q failed: %v", adapter.LogPrefix(), legacy, groupName, err)
		return
	}
	if moved > 0 {
		logger.Infof("[SCAN] %s: moved %d rows from room %q to %q", adapter.LogPrefix(), moved, legacy, groupName)
	}
}

// dispatchKind classifies how a message feeds the completion pipeline.
type dispatchKind int

const (
	dispatchNone dispatchKind = iota
	// dispatchThreaded is a fromMe quoted reply — same-thread completion/update signal.
	dispatchThreaded
	// dispatchCrossChannel is any message (fromMe or counterparty) carrying a plain
	// completion signal outside a reply chain — confirm-first candidate matching only.
	dispatchCrossChannel
)

// completionDispatchKind classifies a raw message for the outgoing-completion pipeline:
// a fromMe quoted reply is threaded (ProcessPotentialCompletion); any message carrying
// a completion signal is cross-channel (ProcessCrossChannelSignal, confirm-first only).
func completionDispatchKind(m types.RawMessage, user store.User, adapter ChannelAdapter) dispatchKind {
	// Why: the first live pass already dispatched completion for this message; re-dispatch
	// on replay can run fallback extraction on a thread its own first pass closed and
	// create a duplicate task — extraction on replay still emits resolve/update for open tasks.
	if m.IsReplay {
		return dispatchNone
	}
	if adapter.IsFromMe(m, user) && m.ReplyToID != "" {
		return dispatchThreaded
	}
	if services.HasCompletionSignal(m.Text) {
		return dispatchCrossChannel
	}
	return dispatchNone
}

// triggerOutgoingCompletions feeds the async completion pipeline when the user
// themselves reply/quote in the given room, plus any signal-bearing plain message
// for cross-channel candidate matching — mirrors the pre-refactor per-channel loop.
// Why: WithoutCancel preserves the WhaTap trace context (carried as a value) while
// detaching cancellation so the goroutines outlive the parent scan timeout.
func triggerOutgoingCompletions(ctx context.Context, msgs []types.RawMessage, user store.User, adapter ChannelAdapter, groupName string) {
	if deps.completionSvc == nil {
		return
	}
	if _, ok := adapter.(driverCompletionOptOut); ok {
		return
	}
	asyncCtx := ctx
	var crossChannel []types.RawMessage
	for _, m := range msgs {
		switch completionDispatchKind(m, user, adapter) {
		case dispatchThreaded:
			dispatchThreadedCompletion(asyncCtx, m, user.Email, adapter.Source(), groupName)
		case dispatchCrossChannel:
			crossChannel = append(crossChannel, m)
		}
	}
	if len(crossChannel) > 0 {
		dispatchCrossChannelCompletions(asyncCtx, crossChannel, user, adapter, groupName)
	}
}

func dispatchThreadedCompletion(asyncCtx context.Context, m types.RawMessage, email, source, groupName string) {
	startDetached(asyncCtx, func(asyncCtx context.Context) {
		em, src, room, r := email, source, groupName, m
		defer safego.Recover("outgoing-completion-" + src)
		if _, err := deps.completionSvc.ProcessPotentialCompletion(asyncCtx, store.ConsolidatedMessage{
			UserEmail: em, Source: src, Room: room, ThreadID: r.ReplyToID,
			OriginalText: r.Text, SourceTS: r.ID, CreatedAt: r.Timestamp,
			RequesterCanonical: em,
		}); err != nil {
			logger.Warnf("[SCAN] %s: outgoing completion failed for %s: %v", src, room, err)
		}
	})
}

// dispatchCrossChannelCompletions feeds signal-bearing non-reply messages to the
// confirm-first cross-channel pipeline in one goroutine per room (not per message),
// bounding goroutine fan-out when a room batch has many candidate messages.
func dispatchCrossChannelCompletions(asyncCtx context.Context, msgs []types.RawMessage, user store.User, adapter ChannelAdapter, groupName string) {
	startDetached(asyncCtx, func(asyncCtx context.Context) {
		em, src, room, batch := user.Email, adapter.Source(), groupName, msgs
		defer safego.Recover("crosschannel-completion-" + src)
		for _, r := range batch {
			env := store.ConsolidatedMessage{
				UserEmail: em, Source: src, Room: room, ThreadID: r.ReplyToID,
				OriginalText: r.Text, SourceTS: r.ID, CreatedAt: r.Timestamp,
			}
			if adapter.IsFromMe(r, user) {
				env.RequesterCanonical = em
			}
			if _, err := deps.completionSvc.ProcessCrossChannelSignal(asyncCtx, env); err != nil {
				logger.Warnf("[SCAN] %s: cross-channel completion failed for %s: %v", src, room, err)
			}
		}
	})
}

func processChannelGroup(ctx context.Context, user store.User, aliases []string, roomKey, groupName string, group []types.RawMessage, gc *ai.AIClient, language string, wg *sync.WaitGroup, adapter ChannelAdapter) []store.MessageID {
	if len(group) == 0 {
		return nil
	}
	prefix := adapter.LogPrefix()
	source := adapter.Source()
	retry := newGroupRetry(adapter, user.Email)
	open := retry.takeOpen(ctx, adapter, group)
	if len(open) == 0 {
		return nil
	}
	group = retry.analysisGroup(group, open)

	payload, msgMap := adapter.BuildPayload(user, aliases, group)

	// Why: load open tasks before the noise filter so a short counterparty reply
	// that transitions one of them (reply-to link or completion wording) is never
	// dropped as group-level noise before extraction ever sees it.
	tasks, err := store.GetActiveContextTasks(ctx, store.GetDB(), user.Email, source, groupName)
	if err != nil {
		logger.Errorf("[SCAN] %s: open-task lookup failed room=%s: %v", prefix, groupName, err)
		// Why: without the open tasks the AI re-creates them, so a channel that can retry waits for the DB.
		if retry.enabled() {
			ackGroup(ctx, adapter, user.Email, open, false)
			return nil
		}
	}
	logger.Debugf("[SCAN] %s: found %d active tasks for room %s", prefix, len(tasks), groupName)

	filterIn := newGroupFilterInput(user.Email, source, groupName, payload, group)
	bypassNoise := retry.hasFailed(open) || (len(tasks) > 0 && groupMayTransitionTask(group, tasks))
	if bypassNoise {
		logger.Debugf("[SCAN] %s: noise filter bypassed (open-task signal or retry) room=%s", prefix, groupName)
	} else if isIgnorableChannelNoise(ctx, filterIn, prefix) {
		ackGroup(ctx, adapter, user.Email, open, groupOutcome(true, nil, nil, 0))
		return nil
	}

	enriched, err := adapter.Enrich(roomKey, payload, group[len(group)-1].Timestamp)
	if err != nil {
		logger.Errorf("[SCAN] %s: enrichment failed: %v", prefix, err)
		ackGroup(ctx, adapter, user.Email, open, groupOutcome(false, err, nil, 0))
		return nil
	}
	enriched.ChatType = chatTypeOf(adapter, roomKey)

	candidates, err := gc.AnalyzeWithContext(ctx, user.Email, *enriched, language, source, groupName, tasks)
	if err != nil {
		logger.Errorf("[SCAN] %s: AI analysis error: %v", prefix, err)
		candidates = buildEnvelopeFallbackCandidates(user, aliases, source, groupName, group, adapter)
		if len(candidates) == 0 {
			ackGroup(ctx, adapter, user.Email, open, groupOutcome(false, nil, err, 0))
			return nil
		}
		logger.Infof("[SCAN] %s: AI unavailable, envelope fallback produced %d items", prefix, len(candidates))
	}

	items := deps.tasksSvc.ResolveProposals(ctx, user.Email, groupName, withSourceContext(candidates, msgMap, user, adapter), tasks)
	// Why: ack only after tasks are persisted -- acking before processChannelItems
	// returns would mark the group processed even if a crash/panic loses the tasks
	// mid-persist, since an ok=true ack is a terminal "never replay again" signal.
	ids, failed := processChannelItems(ctx, user, aliases, openItems(items, group, open), msgMap, groupName, adapter.Is1To1(roomKey), wg, adapter)
	if created, link := groupFilterOutcome(err, len(items), len(ids)); link {
		services.LinkFilterOutcome(ctx, user.Email, source, groupName, filterIn.SourceTS, created)
	}
	retry.settle(ctx, adapter, open, failed)
	return ids
}

func chatTypeOf(adapter ChannelAdapter, roomKey string) string {
	if adapter.Is1To1(roomKey) {
		return "1to1"
	}
	return "group"
}

// withSourceContext copies each candidate with its source message's thread and sender.
// Why: findMatch guards against cross-thread merges by thread, and resolve routing tells auto-close
// (own reply) from confirm-first (counterparty message) by sender.
func withSourceContext(candidates []store.TodoItem, msgMap map[string]types.RawMessage, user store.User, adapter ChannelAdapter) []store.TodoItem {
	out := slices.Clone(candidates)
	for i := range out {
		if raw, ok := msgMap[out[i].SourceTS]; ok {
			out[i].ThreadID = resolveCandidateThreadID(adapter, raw)
			out[i].IsFromMe = resolveCandidateIsFromMe(adapter, raw, user)
			out[i].SenderName = senderRawFor(raw)
		}
	}
	return out
}

// Why: an AI failure says nothing about noise, and resolve/update items prove the payload was
// actionable; labeling either as 'none' would push the threshold up and drop real tasks later.
func groupFilterOutcome(analyzeErr error, items, newIDs int) (created, link bool) {
	if newIDs > 0 {
		return true, true
	}
	if analyzeErr != nil {
		return false, false
	}
	return items > 0, true
}

// Why: tasks extracted from a group carry the id of the message they came from, so the latest
// id lets a later outcome link find this verdict; the full id list stays in MessageRef.
func newGroupFilterInput(email, source, room, payload string, group []types.RawMessage) ai.FilterInput {
	in := ai.FilterInput{Email: email, Source: source, Room: room, Text: payload}
	ids := make([]string, 0, len(group))
	var latest time.Time
	for _, m := range group {
		ids = append(ids, m.ID)
		if in.SourceTS == "" || m.Timestamp.After(latest) {
			in.SourceTS, latest = m.ID, m.Timestamp
		}
	}
	in.MessageRef = strings.Join(ids, ",")
	return in
}

func isIgnorableChannelNoise(ctx context.Context, in ai.FilterInput, prefix string) bool {
	if deps.filterSvc == nil {
		return false
	}
	isNoise, err := deps.filterSvc.IsNoise(ctx, in)
	if err != nil {
		logger.Warnf("[SCAN] %s: filter failed for %s: %v", prefix, in.Email, err)
		return false
	}
	return isNoise
}

// foldSameMessageNewItems collapses the new tasks the AI extracted from one message
// into a single item carrying the rest as subtasks. Why: a message owns one source_ts
// and UNIQUE(user_email, source_ts) lets it own one row, so the 2nd..Nth new item were
// discarded by ON CONFLICT DO NOTHING without an error — 32 Slack tasks lost this way
// between May and September. States other than "new" address an existing row by ID and
// are left untouched.
func foldSameMessageNewItems(items []store.TodoItem) []store.TodoItem {
	firstIdx := make(map[string]int, len(items))
	seen := make(map[string]map[string]bool, len(items))
	out := make([]store.TodoItem, 0, len(items))

	for _, item := range items {
		if item.State != "new" || item.SourceTS == "" {
			out = append(out, item)
			continue
		}
		idx, ok := firstIdx[item.SourceTS]
		if !ok {
			firstIdx[item.SourceTS] = len(out)
			seen[item.SourceTS] = subtaskKeySet(item)
			out = append(out, item)
			continue
		}
		if key := normalizeTaskKey(item.Task); key != "" && !seen[item.SourceTS][key] {
			seen[item.SourceTS][key] = true
			out[idx].Subtasks = append(out[idx].Subtasks, store.TodoSubtask{
				Task:         item.Task,
				AssigneeName: item.Assignee,
			})
		}
	}
	return out
}

func subtaskKeySet(item store.TodoItem) map[string]bool {
	keys := map[string]bool{normalizeTaskKey(item.Task): true}
	for _, s := range item.Subtasks {
		keys[normalizeTaskKey(s.Task)] = true
	}
	return keys
}

func normalizeTaskKey(s string) string {
	return strings.ToLower(strings.TrimSpace(s))
}

// processChannelItems persists a group's items and reports the source_ts of every message with an
// item that could not be written.
func processChannelItems(ctx context.Context, user store.User, aliases []string, items []store.TodoItem, msgMap map[string]types.RawMessage, group string, is1to1 bool, wg *sync.WaitGroup, adapter ChannelAdapter) ([]store.MessageID, map[string]bool) {
	var newIDs []store.MessageID
	var routed []routedItem
	failed := make(map[string]bool)
	retry := newGroupRetry(adapter, user.Email)
	for _, item := range foldSameMessageNewItems(items) {
		m, ok := msgMap[item.SourceTS]
		if !ok {
			// Why: the AI echoes source_ts back; an unmatched one drops the item before
			// it ever reaches routing, so it leaves no [DECISION] line to account for it.
			logger.Warnf("[SCAN] %s: item dropped, source_ts %q not in batch (task=%q)",
				adapter.LogPrefix(), item.SourceTS, item.Task)
			continue
		}
		if retry.alreadyRouted(m, item) {
			logger.Debugf("[SCAN] %s: item already persisted by an earlier pass (source_ts=%s)", adapter.LogPrefix(), m.ID)
			continue
		}
		id, err := saveChannelItem(ctx, user, aliases, item, m, group, is1to1, adapter)
		if err != nil {
			failed[m.ID] = true
			continue
		}
		routed = append(routed, routedItem{msg: m, item: item, id: id})
		if id > 0 {
			newIDs = append(newIDs, id)
		}
	}
	retry.rememberPartial(routed, failed)
	triggerAsyncTranslation(ctx, user.Email, newIDs, wg)
	return newIDs, failed
}

// resolveCandidateIsFromMe — Why: Slack pins adapter.IsFromMe false to preserve
// its category-override behavior in saveChannelItem, so resolve-trust routing
// (isTrustedResolve) reads the real sender-identity check off resolveTrustSource
// when the adapter implements it, falling back to adapter.IsFromMe otherwise.
func resolveCandidateIsFromMe(adapter ChannelAdapter, raw types.RawMessage, user store.User) bool {
	if trustSource, ok := adapter.(resolveTrustSource); ok {
		return trustSource.IsOwnMessage(raw, user)
	}
	return adapter.IsFromMe(raw, user)
}

// resolveCandidateThreadID prefers the adapter's proposalThreadAnchor when available
// (Slack) since raw.ThreadID is never populated for that channel; other channels
// (WhatsApp/Telegram/LINE) keep using raw.ThreadID unchanged.
func resolveCandidateThreadID(adapter ChannelAdapter, raw types.RawMessage) string {
	if anchor, ok := adapter.(proposalThreadAnchor); ok {
		return anchor.ProposalThreadID(raw)
	}
	return raw.ThreadID
}

// saveChannelItem returns an error only when a retry could still persist the item; a legitimate
// drop is id 0 with a nil error.
func saveChannelItem(ctx context.Context, user store.User, aliases []string, item store.TodoItem, m types.RawMessage, group string, is1to1 bool, adapter ChannelAdapter) (store.MessageID, error) {
	if adapter.IsFromMe(m, user) && !is1to1 {
		item.Category = string(types.CategoryTask)
	}
	guardedItem, msg, guard, ok := services.GuardAndBuild(ctx, buildChannelTaskParams(ctx, user, aliases, item, m, group, adapter))
	if !ok {
		logger.Infof("[SCAN] room=%s: extraction guard dropped item (%s)", group, guard.DropReason)
		return 0, nil
	}
	if len(guard.Demotions) > 0 {
		logger.Debugf("[SCAN] room=%s: extraction guard demotions: %v", group, guard.Demotions)
	}

	// Why: replay re-queues rows the first pass did not finish; skipping the guard there risks a duplicate task, never a lost one.
	// Returns 0 so an absorbed reminder is not counted as a new task (translation, newIDs).
	if deps.completionSvc != nil && !m.IsReplay && deps.completionSvc.IsReminderOfDone(ctx, guardedItem, msg) {
		return 0, nil
	}

	parentID := foldCandidateParentID(ctx, user, guardedItem, msg, m, adapter)
	id, err := services.HandleTaskState(ctx, nil, user.Email, guardedItem, msg)
	if err != nil {
		isRetryable := ingestretry.IsPersistFailure(guardedItem, err)
		logger.Errorf("[SCAN] %s: persist failed user=%s room=%s source_ts=%s state=%s task=%q retryable=%v: %v",
			adapter.LogPrefix(), user.Email, group, m.ID, guardedItem.State, guardedItem.Task, isRetryable, err)
		if !isRetryable {
			return 0, nil
		}
		return 0, fmt.Errorf("persist item of message %s: %w", m.ID, err)
	}
	if parentID != 0 && id == parentID {
		reviewFoldedAssignee(ctx, msg, parentID, guardedItem.Assignee)
	}
	return id, nil
}

const foldedAssigneeReviewTimeout = 41 * time.Second

// assigneeReviewSkipSources already get AI assignee judgment elsewhere.
// Why: Slack thread replies go through EvaluateThreadReply and Gmail through
// ProcessPotentialCompletion, so reviewing here would pay for the same call twice.
var assigneeReviewSkipSources = map[string]bool{
	store.SourceSlack: true,
	store.SourceGmail: true,
}

// foldCandidateParentID returns the open thread parent a new item may fold into, or 0
// when the folded-assignee review cannot apply. Looked up before HandleTaskState because
// afterwards a freshly created task in the same thread is indistinguishable from the parent.
func foldCandidateParentID(ctx context.Context, user store.User, item store.TodoItem, msg store.ConsolidatedMessage, m types.RawMessage, adapter ChannelAdapter) store.MessageID {
	// Why: replay re-enters saveChannelItem for messages the first pass already reviewed.
	if deps.completionSvc == nil || m.IsReplay || item.State != "new" || item.Assignee == "" || msg.ThreadID == "" {
		return 0
	}
	if assigneeReviewSkipSources[adapter.Source()] || adapter.IsFromMe(m, user) {
		return 0
	}
	parents, err := store.GetIncompleteByThreadID(ctx, store.GetDB(), user.Email, msg.ThreadID)
	if err != nil || len(parents) == 0 {
		return 0
	}
	return parents[0].ID
}

func reviewFoldedAssignee(ctx context.Context, msg store.ConsolidatedMessage, parentID store.MessageID, assignee string) {
	// Why: runs inline in the sequential room loop, so a hung AI call must not stall the batch.
	reviewCtx, cancel := context.WithTimeout(ctx, foldedAssigneeReviewTimeout)
	defer cancel()
	if _, err := deps.completionSvc.ReviewFoldedAssignee(reviewCtx, msg, parentID, assignee); err != nil {
		logger.Warnf("[SCAN] room=%s: folded assignee review failed: %v", msg.Room, err)
	}
}

// senderRawFor resolves the display-name fallback shared by AI-driven and envelope-fallback
// task params. Why: Telegram의 m.Sender는 숫자 ID(예 "123456789"), m.SenderName이 표시명.
// WhatsApp은 m.Sender에 PushName/JID, m.SenderName 빈 칸. SenderName 우선 → Sender 폴백.
func senderRawFor(m types.RawMessage) string {
	if m.SenderName != "" {
		return m.SenderName
	}
	return m.Sender
}

// buildEnvelopeFallbackCandidates builds deterministic envelope-only task candidates for
// each raw message in the group when AI analysis errored out. Why: an AI outage must not
// silently drop the whole batch -- only messages that explicitly address the current user
// qualify (EnvelopeFallbackItem), so unrelated group chatter is never surfaced.
func buildEnvelopeFallbackCandidates(user store.User, aliases []string, source, groupName string, group []types.RawMessage, adapter ChannelAdapter) []store.TodoItem {
	var out []store.TodoItem
	for _, m := range group {
		params := services.TaskBuildParams{
			UserEmail:        user.Email,
			User:             user,
			Aliases:          aliases,
			SenderRaw:        senderRawFor(m),
			Source:           source,
			Room:             groupName,
			SourceTS:         m.ID,
			Timestamp:        m.Timestamp,
			OriginalText:     m.Text,
			ExplicitMentions: adapter.Mentions(m),
		}
		if item, ok := services.EnvelopeFallbackItem(params); ok {
			out = append(out, item)
		}
	}
	return out
}

func buildChannelTaskParams(ctx context.Context, user store.User, aliases []string, item store.TodoItem, m types.RawMessage, group string, adapter ChannelAdapter) services.TaskBuildParams {
	source := adapter.Source()

	params := services.TaskBuildParams{
		UserEmail:        user.Email,
		User:             user,
		Aliases:          aliases,
		Item:             item,
		SenderRaw:        senderRawFor(m),
		Source:           source,
		Room:             group,
		SourceTS:         m.ID,
		Timestamp:        m.Timestamp,
		OriginalText:     m.Text,
		RepliedToID:      m.ReplyToID,
		SourceChannels:   []string{source},
		ExplicitMentions: adapter.Mentions(m),
	}
	if anchor, ok := adapter.(saveThreadAnchor); ok {
		params.ThreadID = anchor.SaveThreadID(m)
	}
	if linker, ok := adapter.(saveLinker); ok {
		params.Link = linker.SaveLink(ctx, m, user.Email)
	}
	return params
}

// isFromMe is shared by the WhatsApp and Telegram adapters (Slack has its own
// SlackID-aware variant inline in scanner_slack.go).
func isFromMe(m types.RawMessage, user store.User) bool {
	if m.IsFromMe {
		return true
	}
	lowerSender := strings.ToLower(m.Sender)
	return lowerSender == strings.ToLower(user.Name) || lowerSender == strings.ToLower(user.Email)
}
