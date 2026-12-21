// Command harlequin-server runs the Harlequin REST/SSE API server.
package main

import (
	"context"
	"database/sql"
	"errors"
	"flag"
	"log"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/ivoras/harlequin"
	"github.com/ivoras/harlequin/internal/server/agent"
	"github.com/ivoras/harlequin/internal/server/api"
	"github.com/ivoras/harlequin/internal/server/audit"
	"github.com/ivoras/harlequin/internal/server/auth"
	"github.com/ivoras/harlequin/internal/server/config"
	"github.com/ivoras/harlequin/internal/server/cron"
	"github.com/ivoras/harlequin/internal/server/docevents"
	"github.com/ivoras/harlequin/internal/server/docling"
	"github.com/ivoras/harlequin/internal/server/documents"
	"github.com/ivoras/harlequin/internal/server/email"
	"github.com/ivoras/harlequin/internal/server/embed"
	"github.com/ivoras/harlequin/internal/server/jsrun"
	"github.com/ivoras/harlequin/internal/server/llm"
	"github.com/ivoras/harlequin/internal/server/mcp"
	"github.com/ivoras/harlequin/internal/server/mdpdf"
	"github.com/ivoras/harlequin/internal/server/mdtmpl"
	"github.com/ivoras/harlequin/internal/server/mdword"
	"github.com/ivoras/harlequin/internal/server/memory"
	"github.com/ivoras/harlequin/internal/server/notify"
	"github.com/ivoras/harlequin/internal/server/notifyx"
	"github.com/ivoras/harlequin/internal/server/ocrvision"
	"github.com/ivoras/harlequin/internal/server/pdfextract"
	"github.com/ivoras/harlequin/internal/server/presence"
	"github.com/ivoras/harlequin/internal/server/project"
	"github.com/ivoras/harlequin/internal/server/projectchat"
	"github.com/ivoras/harlequin/internal/server/secrets"
	"github.com/ivoras/harlequin/internal/server/session"
	"github.com/ivoras/harlequin/internal/server/sessionhub"
	"github.com/ivoras/harlequin/internal/server/sessionlog"
	"github.com/ivoras/harlequin/internal/server/skills"
	"github.com/ivoras/harlequin/internal/server/storage"
	"github.com/ivoras/harlequin/internal/server/telegram"
	"github.com/ivoras/harlequin/internal/server/telegrambot"
	"github.com/ivoras/harlequin/internal/server/usage"
	"github.com/ivoras/harlequin/internal/server/userconfig"
	"github.com/ivoras/harlequin/internal/server/webfetch"
	"github.com/ivoras/harlequin/internal/server/websearch"
	"github.com/ivoras/harlequin/internal/server/xberg"
	"github.com/ivoras/harlequin/internal/shared/types"
)

func main() {
	if dispatchCLI(os.Args[1:]) {
		return
	}

	configPath := flag.String("config", "server.yaml", "path to server config YAML")
	logTimestamps := flag.Bool("log-timestamps", false,
		"prefix log lines with date+time (off by default: journald/docker add their own)")
	flag.Parse()
	// Anything left over is invalid (e.g. a subcommand placed after the flags);
	// fail loudly instead of silently starting the server.
	rejectStrayArgs(flag.Args())

	if !*logTimestamps {
		log.SetFlags(0)
	}

	cfg, err := config.Load(*configPath)
	if err != nil {
		log.Fatalf("config: %v", err)
	}

	store, err := storage.New(cfg.DataDir, cfg.DBPath, cfg.Embeddings.Dim)
	if err != nil {
		log.Fatalf("storage: %v", err)
	}
	defer store.Close()

	authStore := auth.NewStore(store.System)

	// Build providers and the routing provider.
	usageStore := usage.NewStore(cfg.Prices)
	providers := map[string]*llm.OpenAICompatible{}
	for _, p := range cfg.Providers {
		prov := llm.NewOpenAICompatible(p.Name, p.BaseURL, p.APIKey, p.Model)
		prov.SetReturnProgress(p.ReturnProgress)
		prov.SetLocal(p.Local)
		prov.SetModelOptions(llmModelOptions(cfg))
		providers[p.Name] = prov
	}
	// Usage is recorded in the agent loop where the user/session are known,
	// so the routing provider's recorder is left nil to avoid double-counting.
	ctxWindows := make(map[string]int, len(cfg.ContextWindows))
	maps.Copy(ctxWindows, cfg.ContextWindows)
	// Models the config actually references: each provider's model plus the
	// model_rules keys. Discovery against a hosted catalog (OpenRouter) returns
	// hundreds of models we never route to — only these are worth keeping.
	configuredModels := map[string]bool{}
	for _, p := range cfg.Providers {
		if p.Model != "" {
			configuredModels[p.Model] = true
		}
	}
	for model := range cfg.Routing.ModelRules {
		configuredModels[model] = true
	}
	if cfg.Routing.FallbackModel != "" {
		configuredModels[cfg.Routing.FallbackModel] = true
	}
	for _, p := range cfg.Providers {
		if p.ContextWindow > 0 {
			ctxWindows[p.Model] = p.ContextWindow
		}
		if discovered, err := llm.DiscoverContextWindows(context.Background(), p.BaseURL, p.APIKey); err == nil {
			// A single-model endpoint (llama.cpp) is taken as-is: its id is the
			// actual loaded model, aliased to the config's name for it.
			single := len(discovered) == 1
			llm.ApplyConfigModelAlias(discovered, p.Model)
			for id, n := range discovered {
				if !single && !configuredModels[id] {
					continue
				}
				ctxWindows[id] = n
				log.Printf("context window: provider %q model %q -> %d tokens (from /v1/models)", p.Name, id, n)
			}
		} else if p.ContextWindow == 0 {
			log.Printf("context window: provider %q: /v1/models discovery failed (%v); set context_window in config", p.Name, err)
		}
	}
	recorder := recordUsage(store, usageStore)
	router := llm.NewRoutingProvider(providers, cfg.Routing.DefaultProvider, cfg.Routing.FallbackOrder, cfg.Routing.ModelRules, ctxWindows, recorder)
	router.SetFallbackModel(cfg.Routing.FallbackModel)
	router.SetSystemSuffix(cfg.Server.OrgSystemPrompt)
	log.Printf("models: suite=%s default_provider=%s fallback_order=%v fallback_model=%q", cfg.ModelSuite, cfg.Routing.DefaultProvider, cfg.Routing.FallbackOrder, cfg.Routing.FallbackModel)
	for _, p := range cfg.Providers {
		log.Printf("models: provider %q -> %s @ %s (local=%v)", p.Name, p.Model, p.BaseURL, p.Local)
	}
	for _, model := range cfg.UnpricedModels() {
		log.Printf("WARNING: no price configured for model %q: calls whose cost the provider does not report are recorded as $0; add `price:` to its model_suites entry", model)
	}
	log.Printf("models: embeddings=%s (dim %d) web_fetch=%q", cfg.Embeddings.Model, cfg.Embeddings.Dim, cfg.Agent.WebFetch.Model)

	embedder := embed.New(cfg.Embeddings.BaseURL, cfg.Embeddings.APIKey, cfg.Embeddings.Model, cfg.Embeddings.Dim, cfg.Embeddings.QueryPrefix, cfg.Embeddings.DocPrefix)
	// Embeddings are billed like completions (prompt tokens only), so they go
	// through the same recorder, attributed to whoever's request caused them.
	embedder.SetUsageFunc(embedderUsage(recorder))

	skillRunner := jsrun.New(jsrun.Options{
		Timeout:        cfg.Agent.SkillRenderTimeout.D(),
		OutputCap:      cfg.Agent.JSOutputCap,
		FetchAllowlist: cfg.Agent.JSFetchAllowlist,
	})

	memStore := memory.NewStore(store.Shared, embedder)
	memStore.SetFusion(cfg.Memory.FTSWeightValue(), cfg.Memory.VectorWeightValue())
	memStore.SetSlotSearchWeight(cfg.Memory.SlotSearchWeightValue())
	memStore.SetSearchMaxDistance(cfg.Memory.SearchMaxDistanceValue())
	if cfg.Memory.ConflictCheckEnabled() {
		memStore.SetConflictJudge(llm.WithModel(router, cfg.AuxModel), cfg.Memory.ConflictCandidates)
	}
	authStore.SetOnCreate(emailMemory{store, memStore}.onCreate)
	docStore := newDocStore(cfg, store, embedder)
	sessStore := session.NewStore()
	auditStore := audit.NewStore()
	sessionLog := sessionlog.New(cfg.SessionsDir(), cfg.Sessions.EnabledValue(), cfg.Sessions.LogTokens, cfg.Sessions.Redact)

	// The single JS-template context provider, used for every .md the server
	// renders (skills, the system prompt, and hat prompts).
	cfgView := cfg.View()
	makeCtx := mdtmpl.New(memStore, docStore, store, func(k string) any { return config.Lookup(cfgView, k) })
	skillMgr := skills.NewManager(store.Shared, harlequin.BakedFS(), skillRunner, makeCtx)
	// One-time import of legacy on-disk hats (<data_dir>/hats/) into the shared
	// database, then seed baked-in skills + hats (hash-guarded; preserves edits).
	if err := skills.ImportHatsFromDisk(context.Background(), store.Shared, cfg.HatsDir()); err != nil {
		log.Fatalf("import hats: %v", err)
	}
	if err := skillMgr.Seed(context.Background()); err != nil {
		log.Fatalf("seed skills: %v", err)
	}
	// Every user and project database is migrated now, not on first use; owners
	// are alerted about any that fail.
	failedMigrations := store.MigrateAll(context.Background())
	if len(failedMigrations) > 0 {
		log.Printf("migrate: %d user/project database(s) failed, see above; they are retried on next use", len(failedMigrations))
	}
	syncMigrationAlert(context.Background(), store, notify.NewStore(), failedMigrations)
	// Heal description columns left empty by the skill_overrides back-fill
	// migration (listings read the column, not the SKILL.md frontmatter).
	if err := skills.RepairDescriptions(context.Background(), store.Shared); err != nil {
		log.Printf("repair skill descriptions (shared): %v", err)
	}
	_ = store.EachUser(context.Background(), func(id int64, udb *sql.DB) error {
		if err := skills.RepairDescriptions(context.Background(), udb); err != nil {
			log.Printf("repair skill descriptions (user %d): %v", id, err)
		}
		return nil
	})
	_ = store.EachProject(context.Background(), func(id int64, pdb *sql.DB) error {
		if err := skills.RepairDescriptions(context.Background(), pdb); err != nil {
			log.Printf("repair skill descriptions (project %d): %v", id, err)
		}
		return nil
	})

	var webFetcher *webfetch.Client
	if cfg.Agent.WebFetch.EnabledValue() {
		webFetcher = webfetch.New(webfetch.Options{AllowPrivate: cfg.Agent.WebFetch.AllowPrivate, ZyteAPIKey: cfg.ZyteAPIKey})
	}

	// The run_js / skill-tool runner. fetch() is routed through the web fetcher
	// (any public host, SSRF-guarded) when WebFetch is enabled; otherwise it falls
	// back to the optional host allowlist.
	runnerOpts := jsrun.Options{
		Timeout:        cfg.Agent.JSToolTimeout.D(),
		OutputCap:      cfg.Agent.JSOutputCap,
		FetchAllowlist: cfg.Agent.JSFetchAllowlist,
	}
	if webFetcher != nil {
		runnerOpts.Fetcher = webFetchAdapter{c: webFetcher}
	}
	runner := jsrun.New(runnerOpts)

	// MCP client: external tool servers. Credentials are encrypted at rest with
	// the configured master key; without it, only auth-less servers are usable.
	notifyStore := notify.NewStore()
	var mcpManager *mcp.Manager
	if cfg.MCP.Enabled {
		var cipher *secrets.Cipher
		if len(cfg.SecretKey) > 0 {
			if cipher, err = secrets.New(cfg.SecretKey); err != nil {
				log.Fatalf("mcp: invalid secret key: %v", err)
			}
		} else {
			log.Printf("mcp: HARLEQUIN_SECRET_KEY not set; only auth-less MCP servers will work")
		}
		reg := mcp.NewRegistry(store.Shared, cipher)
		mcpManager = mcp.NewManager(reg, mcp.ManagerConfig{
			SessionIdle:     cfg.MCP.SessionIdleValue(),
			ToolsCacheTTL:   cfg.MCP.ToolsCacheTTLValue(),
			CallbackBaseURL: cfg.MCP.OAuthCallbackBaseURL,
			ClientName:      "harlequin",
			ClientVersion:   "0.1.0",
			WithUser:        store.WithUser,
			OnAuthLost: func(ctx context.Context, userID int64, udb *sql.DB, srv mcp.Server) {
				if _, err := notifyStore.Create(ctx, udb, mcp.SignInNotice(srv, true)); err != nil {
					log.Printf("mcp: sign-in reminder for user %d: %v", userID, err)
				}
			},
		}, nil)
		defer mcpManager.Close()
	}

	projectStore := project.NewStore(store.System)
	projectStore.SetAdminsSeeAll(cfg.Server.AdminsSeeAllProjectsValue())
	cronStore := cron.NewStore()
	presenceTracker := presence.New()
	userCfgStore := userconfig.NewStore()

	// Outbound notification delivery: in-app store + optional email/Telegram.
	emailSender := email.New(cfg.Email)
	tgClient := telegram.New(cfg.Telegram.BotToken, cfg.Telegram.APIBase)
	dispatch := notifyx.NewDispatcher(notifyStore, emailSender, tgClient, userCfgStore)

	docConv := newDocConverter(cfg)
	docEvents := docevents.New() // document change pushes to connected clients
	ag := &agent.Agent{
		Provider:            router,
		Storage:             store,
		Memory:              memStore,
		Docs:                docStore,
		Skills:              skillMgr,
		Runner:              runner,
		Sessions:            sessStore,
		Audit:               auditStore,
		Session:             sessionLog,
		WebFetcher:          webFetcher,
		MarkdownConverter:   docConv, // MarkdownFetch tool; nil when no converter is configured
		DocEvents:           docEvents,
		WebSearch:           websearch.New(cfg.WebSearch.APIKey, cfg.WebSearch.APIBase),
		MCP:                 mcpManager,
		WebFetchModel:       cfg.Agent.WebFetch.Model,
		BackgroundModel:     cfg.AuxModel,
		ChatReasoningEffort: cfg.ChatReasoningEffort,
		WebFetchTemperature: cfg.Agent.WebFetch.TemperatureValue(),
		WebFetchTools:       cfg.Agent.WebFetch.ToolsEnabledValue(),
		ReportTiming:        cfg.Agent.ReportTiming,
		SkillToolsUpfront:   cfg.Agent.SkillToolsUpfront,
		MaxSteps:            cfg.Agent.MaxSteps,
		CompactThreshold:    cfg.Agent.Compaction.Threshold(),
		CompactKeep:         cfg.Agent.Compaction.Keep(),
		CompactKeepTurns:    cfg.Agent.Compaction.KeepTurns(),
		Summarize:           cfg.Agent.Compaction.Summarization(),
		Vision:              cfg.ChatVision(),
		Email:               emailSender,
		Temperature:         cfg.Agent.TemperatureValue(),
		AutoExtract:         cfg.Memory.AutoExtract,
		MemDefaultTTL:       cfg.Memory.DefaultTTL.D(),
		DataDir:             cfg.DataDir,
		Cron:                cronStore,
		Projects:            projectStore,
		Notify:              notifyStore,
		NotifyDispatch:      dispatch,
		Presence:            presenceTracker,
		ContextMax:          router.ContextMax,
		PrefillRate:         router.PrefillRate,
		OrgLanguage:         cfg.Server.OrgLanguage,
	}

	if r, err := mdpdf.New(cfg.Documents.PDFChrome); err != nil {
		log.Printf("create_pdf is unavailable: %v", err)
	} else {
		ag.PDF = r
	}
	if r, err := mdword.New(cfg.Documents.WordSoffice); err != nil {
		log.Printf("create_word is unavailable: %v", err)
	} else {
		ag.Word = r
	}

	// Live sessions: each active chat is a server-side goroutine that survives
	// client disconnects and streams over WebSocket; it exits after idle_timeout
	// with no connection and no running turn.
	hub := sessionhub.New(sessionHubAgent{ag: ag, store: store, sessions: sessStore}, sessionLog, cfg.Sessions.IdleTimeoutValue())
	defer hub.Stop()

	srv := &api.Server{
		Cfg:        cfg,
		Storage:    store,
		Auth:       authStore,
		Sessions:   sessStore,
		Memory:     memStore,
		Docs:       docStore,
		Skills:     skillMgr,
		Usage:      usageStore,
		Audit:      auditStore,
		Session:    sessionLog,
		Agent:      ag,
		MCP:        mcpManager,
		Notify:     notifyStore,
		Cron:       cronStore,
		CronSched:  cron.NewScheduler(store, cronStore, ag, dispatch),
		UserConfig: userCfgStore,
		Presence:   presenceTracker,
		Email:      emailSender,
		Hub:        hub,
		DocEvents:  docEvents,
		Projects:   projectStore,
		ChatHub:    projectchat.New(),
	}

	// Telegram chat surface: users talk to the bot from a linked private chat.
	if tgClient.Configured() {
		srv.Telegram = &telegrambot.Bot{
			TG: tgClient, System: store.System, Storage: store, Auth: authStore, Sessions: sessStore,
			UserConfig: userCfgStore, Hub: hub, Audit: auditStore, Hat: srv.StickyHat,
		}
		go srv.Telegram.Run(context.Background())
	}

	// PDF text extraction for document uploads (PDFium via wasm; best-effort).
	// The cache saves recompiling PDFium (~4 s) at every start (a dot directory:
	// wazero makes it 0700, and Go tooling walking the module must skip it). One-off commands
	// don't use it: run as another user, they could leave files the service can't read.
	if ex, err := pdfextract.NewCached(filepath.Join(cfg.DataDir, ".cache", "wazero")); err != nil {
		log.Printf("pdf extraction unavailable: %v", err)
	} else {
		srv.PDFExtract = ex
		ag.PDFPages = ex
		defer ex.Close()
		useVisionOCR(cfg, docConv, router, ex)
	}

	srv.Converter = docConv
	if c := srv.Converter; c != nil {
		if c.Healthy(context.Background()) {
			log.Printf("%s: converting PDF/DOCX uploads", c.Name())
		} else {
			log.Printf("%s: configured but not responding; uploads will retry it and fall back to built-in extractors", c.Name())
		}
	}

	// Queue onboarding for any existing users who still need it.
	srv.SweepOnboarding(context.Background())

	// Backfill catalogue descriptions for documents that have none (their
	// at-upload attempt lost to model contention). Backgrounded LLM work.
	go srv.SweepDocumentDescriptions(context.Background())

	// Background maintenance: expire memories, sweep old session logs, and evict
	// stale per-user tmp dumps (hourly).
	go maintenance(authStore, store, memStore, sessionLog, ag, cfg.DataRetentionDaysValue())

	// Start the cron scheduler (1-minute granularity; each due job runs in its
	// own goroutine).
	srv.CronSched.Start(context.Background())

	// Background session auto-titler: names idle, generically-titled sessions.
	go ag.RunAutoTitle(context.Background(), cfg.Agent.AutoTitle.EnabledValue())

	httpServer := &http.Server{
		Addr:    cfg.Server.Addr,
		Handler: srv.Router(),
	}
	log.Printf("harlequin-server listening on %s (data dir %s)", cfg.Server.Addr, cfg.DataDir)
	if cfg.Server.Web.Dir != "" {
		log.Printf("web UI: serving static files from %q at /", cfg.Server.Web.Dir)
	}
	if err := httpServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatalf("server: %v", err)
	}
}

// sessionHubAgent adapts the concrete agent + storage to the sessionhub.Agent
// interface, so the hub package itself stays free of the storage/sqlite link
// chain (and unit-testable).
type sessionHubAgent struct {
	ag       *agent.Agent
	store    *storage.Manager
	sessions *session.Store
}

func (a sessionHubAgent) Run(ctx context.Context, projectID, sessionID, userID int64, username, role, api, iface, content, effort string, emit func(types.StreamEvent)) error {
	return a.ag.Run(ctx, projectID, sessionID, userID, username, role, api, iface, content, effort, emit)
}

func (a sessionHubAgent) LastMessageID(ctx context.Context, projectID, userID, sessionID int64) (int64, error) {
	var id int64
	read := func(db *sql.DB) error {
		var e error
		id, e = a.sessions.LastMessageID(ctx, db, sessionID)
		return e
	}
	if projectID > 0 {
		return id, a.store.WithProject(ctx, projectID, read)
	}
	return id, a.store.WithUser(ctx, userID, read)
}

// webFetchAdapter adapts the web fetcher to the jsrun.Fetcher interface so the
// sandbox fetch() reuses the same anti-bot headers, redirect handling, and SSRF
// guard as the WebFetch tool.
type webFetchAdapter struct{ c *webfetch.Client }

func (a webFetchAdapter) FetchRaw(ctx context.Context, url string) (jsrun.FetchResult, error) {
	r, err := a.c.FetchRaw(ctx, url)
	if err != nil {
		return jsrun.FetchResult{}, err
	}
	return jsrun.FetchResult{Status: r.Status, Body: r.Body, Truncated: r.Truncated, FinalURL: r.FinalURL, ContentType: r.ContentType}, nil
}

// emptySessionMaxAge: empty "New session" placeholders idle this long are
// deleted by the hourly sweep (a rolling 7 days, so restarts don't reset the clock).
const emptySessionMaxAge = 7 * 24 * time.Hour

func maintenance(authStore *auth.Store, store *storage.Manager, mem *memory.Store, sessionLog *sessionlog.Logger, ag *agent.Agent, dataRetentionDays int) {
	const sweepInterval = time.Hour
	ticker := time.NewTicker(sweepInterval)
	defer ticker.Stop()
	sweep := func() {
		ctx := context.Background()
		_, _ = mem.SweepExpiredDB(ctx, store.Shared)
		_ = store.EachUser(ctx, func(_ int64, udb *sql.DB) error {
			_, _ = mem.SweepExpiredDB(ctx, udb)
			_, _ = ag.Sessions.DeleteEmptyPlaceholders(ctx, udb, emptySessionMaxAge)
			return nil
		})
		sessionLog.SweepRetention(dataRetentionDays)
		ag.SweepTmp(dataRetentionDays)
		ag.SweepSheetCaches()
		authStore.PruneTokens(ctx)
	}
	sweep() // run once at startup, then every hour
	for range ticker.C {
		sweep()
	}
}

// recordUsage stores each finished LLM call's usage and cost in the attributed
// user's db (see llm.Attribution); calls without attribution (e.g. document
// descriptions) are only in the server log's per-call stats line.
func recordUsage(store *storage.Manager, us *usage.Store) llm.UsageRecorder {
	return func(ctx context.Context, provider, model string, u llm.Usage) {
		at, ok := llm.AttributionFrom(ctx)
		if !ok || at.UserID == 0 {
			// No acting user (background/delegated call): keep the spend anyway.
			wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cancel()
			if err := us.RecordUnattributed(wctx, store.System, provider, model, u.PromptTokens, u.CachedPromptTokens(), u.CompletionTokens, u.Cost); err != nil {
				log.Printf("usage: record unattributed call: %v", err)
			}
			return
		}
		var sid *int64
		if at.SessionID != 0 {
			sid = &at.SessionID
		}
		// The call's own ctx may be at its deadline by now; the write must land.
		wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if err := store.WithUser(wctx, at.UserID, func(udb *sql.DB) error {
			return us.Record(wctx, udb, at.ProjectID, sid, provider, model, u.PromptTokens, u.CachedPromptTokens(), u.CompletionTokens, u.Cost)
		}); err != nil {
			log.Printf("usage: record for user %d: %v", at.UserID, err)
		}
	}
}

// llmModelOptions converts the model suite's per-model settings for the providers.
func llmModelOptions(cfg *config.Config) map[string]llm.ModelOptions {
	out := make(map[string]llm.ModelOptions, len(cfg.ModelOptions))
	for model, o := range cfg.ModelOptions {
		out[model] = llm.ModelOptions{ReasoningEffort: o.ReasoningEffort, DropReasoning: !o.PassReasoning, DropSignatures: !o.PassSignatures}
	}
	return out
}

// newDocStore is the document store with the configured chunking and search
// fusion (the server and reingest-doc must chunk alike).
func newDocStore(cfg *config.Config, store *storage.Manager, embedder *embed.OpenAIEmbedder) *documents.Store {
	docStore := documents.NewStore(store.Shared, embedder)
	docStore.SetChunkConfig(documents.ChunkConfig{
		Strategy:      cfg.Documents.Chunker,
		SemAdjGate:    cfg.Documents.SemAdjGate,
		MaxChunkRunes: cfg.Documents.MaxChunkRunes,
		MinSentences:  cfg.Documents.MinSentences,
	})
	docStore.SetFusion(cfg.Documents.FTS5Weight, cfg.Documents.FTS5ScoreGatePct)
	docStore.SetEmbedConcurrency(cfg.DocEmbedConcurrency())
	return docStore
}

// newDocConverter is the optional converter for PDF/DOCX uploads — docling or
// xberg, whichever is configured; nil when neither is. Registered even when
// the instance is currently down: each upload retries it and falls back to
// the built-in extractors on failure.
func newDocConverter(cfg *config.Config) api.DocConverter {
	if base := cfg.Documents.Xberg.BaseURL; base != "" {
		if cfg.Documents.Docling.BaseURL != "" {
			log.Printf("documents: both xberg and docling are configured; using xberg")
		}
		return xberg.New(base, cfg.Documents.Xberg.Timeout.D(), cfg.Documents.Xberg.FastValue())
	}
	if base := cfg.Documents.Docling.BaseURL; base != "" {
		return docling.New(base, cfg.Documents.Docling.Timeout.D(), cfg.Documents.Docling.FastValue())
	}
	return nil
}

// useVisionOCR has docling read PDF pages without text with the vision model
// (vision_model_for_ocr).
func useVisionOCR(cfg *config.Config, conv api.DocConverter, router llm.Provider, ex *pdfextract.Extractor) {
	m := cfg.OCRVisionModel()
	if m == "" {
		return
	}
	dc, ok := conv.(*docling.Client)
	if !ok {
		log.Printf("documents: vision_model_for_ocr needs docling as the converter; ignored")
		return
	}
	dc.SetPageOCR((&ocrvision.Reader{Provider: router, Model: m, Render: ex.RenderPages, Context: ocrvision.OrgContext(cfg.Server.OrgName, cfg.Server.OrgDescription)}).Pages)
	log.Printf("documents: scanned PDF pages are OCRed with vision model %s", m)
}
