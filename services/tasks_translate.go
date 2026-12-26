package services

import (
	"context"
	"encoding/json"
	"fmt"
	"message-consolidator/internal/lifecycle"
	"message-consolidator/logger"
	"message-consolidator/store"
	"strings"
	"time"
)

// BatchTranslateResult represents the status of a single task translation within a batch request.
type BatchTranslateResult struct {
	ID             store.MessageID `json:"id"`
	Success        bool            `json:"success"`
	TranslatedText string          `json:"translated_text,omitempty"`
	Error          string          `json:"error,omitempty"`
}

// translationPayload is the JSON structure stored in task_translations.translated_text
// when subtasks are present. Plain strings (legacy) are still supported.
type translationPayload struct {
	T string   `json:"t"`
	S []string `json:"s,omitempty"`
}

func (s *TasksService) GetTranslationService() *TranslationService {
	return s.translationSvc
}

func (s *TasksService) ApplyTranslations(ctx context.Context, email, lang string, msgs []store.ConsolidatedMessage) {
	if lang == "" || strings.EqualFold(lang, "en") || len(msgs) == 0 {
		return
	}
	ids := make([]store.MessageID, len(msgs))
	sources := make(map[store.MessageID]string, len(msgs))
	for i, m := range msgs {
		ids[i] = m.ID
		sources[m.ID] = m.Task
	}
	translations, _ := store.GetTaskTranslationsBatch(ctx, ids, lang, sources)
	var missingIDs []store.MessageID
	for i := range msgs {
		if raw, ok := translations[msgs[i].ID]; ok {
			mainTask, subTexts := parseTranslatedText(raw)
			msgs[i].Task = mainTask
			if len(subTexts) > 0 && len(msgs[i].Subtasks) == len(subTexts) {
				for j := range msgs[i].Subtasks {
					msgs[i].Subtasks[j].Task = subTexts[j]
				}
			}
		} else {
			missingIDs = append(missingIDs, msgs[i].ID)
		}
	}
	s.triggerJITTranslation(email, lang, missingIDs) //nolint:contextcheck // Async fan-out uses Background ctx with its own timeout.
}

func (s *TasksService) triggerJITTranslation(email, lang string, ids []store.MessageID) {
	if len(ids) == 0 {
		return
	}
	// Why: Asynchronously triggers JIT translation to avoid blocking the main data request.
	// The next list load retries anything shutdown cancels.
	lifecycle.Interruptible().Go(context.Background(), "jit-translation", 60*time.Second, func(ctx context.Context) {
		_, _ = s.ProcessBatchTranslation(ctx, email, ids, lang)
	})
}

func (s *TasksService) ProcessBatchTranslation(ctx context.Context, email string, taskIDs []store.MessageID, lang string) ([]BatchTranslateResult, error) {
	if s.translationSvc == nil {
		return nil, fmt.Errorf("service not ready")
	}

	prepared, sources := s.PrepareTranslateRequestsWithSources(ctx, email, taskIDs, nil)
	eligibleIDs := make([]store.MessageID, len(prepared))
	for i, task := range prepared {
		eligibleIDs[i] = task.ID
	}
	cached, _ := store.GetTaskTranslationsBatch(ctx, eligibleIDs, lang, sources)
	missingIDs := FilterMissingIDs(eligibleIDs, cached)

	newTrans := make(map[store.MessageID]string)
	if len(missingIDs) > 0 {
		var err error
		newTrans, err = s.executeBatchTranslation(ctx, email, missingIDs, lang)
		if err != nil {
			logger.Warnf("[TASKS] batch translation failed: %v", err)
		}
	}

	return s.mergeBatchResults(taskIDs, cached, newTrans), nil
}

// FilterMissingIDs returns IDs not present in cached.
func FilterMissingIDs(all []store.MessageID, cached map[store.MessageID]string) []store.MessageID {
	var missing []store.MessageID
	for _, id := range all {
		if _, ok := cached[id]; !ok {
			missing = append(missing, id)
		}
	}
	return missing
}

// PrepareTranslateRequests loads message text for each id and builds TranslateRequests.
func (s *TasksService) PrepareTranslateRequests(ctx context.Context, email string, ids []store.MessageID) []store.TranslateRequest {
	return s.prepareTranslateRequests(ctx, email, ids)
}

func (s *TasksService) PrepareTranslateRequestsWithSources(ctx context.Context, email string, ids []store.MessageID, expected map[store.MessageID]string) ([]store.TranslateRequest, map[store.MessageID]string) {
	var reqs []store.TranslateRequest
	sources := make(map[store.MessageID]string)
	for _, id := range ids {
		msg, err := store.GetMessageByID(ctx, store.GetDB(), email, id)
		if err != nil || msg.UserEmail != email {
			continue
		}
		if title, ok := expected[id]; ok && title != msg.Task {
			continue
		}
		reqs = append(reqs, BuildTranslateRequest(id, msg.Task, msg.Subtasks))
		sources[id] = msg.Task
	}
	return reqs, sources
}

func (s *TasksService) executeBatchTranslation(ctx context.Context, email string, ids []store.MessageID, lang string) (map[store.MessageID]string, error) {
	reqs, sources := s.PrepareTranslateRequestsWithSources(ctx, email, ids, nil)
	if len(reqs) == 0 {
		return nil, nil
	}

	// Why: TranslateBatch may return (partial, err) when a later chunk fails — keep the
	// successful prefix so prior chunks' token spend isn't wasted on next JIT retry.
	results, err := s.translationSvc.TranslateBatch(ctx, email, reqs, lang)

	batchMap := make(map[store.MessageID]string)
	for _, r := range results {
		if r.Error == "" {
			batchMap[r.MessageID] = r.Text
		}
	}

	accepted, saveErr := store.SaveTaskTranslationsForSources(ctx, lang, batchMap, sources)
	if saveErr != nil {
		logger.Warnf("[TASKS] save translation failed lang=%s: %v", lang, saveErr)
	}
	return accepted, err
}

func (s *TasksService) prepareTranslateRequests(ctx context.Context, email string, ids []store.MessageID) []store.TranslateRequest {
	reqs, _ := s.PrepareTranslateRequestsWithSources(ctx, email, ids, nil)
	return reqs
}

func (s *TasksService) mergeBatchResults(ids []store.MessageID, cached, newTrans map[store.MessageID]string) []BatchTranslateResult {
	final := make([]BatchTranslateResult, len(ids))
	for i, id := range ids {
		text, ok := cached[id]
		if !ok {
			text = newTrans[id]
		}

		success := text != ""
		final[i] = BatchTranslateResult{ID: id, Success: success, TranslatedText: text}
		if !success {
			final[i].Error = "translation missing"
		}
	}
	return final
}

// BuildTranslateRequest encodes task + subtask texts into a single TranslateRequest.
// The Text field uses JSON when subtasks exist so the translator receives structured content.
func BuildTranslateRequest(id store.MessageID, task string, subtasks []store.Subtask) store.TranslateRequest {
	if len(subtasks) == 0 {
		return store.TranslateRequest{ID: id, Text: task}
	}
	subs := make([]string, len(subtasks))
	for i, s := range subtasks {
		subs[i] = s.Task
	}
	p := translationPayload{T: task, S: subs}
	b, err := json.Marshal(p)
	if err != nil {
		return store.TranslateRequest{ID: id, Text: task}
	}
	return store.TranslateRequest{ID: id, Text: string(b)}
}

// TranslateTaskTexts ensures translations exist for ids (translating cache misses
// inline) and returns id -> translated main task text. Subtasks are dropped since
// callers here (e.g. commitments view) render task text only.
func (s *TasksService) TranslateTaskTexts(ctx context.Context, email string, ids []store.MessageID, lang string) map[store.MessageID]string {
	out := make(map[store.MessageID]string)
	if lang == "" || strings.EqualFold(lang, "en") || len(ids) == 0 {
		return out
	}
	results, _ := s.ProcessBatchTranslation(ctx, email, ids, lang)
	for _, r := range results {
		if r.Success && r.TranslatedText != "" {
			main, _ := parseTranslatedText(r.TranslatedText)
			out[r.ID] = main
		}
	}
	return out
}

// parseTranslatedText parses a stored translated_text value (plain or JSON).
// Returns (mainTask, subtaskTexts).
func parseTranslatedText(raw string) (string, []string) {
	if len(raw) == 0 || raw[0] != '{' {
		return raw, nil
	}
	var p translationPayload
	if err := json.Unmarshal([]byte(raw), &p); err != nil {
		return raw, nil
	}
	return p.T, p.S
}
