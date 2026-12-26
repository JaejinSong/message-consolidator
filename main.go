// package main orchestrates the initialization and lifecycle of the Message Consolidator backend.
// It wires up configurations, initializes external connections, and ensures a safe teardown during exit.
package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"message-consolidator/ai"
	"message-consolidator/auth"
	"message-consolidator/channels"
	"message-consolidator/config"
	"message-consolidator/handlers"
	"message-consolidator/internal/lifecycle"
	"message-consolidator/internal/safego"
	"message-consolidator/logger"
	"message-consolidator/scanner"
	"message-consolidator/services"
	"message-consolidator/store"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/gorilla/mux"
	"github.com/whatap/go-api/trace"
)

var cfg *config.Config

func main() {
	lumberjackLogger := logger.InitLogging()
	cfg = config.LoadConfig()
	logger.SetLevel(cfg.LogLevel)

	// Why: Manual WhaTap instrumentation requires explicit trace.Init/Shutdown.
	// `whatap-go-inst` auto-instrumentation used to inject these calls at build time,
	// but we removed that toolchain (gorilla/mux incompatible). Without Init the
	// global `disable` flag stays true and every trace.Start*/Step is a no-op,
	// producing zero transactions in WhaTap (verified 2026-04-25).
	// Empty config map → agent reads whatap.conf for license, server.host, app_name.
	trace.Init(map[string]string{})
	defer trace.Shutdown()

	logEnvDebug()
	store.SetAutoArchiveDays(cfg.AutoArchiveDays)
	store.SetStaleThresholdWorkingDays(cfg.StaleThresholdWorkingDays)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	logger.StartLogRotator(ctx, lumberjackLogger)

	jobs := lifecycle.Jobs{Interruptible: lifecycle.New(ctx), Drained: lifecycle.New(context.WithoutCancel(ctx))}
	lifecycle.Install(jobs)

	if err := store.InitDB(ctx, cfg); err != nil {
		log.Fatalf("DB Init failed: %v", err)
	}
	if n, err := store.FailInterruptedReports(ctx); err != nil {
		logger.Warnf("[INIT] failed to release interrupted reports: %v", err)
	} else if n > 0 {
		logger.Infof("[INIT] marked %d interrupted reports as failed", n)
	}
	// Why: load the AES key for at-rest OAuth/session token encryption before any token I/O.
	store.InitTokenEncryption()
	// Why: applies admin-managed app_settings on top of .env so DB-stored overrides win at boot.
	// Failure is non-fatal — operator config issues should not block startup.
	if err := config.OverlayFromDB(ctx, cfg, store.LoadAllSettings); err != nil {
		logger.Warnf("[INIT] failed to overlay DB settings onto config: %v", err)
	}
	logger.SetLevel(cfg.LogLevel)
	store.SetAutoArchiveDays(cfg.AutoArchiveDays)
	store.SetStaleThresholdWorkingDays(cfg.StaleThresholdWorkingDays)
	if err := store.LoadMetadata(ctx); err != nil {
		logger.Warnf("[INIT] failed to load metadata cache: %v", err)
	}
	scanner.Init(cfg)

	reportsSvc, tasksSvc, identityResolver, filterReview := initAIServices(ctx, cfg)
	slackBot := initSlackBot(cfg, tasksSvc)

	scanner.WireWeeklyReport(reportsSvc)
	scanner.WireDailyDigest(reportsSvc)

	api := handlers.NewAPI(cfg, scanner.StartManualScan, func() {
		var wg sync.WaitGroup
		scanner.RunAllScans(ctx, &wg)
		wg.Wait()
	}, reportsSvc, tasksSvc, identityResolver, slackBot)
	api.FilterReview = filterReview
	api.Digest = scanner.TriggerDigest
	api.WeeklyDispatch = scanner.TriggerWeeklyReport

	srv, app := setupApp(ctx, cfg, api)

	waitForShutdownSignal()
	if err := runShutdown(shutdownSteps{drainHTTP: drainServer(srv), cancelBackground: cancel, backgroundDone: app.scannerDone, disconnectClients: disconnectClients, bootDone: app.bootDone, notionDone: app.notionDone, notionFlush: app.notionFlush, interruptibleDone: jobs.Interruptible.Done(), drainJobs: drainJobs(jobs.Drained), flush: flushInMemoryData, closeDB: closeDB}, shutdownBudget); err != nil {
		logger.Errorf("[SHUTDOWN] shutdown failed: %v", err)
		return
	}
}

// Why: Diagnoses DSN-modifying env vars (TURSO_*/WHATAP_*) at boot. Secrets masked.
func logEnvDebug() {
	logger.Infof("[ENV-DEBUG] Checking environment for DSN modifiers...")
	for _, env := range os.Environ() {
		if !strings.HasPrefix(env, "TURSO_") && !strings.HasPrefix(env, "WHATAP_") {
			continue
		}
		parts := strings.SplitN(env, "=", 2)
		key, value := parts[0], ""
		if len(parts) > 1 {
			value = parts[1]
		}
		if key == "TURSO_AUTH_TOKEN" || key == "WHATAP_LICENSE" {
			value = "****"
		}
		logger.Infof("[ENV-DEBUG] %s=%s", key, value)
	}
}

// initSlackBot returns a configured SlackBot or nil when SLACK_TOKEN is unset.
// Why: routes.go gates registration on `Bot == nil`, so a missing token cleanly disables
// the DM surface without forcing optional checks throughout the call graph.
func initSlackBot(cfg *config.Config, tasks *services.TasksService) *services.SlackBot {
	if cfg.SlackToken == "" || tasks == nil {
		return nil
	}
	return services.NewSlackBot(channels.NewSlackClient(cfg.SlackToken), tasks)
}

// Why: Boots AI-backed services lazily; falls back to AI-less TasksService when no
// API key is configured.
func initAIServices(ctx context.Context, cfg *config.Config) (*services.ReportsService, *services.TasksService, *ai.IdentityResolver, *services.FilterReviewService) {
	var gClient *ai.AIClient
	if pc := ai.ProviderConfigFromConfig(cfg); pc.Enabled() {
		var err error
		// Why: the transport takes ctx only per request via http.Request, not at construction.
		gClient, err = ai.NewAIClient(pc) //nolint:contextcheck // see comment above
		if err != nil {
			logger.Errorf("[INIT] failed to initialize AI client: %v", err)
		}
	}
	if gClient == nil {
		return nil, services.NewTasksService(nil, nil), nil, services.NewFilterReviewService(nil)
	}
	transSvc := services.NewTranslationService(gClient)
	summarizer := services.NewFlashSingleSummarizer(gClient)
	reportsCfg := services.ReportConfig{CutoffSize: cfg.ReportCutoffSize}
	reportsSvc := services.NewReportsService(summarizer, gClient, transSvc, reportsCfg)
	tasksSvc := services.NewTasksService(transSvc, gClient)
	identityResolver := ai.NewIdentityResolver(gClient)
	return reportsSvc, tasksSvc, identityResolver, services.NewFilterReviewService(gClient)
}

// Why: Blocks until SIGINT/SIGTERM so the orchestration loop can drive a controlled shutdown.
func waitForShutdownSignal() {
	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)
	<-quit
}

// Why: One budget shared by HTTP drain and scanner wait; prime seconds per project preference, just above the former 30s.
const shutdownBudget = 31 * time.Second

// Why: bounds the wait for user-facing jobs so one stuck job cannot consume the flush's share of the budget.
const jobDrainGrace = 7 * time.Second

// shutdownSteps injects each teardown action so runShutdown ordering is testable without real clients.
type shutdownSteps struct {
	drainHTTP         func(context.Context) error
	cancelBackground  func()
	backgroundDone    <-chan struct{}
	disconnectClients func(context.Context) error
	bootDone          <-chan struct{}
	notionDone        <-chan struct{}
	notionFlush       func(context.Context) error
	interruptibleDone <-chan struct{}
	drainJobs         func(context.Context) error
	flush             func(context.Context) error
	closeDB           func() error
}

// Why: cancel first so ctx-bound handlers and scanner loops unwind during the drain; clients disconnect only after both are done.
func runShutdown(steps shutdownSteps, budget time.Duration) error {
	start := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), budget)
	defer cancel()
	steps.cancelBackground()
	if err := runShutdownPhase(ctx, steps.drainHTTP); err != nil {
		logger.Errorf("[SHUTDOWN] server shutdown error: %v", err)
		if ctx.Err() != nil {
			return fmt.Errorf("drain HTTP: %w", ctx.Err())
		}
	}
	if err := waitShutdownDone(ctx, steps.backgroundDone); err != nil {
		return fmt.Errorf("scanner: %w", err)
	}
	if err := waitShutdownDone(ctx, steps.bootDone); err != nil {
		return fmt.Errorf("client initialization: %w", err)
	}
	if err := runShutdownPhase(ctx, steps.disconnectClients); err != nil {
		return fmt.Errorf("disconnect clients: %w", err)
	}
	if err := waitShutdownDone(ctx, steps.interruptibleDone); err != nil {
		return fmt.Errorf("interruptible jobs: %w", err)
	}
	// Why: admission closes only here because HTTP handlers, the scanner and interruptible jobs all start drained jobs.
	if err := runShutdownPhase(ctx, steps.drainJobs); err != nil {
		return fmt.Errorf("drain jobs: %w", err)
	}
	if err := waitShutdownDone(ctx, steps.notionDone); err != nil {
		return fmt.Errorf("notion loop: %w", err)
	}
	if err := runShutdownPhase(ctx, steps.notionFlush); err != nil {
		return fmt.Errorf("notion flush: %w", err)
	}
	if err := runShutdownPhase(ctx, steps.flush); err != nil {
		return fmt.Errorf("flush in-memory data: %w", err)
	}
	if err := runShutdownPhase(ctx, func(context.Context) error { return steps.closeDB() }); err != nil {
		return fmt.Errorf("close database: %w", err)
	}
	logger.Infof("[SHUTDOWN] server exited. total shutdown time: %v", time.Since(start))
	return nil
}

func waitShutdownDone(ctx context.Context, done <-chan struct{}) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-done:
		return ctx.Err()
	}
}

func runShutdownPhase(ctx context.Context, phase func(context.Context) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	done := make(chan error, 1)
	go func() {
		if err := ctx.Err(); err != nil {
			done <- err
			return
		}
		done <- phase(ctx)
	}()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case err := <-done:
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return err
	}
}

// Why: Shutdown only stops accepting and waits; on budget expiry Close force-drops lingering connections.
func drainServer(srv *http.Server) func(context.Context) error {
	return func(ctx context.Context) error {
		err := srv.Shutdown(ctx)
		if err != nil {
			_ = srv.Close()
		}
		return err
	}
}

func drainJobs(owner *lifecycle.Owner) func(context.Context) error {
	return func(ctx context.Context) error { return owner.Drain(ctx, jobDrainGrace) }
}

func disconnectClients(ctx context.Context) error {
	if err := channels.DefaultWAManager.Shutdown(ctx); err != nil {
		return fmt.Errorf("whatsapp: %w", err)
	}
	if err := channels.DefaultTelegramManager.Shutdown(ctx); err != nil {
		return fmt.Errorf("telegram: %w", err)
	}
	return nil
}

func flushInMemoryData(ctx context.Context) error {
	if err := store.FlushTokenUsage(ctx); err != nil {
		return fmt.Errorf("token usage: %w", err)
	}
	if err := store.FlushAllScanMetadata(ctx); err != nil {
		return fmt.Errorf("scan metadata: %w", err)
	}
	logger.Infof("[SHUTDOWN] In-memory data flushed successfully.")
	return nil
}

func closeDB() error {
	if db := store.GetDB(); db != nil {
		return db.Close()
	}
	return nil
}

// Why: Encapsulates the wiring of external services, background workers, and HTTP routes to provide a testable, fully configured server instance.
type appLifecycle struct {
	scannerDone <-chan struct{}
	bootDone    <-chan struct{}
	notionDone  <-chan struct{}
	notionFlush func(context.Context) error
}

func setupApp(ctx context.Context, cfg *config.Config, api *handlers.API) (*http.Server, appLifecycle) {
	waDBLogger := services.NewWADBLogger()
	waDBLogger.ChatNameResolver = channels.DefaultWAManager.GetGroupName
	waNotionLogger := services.NewWANotionLogger(cfg.NotionToken, cfg.NotionWALogPageID) //nolint:contextcheck // whataphttpx.Client takes no ctx by design; trace rides on http.Request.Context (see package doc)
	waNotionLogger.ChatNameResolver = channels.DefaultWAManager.GetGroupName
	notionDone := make(chan struct{})
	if waNotionLogger.Enabled() {
		logger.Infof("[notion-wa] enabled (page=%s)", cfg.NotionWALogPageID)
		go func() {
			defer close(notionDone)
			defer safego.Recover("notion-wa-logger")
			waNotionLogger.Start(ctx)
		}()
	} else {
		logger.Infof("[notion-wa] disabled: NOTION_TOKEN or NOTION_WA_LOG_PAGE_ID not set")
		close(notionDone)
	}
	wireWhatsAppHooks(ctx, waDBLogger, waNotionLogger)
	wireTelegramHooks(ctx)
	channels.InitLINE(ctx, cfg.LineChannelToken)
	bootDone := bootChannelClients(ctx, cfg)

	//Why: Initializes OAuth configurations for third-party integrations (Google/Gmail) and system-wide authentication.
	auth.SetupOAuth(cfg)
	channels.SetupGmailOAuth(cfg)

	scannerDone := scanner.StartBackgroundScanner(ctx)

	//Why: Registers all application endpoints to the HTTP router, enabling public and private access points.
	r := mux.NewRouter()
	api.RegisterRoutes(r)

	port := os.Getenv("PORT")
	if port == "" {
		port = "8080"
	}

	srv := &http.Server{
		Addr:              ":" + port,
		Handler:           r,
		ReadHeaderTimeout: 10 * time.Second,
	}

	go func() {
		logger.Infof("[INIT] startup complete, server listening on :%s", port)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("Server error: %v", err)
		}
	}()

	return srv, appLifecycle{scannerDone: scannerDone, bootDone: bootDone, notionDone: notionDone, notionFlush: waNotionLogger.Flush}
}

// Why: WhatsApp IoC hooks injected before client boot — UpdateUserWAJID writes back via Background ctx because OnConnected/OnLoggedOut fire from manager goroutines outlasting the boot ctx.
func wireWhatsAppHooks(ctx context.Context, dbLogger *services.WADBLogger, notionLogger *services.WANotionLogger) {
	channels.DefaultWAManager.FetchUserWAJID = func(email string) (string, error) {
		u, err := store.GetOrCreateUser(ctx, email, "", "")
		if err != nil {
			return "", err
		}
		return u.WAJID, nil
	}
	channels.DefaultWAManager.OnConnected = func(email, wajid string) {
		if err := store.UpdateUserWAJID(context.Background(), email, wajid); err != nil {
			logger.Warnf("[WA] UpdateUserWAJID(connect) failed for %s: %v", email, err)
		}
	}
	channels.DefaultWAManager.OnLoggedOut = func(email string) {
		if err := store.UpdateUserWAJID(context.Background(), email, ""); err != nil {
			logger.Warnf("[WA] UpdateUserWAJID(logout) failed for %s: %v", email, err)
		}
	}
	// Why: DB log stays first and synchronous — the durable replay queue depends on
	// the wa_messages insert; the Notion mirror only enqueues, so it never blocks it.
	channels.DefaultWAManager.OnMessage = services.FanOutWAReceivers(dbLogger.Receive, notionLogger.Receive)
}

// Why: Telegram IoC mirrors WhatsApp; FetchUserTgSession/OnSessionUpdated bind telegram_sessions, OnConnected/OnLoggedOut persist tg_user_id.
func wireTelegramHooks(ctx context.Context) {
	channels.DefaultTelegramManager.FetchUserTgSession = func(email string) ([]byte, error) {
		return store.GetTelegramSession(ctx, email)
	}
	channels.DefaultTelegramManager.FetchUserTgCreds = func(email string) (int, string, bool) {
		id, hash, ok, err := store.GetTelegramCreds(context.Background(), email)
		if err != nil {
			logger.Warnf("[TG] GetTelegramCreds failed for %s: %v", email, err)
			return 0, "", false
		}
		return id, hash, ok
	}
	channels.DefaultTelegramManager.OnSessionUpdated = func(email string, data []byte) {
		if err := store.UpsertTelegramSession(context.Background(), email, data); err != nil {
			logger.Warnf("[TG] UpsertTelegramSession failed for %s: %v", email, err)
		}
	}
	channels.DefaultTelegramManager.OnConnected = func(email string, userID int64) {
		if err := store.UpdateUserTgID(context.Background(), email, strconv.FormatInt(userID, 10)); err != nil {
			logger.Warnf("[TG] UpdateUserTgID(connect) failed for %s: %v", email, err)
		}
	}
	channels.DefaultTelegramManager.OnLoggedOut = func(email string) {
		if err := store.UpdateUserTgID(context.Background(), email, ""); err != nil {
			logger.Warnf("[TG] UpdateUserTgID(logout) failed for %s: %v", email, err)
		}
		if err := store.DeleteTelegramSession(context.Background(), email); err != nil {
			logger.Warnf("[TG] DeleteTelegramSession failed for %s: %v", email, err)
		}
	}
}

// Why: Init*X owns its own long-lived client lifecycle (teardown via DisconnectAllX in runShutdown), so it intentionally outlives the boot ctx.
func bootChannelClients(ctx context.Context, cfg *config.Config) <-chan struct{} {
	done := make(chan struct{})
	users, err := store.GetAllUsers(ctx)
	if err != nil {
		logger.Errorf("[INIT] failed to load users for channel initialization: %v", err)
	}
	var wg sync.WaitGroup
	for _, u := range users {
		email := u.Email
		wg.Add(2)
		go func() { //nolint:contextcheck // WAManager owns cancellation; bootDone and Shutdown join initialization.
			defer wg.Done()
			defer safego.Recover("init-whatsapp-" + email)
			channels.DefaultWAManager.InitWhatsApp(email, cfg)
		}()
		go func() { //nolint:contextcheck // TelegramManager owns cancellation; bootDone and Shutdown join initialization.
			defer wg.Done()
			defer safego.Recover("init-telegram-" + email)
			channels.DefaultTelegramManager.InitTelegram(email, cfg)
		}()
	}
	go func() { wg.Wait(); close(done) }()
	return done
}
