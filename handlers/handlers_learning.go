package handlers

import (
	"errors"
	"net/http"
	"strings"

	"message-consolidator/auth"
	"message-consolidator/services"
	"message-consolidator/store"
	"message-consolidator/types"
)

// Why: bound the returned example set; matches project convention of prime-numbered caps.
const learnedExamplesLimit = 97

type patchMessageDetailsRequest struct {
	ID       store.MessageID `json:"id"`
	Task     *string         `json:"task,omitempty"`
	Assignee *string         `json:"assignee,omitempty"`
	Deadline *string         `json:"deadline,omitempty"`
	Category *string         `json:"category,omitempty"`
}

// HandlePatchMessageDetails applies a user-facing correction to task/assignee/
// deadline/category. Why: distinct from HandleUpdateTask (task-title only) -- this
// is the write path that also marks field_sources and feeds correction learning
// (see services.CorrectTask).
func (a *API) HandlePatchMessageDetails(w http.ResponseWriter, r *http.Request) {
	email := auth.GetUserEmail(r)
	var req patchMessageDetailsRequest
	if !bindJSON(w, r, &req) {
		return
	}
	if req.ID <= 0 {
		respondError(w, http.StatusBadRequest, "Invalid Task ID")
		return
	}
	if req.Task != nil && strings.TrimSpace(*req.Task) == "" {
		respondError(w, http.StatusBadRequest, "task is required")
		return
	}
	if req.Category != nil && !types.IsValidTaskCategory(*req.Category) {
		respondError(w, http.StatusBadRequest, "Invalid category")
		return
	}
	edit := services.EditFields{
		Task: req.Task, Assignee: req.Assignee, Deadline: req.Deadline, Category: req.Category,
	}
	if len(edit.FieldNames()) == 0 {
		respondError(w, http.StatusBadRequest, "No fields to update")
		return
	}

	err := services.CorrectTask(r.Context(), email, req.ID, edit)
	switch {
	case errors.Is(err, services.ErrTaskNotOwned):
		respondError(w, http.StatusUnauthorized, "Unauthorized access")
	case errors.Is(err, services.ErrTaskFetch):
		handleAPIError(w, r, err, "[LEARNING] fetch message for "+email, "Failed to fetch task")
	case err != nil:
		handleAPIError(w, r, err, "[LEARNING] correct task for "+email, "Failed to update task")
	default:
		w.WriteHeader(http.StatusOK)
	}
}

type createMessageRequest struct {
	Task         string  `json:"task"`
	Assignee     *string `json:"assignee,omitempty"`
	Deadline     *string `json:"deadline,omitempty"`
	Category     *string `json:"category,omitempty"`
	Room         string  `json:"room,omitempty"`
	OriginalText string  `json:"original_text,omitempty"`
}

// HandleCreateMessage lets the user add a task the AI missed. Why: the highest-value
// correction-learning signal (false negative) -- see services.CreateManualTask.
func (a *API) HandleCreateMessage(w http.ResponseWriter, r *http.Request) {
	email := auth.GetUserEmail(r)
	var req createMessageRequest
	if !bindJSON(w, r, &req) {
		return
	}
	req.Task = strings.TrimSpace(req.Task)
	if req.Task == "" {
		respondError(w, http.StatusBadRequest, "task is required")
		return
	}
	if req.Category != nil && !types.IsValidTaskCategory(*req.Category) {
		respondError(w, http.StatusBadRequest, "Invalid category")
		return
	}

	msg, err := services.CreateManualTask(r.Context(), email, services.ManualTask{
		Task: req.Task, Assignee: req.Assignee, Deadline: req.Deadline, Category: req.Category,
		Room: req.Room, OriginalText: req.OriginalText,
	})
	if err != nil {
		handleAPIError(w, r, err, "[LEARNING] create manual message for "+email, "Failed to create task")
		return
	}
	respondJSON(w, http.StatusOK, msg)
}

// HandleListObservations lists learned correction observations by status (default
// "promoted") for the confirm/reject UI.
func (a *API) HandleListObservations(w http.ResponseWriter, r *http.Request) {
	email := auth.GetUserEmail(r)
	status := r.URL.Query().Get("status")
	if status == "" {
		status = "promoted"
	}
	rows, err := store.ListCorrectionObservations(r.Context(), email, status)
	if err != nil {
		handleAPIError(w, r, err, "[LEARNING] list observations for "+email, "Failed to list observations")
		return
	}
	respondJSON(w, http.StatusOK, rows)
}

type decideObservationRequest struct {
	ID      int64 `json:"id"`
	Approve bool  `json:"approve"`
}

// HandleDecideObservation records a human approve/reject decision on a pending
// correction observation.
func (a *API) HandleDecideObservation(w http.ResponseWriter, r *http.Request) {
	email := auth.GetUserEmail(r)
	var req decideObservationRequest
	if !bindJSON(w, r, &req) {
		return
	}
	if req.ID <= 0 {
		respondError(w, http.StatusBadRequest, "Invalid observation ID")
		return
	}
	if err := services.DecideObservation(r.Context(), email, req.ID, req.Approve); err != nil {
		handleAPIError(w, r, err, "[LEARNING] decide observation for "+email, "Failed to update observation")
		return
	}
	w.WriteHeader(http.StatusOK)
}

// HandleListLearnedExamples lists the most recent learned few-shot examples.
func (a *API) HandleListLearnedExamples(w http.ResponseWriter, r *http.Request) {
	email := auth.GetUserEmail(r)
	rows, err := store.ListLearnedExamples(r.Context(), email, learnedExamplesLimit)
	if err != nil {
		handleAPIError(w, r, err, "[LEARNING] list examples for "+email, "Failed to list examples")
		return
	}
	respondJSON(w, http.StatusOK, rows)
}

type deleteLearnedExampleRequest struct {
	ID int64 `json:"id"`
}

// HandleDeleteLearnedExample deletes a learned few-shot example. Why: reversibility --
// a mined example that turns out wrong (e.g. a false-positive completion signal) must
// be removable without direct DB access.
func (a *API) HandleDeleteLearnedExample(w http.ResponseWriter, r *http.Request) {
	email := auth.GetUserEmail(r)
	var req deleteLearnedExampleRequest
	if !bindJSON(w, r, &req) {
		return
	}
	if req.ID <= 0 {
		respondError(w, http.StatusBadRequest, "Invalid example ID")
		return
	}
	if err := store.DeleteLearnedExample(r.Context(), email, req.ID); err != nil {
		handleAPIError(w, r, err, "[LEARNING] delete example for "+email, "Failed to delete example")
		return
	}
	w.WriteHeader(http.StatusOK)
}
