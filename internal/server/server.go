package server

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/go-redis/redis/v8"
	"github.com/vigilagent/vigilagent/internal/agent"
	"github.com/vigilagent/vigilagent/internal/attackgraph"
	"github.com/vigilagent/vigilagent/internal/audit"
	"github.com/vigilagent/vigilagent/internal/auth"
	"github.com/vigilagent/vigilagent/internal/compliance"
	"github.com/vigilagent/vigilagent/internal/confidence"
	"github.com/vigilagent/vigilagent/internal/config"
	"github.com/vigilagent/vigilagent/internal/cors"
	"github.com/vigilagent/vigilagent/internal/cost"
	"github.com/vigilagent/vigilagent/internal/costintel"
	"github.com/vigilagent/vigilagent/internal/database"
	"github.com/vigilagent/vigilagent/internal/email"
	"github.com/vigilagent/vigilagent/internal/extraction"
	"github.com/vigilagent/vigilagent/internal/featureflags"
	"github.com/vigilagent/vigilagent/internal/ipfilter"
	"github.com/vigilagent/vigilagent/internal/knowledge"
	"github.com/vigilagent/vigilagent/internal/llm"
	"github.com/vigilagent/vigilagent/internal/memory"
	mw "github.com/vigilagent/vigilagent/internal/middleware"
	"github.com/vigilagent/vigilagent/internal/queue"
	"github.com/vigilagent/vigilagent/internal/repository"
	"github.com/vigilagent/vigilagent/internal/requirements"
	"github.com/vigilagent/vigilagent/internal/router"
	"github.com/vigilagent/vigilagent/internal/scanner"
	"github.com/vigilagent/vigilagent/internal/schema"
	"github.com/vigilagent/vigilagent/internal/skillengine"
	"github.com/vigilagent/vigilagent/internal/skills"
	"github.com/vigilagent/vigilagent/internal/telemetry"
	"github.com/vigilagent/vigilagent/internal/tools"
	"github.com/vigilagent/vigilagent/internal/webhook"
)

type Server struct {
	cfg            *config.Config
	router         *router.Router
	db             *database.Postgres
	redis          *database.Redis
	nats           *queue.NATS
	cleanup        func()
	hotReload      *config.HotReloader
	shutdownCtx    context.Context
	shutdownCancel context.CancelFunc
}

func New(cfg *config.Config) (*Server, error) {
	if err := cfg.Validate(); err != nil {
		return nil, fmt.Errorf("invalid configuration: %w", err)
	}

	// #nosec context_leak: background context for long-running startup/worker/lifecycle code - no request context exists here
	shutdownCtx, shutdownCancel := context.WithCancel(context.Background())
	srv := &Server{
		cfg:            cfg,
		shutdownCtx:    shutdownCtx,
		shutdownCancel: shutdownCancel,
	}

	isDev := cfg.Server.Env == "development" || cfg.Server.Env == "dev"
	maxDBAttempts := 10
	if isDev {
		maxDBAttempts = 1
	}

	// Connect to PostgreSQL with retry (services may not be ready yet in Docker)
	var err error
	var db *database.Postgres
	for attempt := 1; attempt <= maxDBAttempts; attempt++ {
		// #nosec context_leak: background context for long-running startup/worker/lifecycle code - no request context exists here
		db, err = database.NewPostgres(context.Background(), &cfg.Database)
		if err == nil {
			break
		}
		if !isDev {
			slog.Warn("database connection failed, retrying...", "attempt", attempt, "max", maxDBAttempts, "error", err)
			// #nosec time_sleep_in_handler: startup retry backoff / worker pacing, not a request handler
			time.Sleep(time.Duration(attempt) * 2 * time.Second)
		}
	}
	if err != nil {
		if isDev {
			slog.Warn("database connection failed; continuing in mock/in-memory mode for development", "error", err)
			db = nil
		} else {
			return nil, fmt.Errorf("database initialization failed after %d attempts: %w", maxDBAttempts, err)
		}
	}
	srv.db = db

	if db != nil {
		if runMigrationsOnStartup() {
			slog.Warn("applying database migrations inline at startup",
				"hint", "set VIGILAGENT_RUN_MIGRATIONS=false in production and run cmd/migrate before rolling out")
			if err := srv.runMigrations(); err != nil {
				db.Close()
				return nil, fmt.Errorf("database migration failed: %w", err)
			}
		} else {
			slog.Info("inline migrations disabled (VIGILAGENT_RUN_MIGRATIONS=false); schema is expected to be migrated by cmd/migrate")
		}
		// Recover stuck tasks from previous crash
		// #nosec context_leak: background context for long-running startup/worker/lifecycle code - no request context exists here
		if err := recoverStuckTasks(context.Background(), db); err != nil {
			slog.Warn("failed to recover stuck tasks", "error", err)
		}
	}

	// Connect to Redis with retry
	var rds *database.Redis
	maxRedisAttempts := 5
	if isDev {
		maxRedisAttempts = 1
	}
	for attempt := 1; attempt <= maxRedisAttempts; attempt++ {
		// #nosec context_leak: background context for long-running startup/worker/lifecycle code - no request context exists here
		rds, err = database.NewRedis(context.Background(), &cfg.Redis)
		if err == nil {
			break
		}
		if !isDev {
			slog.Warn("redis connection failed, retrying...", "attempt", attempt, "max", maxRedisAttempts, "error", err)
			// #nosec time_sleep_in_handler: startup retry backoff / worker pacing, not a request handler
			time.Sleep(time.Duration(attempt) * 2 * time.Second)
		}
	}
	if err != nil {
		if isDev {
			slog.Warn("redis connection failed; continuing in in-memory mode for development", "error", err)
			rds = nil
		} else {
			if db != nil {
				db.Close()
			}
			return nil, fmt.Errorf("redis initialization failed after %d attempts: %w", maxRedisAttempts, err)
		}
	}
	srv.redis = rds

	// Connect to NATS with retry
	var natsConn *queue.NATS
	maxNatsAttempts := 5
	if isDev {
		maxNatsAttempts = 1
	}
	for attempt := 1; attempt <= maxNatsAttempts; attempt++ {
		natsConn, err = queue.NewNATS(&cfg.NATS)
		if err == nil {
			break
		}
		if !isDev {
			slog.Warn("nats connection failed, retrying...", "attempt", attempt, "max", maxNatsAttempts, "error", err)
			// #nosec time_sleep_in_handler: startup retry backoff / worker pacing, not a request handler
			time.Sleep(time.Duration(attempt) * 2 * time.Second)
		}
	}
	if err != nil {
		if isDev {
			slog.Warn("nats connection failed; continuing without NATS for development", "error", err)
			natsConn = nil
		} else {
			if db != nil {
				db.Close()
			}
			if rds != nil {
				rds.Close()
			}
			return nil, fmt.Errorf("nats initialization failed after %d attempts: %w", maxNatsAttempts, err)
		}
	}
	srv.nats = natsConn

	jwtSvc := auth.NewJWT(&cfg.Auth)
	apiKeySvc := auth.NewAPIKeyService(cfg.Auth.APIKeyPrefix)

	// #nosec context_leak: background context for long-running startup/worker/lifecycle code - no request context exists here
	cleanup, err := telemetry.Setup(context.Background(), "vigilagent", "1.0.0")
	if err != nil {
		slog.Warn("opentelemetry setup failed, continuing without tracing", "error", err)
	} else {
		// #nosec context_leak: cleanup runs at shutdown, outside any request context
		srv.cleanup = func() { _ = cleanup(context.Background()) }
	}

	// #nosec context_leak: background context for long-running startup/worker/lifecycle code - no request context exists here
	var conn *database.Conn
	if db != nil {
		conn = db.Conn()
	}

	var redisClient *redis.Client
	if rds != nil {
		redisClient = rds.Client
	}
	userRepo := repository.NewUserRepository(conn)
	orgRepo := repository.NewOrganizationRepository(conn)
	projectRepo := repository.NewProjectRepository(conn)
	agentRepo := repository.NewAgentRepository(conn)
	sessionRepo := repository.NewSessionRepository(conn)
	eventRepo := repository.NewEventRepository(conn)
	apiKeyRepo := repository.NewAPIKeyRepository(conn)
	taskRepo := repository.NewTaskRepository(conn)
	skillRepo := repository.NewSkillRepository(conn)
	alertRepo := repository.NewAlertRepository(conn)

	apiKeyAuth := mw.NewAPIKeyAuth(conn)
	// The VS Code extension's "Local development (no API key needed)" wizard
	// stores the literal key "local-dev". Honor it only in development
	// environments; production deployments keep rejecting it (inert bypass).
	if isDev {
		apiKeyAuth.AllowLocalDev()
		slog.Info("local development API key bypass enabled (key: local-dev)")
	}
	rl := mw.NewRateLimiter(redisClient, 100, time.Minute)
	authRL := mw.NewRateLimiter(redisClient, 10, time.Minute)

	defaultModel := cfg.LLM.DefaultModel
	if cfg.LLM.CustomKey != "" && cfg.LLM.CustomBaseURL != "" {
		// Register the model price before the router snapshots AllPrices().
		llm.RegisterCustomModel(cfg.LLM.CustomModel)
		customModel := cfg.LLM.CustomModel
		if customModel == "" {
			customModel = llm.DefaultCustomModel
		}
		// A configured custom endpoint is the operator's chosen provider:
		// pin generation + analysis to it.
		defaultModel = customModel
	}

	modelRouter := llm.NewModelRouter(&llm.RouterConfig{
		DefaultModel:  defaultModel,
		BudgetPerTask: cfg.LLM.BudgetPerTask,
	})

	if cfg.LLM.OpenAIKey != "" {
		oaiProvider := llm.NewOpenAI(cfg.LLM.OpenAIKey)
		modelRouter.RegisterProvider("openai", oaiProvider)
		slog.Info("registered OpenAI provider")
	}
	if cfg.LLM.AnthropicKey != "" {
		anthropicProvider := llm.NewAnthropic(cfg.LLM.AnthropicKey)
		modelRouter.RegisterProvider("anthropic", anthropicProvider)
		slog.Info("registered Anthropic provider")
	}
	if cfg.LLM.GeminiKey != "" {
		geminiProvider, err := llm.NewGemini(cfg.LLM.GeminiKey)
		if err != nil {
			slog.Warn("failed to create Gemini provider", "error", err)
		} else {
			modelRouter.RegisterProvider("gemini", geminiProvider)
			slog.Info("registered Gemini provider")
		}
	}
	if cfg.LLM.OpenRouterKey != "" {
		openrouterProvider := llm.NewOpenRouter(cfg.LLM.OpenRouterKey)
		modelRouter.RegisterProvider("openrouter", openrouterProvider)
		slog.Info("registered OpenRouter provider")
	}
	if cfg.LLM.MistralKey != "" {
		mistralProvider := llm.NewMistral(cfg.LLM.MistralKey)
		modelRouter.RegisterProvider("mistral", mistralProvider)
		slog.Info("registered Mistral provider")
	}
	if cfg.LLM.GroqKey != "" {
		groqProvider := llm.NewGroq(cfg.LLM.GroqKey)
		modelRouter.RegisterProvider("groq", groqProvider)
		slog.Info("registered Groq provider")
	}
	if cfg.LLM.NVIDIANIMKey != "" {
		nimProvider := llm.NewNVIDIANIM(cfg.LLM.NVIDIANIMKey)
		modelRouter.RegisterProvider("nvidia_nim", nimProvider)
		slog.Info("registered NVIDIA NIM provider")
	}
	if cfg.LLM.CohereKey != "" {
		cohereProvider := llm.NewCohere(cfg.LLM.CohereKey)
		modelRouter.RegisterProvider("cohere", cohereProvider)
		slog.Info("registered Cohere provider")
	}
	if cfg.LLM.CustomKey != "" && cfg.LLM.CustomBaseURL != "" {
		customProvider := llm.NewOpenAIWithBaseURL(cfg.LLM.CustomKey, cfg.LLM.CustomBaseURL)
		modelRouter.RegisterProvider(string(llm.ProviderCustom), customProvider)
		slog.Info("registered custom OpenAI-compatible provider", "base_url", cfg.LLM.CustomBaseURL)
	}

	budgetMgr := cost.NewBudgetManager(conn, 0, cfg.LLM.BudgetPerTask)
	var webhookEngine *webhook.Engine
	if db != nil {
		webhookEngine = webhook.NewEngine(db.Pool)
		budgetMgr.OnExceeded(func(ctx context.Context, err *cost.BudgetExceededError) {
			webhookEngine.Dispatch(ctx, webhook.Event{
				Type: "budget.exceeded",
				Payload: map[string]interface{}{
					"type":     err.Type,
					"id":       err.ID,
					"usage":    err.Usage,
					"budget":   err.Budget,
					"proposed": err.Proposed,
				},
			})
		})
	}
	modelRouter.SetBudgetGuard(budgetMgr)
	modelRouter.SetCache(llm.NewInMemoryCache(time.Hour))
	// Backend-credential entries get their own namespace so a BYOK request can
	// never hit a completion produced with the deployment's keys (and vice
	// versa). BYOK routers set their own namespace from the key hash.
	modelRouter.SetCacheNamespace(llm.CacheNamespaceForKey(""))
	slog.Info("router budget enforcement + response cache enabled", "budget_per_task", cfg.LLM.BudgetPerTask)

	toolRegistry := tools.NewToolRegistry()
	toolRegistry.Register(&tools.ReadFileTool{})
	toolRegistry.Register(&tools.WriteFileTool{})
	toolRegistry.Register(&tools.EditFileTool{})
	toolRegistry.Register(&tools.ListDirectoryTool{})
	toolRegistry.Register(&tools.RunCommandTool{})
	toolRegistry.Register(&tools.SearchCodeTool{})

	// Initialize agent engine
	agentExec := agent.NewAgent(modelRouter, toolRegistry)

	// Initialize memory manager with optional OpenAI embeddings
	var memMgr *memory.Manager
	if cfg.LLM.OpenAIKey != "" {
		memMgr = memory.NewManagerWithEmbedder(conn, memory.NewOpenAIEmbedder(cfg.LLM.OpenAIKey))
		slog.Info("memory manager using OpenAI embeddings")
	} else {
		memMgr = memory.NewManager(conn)
		slog.Warn("no OpenAI key; memory recall running without embeddings (zero vectors)")
	}

	// Wire memory system into agent for episodic recall during task execution
	// Enable Redis-backed working memory so messages survive restarts.
	if rds != nil && rds.Client != nil {
		memMgr.EnableRedisBacking(rds.Client, "global")
	}
	agentExec.SetMemory(&memoryAdapter{mgr: memMgr})
	slog.Info("agent memory wired", "layers", "working+episodic+semantic")

	go modelRouter.StartHealthChecks(shutdownCtx, 2*time.Minute)

	// Wire email service — prefer SendGrid over SMTP when configured.
	var emailSender email.Sender
	if cfg.SendGrid.APIKey != "" {
		emailSender = email.NewSendGridSender(email.SendGridConfig{
			APIKey:    cfg.SendGrid.APIKey,
			FromEmail: cfg.SendGrid.FromEmail,
			FromName:  cfg.SendGrid.FromName,
		})
		slog.Info("email sender configured", "provider", "sendgrid")
	} else if cfg.SMTP.Host != "" {
		emailSender = email.NewSMTPSender(email.SMTPConfig{
			Host:     cfg.SMTP.Host,
			Port:     cfg.SMTP.Port,
			Username: cfg.SMTP.Username,
			Password: cfg.SMTP.Password,
			From:     cfg.SMTP.From,
			FromName: cfg.SMTP.FromName,
		})
		slog.Info("email sender configured", "provider", "smtp", "host", cfg.SMTP.Host)
	} else {
		emailSender = &email.NoOpSender{}
		slog.Info("email sender: no-op (no provider configured)")
	}
	// Use Redis-backed token store for email verification tokens (survives restarts)
	var verificationSvc *email.VerificationService
	if rds != nil && rds.Client != nil {
		redisTokenStore := email.NewRedisTokenStore(rds.Client, 24*time.Hour)
		verificationSvc = email.NewVerificationServiceWithRedis(emailSender, redisTokenStore)
		slog.Info("email verification service: Redis-backed token store")
	} else {
		verificationSvc = email.NewVerificationService(emailSender)
		slog.Warn("email verification service: in-memory token store (tokens lost on restart)")
	}
	go verificationSvc.Cleanup(shutdownCtx, 1*time.Hour)

	// Wire feature flags
	featureFlagMgr := featureflags.NewManager(conn)
	if conn != nil {
		featureFlagMgr.StartRefresh(shutdownCtx, 5*time.Minute)
		// #nosec context_leak: background context for long-running startup/worker/lifecycle code - no request context exists here
		_ = featureflags.EnsureTable(context.Background(), conn)
	} else {
		slog.Warn("feature flags: skipping DB setup (no database connection)")
	}

	// Wire RAG engine for skill marketplace search
	skillRAG := skills.NewRAGEngine(conn, memory.NewNoOpEmbedder(1536))
	if conn != nil {
		// #nosec context_leak: DB bootstrap at startup, outside any request context
		_ = skills.EnsureRequiredTables(context.Background(), conn)
	} else {
		slog.Warn("skill RAG: skipping DB setup (no database connection)")
	}

	// Unified middleware pipeline: built exactly once here, injected into the
	// router, and closed from the server's cleanup chain. The scanner is the
	// SAME engine instance the router uses, so /api/v1/middleware/process
	// reports byte-identical findings whether it runs through the pipeline or
	// the router-local fallback.
	scanEngine := scanner.NewEngine(scanner.NewBuiltinAnalyzer())
	midPipeline := mw.NewPipeline(mw.Deps{
		Scanner:    scanEngine,
		Extraction: extraction.NewEngine(),
	}, mw.DefaultPipelineConfig())
	prevCleanup := srv.cleanup
	srv.cleanup = func() {
		midPipeline.Close()
		if prevCleanup != nil {
			prevCleanup()
		}
	}
	slog.Info("middleware pipeline wired",
		"stages", len(mw.StageOrder()),
		"scan", true,
		"extraction", true)

	opts := router.Options{
		Config:             cfg,
		DB:                 db,
		Redis:              rds,
		NATS:               natsConn,
		JWT:                jwtSvc,
		APIKeys:            apiKeySvc,
		APIAuth:            apiKeyAuth,
		RateLimit:          rl,
		AuthRateLimit:      authRL,
		Users:              userRepo,
		Orgs:               orgRepo,
		Projects:           projectRepo,
		Agents:             agentRepo,
		Sessions:           sessionRepo,
		Events:             eventRepo,
		APIKeyRepo:         apiKeyRepo,
		Tasks:              taskRepo,
		Skills:             skillRepo,
		Alerts:             alertRepo,
		AgentExec:          agentExec,
		LLMRouter:          modelRouter,
		Memory:             memMgr,
		Engine:             scanEngine,
		Requirements:       requirements.NewResolver(),
		Validator:          schema.NewValidator(),
		Compliance:         compliance.NewChecker(),
		MiddlewarePipeline: midPipeline,
		Knowledge:          knowledge.NewGraph(),
		HITLQueue:          mw.NewHITLQueue(redisClient, 5*time.Minute), // shared with agent via hitlAdapter below
		PlanRateLimiter:    mw.NewPlanAwareRateLimiter(redisClient),
		UsageMetering:      mw.NewUsageMeteringMiddleware(redisClient),
		QuotaEnforcer:      mw.NewQuotaEnforcer(redisClient),
		SkillEngine:        skillengine.NewEngine(),
		Confidence:         confidence.NewEngine(),
		AttackGraph:        attackgraph.NewEngine(),
		Audit:              audit.NewEngine(audit.NewMemoryStore()),
		Budget:             budgetMgr,
		Webhook:            webhookEngine,
		CostIntel:          costintel.NewEngine(),
		Email:              verificationSvc,
		FeatureFlags:       featureFlagMgr,
		SkillRAG:           skillRAG,
	}

	// Production always takes the middleware constructor. Previously the
	// no-CORS branch fell back to router.New(opts) and the CORS branch passed a
	// MiddlewareConfig with only RequestID/Timeout/CORS set, so IP filtering
	// was never mounted and the two paths enforced different stacks.
	r := router.NewWithMiddleware(opts, buildMiddlewareConfig(cfg))
	srv.router = r

	// Wire HITL queue into agent so tools requiring approval block until human decides.
	// Uses the SAME queue instance that was passed to the router via opts.HITLQueue.
	agentExec.SetHITLQueue(&hitlAdapter{queue: opts.HITLQueue})
	slog.Info("agent HITL queue wired", "timeout", "5m")

	// Start background event purger (delete events older than 90 days, daily)
	if db != nil {
		// #nosec context_leak: background context for long-running startup/worker/lifecycle code - no request context exists here
		eventCancel := db.StartEventPurger(context.Background(), 90, 24*time.Hour)
		oldCleanup := srv.cleanup
		srv.cleanup = func() {
			eventCancel() // stop purger
			if oldCleanup != nil {
				oldCleanup() // stop telemetry
			}
		}

		// Start session cleanup goroutine (expire sessions inactive > 30 min, check every 5 min)
		// #nosec context_leak: background context for long-running startup/worker/lifecycle code - no request context exists here
		sessCancel := sessionRepo.StartStaleSessionCleanup(context.Background(), 30*time.Minute, 5*time.Minute)
		sessOldCleanup := srv.cleanup
		srv.cleanup = func() {
			sessCancel()     // stop session cleanup
			sessOldCleanup() // stop event purger + telemetry
		}
	}

	// Start config hot reload watcher
	hotReload := config.NewHotReloader(cfg)
	hotReload.OnChange(func(newCfg *config.Config) {
		slog.Info("hot reload: updating model router config")
		modelRouter.SetPrices(llm.AllPrices())
		if newCfg.LLM.DefaultModel != "" {
			slog.Info("hot reload: new default model", "model", newCfg.LLM.DefaultModel)
		}
	})
	// #nosec context_leak: background context for long-running startup/worker/lifecycle code - no request context exists here
	go hotReload.Start(context.Background())
	srv.hotReload = hotReload

	// Start background API key expiry cleanup (run once at startup, then hourly)
	if conn != nil {
		// Run immediately on startup
		go func() {
			// #nosec context_leak: startup cleanup goroutine, outside any request context
			n, err := apiKeyRepo.CleanupExpiredKeys(context.Background())
			if err != nil {
				slog.Warn("apikey cleanup (startup) failed", "error", err)
			} else if n > 0 {
				slog.Info("apikey cleanup (startup)", "cleaned", n)
			}
		}()
		// Then hourly
		// #nosec context_leak: hourly cleanup goroutine, outside any request context
		keyCancel := apiKeyRepo.StartExpiredKeyCleanup(context.Background(), 1*time.Hour)
		oldCleanup2 := srv.cleanup
		srv.cleanup = func() {
			keyCancel()
			if oldCleanup2 != nil {
				oldCleanup2()
			}
		}
	}

	// NOTE: pg_trgm extension should be created via migrations or manually.
	// CREATE EXTENSION requires superuser and hangs through connection poolers.

	slog.Info("server initialized successfully")
	return srv, nil
}

func (s *Server) Router() *router.Router {
	return s.router
}

// buildMiddlewareConfig assembles the router's middleware configuration from
// the app config plus defaults. Every field maps to a layer that
// internal/router/middleware_wiring.go actually mounts — no invented keys.
//
// Audit logging and JWT blacklist/revocation are not listed here: the router
// builds them from its own Options.DB/Options.Redis inside
// initSecurityDependencies and the shared hardening stack mounts them.
func buildMiddlewareConfig(cfg *config.Config) *router.MiddlewareConfig {
	// Generic request deadline. Keep the historical 30s, but never exceed the
	// server write timeout, otherwise the graceful timeout response can no
	// longer be written to the client. LLM-backed endpoints get their own
	// bounded deadline inside setupResilienceMiddleware.
	timeout := 30 * time.Second
	if cfg.Server.WriteTimeout > 0 && cfg.Server.WriteTimeout < timeout {
		timeout = cfg.Server.WriteTimeout
	}

	mcfg := &router.MiddlewareConfig{
		RequestID: true,
		Timeout:   timeout,
		// IP allow/deny filtering. No config keys exist for lists yet, so use
		// the default-open filter: mounting it makes the layer live (deny rules
		// can be added at runtime) without changing behaviour for deployments
		// that never configure it.
		IPFilter: ipfilter.NewFilter(),
	}

	if len(cfg.CORS.AllowedOrigins) > 0 {
		methods := cfg.CORS.AllowedMethods
		if len(methods) == 0 {
			methods = []string{"GET", "POST", "PUT", "PATCH", "DELETE", "OPTIONS"}
		}
		headers := cfg.CORS.AllowedHeaders
		if len(headers) == 0 {
			headers = []string{"Accept", "Authorization", "Content-Type", "X-API-Key", "X-Request-ID"}
		}
		mcfg.CORS = &cors.Config{
			AllowOrigins:     cfg.CORS.AllowedOrigins,
			AllowMethods:     methods,
			AllowHeaders:     headers,
			AllowCredentials: cfg.CORS.AllowCredentials,
			MaxAge:           3600,
		}
	} else if cfg.Server.Env == "production" {
		// Zero configured origins in production means "same-origin only", not
		// "any origin". DefaultConfig() would emit Access-Control-Allow-Origin: *.
		prod := cors.ProductionConfig(nil)
		mcfg.CORS = &prod
	} else {
		// Development keeps the permissive default so local tooling works
		// without a config file.
		def := cors.DefaultConfig()
		mcfg.CORS = &def
	}
	return mcfg
}

//lint:ignore U1000 asserted by server_test.go
var version = "dev"

func (s *Server) Shutdown(ctx context.Context) error {
	slog.Info("cleaning up server resources")
	if s.shutdownCancel != nil {
		s.shutdownCancel()
	}
	if s.router != nil {
		s.router.Shutdown()
	}
	if s.hotReload != nil {
		s.hotReload.Stop()
	}
	if s.cleanup != nil {
		s.cleanup()
	}
	if s.nats != nil {
		// Drain in-flight messages before closing
		drainCtx, drainCancel := context.WithTimeout(ctx, 10*time.Second)
		defer drainCancel()
		if err := s.nats.Drain(drainCtx); err != nil {
			slog.Warn("NATS drain failed, forcing close", "error", err)
			s.nats.Close()
		}
	}
	if s.redis != nil {
		s.redis.Close()
	}
	if s.db != nil {
		s.db.Close()
	}
	slog.Info("server resources cleaned up")
	return nil
}

func (s *Server) runMigrations() error {
	migrationsDir := os.Getenv("MIGRATIONS_DIR")
	if migrationsDir == "" {
		migrationsDir = "migrations"
	}
	// #nosec context_leak: background context for long-running startup/worker/lifecycle code - no request context exists here
	return database.Migrate(context.Background(), s.db.Pool, migrationsDir)
}

// runMigrationsOnStartup reports whether the API should apply pending
// migrations in-process.
//
// Default is true so `go run ./cmd/api` still bootstraps a fresh development
// database. Production deployments set VIGILAGENT_RUN_MIGRATIONS=false and run
// cmd/migrate as a separate Job/init step: every replica migrating at once
// means N pods racing for the same advisory lock inside server.New(), where a
// slow migration looks like a pod that never binds :8080.
func runMigrationsOnStartup() bool {
	raw := strings.TrimSpace(os.Getenv("VIGILAGENT_RUN_MIGRATIONS"))
	if raw == "" {
		return true
	}
	enabled, err := strconv.ParseBool(raw)
	if err != nil {
		slog.Warn("invalid VIGILAGENT_RUN_MIGRATIONS value, falling back to enabled",
			"value", raw, "error", err)
		return true
	}
	return enabled
}

// hitlAdapter bridges middleware.HITLQueue to agent.HITLSubmitter.
// It converts between the two HITLCheckpointEntry types to avoid import cycles.
type hitlAdapter struct {
	queue *mw.HITLQueue
}

func (h *hitlAdapter) Submit(ctx context.Context, entry *agent.HITLCheckpointEntry) (*agent.HITLCheckpointEntry, error) {
	mwEntry := &mw.HITLCheckpointEntry{
		ID:          entry.ID,
		TaskID:      entry.TaskID,
		UserID:      entry.UserID,
		OrgID:       entry.OrgID,
		StepIndex:   entry.StepIndex,
		Description: entry.Description,
		Tool:        entry.Tool,
		Params:      entry.Params,
		Options:     entry.Options,
	}

	result, err := h.queue.Submit(ctx, mwEntry)
	if err != nil {
		return nil, err
	}

	return &agent.HITLCheckpointEntry{
		ID:          result.ID,
		TaskID:      result.TaskID,
		UserID:      result.UserID,
		OrgID:       result.OrgID,
		StepIndex:   result.StepIndex,
		Description: result.Description,
		Tool:        result.Tool,
		Params:      result.Params,
		Options:     result.Options,
		Status:      result.Status,
	}, nil
}

// memoryAdapter bridges memory.Manager to agent.MemoryStore.
type memoryAdapter struct {
	mgr *memory.Manager
}

func (a *memoryAdapter) Recall(ctx context.Context, userID, query string, limit int) ([]agent.MemoryResult, error) {
	results, err := a.mgr.Recall(ctx, userID, query, limit)
	if err != nil {
		return nil, err
	}
	out := make([]agent.MemoryResult, len(results))
	for i, r := range results {
		out[i] = agent.MemoryResult{
			Type:    r.Type,
			Content: r.Content,
			Score:   r.Score,
		}
	}
	return out, nil
}

func (a *memoryAdapter) StoreEpisode(ctx context.Context, userID, episodeType, title, content string, importance float64) error {
	return a.mgr.StoreEpisode(ctx, userID, episodeType, title, content, importance)
}

// recoverStuckTasks marks tasks stuck in non-terminal states for > 5 minutes
// as failed. This handles tasks that were interrupted by a server crash.
func recoverStuckTasks(ctx context.Context, db *database.Postgres) error {
	if db == nil || db.Pool == nil {
		return nil
	}
	query := `
		UPDATE tasks
		SET status = 'failed',
		    error = 'task was running when server restarted',
		    updated_at = NOW()
		WHERE status IN ('executing', 'planning', 'waiting_hitl', 'pending')
		  AND updated_at < NOW() - INTERVAL '5 minutes'
	`
	tag, err := db.Pool.Exec(ctx, query)
	if err != nil {
		return fmt.Errorf("failed to update stuck tasks: %w", err)
	}
	if n := tag.RowsAffected(); n > 0 {
		slog.Info("recovered stuck tasks", "count", n)
	}
	return nil
}
