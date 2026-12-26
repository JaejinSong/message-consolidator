package handlers

import (
	"context"
	"message-consolidator/auth"
	"message-consolidator/logger"
	"message-consolidator/services"
	"message-consolidator/store"
	"net/http"
	"strings"
	"time"
)

// CommitmentItem is the client-facing shape for a single commitment row.
type CommitmentItem struct {
	ID               int64  `json:"id"`
	Task             string `json:"task"`
	Requester        string `json:"requester"`
	Assignee         string `json:"assignee"`
	Category         string `json:"category"`
	Deadline         string `json:"deadline,omitempty"`
	DeadlineDate     string `json:"deadline_date,omitempty"`
	DeadlineInferred bool   `json:"deadline_inferred,omitempty"`
	Room             string `json:"room"`
	Source           string `json:"source"`
	Link             string `json:"link,omitempty"`
	DaysOpen         int    `json:"days_open"`
}

// StalledItem is the client-facing shape for a stalled TASK row.
type StalledItem struct {
	ID          int64  `json:"id"`
	Task        string `json:"task"`
	Requester   string `json:"requester"`
	Assignee    string `json:"assignee"`
	Room        string `json:"room"`
	Source      string `json:"source"`
	Link        string `json:"link,omitempty"`
	DaysStalled int    `json:"days_stalled"`
}

// StalledBucketsResponse groups stalled tasks into mine / observed buckets.
type StalledBucketsResponse struct {
	Mine     []StalledItem `json:"mine"`
	Observed []StalledItem `json:"observed"`
}

// CommitmentsResponse groups commitments into overdue / undated / active buckets + stalled.
type CommitmentsResponse struct {
	Overdue []CommitmentItem       `json:"overdue"`
	Undated []CommitmentItem       `json:"undated"`
	Active  []CommitmentItem       `json:"active"`
	Stalled StalledBucketsResponse `json:"stalled"`
}

// HandleGetCommitments returns open PROMISE/WAITING rows for the authed user.
// Query param view=mine (default) returns PROMISE items assigned to the user;
// view=waiting returns WAITING items where the user is the requester.
func (a *API) HandleGetCommitments(w http.ResponseWriter, r *http.Request) {
	email := auth.GetUserEmail(r)
	if email == "" {
		respondJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return
	}

	view := r.URL.Query().Get("view")
	if view == "" {
		view = services.CommitmentViewMine
	}

	today := time.Now().UTC().Truncate(24 * time.Hour)
	board, err := services.ListCommitments(r.Context(), email, view, today)
	if err != nil {
		logger.Errorf("[COMMITMENTS] %s: %v", email, err)
		respondJSON(w, http.StatusInternalServerError, map[string]string{"error": "db error"})
		return
	}

	resp := CommitmentsResponse{
		Overdue: toCommitmentItems(board.Overdue, today),
		Undated: toCommitmentItems(board.Undated, today),
		Active:  toCommitmentItems(board.Active, today),
		Stalled: StalledBucketsResponse{
			Mine:     toStalledItems(board.Stalled.Mine),
			Observed: toStalledItems(board.Stalled.Observed),
		},
	}

	if lang := r.URL.Query().Get("lang"); lang != "" && !strings.EqualFold(lang, "en") {
		a.translateCommitments(r.Context(), email, lang, &resp)
	}

	respondJSON(w, http.StatusOK, resp)
}

// translateCommitments overwrites each item's Task with its cached/JIT translation.
// Reuses task_translations (message_id, lang); cache misses are translated inline.
func (a *API) translateCommitments(ctx context.Context, email, lang string, resp *CommitmentsResponse) {
	ids := commitmentMessageIDs(resp)
	if len(ids) == 0 {
		return
	}
	tr := a.Tasks.TranslateTaskTexts(ctx, email, ids, lang)
	if len(tr) == 0 {
		return
	}
	apply := func(id int64, task *string) {
		if t, ok := tr[store.MessageID(id)]; ok && t != "" {
			*task = t
		}
	}
	for i := range resp.Overdue {
		apply(resp.Overdue[i].ID, &resp.Overdue[i].Task)
	}
	for i := range resp.Undated {
		apply(resp.Undated[i].ID, &resp.Undated[i].Task)
	}
	for i := range resp.Active {
		apply(resp.Active[i].ID, &resp.Active[i].Task)
	}
	for i := range resp.Stalled.Mine {
		apply(resp.Stalled.Mine[i].ID, &resp.Stalled.Mine[i].Task)
	}
	for i := range resp.Stalled.Observed {
		apply(resp.Stalled.Observed[i].ID, &resp.Stalled.Observed[i].Task)
	}
}

func commitmentMessageIDs(resp *CommitmentsResponse) []store.MessageID {
	seen := make(map[int64]bool)
	var ids []store.MessageID
	add := func(id int64) {
		if id == 0 || seen[id] {
			return
		}
		seen[id] = true
		ids = append(ids, store.MessageID(id))
	}
	for _, it := range resp.Overdue {
		add(it.ID)
	}
	for _, it := range resp.Undated {
		add(it.ID)
	}
	for _, it := range resp.Active {
		add(it.ID)
	}
	for _, it := range resp.Stalled.Mine {
		add(it.ID)
	}
	for _, it := range resp.Stalled.Observed {
		add(it.ID)
	}
	return ids
}

// toCommitmentItems always returns a non-nil slice so empty buckets encode as [].
func toCommitmentItems(rows []store.Commitment, today time.Time) []CommitmentItem {
	items := make([]CommitmentItem, 0, len(rows))
	for _, row := range rows {
		items = append(items, toCommitmentItem(row, today))
	}
	return items
}

func toCommitmentItem(row store.Commitment, today time.Time) CommitmentItem {
	ddStr := ""
	if row.DeadlineDate.Valid {
		ddStr = row.DeadlineDate.Time.Format("2006-01-02")
	}
	daysOpen := 0
	if row.CreatedAt.Valid {
		daysOpen = int(today.Sub(row.CreatedAt.Time.Truncate(24*time.Hour)).Hours() / 24)
	}
	return CommitmentItem{
		ID:               int64(row.ID),
		Task:             row.Task,
		Requester:        row.Requester,
		Assignee:         row.Assignee,
		Category:         row.Category,
		Deadline:         row.Deadline,
		DeadlineDate:     ddStr,
		DeadlineInferred: row.DeadlineInferred,
		Room:             row.Room,
		Source:           row.Source,
		Link:             row.Link,
		DaysOpen:         daysOpen,
	}
}

func toStalledItems(rows []store.StalledRequest) []StalledItem {
	items := make([]StalledItem, 0, len(rows))
	for _, s := range rows {
		items = append(items, StalledItem{
			ID:          int64(s.ID),
			Task:        s.Task,
			Requester:   s.Requester,
			Assignee:    s.Assignee,
			Room:        s.Room,
			Source:      s.Source,
			Link:        s.Link,
			DaysStalled: s.DaysStalled,
		})
	}
	return items
}
