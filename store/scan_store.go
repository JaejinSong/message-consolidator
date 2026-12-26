package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"message-consolidator/db"
	"message-consolidator/logger"
	"strconv"
	"strings"
	"time"
)

// isLockError reports SQLite lock contention (SQLITE_BUSY and its snapshot variant).
func isLockError(err error) bool {
	if err == nil {
		return false
	}
	errStr := err.Error()
	return strings.Contains(errStr, "database is locked") || strings.Contains(errStr, "SQLITE_BUSY")
}

// IsLockError lets callers outside store propagate lock errors so RunInTx can re-run the whole tx.
func IsLockError(err error) bool {
	return isLockError(err)
}

// retryOutsideTx applies statement-level retry only for autocommit queriers.
// Why: inside a tx a lock is a stale snapshot that statement retry cannot cure; RunInTx re-runs the whole tx.
func retryOutsideTx(q Querier, operationName string, fn func() error) error {
	if _, inTx := q.(*sql.Tx); inTx {
		return fn()
	}
	return WithDBRetry(operationName, fn)
}

func isTransientDBError(err error) bool {
	if isLockError(err) {
		return true
	}
	errStr := err.Error()
	return strings.Contains(errStr, "connection refused") || strings.Contains(errStr, "handshake failed")
}

// WithDBRetry executes a database operation with exponential backoff,
// designed to gracefully handle serverless DB (NeonDB) cold starts.
func WithDBRetry(operationName string, fn func() error) error {
	var err error
	maxRetries := 5
	baseDelay := 100 * time.Millisecond

	for i := 1; i <= maxRetries; i++ {
		err = fn()
		if err == nil {
			return nil
		}

		// Why: Only retry on transient database errors (like SQLITE_BUSY or connection reset).
		if !isTransientDBError(err) {
			return err
		}

		// Why: Use exponential backoff to handle concurrent lock contention or serverless cold starts.
		// Progression: 100ms, 200ms, 400ms, 800ms, 1600ms
		delay := baseDelay * (1 << (i - 1))
		logger.Warnf("[DB] retry: %s failed (attempt %d/%d), retrying in %v: %v", operationName, i, maxRetries, delay, err)
		time.Sleep(delay)
	}
	return err
}

func LoadMetadata(ctx context.Context) error {
	metadataMu.Lock()
	defer metadataMu.Unlock()

	logger.Infof("[CACHE] Initializing metadata cache from DB...")

	queries := db.New(GetDB())
	if err := loadUsersCache(ctx, queries); err != nil {
		return err
	}
	if err := loadScanMetadataCache(ctx, queries); err != nil {
		return err
	}
	if err := loadGmailTokensCache(ctx, queries); err != nil {
		return err
	}
	if err := loadSlackUserTokensCache(ctx, queries); err != nil {
		return err
	}

	logger.Infof("[CACHE] Loaded %d users, %d scan entries, %d tokens, %d slack user tokens.",
		len(userCache), len(scanCache), len(tokenCache), len(slackUserTokenCache))
	return nil
}

// Why: Loads user definitions from the database, ensuring names are trimmed for consistent mapping.
// Must be called with metadataMu already held.
func loadUsersCache(ctx context.Context, queries *db.Queries) error {
	userRows, err := queries.LoadUsersAll(ctx)
	if err != nil {
		return fmt.Errorf("failed to load users: %w", err)
	}

	for _, row := range userRows {
		u := User{
			ID:        UserID(row.ID),
			Email:     row.Email.String,
			Name:      row.Name.String,
			SlackID:   row.SlackID.String,
			WAJID:     row.WaJid.String,
			TgUserID:  row.TgUserID.String,
			Picture:   row.Picture.String,
			CreatedAt: row.CreatedAt.Time,
		}
		userCache[u.Email] = &u
	}
	return nil
}

// Why: Restores the last scan timestamps for each source to memory for efficient duplicate detection.
// Must be called with metadataMu already held.
func loadScanMetadataCache(ctx context.Context, queries *db.Queries) error {
	logger.Infof("[STORE] scan: loading existing scan metadata into memory")
	scanRows, err := queries.LoadScanMetadataAll(ctx)
	if err != nil {
		return fmt.Errorf("failed to load scan metadata: %w", err)
	}

	for _, row := range scanRows {
		key := fmt.Sprintf("%s:%s:%s", row.UserEmail, row.Source, row.TargetID)
		scanCache[key] = row.LastTs.String
	}
	logger.Infof("[STORE] scan: loaded %d scan metadata entries", len(scanCache))
	return nil
}

// Why: Loads OAuth refresh tokens into the cache to support background Gmail synchronization.
// Must be called with metadataMu already held.
func loadGmailTokensCache(ctx context.Context, queries *db.Queries) error {
	logger.Infof("[STORE] scan: loading existing gmail tokens into memory")
	tokenRows, err := queries.LoadGmailTokensAll(ctx)
	if err != nil {
		return fmt.Errorf("failed to load gmail tokens: %w", err)
	}

	for _, row := range tokenRows {
		// Why: DB rows are encrypted (encv1:) while the cache must hold plaintext JSON —
		// SaveGmailToken caches plaintext, so a restart without decrypt poisoned the cache
		// and broke every Gmail scan until the next re-auth (2026-07-23 incident).
		tokenCache[row.UserEmail] = decryptString(row.TokenJson)
	}
	return nil
}

// Why: Restores per-user Slack OAuth (xoxp) tokens into memory; rows are encrypted
// (encv1:) so, like gmail_tokens, this must decrypt before caching.
// Must be called with metadataMu already held.
func loadSlackUserTokensCache(ctx context.Context, queries *db.Queries) error {
	logger.Infof("[STORE] scan: loading existing slack user tokens into memory")
	slackTokenRows, err := queries.LoadSlackUserTokensAll(ctx)
	if err != nil {
		return fmt.Errorf("failed to load slack user tokens: %w", err)
	}

	for _, row := range slackTokenRows {
		slackUserTokenCache[row.UserEmail] = SlackUserToken{
			Token:       decryptString(row.TokenEnc),
			SlackUserID: row.SlackUserID,
			Scopes:      row.Scopes,
		}
	}
	return nil
}

// ScanTargetLastSuccess is the scan_metadata target_id recording the unix time of the
// last clean scan pass. Why: token presence alone cannot surface silent scan failures.
const ScanTargetLastSuccess = "last_success"

// LatestScanCursor returns the newest per-target cursor (unix seconds) for a user's source,
// ignoring the last_success stamp. Why: a source that has never stamped last_success (e.g.
// Slack right after the stamp shipped, while the bot had already been removed) must still
// read as stale instead of silently "connected".
func LatestScanCursor(userEmail, source string) int64 {
	prefix := userEmail + ":" + source + ":"
	metadataMu.RLock()
	defer metadataMu.RUnlock()
	var latest int64
	for key, ts := range scanCache {
		if !strings.HasPrefix(key, prefix) || strings.HasSuffix(key, ":"+ScanTargetLastSuccess) {
			continue
		}
		f, err := strconv.ParseFloat(ts, 64)
		if err == nil && int64(f) > latest {
			latest = int64(f)
		}
	}
	return latest
}

func GetLastScan(userEmail, source, targetID string) string {
	metadataMu.RLock()
	defer metadataMu.RUnlock()
	key := fmt.Sprintf("%s:%s:%s", userEmail, source, targetID)
	return scanCache[key]
}

func UpdateLastScan(userEmail, source, targetID, ts string) error {
	metadataMu.Lock()
	key := fmt.Sprintf("%s:%s:%s", userEmail, source, targetID)
	oldTS := scanCache[key]
	scanCache[key] = ts
	if ts != oldTS {
		dirtyScanKeys[key] = true
	}
	metadataMu.Unlock()

	logger.Debugf("[CACHE] Updated memory scan_ts for %s:%s -> %s (dirty: %v)", source, targetID, ts, ts != oldTS)
	return nil
}

type scanMetaUpdate struct {
	source string
	target string
	ts     string
}

func PersistAllScanMetadata(ctx context.Context, userEmail string) error {
	toPersist := snapshotDirtyScanEntries(userEmail)
	if len(toPersist) == 0 {
		return nil //Why: Avoids unnecessary database connections if no dirty metadata entries exist.
	}
	if err := persistScanMetadataTx(ctx, userEmail, toPersist); err != nil {
		logger.Errorf("[STORE] persist scan metadata failed after retries: %v", err)
		return err
	}
	clearDirtyScanFlags(userEmail, toPersist)
	return nil
}

func snapshotDirtyScanEntries(userEmail string) []scanMetaUpdate {
	metadataMu.RLock()
	defer metadataMu.RUnlock()
	prefix := userEmail + ":"
	var out []scanMetaUpdate
	for key := range dirtyScanKeys {
		if !strings.HasPrefix(key, prefix) {
			continue
		}
		parts := strings.Split(key, ":")
		if len(parts) != 3 {
			continue
		}
		out = append(out, scanMetaUpdate{source: parts[1], target: parts[2], ts: scanCache[key]})
	}
	return out
}

func retryScanMetadata(ctx context.Context, fn func() error) error {
	var err error
	for attempt := 0; attempt < 5; attempt++ {
		if err = ctx.Err(); err != nil {
			return err
		}
		err = fn()
		if err == nil || !isTransientDBError(err) {
			return err
		}
		timer := time.NewTimer(100 * time.Millisecond * (1 << attempt))
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
	return err
}

func persistScanMetadataTx(ctx context.Context, userEmail string, updates []scanMetaUpdate) error {
	return retryScanMetadata(ctx, func() error {
		tx, err := GetDB().BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback() }() //Why: Deferred rollback safety net; the explicit Commit overrides on success.

		queries := db.New(tx)
		for _, u := range updates {
			if err := queries.UpsertScanMetadata(ctx, db.UpsertScanMetadataParams{
				UserEmail: userEmail,
				Source:    u.source,
				TargetID:  u.target,
				LastTs:    nullString(u.ts),
			}); err != nil {
				return err
			}
		}
		return tx.Commit()
	})
}

// Why: Concurrency guard — only clear the dirty flag if scanCache is still pointing at the same ts; otherwise a parallel writer's update would be lost.
func clearDirtyScanFlags(userEmail string, updates []scanMetaUpdate) {
	metadataMu.Lock()
	defer metadataMu.Unlock()
	for _, u := range updates {
		key := userEmail + ":" + u.source + ":" + u.target
		if scanCache[key] == u.ts {
			delete(dirtyScanKeys, key)
		}
	}
}

func FlushAllScanMetadata(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	metadataMu.RLock()
	usersToFlush := make(map[string]bool)
	for key := range dirtyScanKeys {
		parts := strings.Split(key, ":")
		if len(parts) >= 1 {
			usersToFlush[parts[0]] = true
		}
	}
	metadataMu.RUnlock()

	var flushErr error
	for email := range usersToFlush {
		flushErr = errors.Join(flushErr, PersistAllScanMetadata(ctx, email))
	}
	return flushErr
}

type SlackThreadMeta struct {
	UserEmail      string
	ChannelID      string
	ThreadTS       string
	LastTS         string
	LastActivityTS string
}

// Why: Provides support functions for the targeted Slack thread scanner worker.
func RegisterTargetedSlackThread(ctx context.Context, channelID, threadTS, lastReplyTS, userEmail string) error {
	if channelID == "" || threadTS == "" {
		return fmt.Errorf("RegisterTargetedSlackThread: channelID and threadTS must be non-empty (channel=%s threadTS=%s)", channelID, threadTS)
	}
	queries := db.New(GetDB())
	return queries.UpsertSlackThread(ctx, db.UpsertSlackThreadParams{
		ChannelID:      nullString(channelID),
		ThreadTs:       nullString(threadTS),
		LastReplyTs:    nullString(lastReplyTS),
		LastActivityTs: nullString(lastReplyTS),
		UserEmail:      nullString(userEmail),
	})
}

func GetTargetedActiveThreads(ctx context.Context) ([]SlackThreadMeta, error) {
	queries := db.New(GetDB())
	rows, err := queries.GetActiveSlackThreadsNew(ctx)
	if err != nil {
		return nil, err
	}

	var threads []SlackThreadMeta
	for _, r := range rows {
		threads = append(threads, SlackThreadMeta{
			ChannelID:      r.ChannelID.String,
			ThreadTS:       r.ThreadTs.String,
			LastTS:         r.LastReplyTs.String,
			LastActivityTS: r.LastActivityTs.String,
			UserEmail:      r.UserEmail.String,
		})
	}
	return threads, nil
}

// GetColdReconciliationThreads returns threads whose linked task is still active but
// whose slack_threads row is no longer status='active' (the hot sweep already gave up
// on them). channel_id is recovered from slack_threads, not from messages.
func GetColdReconciliationThreads(ctx context.Context) ([]SlackThreadMeta, error) {
	queries := db.New(GetDB())
	rows, err := queries.GetColdReconciliationThreads(ctx)
	if err != nil {
		return nil, fmt.Errorf("GetColdReconciliationThreads: %w", err)
	}

	var threads []SlackThreadMeta
	for _, r := range rows {
		threads = append(threads, SlackThreadMeta{
			ChannelID:      r.ChannelID.String,
			ThreadTS:       r.ThreadTs.String,
			LastTS:         r.LastReplyTs.String,
			LastActivityTS: r.LastActivityTs.String,
			UserEmail:      r.UserEmail.String,
		})
	}
	return threads, nil
}

// TouchSlackThreadTimestamps advances the reply cursor for a slack_threads row without
// touching its status column. Why: UpdateTargetedThread (UpsertSlackThread) always writes
// status='active', which would reactivate hot-sweep tracking for a thread the cold tier
// deliberately left resolved/closed.
func TouchSlackThreadTimestamps(ctx context.Context, channelID, threadTS, lastReplyTS, lastActivityTS, userEmail string) error {
	queries := db.New(GetDB())
	return queries.TouchSlackThreadTimestamps(ctx, db.TouchSlackThreadTimestampsParams{
		LastReplyTs:    nullString(lastReplyTS),
		LastActivityTs: nullString(lastActivityTS),
		ChannelID:      nullString(channelID),
		ThreadTs:       nullString(threadTS),
		UserEmail:      nullString(userEmail),
	})
}

func UpdateTargetedThread(ctx context.Context, channelID, threadTS, lastReplyTS, lastActivityTS, userEmail string) error {
	queries := db.New(GetDB())
	return queries.UpsertSlackThread(ctx, db.UpsertSlackThreadParams{
		ChannelID:      nullString(channelID),
		ThreadTs:       nullString(threadTS),
		LastReplyTs:    nullString(lastReplyTS),
		LastActivityTs: nullString(lastActivityTS),
		UserEmail:      nullString(userEmail),
	})
}

func CloseTargetedThread(ctx context.Context, channelID, threadTS, userEmail string) error {
	queries := db.New(GetDB())
	if err := queries.CloseSlackThread(ctx, db.CloseSlackThreadParams{
		ChannelID: nullString(channelID),
		ThreadTs:  nullString(threadTS),
		UserEmail: nullString(userEmail),
	}); err != nil {
		return err
	}
	if threadTS == "" {
		return nil
	}
	const stmt = `UPDATE messages SET metadata = json_set(COALESCE(metadata, '{}'), '$.slack_thread_resolved', 1), updated_at = CURRENT_TIMESTAMP WHERE user_email = ? AND source_ts = ?`
	if _, err := GetDB().ExecContext(ctx, stmt, userEmail, threadTS); err != nil {
		return fmt.Errorf("mark slack thread resolved: %w", err)
	}
	InvalidateCache(userEmail)
	return nil
}
