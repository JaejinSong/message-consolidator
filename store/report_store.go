package store

import (
	"context"
	"fmt"
	"message-consolidator/db"
	"time"
)

// GetReportByDateRange retrieves the first non-failed report matching both dates exactly.
func GetReportByDateRange(ctx context.Context, email, start, end string) (*Report, error) {
	row, err := db.New(GetDB()).GetReportByDate(ctx, db.GetReportByDateParams{
		UserEmail: email, StartDate: start, EndDate: end,
	})
	if err != nil {
		return nil, err
	}
	r := reportFromRow(ReportID(row.ID), row.UserEmail, row.StartDate, row.EndDate,
		row.Visualization, row.Status.String, row.IsTruncated.Int64, row.CreatedAt.Time, row.Summary)
	r.Translations, _ = GetReportTranslations(ctx, r.ID)
	return r, nil
}

// Why: Retrieves a specific report by its unique ID, ensuring it belongs to the requesting user.
func GetReportByID(ctx context.Context, id ReportID, email string) (*Report, error) {
	row, err := db.New(GetDB()).GetReportByID(ctx, db.GetReportByIDParams{ID: int64(id), UserEmail: email})
	if err != nil {
		return nil, err
	}
	r := reportFromRow(ReportID(row.ID), row.UserEmail, row.StartDate, row.EndDate,
		row.Visualization, row.Status.String, row.IsTruncated.Int64, row.CreatedAt.Time, row.Summary)
	r.Translations, _ = GetReportTranslations(ctx, r.ID)
	return r, nil
}

// Why: Saves the metadata portion of a report and returns the generated primary key.
// Uses sqlc-generated InsertReport to avoid SQL.InsertReport being an empty bridge string.
func SaveReport(ctx context.Context, r *Report) (ReportID, error) {
	isTruncated := 0
	if r.IsTruncated {
		isTruncated = 1
	}
	if r.Status == "" {
		r.Status = "completed"
	}
	newID, err := db.New(GetDB()).InsertReport(ctx, db.InsertReportParams{
		UserEmail:     r.UserEmail,
		StartDate:     r.StartDate,
		EndDate:       r.EndDate,
		Visualization: r.Visualization,
		Status:        nullString(r.Status),
		IsTruncated:   nullInt64(int64(isTruncated)),
	})
	if err != nil {
		return 0, err
	}
	return ReportID(newID), nil
}

// UpdateReportStatus updates the generation status and visualization data for a report.
func UpdateReportStatus(ctx context.Context, status, viz string, isTruncated bool, id ReportID, email string) error {
	truncVal := int64(0)
	if isTruncated {
		truncVal = 1
	}
	return db.New(GetDB()).UpdateReportStatus(ctx, db.UpdateReportStatusParams{
		Status:        nullString(status),
		Visualization: viz,
		IsTruncated:   nullInt64(truncVal),
		ID:            int64(id),
		UserEmail:     email,
	})
}

// FailInterruptedReports fails every report still processing and returns how many it changed.
// Why: generation lives only in the backend process, so with a single instance any such row at boot was
// orphaned by the previous one. Call it from server boot only; mc-util may run next to a live server.
func FailInterruptedReports(ctx context.Context) (int64, error) {
	n, err := db.New(GetDB()).FailProcessingReports(ctx)
	if err != nil {
		return 0, fmt.Errorf("fail interrupted reports: %w", err)
	}
	return n, nil
}

// Why: Persists a specific language translation for a given report metadata entry.
func SaveReportTranslation(ctx context.Context, reportID ReportID, langCode, summary string) error {
	return db.New(GetDB()).InsertReportTranslation(ctx, db.InsertReportTranslationParams{
		ReportID:     int64(reportID),
		LanguageCode: langCode,
		Summary:      summary,
	})
}

// GetReportTranslationsBatch retrieves translations for multiple reports in a single query to eliminate N+1 overhead.
func GetReportTranslationsBatch(ctx context.Context, reportIDs []ReportID) (map[ReportID]map[string]string, error) {
	if len(reportIDs) == 0 {
		return make(map[ReportID]map[string]string), nil
	}

	ids := make([]int64, len(reportIDs))
	for i, id := range reportIDs {
		ids[i] = int64(id)
	}
	rows, err := db.New(GetDB()).GetReportTranslationsByIDs(ctx, ids)
	if err != nil {
		return nil, err
	}

	res := make(map[ReportID]map[string]string)
	for _, row := range rows {
		rid := ReportID(row.ReportID)
		if res[rid] == nil {
			res[rid] = make(map[string]string)
		}
		res[rid][row.LanguageCode] = row.Summary
	}
	return res, nil
}

// Why: Retrieves all available language translations for a specific report to support the multi-language UI.
func GetReportTranslations(ctx context.Context, reportID ReportID) (map[string]string, error) {
	rows, err := db.New(GetDB()).GetReportTranslations(ctx, int64(reportID))
	if err != nil {
		return nil, err
	}
	translations := make(map[string]string)
	for _, row := range rows {
		translations[row.LanguageCode] = row.Summary
	}
	return translations, nil
}

// reportFromRow maps sqlc row fields to a Report domain object.
func reportFromRow(id ReportID, email, start, end, viz, status string, isTruncated int64, createdAt time.Time, summary string) *Report {
	if status == "" {
		status = "completed"
	}
	return &Report{
		ID: id, UserEmail: email, StartDate: start, EndDate: end,
		Visualization: viz, Status: status, IsTruncated: isTruncated != 0,
		CreatedAt: createdAt, ReportSummary: summary,
		Translations: make(map[string]string),
	}
}

// Why: Provides a chronological list of a user's generated reports for the UI sidebar.
// Refactored: Uses 1+1 pattern (metadata batch + translations batch) to eliminate N+1 overhead.
func ListReports(ctx context.Context, email string) ([]Report, error) {
	rows, err := db.New(GetDB()).ListReports(ctx, email)
	if err != nil {
		return nil, err
	}
	var reports []Report
	for _, row := range rows {
		r := reportFromRow(ReportID(row.ID), email, row.StartDate, row.EndDate,
			"", row.Status.String, row.IsTruncated.Int64, row.CreatedAt.Time, row.Summary)
		reports = append(reports, *r)
	}
	if len(reports) == 0 {
		return reports, nil
	}

	ids := collectReportIDs(reports)
	transMap, err := GetReportTranslationsBatch(ctx, ids)
	if err != nil {
		// Why: Partial success - return reports without translations rather than failing entirely.
		return reports, nil
	}

	mapTranslationsToReports(reports, transMap)
	return reports, nil
}

// GetReportList returns a lightweight list of reports (metadata only) for history navigation.
func GetReportList(ctx context.Context, email string) ([]Report, error) {
	rows, err := db.New(GetDB()).GetReportList(ctx, email)
	if err != nil {
		return nil, err
	}

	var reports []Report
	for _, row := range rows {
		reports = append(reports, Report{
			ID:        ReportID(row.ID),
			StartDate: row.StartDate,
			EndDate:   row.EndDate,
			CreatedAt: row.CreatedAt.Time,
			Status:    row.Status.String,
		})
	}
	return reports, nil
}

func collectReportIDs(reports []Report) []ReportID {
	ids := make([]ReportID, len(reports))
	for i, r := range reports {
		ids[i] = r.ID
	}
	return ids
}

func mapTranslationsToReports(reports []Report, transMap map[ReportID]map[string]string) {
	for i := range reports {
		reports[i].Translations = transMap[reports[i].ID]
	}
}

// Why: Allows users to manage their stored reports and remove unneeded entries.
func DeleteReport(ctx context.Context, id ReportID, email string) error {
	return db.New(GetDB()).DeleteReport(ctx, db.DeleteReportParams{
		ID: int64(id), UserEmail: email,
	})
}

// GetMessagesForReport fetches active messages for a user with optional source and status filters.
func GetMessagesForReport(ctx context.Context, email string, since time.Time, source *string, done *bool) ([]ConsolidatedMessage, error) {
	// Why: libsql driver serializes sql.NullTime in a way SQLite's lexical compare on
	// "YYYY-MM-DD HH:MM:SS" rejects; binding the canonical string and wrapping in
	// datetime() in SQL gives a deterministic, format-independent compare.
	sinceStr := since.UTC().Format("2006-01-02 15:04:05")
	arg := db.GetMessagesForReportParams{
		UserEmail: email,
		Datetime:  sinceStr,
	}
	if source != nil {
		arg.Source = *source
	}
	if done != nil {
		arg.Done = *done
	}

	rows, err := db.New(GetDB()).GetMessagesForReport(ctx, arg)
	if err != nil {
		return nil, LogSQLError("GetMessagesForReportFiltered", err, email, since)
	}

	msgs := make([]ConsolidatedMessage, len(rows))
	for i, row := range rows {
		msgs[i] = toConsolidatedFromByMessages(row)
	}
	return msgs, nil
}

func toConsolidatedFromByMessages(row db.GetMessagesForReportRow) ConsolidatedMessage {
	return MapVMessageToConsolidated(
		MessageID(row.ID), row.UserEmail, row.Source, row.Room, row.Task,
		row.Requester, row.Assignee, row.Link, row.SourceTs,
		row.OriginalText, row.Done, row.IsDeleted, row.CreatedAt,
		row.Category, row.Deadline, row.ThreadID,
		row.RequesterCanonical, row.AssigneeCanonical, row.AssigneeReason,
		row.RepliedToID, int(row.IsContextQuery), row.Constraints,
		row.ConsolidatedContext, row.Metadata, row.SourceChannels,
		row.RequesterType, row.AssigneeType, row.Subtasks,
		row.AssignedAt, row.CompletedAt, row.UpdatedAt,
		NullTimeFromInterface(row.DeadlineDate), row.DeadlineInferred,
	)
}
