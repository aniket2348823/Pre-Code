package router

import (
	"context"
	"net/http"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/vigilagent/vigilagent/internal/agent"
	"github.com/vigilagent/vigilagent/internal/attackgraph"
	"github.com/vigilagent/vigilagent/internal/audit"
	"github.com/vigilagent/vigilagent/internal/auth"
	"github.com/vigilagent/vigilagent/internal/compliance"
	"github.com/vigilagent/vigilagent/internal/confidence"
	"github.com/vigilagent/vigilagent/internal/config"
	"github.com/vigilagent/vigilagent/internal/cost"
	"github.com/vigilagent/vigilagent/internal/costintel"
	"github.com/vigilagent/vigilagent/internal/database"
	"github.com/vigilagent/vigilagent/internal/email"
	"github.com/vigilagent/vigilagent/internal/featureflags"
	"github.com/vigilagent/vigilagent/internal/knowledge"
	"github.com/vigilagent/vigilagent/internal/llm"
	"github.com/vigilagent/vigilagent/internal/memory"
	mw "github.com/vigilagent/vigilagent/internal/middleware"
	"github.com/vigilagent/vigilagent/internal/pipeline"
	"github.com/vigilagent/vigilagent/internal/queue"
	"github.com/vigilagent/vigilagent/internal/repository"
	"github.com/vigilagent/vigilagent/internal/requirements"
	"github.com/vigilagent/vigilagent/internal/scanner"
	"github.com/vigilagent/vigilagent/internal/schema"
	"github.com/vigilagent/vigilagent/internal/skillengine"
	"github.com/vigilagent/vigilagent/internal/skills"
	"github.com/vigilagent/vigilagent/internal/webhook"
	"github.com/vigilagent/vigilagent/internal/websocket"
)

// Options holds all dependencies for the Router.
type Options struct {
	// Config
	Config *config.Config

	// Infrastructure
	DB      *database.Postgres
	Redis   *database.Redis
	NATS    *queue.NATS
	RedisDS interface{} // *redis.Client for rate limiter

	// Auth
	JWT           *auth.JWT
	APIKeys       *auth.APIKeyService
	APIAuth       *mw.APIKeyAuth
	RateLimit     *mw.RateLimiter
	AuthRateLimit *mw.RateLimiter

	// Repositories
	Users      *repository.UserRepository
	Orgs       *repository.OrganizationRepository
	Projects   *repository.ProjectRepository
	Agents     *repository.AgentRepository
	Sessions   *repository.SessionRepository
	Events     *repository.EventRepository
	APIKeyRepo *repository.APIKeyRepository
	Tasks      *repository.TaskRepository
	Skills     *repository.SkillRepository
	Alerts     *repository.AlertRepository

	// Engine
	AgentExec *agent.Agent
	LLMRouter *llm.ModelRouter
	Memory    *memory.Manager
	Budget    *cost.BudgetManager
	Worker    *queue.TaskWorker

	// Deterministic engine (static analysis)
	Engine *scanner.Engine

	// Deterministic engine (security requirements)
	Requirements *requirements.Resolver

	// Deterministic engine (schema validation)
	Validator *schema.Validator

	// Deterministic engine (compliance)
	Compliance *compliance.Checker

	// Unified validation pipeline
	Pipeline *pipeline.Pipeline

	// Unified middleware pipeline (sanitise → scan → extract → …). Built once
	// at startup and injected here so /api/v1/middleware/process runs the
	// shared implementation instead of the router-local duplicate. Nil means
	// the router falls back to that local implementation.
	MiddlewarePipeline *mw.Pipeline

	// Knowledge graph
	Knowledge *knowledge.Graph

	// HITL queue
	HITLQueue *mw.HITLQueue

	// Plan-based rate limiting
	PlanRateLimiter *mw.PlanAwareRateLimiter
	UsageMetering   *mw.UsageMeteringMiddleware
	QuotaEnforcer   *mw.QuotaEnforcer

	// Skill engine
	SkillEngine *skillengine.Engine

	// Confidence engine
	Confidence *confidence.Engine

	// Attack graph
	AttackGraph *attackgraph.Engine

	// Audit layer
	Audit *audit.Engine

	// Webhook engine for event notifications
	Webhook *webhook.Engine

	// Cost intelligence engine
	CostIntel *costintel.Engine

	// Email service
	Email *email.VerificationService

	// Feature flags
	FeatureFlags *featureflags.Manager

	// Skill marketplace RAG engine
	SkillRAG *skills.RAGEngine

	// Login rate limiter (per-IP + per-email progressive lockout)
	LoginRateLimiter *mw.LoginRateLimiter

	// API key creation rate limiter (per-user)
	APIKeyCreateRateLimiter *mw.APIKeyCreateRateLimiter
}

// Router holds all HTTP handlers and dependencies.
type Router struct {
	*chi.Mux
	cfg                   *config.Config
	db                    *database.Postgres
	rds                   *database.Redis
	nats                  *queue.NATS
	auth                  *auth.JWT
	apiKM                 *auth.APIKeyService
	apiKeyAuth            *mw.APIKeyAuth
	rl                    *mw.RateLimiter
	authRL                *mw.RateLimiter
	authSessionMiddleware *mw.AuthSessionMiddleware
	webhookEngine         *webhook.Engine
	wsManager             *WebSocketManager

	// Repositories
	users    *repository.UserRepository
	orgs     *repository.OrganizationRepository
	projects *repository.ProjectRepository
	agents   *repository.AgentRepository
	sessions *repository.SessionRepository
	events   *repository.EventRepository
	apiKeys  *repository.APIKeyRepository
	tasks    *repository.TaskRepository
	skills   *repository.SkillRepository
	alerts   *repository.AlertRepository

	// Engine
	agentExec         *agent.Agent
	llmRouter         *llm.ModelRouter
	memory            *memory.Manager
	budget            *cost.BudgetManager
	worker            *queue.TaskWorker
	engine            *scanner.Engine
	requirements      *requirements.Resolver
	validator         *schema.Validator
	complianceChecker *compliance.Checker
	pipeline          *pipeline.Pipeline
	midPipeline       *mw.Pipeline
	knowledge         *knowledge.Graph
	skillEng          *skillengine.Engine
	confidence        *confidence.Engine
	attackGraph       *attackgraph.Engine
	audit             *audit.Engine
	costIntel         *costintel.Engine
	hitlQueue         *mw.HITLQueue
	hitlHandler       *mw.HITLHandler
	hitlOnce          sync.Once
	planRateLimiter   *mw.PlanAwareRateLimiter
	usageMetering     *mw.UsageMeteringMiddleware
	quotaEnforcer     *mw.QuotaEnforcer
	lockout           mw.Lockout
	lockoutCancel     context.CancelFunc

	// Security middleware
	blacklist     *mw.JWTBlacklist
	auditLogger   *mw.AuditLogger
	csrf          *mw.CSRFMiddleware
	idempotency   *mw.IdempotencyMiddleware
	responseCache *mw.ResponseCache
	rlHeaders     *mw.RateLimitHeadersMiddleware

	// auditSinkOverride replaces auditLogger as the sink for the route-level
	// audit middleware. Tests inject a recorder here to assert that audit
	// runs after authentication (and exactly once).
	auditSinkOverride mw.AuditEventLogger

	// requestIDMounted guards against double-mounting requestid.Middleware
	// when both the shared hardening helper and the observability helper run.
	requestIDMounted bool

	// Login rate limiter (per-IP + per-email progressive lockout)
	loginRateLimiter *mw.LoginRateLimiter

	// API key creation rate limiter (per-user)
	apiKeyCreateRateLimiter *mw.APIKeyCreateRateLimiter

	// Email + Feature Flags + RAG
	email        *email.VerificationService
	featureFlags *featureflags.Manager
	skillRAG     *skills.RAGEngine

	// WebSocket
	wsHub     *websocket.Hub
	wsHandler *websocket.Handler

	requirementsHandlerFn http.HandlerFunc
	validateHandlerFn     http.HandlerFunc
	schemaHandlerFn       http.HandlerFunc
	complianceHandlerFn   http.HandlerFunc
	pipelineHandlerFn     http.HandlerFunc
	knowledgeHandlerFn    http.HandlerFunc
	skillEngineHandlerFn  http.HandlerFunc
	confidenceHandlerFn   http.HandlerFunc
	attackGraphHandlerFn  http.HandlerFunc
	auditHandlerFn        http.HandlerFunc
}

// newRouter creates a Router from Options without wiring middleware or routes.
func newRouter(opts Options) *Router {
	// Use Redis-backed lockout if Redis is available, otherwise in-memory
	var lockout mw.Lockout
	if opts.Redis != nil && opts.Redis.Client != nil {
		lockout = mw.NewLockout(opts.Redis.Client, 5, 15*time.Minute)
	} else {
		lockout = mw.NewAccountLockout(5, 15*time.Minute)
	}

	return &Router{
		Mux:                     chi.NewMux(),
		cfg:                     opts.Config,
		db:                      opts.DB,
		rds:                     opts.Redis,
		nats:                    opts.NATS,
		auth:                    opts.JWT,
		apiKM:                   opts.APIKeys,
		apiKeyAuth:              opts.APIAuth,
		rl:                      opts.RateLimit,
		authRL:                  opts.AuthRateLimit,
		users:                   opts.Users,
		orgs:                    opts.Orgs,
		projects:                opts.Projects,
		agents:                  opts.Agents,
		sessions:                opts.Sessions,
		events:                  opts.Events,
		apiKeys:                 opts.APIKeyRepo,
		tasks:                   opts.Tasks,
		skills:                  opts.Skills,
		alerts:                  opts.Alerts,
		agentExec:               opts.AgentExec,
		llmRouter:               opts.LLMRouter,
		memory:                  opts.Memory,
		budget:                  opts.Budget,
		worker:                  opts.Worker,
		engine:                  opts.Engine,
		requirements:            opts.Requirements,
		validator:               opts.Validator,
		complianceChecker:       opts.Compliance,
		pipeline:                opts.Pipeline,
		midPipeline:             opts.MiddlewarePipeline,
		knowledge:               opts.Knowledge,
		skillEng:                opts.SkillEngine,
		confidence:              opts.Confidence,
		attackGraph:             opts.AttackGraph,
		audit:                   opts.Audit,
		webhookEngine:           opts.Webhook,
		wsManager:               NewWebSocketManager(DefaultWebSocketManagerConfig()),
		lockout:                 lockout,
		costIntel:               opts.CostIntel,
		hitlQueue:               opts.HITLQueue,
		planRateLimiter:         opts.PlanRateLimiter,
		usageMetering:           opts.UsageMetering,
		quotaEnforcer:           opts.QuotaEnforcer,
		email:                   opts.Email,
		featureFlags:            opts.FeatureFlags,
		skillRAG:                opts.SkillRAG,
		loginRateLimiter:        opts.LoginRateLimiter,
		apiKeyCreateRateLimiter: opts.APIKeyCreateRateLimiter,
	}
}

// initSecurityDependencies wires security-critical components that both the
// default (New) and NewWithMiddleware construction paths must have. Missing
// these causes nil-pointer panics at request time (e.g. the API-key creation
// rate limiter), so both constructors share this initialization.
func (r *Router) initSecurityDependencies() {
	if r.db != nil && r.db.Pool != nil {
		r.authSessionMiddleware = mw.NewAuthSessionMiddleware(r.db.Conn())
	}

	// Initialize security middleware
	if r.rds != nil && r.rds.Client != nil {
		r.blacklist = mw.NewJWTBlacklist(r.rds.Client)
	}
	if r.db != nil && r.db.Pool != nil {
		r.auditLogger = mw.NewAuditLogger(r.db.Conn())
	}
	if r.cfg != nil {
		// Use JWT secret as CSRF secret for HMAC signing
		r.csrf = mw.NewCSRFMiddleware([]byte(r.cfg.Auth.JWTSecret))
	}
	r.idempotency = mw.NewIdempotencyMiddleware(10 * time.Minute)

	// Initialize login rate limiter if not provided
	if r.loginRateLimiter == nil {
		r.loginRateLimiter = mw.NewLoginRateLimiter(nil, mw.DefaultLoginRateLimiterConfig())
	}

	// Initialize API key creation rate limiter if not provided
	if r.apiKeyCreateRateLimiter == nil {
		r.apiKeyCreateRateLimiter = mw.NewAPIKeyCreateRateLimiter(nil, mw.DefaultAPIKeyCreateRateLimiterConfig())
	}
}

// auditSink returns the sink the route-level audit middleware should use, or
// nil when auditing is disabled (no database, no override).
func (r *Router) auditSink() mw.AuditEventLogger {
	if r.auditSinkOverride != nil {
		return r.auditSinkOverride
	}
	if r.auditLogger == nil {
		return nil
	}
	return r.auditLogger
}

// New creates a Router from an Options struct with the default middleware stack.
func New(opts Options) *Router {
	r := newRouter(opts)
	r.initSecurityDependencies()
	r.initHandlers()
	r.setupMiddleware()

	// WebSocket hub/handler wiring shared with NewWithMiddleware.
	r.initWebSocket()

	r.setupRoutes()
	return r
}

// initWebSocket builds the WebSocket hub and handler. Both constructors call
// it: keeping it out of New() alone meant the /ws route no-oped on any path
// that used NewWithMiddleware.
func (r *Router) initWebSocket() {
	r.wsHub = websocket.NewHub(100)
	go r.wsHub.Run()
	r.wsHandler = websocket.NewHandler(r.wsHub, func(token string) (string, bool) {
		if r.auth == nil {
			return "", false
		}
		claims, err := r.auth.ValidateToken(token)
		if err != nil {
			return "", false
		}
		return claims.UserID, true
	})
}

// initHandlers builds deterministic engine handlers at construction time.
func (r *Router) initHandlers() {
	// Start lockout cleanup goroutine for in-memory implementation
	if al, ok := r.lockout.(*mw.AccountLockout); ok {
		// #nosec context_leak: background context for long-running startup/worker/lifecycle code - no request context exists here
		ctx, cancel := context.WithCancel(context.Background())
		go al.Cleanup(ctx, 5*time.Minute)
		r.lockoutCancel = cancel
	}

	if r.engine == nil {
		r.engine = scanner.NewEngine(scanner.NewBuiltinAnalyzer())
	}

	reqResolver := r.requirements
	if reqResolver == nil {
		reqResolver = requirements.NewResolver()
	}
	r.requirementsHandlerFn = requirements.NewHTTPHandler(reqResolver)
	r.validateHandlerFn = requirements.NewValidateHTTPHandler(reqResolver)

	validator := r.validator
	if validator == nil {
		validator = schema.NewValidator()
	}
	r.schemaHandlerFn = schema.NewHTTPHandler(validator)

	checker := r.complianceChecker
	if checker == nil {
		checker = compliance.NewChecker()
	}
	r.complianceHandlerFn = compliance.NewHTTPHandler(checker)

	if r.pipeline == nil {
		r.pipeline = pipeline.NewPipeline(validator, reqResolver, checker, r.engine)
	}
	r.pipelineHandlerFn = pipeline.NewHTTPHandler(r.pipeline)

	kg := r.knowledge
	if kg == nil {
		kg = knowledge.NewGraph()
	}
	r.knowledgeHandlerFn = knowledge.NewHTTPHandler(kg)

	se := r.skillEng
	if se == nil {
		se = skillengine.NewEngine()
	}
	r.skillEngineHandlerFn = skillengine.NewHTTPHandler(se)

	ce := r.confidence
	if ce == nil {
		ce = confidence.NewEngine()
	}
	r.confidenceHandlerFn = confidence.NewHTTPHandler(ce)

	ag := r.attackGraph
	if ag == nil {
		ag = attackgraph.NewEngine()
	}
	r.attackGraphHandlerFn = attackgraph.NewHTTPHandler(ag)

	au := r.audit
	if au == nil {
		au = audit.NewEngine(audit.NewMemoryStore())
	}
	r.auditHandlerFn = audit.NewHTTPHandler(au)
}

// dispatchWebhook safely dispatches a webhook event, no-op when the engine is
// nil (e.g. dev/mock mode with no database). Keeps every call site free of
// nil checks while guaranteeing handlers can never panic on a nil engine.
func (r *Router) dispatchWebhook(ctx context.Context, event webhook.Event) {
	if r.webhookEngine != nil {
		r.webhookEngine.Dispatch(ctx, event)
	}
}

// Shutdown cancels background goroutines started by the router.
func (r *Router) Shutdown() {
	if r.lockoutCancel != nil {
		r.lockoutCancel()
	}
	if r.hitlQueue != nil {
		r.hitlQueue.Close()
	}
	if r.wsHub != nil {
		r.wsHub.Stop()
	}
}
