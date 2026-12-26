package services

import (
	"context"
	"errors"
	"fmt"
	"message-consolidator/ai"
	"message-consolidator/internal/lifecycle"
	"message-consolidator/logger"
	"message-consolidator/store"
	"time"

	"github.com/whatap/go-api/trace"
)

// ReportSummarizer defines the strategy for generating report summaries from logs.
// reportID enables per-report token cost attribution.
type ReportSummarizer interface {
	Generate(ctx context.Context, email, logs, window string, reportID store.ReportID) (string, error)
}

// ReportConfig encapsulates configuration parameters for the report service.
type ReportConfig struct {
	CutoffSize int
}

// Why: ~16K tokens at 4 chars/token — well within the model's context window; covers 250+ task
// heavy weeks after done-task evidence removal. Tunable via REPORT_CUTOFF_SIZE env var.
const DefaultReportCutoffSize = 65000

// Why: bound JIT translation latency so async report goroutines and slow LLM calls
// can't keep the request/parent context alive indefinitely. WithTimeout derives from
// the caller's deadline, so a tighter parent deadline still wins.
const defaultOnDemandTranslationTimeout = 30 * time.Second

const reportPersistTimeout = 5 * time.Second

var errShuttingDown = errors.New("server is shutting down")

// Log is a type alias for ConsolidatedMessage to satisfy technical requirements while maintaining consistency.
type Log = store.ConsolidatedMessage

// FlashSingleSummarizer implements ReportSummarizer using a single LLM call.
type FlashSingleSummarizer struct {
	llm *ai.AIClient
}

func NewFlashSingleSummarizer(llm *ai.AIClient) *FlashSingleSummarizer {
	return &FlashSingleSummarizer{llm: llm}
}

// Generate implements the ReportSummarizer interface by calling the LLM once for a single-pass summary.
func (s *FlashSingleSummarizer) Generate(ctx context.Context, email, logs, window string, reportID store.ReportID) (string, error) {
	return s.llm.GenerateReportSummary(ctx, email, logs, window, reportID)
}

type ReportsService struct {
	summarizer     ReportSummarizer
	aiClient       *ai.AIClient
	translationSvc *TranslationService
	config         ReportConfig
	isTest         bool
}

func NewReportsService(summarizer ReportSummarizer, aiClient *ai.AIClient, trans *TranslationService, config ReportConfig) *ReportsService {
	return &ReportsService{
		summarizer:     summarizer,
		aiClient:       aiClient,
		translationSvc: trans,
		config:         config,
	}
}

// Why: Date-range cache only kicks in for unfiltered queries — source/done filters bypass the cached report by design.
func (s *ReportsService) findReusableReport(ctx context.Context, email, start, end string, source *string, done *bool) *store.Report {
	if source != nil || done != nil {
		return nil
	}
	existing, _ := store.GetReportByDateRange(ctx, email, start, end)
	if existing == nil {
		return nil
	}
	if existing.Status != store.ReportStatusProcessing && existing.Status != store.ReportStatusCompleted {
		return nil
	}
	if existing.Status == store.ReportStatusCompleted {
		existing.Translations, _ = store.GetReportTranslations(ctx, existing.ID)
	}
	return existing
}

// Why: Orchestrates the generation of an AI-powered work report.
func (s *ReportsService) GenerateReport(ctx context.Context, email, start, end, lang string, source *string, done *bool) (*store.Report, error) {
	// 1. Check for processing or existing
	// Note: We ignore cache for filtered reports as the date-based cache in GetReportByDate
	// currently doesn't account for source/status filters.
	if existing := s.findReusableReport(ctx, email, start, end, source, done); existing != nil {
		return existing, nil
	}

	// 2. Fetch and sanitize
	activity, stalled, backlog, err := s.fetchAndFilterMessages(ctx, email, start, end, source, done)
	if err != nil {
		return nil, err
	}
	// Why: Batch-resolve identities in one DB call by sanitizing combined slice, then split back by original lengths.
	actLen, stalledLen := len(activity), len(stalled)
	combined := append(append(append([]Log{}, activity...), stalled...), backlog...)
	combined, _ = s.sanitizeMessages(ctx, email, combined) // Ignore error, self-healing
	activity = combined[:actLen]
	stalled = combined[actLen : actLen+stalledLen]
	backlog = combined[actLen+stalledLen:]

	// 3. Create Placeholder
	report := &store.Report{
		UserEmail: email, StartDate: start, EndDate: end,
		Status: store.ReportStatusProcessing, Visualization: "{}", Translations: make(map[string]string),
	}
	id, err := store.SaveReport(ctx, report)
	if err != nil {
		return nil, err
	}
	report.ID = id

	// 4. Background Job
	if s.isTest {
		s.processAsyncReport(ctx, email, start, end, lang, report.ID, activity, stalled, backlog)
		// 💡 Sync update for test: Re-fetch report to ensure all fields (Status, Summary, Translations) are refreshed
		refreshed, err := store.GetReportByID(ctx, report.ID, email)
		if err == nil {
			*report = *refreshed
		}
		return report, nil
	}
	accepted := lifecycle.Interruptible().Go(context.Background(), "async-report", 0, func(jobCtx context.Context) { //nolint:contextcheck // trace.Start needs a context without the request's trace.
		s.processAsyncReport(jobCtx, email, start, end, lang, report.ID, activity, stalled, backlog)
	})
	if !accepted {
		s.markFailed(ctx, email, report.ID)
		return nil, fmt.Errorf("start report %d: %w", report.ID, errShuttingDown)
	}
	return report, nil
}

// withinWindow keeps messages whose effective date (updated_at when present, else
// created_at) falls inside the inclusive report window.
func withinWindow(messages []Log, startDate, endDate string) []Log {
	var out []Log
	for _, m := range messages {
		t := m.CreatedAt
		if m.UpdatedAt != nil {
			t = *m.UpdatedAt
		}
		if ds := t.Format("2006-01-02"); ds >= startDate && ds <= endDate {
			out = append(out, m)
		}
	}
	return out
}

// fetchStalled collects still-open tasks that predate the window. It returns two views of the
// same fetch: `stalled` is the stale-threshold subset that gets its own section in the AI
// prompt (not counted in Activity), and `backlog` is every pre-window open task regardless of
// age. Why both: the BLUF stage must see the whole backlog -- a task created two working days
// before the window and never touched is in neither Activity nor Stalled, yet is exactly the
// kind of item the reader has lost sight of.
func (s *ReportsService) fetchStalled(ctx context.Context, email, startDate string, source *string) (stalled, backlog []Log) {
	doneFalse := false
	threshold := store.GetStaleThresholdWorkingDays()
	now := time.Now()
	// Why: zero time = no lower bound so tasks older than the threshold are fetched;
	// stale filter (stalledAge >= threshold) is applied in Go below.
	stalledMsgs, err := store.GetMessagesForReport(ctx, email, time.Time{}, source, &doneFalse)
	if err != nil {
		// Why: report generation must not fail because the stalled/backlog section
		// couldn't be fetched -- log and continue with an empty section instead.
		logger.Warnf("[REPORTS] stalled-task lookup failed for %s: %v", email, err)
		return nil, nil
	}
	for _, m := range stalledMsgs {
		// Skip tasks already captured in the activity window.
		if ds := m.CreatedAt.Format("2006-01-02"); ds >= startDate {
			continue
		}
		backlog = append(backlog, m)
		if stalledAge(m, now) >= threshold {
			stalled = append(stalled, m)
		}
	}
	return stalled, backlog
}

func (s *ReportsService) fetchAndFilterMessages(ctx context.Context, email, startDate, endDate string, source *string, done *bool) (activity, stalled, backlog []Log, err error) {
	start, _ := time.Parse("2006-01-02", startDate)
	messages, err := store.GetMessagesForReport(ctx, email, start, source, done)
	if err != nil {
		return nil, nil, nil, err
	}
	activity = withinWindow(messages, startDate, endDate)

	// Why: skip when the caller requested a done-only view -- done tasks cannot be stalled.
	if done == nil || !*done {
		stalled, backlog = s.fetchStalled(ctx, email, startDate, source)
	}

	if len(activity) == 0 && len(stalled) == 0 {
		return nil, nil, nil, fmt.Errorf("no messages found for %s ~ %s (source: %v, done: %v)", startDate, endDate, source, done)
	}
	return activity, stalled, backlog, nil
}

func (s *ReportsService) processAsyncReport(ctx context.Context, email, start, end, lang string, id store.ReportID, activity, stalled, backlog []Log) {
	// Why: trace.Start (not StartWithContext) creates a NEW trace context on a fresh
	// background ctx — StartWithContext silently skips when no parent trace ctx exists.
	// Name MUST start with `/` so urlutil.NewURL parses it as Path; without the slash
	// it becomes Host and the WhaTap Transaction column renders blank.
	ctx, _ = trace.Start(ctx, "/Reports-Generate")
	var err error
	defer func() { _ = trace.End(ctx, err) }()
	completed := false
	// Why: a row left processing blocks its date range, so error, cancellation and panic must all fail it.
	defer func() {
		if !completed {
			s.markFailed(ctx, email, id)
		}
	}()

	taskLogs, isTruncated := s.PrepareLogsForAI(email, activity, stalled)
	if isTruncated {
		logger.Warnf("[REPORTS] input logs truncated at cutoff (%d bytes): email=%s, total_logs=%d, report_id=%d",
			s.config.CutoffSize, email, len(activity)+len(stalled), id)
	}
	taskLogs = s.withDecidedBLUF(ctx, email, start+" ~ "+end, id, activity, backlog, taskLogs)
	summary, err := s.summarizer.Generate(ctx, email, taskLogs, start+" ~ "+end, id)
	if err != nil {
		return
	}
	vizJSON := s.getVisualizationJSON(ctx, email, activity)
	// Why: cancellation degrades the graph silently, so do not store it as a finished report.
	if err = ctx.Err(); err != nil {
		return
	}
	if err = saveCompletedReport(ctx, email, id, summary, vizJSON, isTruncated); err != nil {
		logger.Errorf("[REPORTS] saving report %d failed: %v", id, err)
		return
	}
	completed = true
	if lang != "" && lang != "en" {
		if _, err := s.ProcessOnDemandTranslation(ctx, email, id, lang); err != nil {
			logger.Warnf("[REPORTS] ProcessOnDemandTranslation(%s) failed for report %d: %v", lang, id, err)
		}
	}
}

// withDecidedBLUF runs the dedicated BLUF stage and prepends its verdict to the report payload
// as a `# DECIDED BLUF:` directive. Why prepend rather than widen ReportSummarizer: the
// leading directive block already carries pre-computed instructions the report model must
// honor (the Type B ownership trigger, the cross-source hint, the ranked BLUF shortlist), so a
// decided BLUF belongs in the same channel.
//
// Every failure path returns the payload untouched. The report prompt then applies its own
// BLUF rule against the ranked shortlist that buildBLUFCandidateLine already put in the Stats
// block, so a BLUF-stage outage degrades the line's quality but never blocks the report.
func (s *ReportsService) withDecidedBLUF(ctx context.Context, email, window string, id store.ReportID, activity, backlog []Log, payload string) string {
	if s.aiClient == nil {
		return payload
	}
	dossiers := buildBLUFDossiers(activity, backlog, email, time.Now())
	rendered := renderBLUFDossiers(dossiers, email)
	if rendered == "" {
		return payload
	}
	res, err := s.aiClient.SelectBLUF(ctx, email, rendered, window, id)
	if err != nil {
		logger.Warnf("[REPORTS] BLUF stage unavailable for report %d, falling back to the in-prompt rule: %v", id, err)
		return payload
	}
	logger.Infof("[REPORTS] BLUF decided for report %d: covers=%v panel=%v drafts=%d rationale=%q pattern=%q lead=%q",
		id, res.CandidateIDs, res.Panel, res.Nominations, res.Rationale, res.Pattern, res.LeadStake)
	return "# DECIDED BLUF: " + res.Line + "\n" + payload
}

// Why: the summary is already paid for, so shutdown must not cancel the two writes that keep it.
func saveCompletedReport(ctx context.Context, email string, id store.ReportID, summary, vizJSON string, isTruncated bool) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), reportPersistTimeout)
	defer cancel()
	if err := store.SaveReportTranslation(ctx, id, "en", summary); err != nil {
		return fmt.Errorf("save summary: %w", err)
	}
	if err := store.UpdateReportStatus(ctx, store.ReportStatusCompleted, vizJSON, isTruncated, id, email); err != nil {
		return fmt.Errorf("mark completed: %w", err)
	}
	return nil
}

func (s *ReportsService) markFailed(ctx context.Context, email string, id store.ReportID) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), reportPersistTimeout)
	defer cancel()
	if err := store.UpdateReportStatus(ctx, store.ReportStatusFailed, "{}", false, id, email); err != nil {
		logger.Warnf("[REPORTS] UpdateReportStatus(failed) failed for report %d: %v", id, err)
	}
}

// ProcessOnDemandTranslation handles Just-In-Time (JIT) translation for a specific report and language.
// It delegates the heavy lifting to TranslationService while managing report-specific caching.
func (s *ReportsService) ProcessOnDemandTranslation(ctx context.Context, email string, reportID store.ReportID, langCode string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, defaultOnDemandTranslationTimeout)
	defer cancel()

	// 2. Fetch the original report (usually English if it's the fallback)
	report, err := store.GetReportByID(ctx, reportID, email)
	if err != nil {
		return "", fmt.Errorf("failed to fetch original report: %w", err)
	}

	// Double-check the map in the fetched report
	if summary, exists := report.Translations[langCode]; exists {
		return summary, nil
	}

	// 3. Delegate to TranslationService (handles Singleflight internally)
	if s.translationSvc == nil {
		return report.ReportSummary, nil // Return original English as fallback
	}
	key := fmt.Sprintf("report_%d_%s", reportID, langCode)
	translated, err := s.translationSvc.Translate(ctx, email, key, report.ReportSummary, langCode, true, reportID)
	if err != nil {
		return "", fmt.Errorf("AI translation failed: %w", err)
	}

	// 4. Cache in DB
	if err := store.SaveReportTranslation(ctx, reportID, langCode, translated); err != nil {
		logger.Warnf("[REPORTS] cache translation failed: %v", err)
	}

	return translated, nil
}
