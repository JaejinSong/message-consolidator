package handlers

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"unicode/utf8"

	"message-consolidator/auth"
	"message-consolidator/logger"
	"message-consolidator/services"
	"message-consolidator/store"
)

// Why: prevent unbounded SQL fan-out / memory blow-up from a forged ?limit=. defaultArchivePageSize matches FE infinite-scroll batch.
const (
	defaultArchivePageSize = 50
	maxArchivePageSize     = 200
)

type archivedMessagesResponse struct {
	Messages []store.ConsolidatedMessage `json:"messages"`
	Total    int                         `json:"total"`
}

type batchTranslateResponse struct {
	Results []services.BatchTranslateResult `json:"results"`
}

type categorizedMessages struct {
	Inbox     []store.ConsolidatedMessage `json:"inbox"`
	Delegated []store.ConsolidatedMessage `json:"delegated"`
	Reference []store.ConsolidatedMessage `json:"reference"`
}

func categorizeForResponse(msgs []store.ConsolidatedMessage) categorizedMessages {
	res := categorizedMessages{
		Inbox:     make([]store.ConsolidatedMessage, 0),
		Delegated: make([]store.ConsolidatedMessage, 0),
		Reference: make([]store.ConsolidatedMessage, 0),
	}
	for _, m := range msgs {
		switch m.Category {
		case services.CategoryPersonal:
			res.Inbox = append(res.Inbox, m)
		case services.CategoryRequested:
			res.Delegated = append(res.Delegated, m)
		default:
			res.Reference = append(res.Reference, m)
		}
	}
	return res
}

func (a *API) HandleGetMessages(w http.ResponseWriter, r *http.Request) {
	email := auth.GetUserEmail(r)
	msgsRaw, err := store.GetMessages(r.Context(), email)
	if err != nil {
		handleAPIError(w, r, err, "[MESSAGES] Cache fetch error for "+email, "Failed to fetch messages (Internal logic error)")
		return
	}

	msgs := make([]store.ConsolidatedMessage, len(msgsRaw))
	copy(msgs, msgsRaw)
	if a.Tasks != nil {
		a.Tasks.PrepareMessagesForClient(r.Context(), email, msgs, r.URL.Query().Get("lang"))
	}

	respondJSON(w, http.StatusOK, categorizeForResponse(msgs))
}

// Why: trigram tokenizer needs ≥3 runes; below threshold FE keeps client-side LIKE on cached state.
const minActiveSearchRunes = 3

func (a *API) HandleSearchActive(w http.ResponseWriter, r *http.Request) {
	email := auth.GetUserEmail(r)
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	if utf8.RuneCountInString(q) < minActiveSearchRunes {
		respondError(w, http.StatusBadRequest, "query must be at least 3 characters")
		return
	}

	msgs, err := store.SearchActiveMessages(r.Context(), email, q)
	if err != nil {
		handleAPIError(w, r, err, "[MESSAGES] Active search error for "+email, "Failed to search messages")
		return
	}
	if a.Tasks != nil {
		a.Tasks.PrepareMessagesForClient(r.Context(), email, msgs, r.URL.Query().Get("lang"))
	}

	respondJSON(w, http.StatusOK, categorizeForResponse(msgs))
}

func (a *API) HandleMarkDone(w http.ResponseWriter, r *http.Request) {
	email := auth.GetUserEmail(r)
	var req struct {
		ID   store.MessageID `json:"id"`
		Done bool            `json:"done"`
	}
	if !bindJSON(w, r, &req) {
		return
	}

	if a.Tasks == nil {
		respondError(w, http.StatusServiceUnavailable, "Task service not available")
		return
	}

	// [Explicit Integer Conversion]
	if req.ID <= 0 {
		respondError(w, http.StatusBadRequest, "Invalid Task ID")
		return
	}

	err := a.Tasks.HandleTaskCompletion(r.Context(), email, req.ID, req.Done)
	if err != nil {
		handleAPIError(w, r, err, "[TASKS]", "Failed to complete task")
		return
	}
	if req.Done {
		recordUneditedCompletionIfLoaded(r.Context(), email, req.ID)
	}

	a.respondWithUpdatedTask(w, r, email, req.ID)
}

// HandleDismissCompletionCandidate clears a confirm-first completion candidate the user
// rejected. The task stays open; only the metadata suggestion is removed.
func (a *API) HandleDismissCompletionCandidate(w http.ResponseWriter, r *http.Request) {
	email := auth.GetUserEmail(r)
	id, ok := bindTaskID(w, r)
	if !ok {
		return
	}
	if err := store.DismissCompletionCandidate(r.Context(), store.GetDB(), email, id); err != nil {
		handleAPIError(w, r, err, "[TASKS] dismiss candidate for "+email, "Failed to dismiss candidate")
		return
	}
	w.WriteHeader(http.StatusOK)
}

// HandleConfirmExclusion parks a long-term-unprocessed task out of tracking
// (lifecycle -> excluded). Confirm-first: only fired from the candidate banner.
func (a *API) HandleConfirmExclusion(w http.ResponseWriter, r *http.Request) {
	email := auth.GetUserEmail(r)
	id, ok := bindTaskID(w, r)
	if !ok {
		return
	}
	if err := store.ConfirmExclusion(r.Context(), store.GetDB(), email, id); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			respondError(w, http.StatusNotFound, "Task not found or already closed")
			return
		}
		handleAPIError(w, r, err, "[TASKS] confirm exclusion for "+email, "Failed to exclude task")
		return
	}
	a.respondWithUpdatedUser(w, r, email)
}

// HandleDismissExclusionCandidate rejects the exclusion suggestion; the task stays
// active and is not re-proposed until new activity or the repropose window elapses.
func (a *API) HandleDismissExclusionCandidate(w http.ResponseWriter, r *http.Request) {
	email := auth.GetUserEmail(r)
	id, ok := bindTaskID(w, r)
	if !ok {
		return
	}
	if err := store.DismissExclusionCandidate(r.Context(), store.GetDB(), email, id); err != nil {
		handleAPIError(w, r, err, "[TASKS] dismiss exclusion for "+email, "Failed to dismiss exclusion candidate")
		return
	}
	w.WriteHeader(http.StatusOK)
}

// HandleRestoreExcluded moves a parked task back to active tracking with a fresh
// long-term-unprocessed runway (updated_at reset, exclusion markers cleared).
func (a *API) HandleRestoreExcluded(w http.ResponseWriter, r *http.Request) {
	email := auth.GetUserEmail(r)
	id, ok := bindTaskID(w, r)
	if !ok {
		return
	}
	if err := store.RestoreExcluded(r.Context(), store.GetDB(), email, id); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			respondError(w, http.StatusNotFound, "Task not found or not excluded")
			return
		}
		handleAPIError(w, r, err, "[TASKS] restore excluded for "+email, "Failed to restore task")
		return
	}
	a.respondWithUpdatedUser(w, r, email)
}

func (a *API) HandleToggleSubtask(w http.ResponseWriter, r *http.Request) {
	email := auth.GetUserEmail(r)
	var req struct {
		ID           store.MessageID `json:"id"`
		SubtaskIndex int             `json:"subtask_index"`
		Done         bool            `json:"done"`
	}
	if !bindJSON(w, r, &req) {
		return
	}

	if req.ID <= 0 {
		respondError(w, http.StatusBadRequest, "Invalid Task ID")
		return
	}

	if a.Tasks == nil {
		respondError(w, http.StatusServiceUnavailable, "Task service not available")
		return
	}

	err := a.Tasks.ToggleSubtask(r.Context(), email, req.ID, req.SubtaskIndex, req.Done)
	if err != nil {
		handleAPIError(w, r, err, "[SUBTASK] Update error", "Failed to update subtask")
		return
	}

	a.respondWithUpdatedTask(w, r, email, req.ID)
}

func (a *API) HandleGetArchived(w http.ResponseWriter, r *http.Request) {
	email := auth.GetUserEmail(r)
	q := r.URL.Query().Get("q")
	limitStr := r.URL.Query().Get("limit")
	offsetStr := r.URL.Query().Get("offset")
	lang := r.URL.Query().Get("lang")
	sort := r.URL.Query().Get("sort")
	order := r.URL.Query().Get("order")
	status := r.URL.Query().Get("status")
	if status == "" {
		status = "all"
	}

	limit, _ := strconv.Atoi(limitStr)
	offset, _ := strconv.Atoi(offsetStr)

	if limit <= 0 {
		limit = defaultArchivePageSize
	} else if limit > maxArchivePageSize {
		limit = maxArchivePageSize
	}
	if offset < 0 {
		offset = 0
	}

	filter := store.ArchiveFilter{
		Email:  email,
		Limit:  limit,
		Offset: offset,
		Query:  q,
		Sort:   sort,
		Order:  order,
		Status: status,
	}
	msgsRaw, total, err := store.GetArchivedMessagesFiltered(r.Context(), filter)
	if err != nil {
		handleAPIError(w, r, err, "[ARCHIVE] Fetch error for "+email, "Failed to fetch archived messages")
		return
	}

	//Why: Uses the direct database result instead of a copy because newly allocated query slices are already safe from cache contamination.
	msgs := msgsRaw

	if a.Tasks != nil {
		a.Tasks.PrepareMessagesForClient(r.Context(), email, msgs, lang)
	}

	respondJSON(w, http.StatusOK, archivedMessagesResponse{Messages: msgs, Total: total})
}

func (a *API) HandleGetArchivedCount(w http.ResponseWriter, r *http.Request) {
	email := auth.GetUserEmail(r)
	q := r.URL.Query().Get("q")
	status := r.URL.Query().Get("status")
	if status == "" {
		status = "all"
	}

	filter := store.ArchiveFilter{
		Email:  email,
		Query:  q,
		Status: status,
	}
	total, err := store.GetArchivedMessagesCount(r.Context(), filter)
	if err != nil {
		handleAPIError(w, r, err, "[ARCHIVE_COUNT] Fetch error for "+email, "Failed to fetch archive count")
		return
	}

	respondJSON(w, http.StatusOK, map[string]int{"count": total})
}

func (a *API) HandleDelete(w http.ResponseWriter, r *http.Request) {
	email := auth.GetUserEmail(r)
	ids, ok := parseBatchIDs(w, r)
	if !ok {
		return
	}
	// Why: a false-positive read failure must never block the delete itself --
	// best-effort snapshot for correction learning before the rows are gone.
	deleted, loadErr := store.GetMessagesByIDs(r.Context(), store.GetDB(), email, ids)
	if loadErr != nil {
		logger.Warnf("[LEARNING] load messages before delete for %s: %v", email, loadErr)
	}
	if err := store.DeleteMessages(r.Context(), store.GetDB(), email, ids); err != nil {
		handleAPIError(w, r, err, "[MESSAGES] delete error for "+email, "Failed to delete messages")
		return
	}
	if len(deleted) > 0 {
		services.RecordTaskDeletion(r.Context(), email, deleted)
	}
	a.respondWithUpdatedUser(w, r, email)
}

// respondWithUpdatedUser fetches the latest user profile and returns it as a JSON response.
// Why: Enables frontend state sync (XP, streak, completed count) after mutations.
func (a *API) respondWithUpdatedUser(w http.ResponseWriter, r *http.Request, email string) {
	user, err := store.GetOrCreateUser(r.Context(), email, "", "")
	if err != nil {
		handleAPIError(w, r, err, "[USER]", "Failed to refresh user info")
		return
	}
	respondJSON(w, http.StatusOK, struct {
		User *store.User `json:"user"`
	}{
		User: user,
	})
}

func (a *API) respondWithUpdatedTask(w http.ResponseWriter, r *http.Request, email string, id store.MessageID) {
	task, err := store.GetMessageByID(r.Context(), store.GetDB(), email, id)
	if err != nil {
		handleAPIError(w, r, err, "[TASKS]", "Failed to refresh task")
		return
	}
	user, err := store.GetOrCreateUser(r.Context(), email, "", "")
	if err != nil {
		handleAPIError(w, r, err, "[USER]", "Failed to refresh user info")
		return
	}
	tasks := []store.ConsolidatedMessage{task}
	a.Tasks.StripOriginalText(tasks)
	respondJSON(w, http.StatusOK, struct {
		User *store.User               `json:"user"`
		Task store.ConsolidatedMessage `json:"task"`
	}{User: user, Task: tasks[0]})
}

// HandleGetOriginal retrieves the original, un-summarized text for a specific message.
// Why: [Explicit Integer Conversion] and [Guard Clauses] ensure type safety and early failure for malformed or unauthorized requests.
func (a *API) HandleGetOriginal(w http.ResponseWriter, r *http.Request) {
	email := auth.GetUserEmail(r)
	rawID, err := parsePathID(r, "id")
	id := store.MessageID(rawID)
	if err != nil {
		logger.Warnf("[MESSAGES] Invalid ID provided by %s", email)
		respondError(w, http.StatusBadRequest, "Invalid message ID format")
		return
	}

	msg, err := store.GetMessageByID(r.Context(), store.GetDB(), email, id)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			respondError(w, http.StatusNotFound, "Message not found")
			return
		}
		if errors.Is(err, context.Canceled) {
			handleAPIError(w, r, err, "[MESSAGES] Error for "+email, "Message not found")
			return
		}
		handleAPIError(w, r, err, "[MESSAGES] DB error for "+email, "Failed to fetch original text")
		return
	}

	// [Security] Strict isolation check to prevent cross-user ID enumeration.
	if msg.UserEmail != email {
		logger.Errorf("[MESSAGES] Unauthorized access attempt by %s for message %d (belongs to %s)", email, id, msg.UserEmail)
		respondError(w, http.StatusUnauthorized, "Unauthorized access")
		return
	}

	respondJSON(w, http.StatusOK, map[string]string{"original_text": msg.OriginalText})
}

func (a *API) HandleHardDelete(w http.ResponseWriter, r *http.Request) {
	email := auth.GetUserEmail(r)
	ids, ok := parseBatchIDs(w, r)
	if !ok {
		return
	}
	if err := store.HardDeleteMessages(r.Context(), store.GetDB(), email, ids); err != nil {
		handleAPIError(w, r, err, "[MESSAGES] hard delete error for "+email, "Failed to permanently delete messages")
		return
	}
	w.WriteHeader(http.StatusOK)
}

func (a *API) HandleRestore(w http.ResponseWriter, r *http.Request) {
	email := auth.GetUserEmail(r)
	ids, ok := parseBatchIDs(w, r)
	if !ok {
		return
	}
	if err := store.RestoreMessages(r.Context(), store.GetDB(), email, ids); err != nil {
		handleAPIError(w, r, err, "[MESSAGES] restore error for "+email, "Failed to restore messages")
		return
	}
	w.WriteHeader(http.StatusOK)
}

func (a *API) HandleUpdateTask(w http.ResponseWriter, r *http.Request) {
	email := auth.GetUserEmail(r)
	var req struct {
		ID   store.MessageID `json:"id"`
		Task string          `json:"task"`
	}
	if !bindJSON(w, r, &req) {
		return
	}
	if strings.TrimSpace(req.Task) == "" {
		respondError(w, http.StatusBadRequest, "task is required")
		return
	}
	if err := store.UpdateTaskText(r.Context(), store.GetDB(), email, req.ID, req.Task); err != nil {
		handleAPIError(w, r, err, "[UPDATE_TASK] Error for "+email, "Failed to update task")
		return
	}
	w.WriteHeader(http.StatusOK)
}

// HandleMergeTasks consolidates multiple tasks into a single destination task.
// Why: Provides a manual mechanism to correct AI deduplication failures by merging related context.
func (a *API) HandleMergeTasks(w http.ResponseWriter, r *http.Request) {
	email := auth.GetUserEmail(r)
	var req struct {
		TargetIDs     []store.MessageID `json:"target_ids"`
		DestinationID store.MessageID   `json:"destination_id"`
	}

	if err := decodeJSON(r, &req); err != nil {
		respondError(w, http.StatusBadRequest, "Invalid request body: "+err.Error())
		return
	}

	if len(req.TargetIDs) == 0 || req.DestinationID == 0 {
		respondError(w, http.StatusBadRequest, "Missing target_ids or destination_id")
		return
	}

	if a.Tasks == nil {
		respondError(w, http.StatusServiceUnavailable, "task service not initialized")
		return
	}

	// Why: [Logic Delegation] Delegates task logic to services to ensure AI summary and transaction integrity.
	if err := a.Tasks.MergeTasks(r.Context(), email, req.TargetIDs, req.DestinationID); err != nil {
		handleAPIError(w, r, err, "[TASKS]", "Failed to merge tasks")
		return
	}

	respondJSON(w, http.StatusOK, map[string]string{"status": "success"})
}

// HandleTranslateBatchTasks handles JIT translation requests for a batch of tasks.
// Why: Implements a cost-efficient cache-first pattern to minimize redundant AI calls.
// HandleTranslateBatchTasks handles JIT translation requests for a batch of tasks.
// Why: Implements a cost-efficient cache-first pattern to minimize redundant AI calls.
func (a *API) HandleTranslateBatchTasks(w http.ResponseWriter, r *http.Request) {
	email := auth.GetUserEmail(r)
	var req struct {
		TaskIDs      []store.MessageID          `json:"task_ids"`
		Lang         string                     `json:"lang"`
		SourceTitles map[store.MessageID]string `json:"source_titles"`
	}
	if err := decodeJSON(r, &req); err != nil {
		respondError(w, http.StatusBadRequest, "Invalid request format")
		return
	}

	// 1. [Pre-filter] Get existing translations from DB/Cache
	prepared, sourceTitles := a.Tasks.PrepareTranslateRequestsWithSources(r.Context(), email, req.TaskIDs, req.SourceTitles)
	eligibleIDs := make([]store.MessageID, len(prepared))
	for i, task := range prepared {
		eligibleIDs[i] = task.ID
	}
	cached, _ := store.GetTaskTranslationsBatch(r.Context(), eligibleIDs, req.Lang, sourceTitles)
	missingIDs := services.FilterMissingIDs(eligibleIDs, cached)

	// [Guard Clause] If all tasks are already translated, return immediately.
	if len(missingIDs) == 0 {
		a.respondWithResults(w, req.TaskIDs, cached, nil, nil)
		return
	}

	// 2. [Batch AI] Translate only missing tasks
	missingReqs, sources := a.Tasks.PrepareTranslateRequestsWithSources(r.Context(), email, missingIDs, sourceTitles)
	newTrans, err := a.Tasks.GetTranslationService().TranslateBatch(r.Context(), email, missingReqs, req.Lang)
	if err != nil {
		handleAPIError(w, r, err, "[TRANSLATE]", "Translation service failed")
		return
	}

	// 3. [Partial Success] Save only entries without errors.
	successMap := make(map[store.MessageID]string)
	errorMap := make(map[store.MessageID]string)
	for _, rt := range newTrans {
		if rt.Error == "" {
			successMap[rt.MessageID] = rt.Text
		} else {
			errorMap[rt.MessageID] = rt.Error
		}
	}

	if len(successMap) > 0 {
		var saveErr error
		successMap, saveErr = store.SaveTaskTranslationsForSources(r.Context(), req.Lang, successMap, sources)
		if saveErr != nil {
			logger.Warnf("[TRANSLATE] save translation failed: %v", saveErr)
		}
	}

	a.respondWithResults(w, req.TaskIDs, cached, successMap, errorMap)
}

// recordUneditedCompletionIfLoaded loads the just-completed row for correction
// learning. Why: a read failure here must never affect the completion response
// already committed by a.Tasks.HandleTaskCompletion above.
func recordUneditedCompletionIfLoaded(ctx context.Context, email string, id store.MessageID) {
	msg, err := store.GetMessageByID(ctx, store.GetDB(), email, id)
	if err != nil {
		logger.Warnf("[LEARNING] load message after completion for %s: %v", email, err)
		return
	}
	services.RecordUneditedCompletion(ctx, email, msg)
}

func (a *API) respondWithResults(w http.ResponseWriter, ids []store.MessageID, cached, newlyTrans, errors map[store.MessageID]string) {
	results := make([]services.BatchTranslateResult, len(ids))
	for i, id := range ids {
		text, ok := cached[id]
		if !ok {
			text = newlyTrans[id]
		}

		results[i] = services.BatchTranslateResult{
			ID:             id,
			Success:        text != "",
			TranslatedText: text,
			Error:          errors[id],
		}
	}
	respondJSON(w, http.StatusOK, batchTranslateResponse{Results: results})
}
