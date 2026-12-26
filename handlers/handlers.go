package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"message-consolidator/ai"
	"message-consolidator/config"
	"message-consolidator/logger"
	"message-consolidator/services"
	"message-consolidator/store"
	"net/http"
	"strconv"

	"github.com/gorilla/mux"
)

// API holds all dependencies for API handlers, promoting testability and avoiding global state.
type API struct {
	Config           *config.Config
	ScanFunc         func(ctx context.Context, email string, lang string) bool
	FullScanFunc     func()
	Digest           func(ctx context.Context) error
	WeeklyDispatch   func(ctx context.Context, recipient string) error
	Reports          *services.ReportsService
	Tasks            *services.TasksService
	IdentityResolver *ai.IdentityResolver
	Bot              *services.SlackBot
	FilterReview     *services.FilterReviewService
}

// NewAPI is a constructor for the API struct, making dependency injection explicit.
func NewAPI(cfg *config.Config, scanFunc func(context.Context, string, string) bool, fullScanFunc func(), reports *services.ReportsService, tasks *services.TasksService, identityResolver *ai.IdentityResolver, bot *services.SlackBot) *API {
	return &API{
		Config:           cfg,
		ScanFunc:         scanFunc,
		FullScanFunc:     fullScanFunc,
		Reports:          reports,
		Tasks:            tasks,
		IdentityResolver: identityResolver,
		Bot:              bot,
	}
}

// HandleHealth provides a simple health check endpoint.
// It's now a method on the API struct, allowing access to dependencies if needed.
func (a *API) HandleHealth(w http.ResponseWriter, r *http.Request) {
	respondJSON(w, http.StatusOK, map[string]string{"status": "OK"})
}

// respondError is a helper function for sending consistent JSON error responses.
func respondError(w http.ResponseWriter, code int, message string) {
	//Why: Provides a centralized location for future error logging and monitoring integration.
	// logger.Errorf("API Error: %s", message)
	respondJSON(w, code, map[string]string{"error": message})
}

// handleAPIError handles common API errors including context cancellation.
// Why: [DRY] Gracefully handles Turso DB's 'context canceled' to prevent 500 error logs and returns 499 for client cancellations.
func handleAPIError(w http.ResponseWriter, r *http.Request, err error, logPrefix, errMsg string) {
	if errors.Is(err, context.Canceled) {
		// HTTP 499 Client Closed Request
		w.WriteHeader(499)
		return
	}
	logger.Errorf("%s: %v", logPrefix, err)
	respondError(w, http.StatusInternalServerError, errMsg)
}

// respondJSON is a helper function to marshal data and send a JSON response.
// any 사유: payload는 호출자별 임의 DTO 구조체 — 제네릭 marshaller 시그니처.
func respondJSON(w http.ResponseWriter, code int, payload any) {
	response, err := json.Marshal(payload)
	if err != nil {
		logger.Errorf("[SERVER] marshal JSON response failed: %v", err)
		http.Error(w, "Internal Server Error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_, _ = w.Write(response)
}

// BatchIDsRequest is a common DTO for operations targeting multiple message IDs.
// Why: [DRY] Consolidates request parsing and validation for deletion, restoration, and batch updates.
type BatchIDsRequest struct {
	IDs []store.MessageID `json:"ids"`
	ID  store.MessageID   `json:"id"` // Fallback for single ID operations
}

// GetIDs normalizes single and multiple ID inputs into a uniform slice.
func (r *BatchIDsRequest) GetIDs() []store.MessageID {
	if len(r.IDs) == 0 && r.ID != 0 {
		return []store.MessageID{r.ID}
	}
	return r.IDs
}

// Validate ensures all provided IDs are strictly positive integers.
// Why: [Explicit Integer Conversion] and [Guard Clauses] prevent malformed or invalid database queries.
func (r *BatchIDsRequest) Validate() error {
	ids := r.GetIDs()
	if len(ids) == 0 {
		return errors.New("no valid IDs provided")
	}
	for _, id := range ids {
		if id <= 0 {
			return fmt.Errorf("invalid ID: %d (must be > 0)", id)
		}
	}
	return nil
}

// parsePathID extracts a primary-key path variable as a raw int64. Callers
// wrap with the appropriate phantom type (store.MessageID, store.ReportID, …)
// since a single path can target different entities (messages vs reports).
func parsePathID(r *http.Request, key string) (int64, error) {
	idStr := mux.Vars(r)[key]
	if idStr == "" {
		return 0, httpError("Missing " + key)
	}
	id64, err := strconv.ParseInt(idStr, 10, 64)
	if err != nil {
		return 0, err
	}
	return id64, nil
}

// parseBatchIDs decodes and validates a BatchIDsRequest, writing error responses on failure.
func parseBatchIDs(w http.ResponseWriter, r *http.Request) ([]store.MessageID, bool) {
	var req BatchIDsRequest
	if !bindJSON(w, r, &req) {
		return nil, false
	}
	if err := req.Validate(); err != nil {
		respondError(w, http.StatusBadRequest, err.Error())
		return nil, false
	}
	return req.GetIDs(), true
}

// bindTaskID decodes a single-ID JSON request body ({"id": ...}) and validates it as a
// strictly positive task ID, writing the standard 400 response on failure.
// Why: [DRY] Several single-task endpoints repeated this bindJSON+ID<=0 guard verbatim.
func bindTaskID(w http.ResponseWriter, r *http.Request) (store.MessageID, bool) {
	var req struct {
		ID store.MessageID `json:"id"`
	}
	if !bindJSON(w, r, &req) {
		return 0, false
	}
	if req.ID <= 0 {
		respondError(w, http.StatusBadRequest, "Invalid Task ID")
		return 0, false
	}
	return req.ID, true
}

// decodeJSON is a common helper that parses JSON from an HTTP request and safely closes the Body to prevent memory leaks.
// Why: [DRY] Centralizes JSON decoding logic used across multiple handler files.
// any 사유: v는 호출자별 임의 DTO 포인터 — encoding/json Decode 시그니처와 동일.
func decodeJSON(r *http.Request, v any) error {
	defer r.Body.Close()
	return json.NewDecoder(r.Body).Decode(v)
}

// bindJSON decodes the request body and writes a 400 response on failure. Returns false if decoding failed.
func bindJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	if err := decodeJSON(r, v); err != nil {
		respondError(w, http.StatusBadRequest, err.Error())
		return false
	}
	return true
}
