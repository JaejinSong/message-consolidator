package services

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"message-consolidator/logger"
	"message-consolidator/store"
	"message-consolidator/types"
)

var (
	// ErrTaskFetch marks a failure to load the task a correction targets.
	ErrTaskFetch = errors.New("fetch task")
	// ErrTaskNotOwned marks an attempt to correct another user's task.
	ErrTaskNotOwned = errors.New("task belongs to another user")
)

// FieldNames lists the fields this edit touches.
func (e EditFields) FieldNames() []string {
	var edited []string
	if e.Task != nil {
		edited = append(edited, "task")
	}
	if e.Assignee != nil {
		edited = append(edited, "assignee")
	}
	if e.Deadline != nil {
		edited = append(edited, "deadline")
	}
	if e.Category != nil {
		edited = append(edited, "category")
	}
	return edited
}

// CorrectTask applies a human correction and records it for correction learning.
func CorrectTask(ctx context.Context, email string, id store.MessageID, edit EditFields) error {
	before, err := store.GetMessageByID(ctx, store.GetDB(), email, id)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrTaskFetch, err)
	}
	// Why: strict isolation check to prevent cross-user ID enumeration.
	if before.UserEmail != email {
		return ErrTaskNotOwned
	}

	fields, err := buildCorrectionFields(edit, before)
	if err != nil {
		return fmt.Errorf("build correction fields: %w", err)
	}
	if err := store.UpdateMessageCorrection(ctx, store.GetDB(), email, id, fields); err != nil {
		return fmt.Errorf("update message correction: %w", err)
	}

	RecordTaskEdit(ctx, email, before, edit)
	return nil
}

// buildCorrectionFields translates the pointer-field edit into a store update,
// computing deadline_date/deadline_inferred and merging field_sources metadata.
// Why: known limitation -- COALESCE cannot express "set NULL", so clearing a
// deadline to "" leaves a stale deadline_date; see store/message_update.go
// unmarkMessageDone for the established raw-SQL pattern used elsewhere for this
// exact limitation.
func buildCorrectionFields(edit EditFields, before store.ConsolidatedMessage) (store.UpdateMessageCorrectionFields, error) {
	var f store.UpdateMessageCorrectionFields
	if edit.Task != nil {
		f.Task = sql.NullString{String: *edit.Task, Valid: true}
	}
	if edit.Assignee != nil {
		f.Assignee = sql.NullString{String: *edit.Assignee, Valid: true}
	}
	if edit.Category != nil {
		f.Category = sql.NullString{String: strings.ToUpper(*edit.Category), Valid: true}
	}
	if edit.Deadline != nil {
		f.Deadline = sql.NullString{String: *edit.Deadline, Valid: true}
		deadlineDate, inferred := ParseDeadline(*edit.Deadline, time.Now())
		f.DeadlineDate = parseDeadlineDateColumn(deadlineDate)
		f.DeadlineInferred = sql.NullInt64{Int64: inferredFlag(inferred), Valid: true}
	}
	meta, err := MarkFieldSources(before.Metadata, edit.FieldNames())
	if err != nil {
		return f, fmt.Errorf("mark field sources: %w", err)
	}
	f.Metadata = sql.NullString{String: string(meta), Valid: true}
	return f, nil
}

// parseDeadlineDateColumn converts an ISO YYYY-MM-DD string for the deadline_date
// column. Empty/unparseable input yields Valid=false.
func parseDeadlineDateColumn(iso string) sql.NullTime {
	if iso == "" {
		return sql.NullTime{}
	}
	t, err := time.Parse("2006-01-02", iso)
	if err != nil {
		return sql.NullTime{}
	}
	return sql.NullTime{Time: t, Valid: true}
}

func inferredFlag(b bool) int64 {
	if b {
		return 1
	}
	return 0
}

// ManualTask is a user-authored task. Task and Category are already validated by the caller;
// nil pointers mean the user did not supply the field.
type ManualTask struct {
	Task         string
	Assignee     *string
	Deadline     *string
	Category     *string
	Room         string
	OriginalText string
}

// CreateManualTask saves a task the AI missed -- the highest-value correction-learning
// signal (false negative) -- and returns the stored row.
func CreateManualTask(ctx context.Context, email string, in ManualTask) (store.ConsolidatedMessage, error) {
	user, err := store.GetOrCreateUser(ctx, email, "", "")
	if err != nil {
		return store.ConsolidatedMessage{}, fmt.Errorf("load user: %w", err)
	}

	msg, err := buildManualMessage(email, user.PreferredName(), in)
	if err != nil {
		return store.ConsolidatedMessage{}, fmt.Errorf("build manual message: %w", err)
	}

	_, id, err := store.SaveMessage(ctx, store.GetDB(), msg)
	if err != nil {
		return store.ConsolidatedMessage{}, fmt.Errorf("save manual message: %w", err)
	}
	msg.ID = id

	RecordManualAdd(ctx, email, msg, in.OriginalText)

	final, err := store.GetMessageByID(ctx, store.GetDB(), email, id)
	if err != nil {
		// Why: the write already succeeded -- fall back to the constructed row
		// rather than failing a successful create on a read-back error.
		logger.Warnf("[LEARNING] read back manual message %d: %v", id, err)
		return msg, nil
	}
	return final, nil
}

// buildManualMessage assembles the row for a manually-created task.
// Why: source="manual" and a synthetic source_ts (no external message backs this row)
// plus field_sources marking every field the user actually supplied (not the
// preferred-name/category defaults) so a later rescan cannot overwrite them.
func buildManualMessage(email, defaultAssignee string, in ManualTask) (store.ConsolidatedMessage, error) {
	msg := store.ConsolidatedMessage{
		UserEmail:    email,
		Source:       store.SourceManual,
		Room:         in.Room,
		Task:         in.Task,
		Assignee:     defaultAssignee,
		Category:     string(types.CategoryTask),
		SourceTS:     fmt.Sprintf("manual-%d", time.Now().UnixNano()),
		OriginalText: in.OriginalText,
	}
	if in.Assignee != nil {
		msg.Assignee = *in.Assignee
	}
	if in.Category != nil {
		msg.Category = strings.ToUpper(*in.Category)
	}
	if in.Deadline != nil {
		msg.Deadline = *in.Deadline
		msg.DeadlineDate, msg.DeadlineInferred = ParseDeadline(*in.Deadline, time.Now())
	}
	supplied := EditFields{Task: &in.Task, Assignee: in.Assignee, Deadline: in.Deadline, Category: in.Category}
	meta, err := MarkFieldSources(nil, supplied.FieldNames())
	if err != nil {
		return msg, fmt.Errorf("mark field sources: %w", err)
	}
	msg.Metadata = meta
	return msg, nil
}

// DeleteTasks soft-deletes the tasks and records the deletion for correction learning.
func DeleteTasks(ctx context.Context, email string, ids []store.MessageID) error {
	// Why: a read failure must never block the delete itself -- best-effort
	// snapshot for correction learning before the rows are gone.
	deleted, loadErr := store.GetMessagesByIDs(ctx, store.GetDB(), email, ids)
	if loadErr != nil {
		logger.Warnf("[LEARNING] load messages before delete for %s: %v", email, loadErr)
	}
	if err := store.DeleteMessages(ctx, store.GetDB(), email, ids); err != nil {
		return fmt.Errorf("delete messages: %w", err)
	}
	if len(deleted) > 0 {
		RecordTaskDeletion(ctx, email, deleted)
	}
	return nil
}
