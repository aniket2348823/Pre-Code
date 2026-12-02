// Package middleware implements the unified VigilAgent middleware pipeline
// that orchestrates all components: input sanitisation → rate limiting → response
// caching → context building → skill matching → memory recall → LLM generation →
// critique → feedback → cache store → scan/extract → cost → memory store → metrics.
//
// This is the core orchestration layer that makes every LLM call better than
// raw API usage through the self-improving feedback loop.
//
// Every stage is optional. A stage whose dependency is nil (or whose config
// flag is off) is skipped and reported in Response.Stages, so a degraded run is
// visible to the caller instead of silently behaving like a normal one.
package middleware

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"sync"
	"time"

	"github.com/vigilagent/vigilagent/internal/api/contract"
	"github.com/vigilagent/vigilagent/internal/cache"
	"github.com/vigilagent/vigilagent/internal/configdrift"
	"github.com/vigilagent/vigilagent/internal/contextbuilder"
	"github.com/vigilagent/vigilagent/internal/costintel"
	"github.com/vigilagent/vigilagent/internal/critic"
	"github.com/vigilagent/vigilagent/internal/extraction"
	"github.com/vigilagent/vigilagent/internal/feedback"
	"github.com/vigilagent/vigilagent/internal/health"
	"github.com/vigilagent/vigilagent/internal/llm"
	"github.com/vigilagent/vigilagent/internal/memory"
	"github.com/vigilagent/vigilagent/internal/observability"
	"github.com/vigilagent/vigilagent/internal/ratelimit"
	"github.com/vigilagent/vigilagent/internal/retry"
	"github.com/vigilagent/vigilagent/internal/scanner"
	"github.com/vigilagent/vigilagent/internal/security"
	"github.com/vigilagent/vigilagent/internal/util"
)

// Errors returned by the pipeline. They are sentinels so HTTP handlers can map
// them to status codes with errors.Is instead of string matching.
var (
	// ErrNilContext is returned when Process is called with a nil context.
	ErrNilContext = errors.New("middleware: nil context")
	// ErrNilRequest is returned when Process is called with a nil request.
	ErrNilRequest = errors.New("middleware: nil request")
	// ErrRateLimited is returned (wrapped) when a user exceeds the limit.
	ErrRateLimited = errors.New("middleware: rate limit exceeded")
	// ErrNoGenerator is returned when no LLM generator is configured.
	ErrNoGenerator = errors.New("middleware: no LLM generator configured")
	// ErrRetriesExhausted is returned when every generation attempt failed.
	// It always wraps the last provider error and, on cancellation, the context
	// error as well.
	ErrRetriesExhausted = errors.New("middleware: retries exhausted")
	// ErrNoConfigSnapshot is returned by ConfigDrift before any snapshot exists.
	ErrNoConfigSnapshot = errors.New("middleware: no config snapshot recorded")
)

// Generator is the minimal LLM surface the pipeline needs. *llm.ModelRouter
// satisfies it; tests and alternative backends can satisfy it without importing
// the router.
type Generator interface {
	ExecuteWithFailover(ctx context.Context, task *llm.Task) (*llm.ChatResponse, error)
}

// Critic evaluates a generated response. *critic.Pipeline satisfies it.
type Critic interface {
	Evaluate(ctx context.Context, request string, response string, taskType string) (*critic.CritiqueResult, error)
}

// MemoryStore is the minimal long-term memory surface the pipeline uses.
// *memory.Manager satisfies it; tests can supply an in-memory fake.
type MemoryStore interface {
	Recall(ctx context.Context, userID, query string, limit int) ([]memory.MemoryResult, error)
	StoreEpisode(ctx context.Context, userID, episodeType, title, content string, importance float64) error
}

// Scanner is the minimal deterministic scanner surface the pipeline uses.
// *scanner.Engine satisfies it.
type Scanner interface {
	Run(ctx context.Context, in scanner.Input) *scanner.Report
}

// Deps holds the pipeline's collaborators. Every field is optional: a nil
// dependency disables the stage it drives, and that stage is reported as
// skipped in the run report. Nothing here is required to construct a Pipeline.
type Deps struct {
	Generator  Generator
	Critic     Critic
	Extraction *extraction.Engine
	Memory     MemoryStore
	Context    *contextbuilder.Builder
	Scanner    Scanner
	Feedback   *feedback.Engine
}

// Request is the input to the middleware pipeline.
type Request struct {
	ID          string                       `json:"id"`
	UserID      string                       `json:"user_id"`
	TaskType    string                       `json:"task_type"`
	Description string                       `json:"description"`
	Code        string                       `json:"code,omitempty"`
	Language    string                       `json:"language,omitempty"`
	Filename    string                       `json:"filename,omitempty"`
	Context     *contextbuilder.BuildRequest `json:"context,omitempty"`
	Budget      float64                      `json:"budget,omitempty"`
}

// Response is the output from the middleware pipeline.
type Response struct {
	ID            string                 `json:"id"`
	Content       string                 `json:"content"`
	Model         string                 `json:"model"`
	Provider      string                 `json:"provider"`
	Cost          float64                `json:"cost"`
	TokensUsed    int                    `json:"tokens_used"`
	LatencyMs     float64                `json:"latency_ms"`
	Critique      *critic.CritiqueResult `json:"critique,omitempty"`
	SkillsMatched int                    `json:"skills_matched"`
	Findings      int                    `json:"findings"`
	Patterns      int                    `json:"patterns"`
	Retries       int                    `json:"retries"`
	Accepted      bool                   `json:"accepted"`
	Grade         string                 `json:"grade"`
	Cached        bool                   `json:"cached"`
	RateLimited   bool                   `json:"rate_limited"`
	// Stages reports which stages ran, which were skipped (and why) and which
	// failed. A caller can therefore distinguish a full run from a degraded one.
	Stages []StageReport `json:"stages,omitempty"`
	// Degraded is true when any stage failed or the LLM stage was skipped.
	Degraded bool `json:"degraded"`
	// RateLimit carries the contract rate-limit state for the caller's key.
	RateLimit *contract.RateLimitInfo `json:"rate_limit,omitempty"`
}

// Stage identifies one pipeline stage.
type Stage string

// Canonical stage names. The order of the constants below is the execution
// order of Process, and StageOrder returns the same sequence.
const (
	StageSanitize     Stage = "sanitize"
	StageRateLimit    Stage = "rate_limit"
	StageCacheLookup  Stage = "cache_lookup"
	StageContext      Stage = "context"
	StageSkillMatch   Stage = "skill_match"
	StageMemoryRecall Stage = "memory_recall"
	StageGenerate     Stage = "generate"
	StageCritique     Stage = "critique"
	StageFeedback     Stage = "feedback"
	StageCacheStore   Stage = "cache_store"
	StageScan         Stage = "scan"
	StageExtract      Stage = "extract"
	StageCost         Stage = "cost"
	StageMemoryStore  Stage = "memory_store"
	StageMetrics      Stage = "metrics"
)

// StageStatus describes how a stage ended.
type StageStatus string

// Possible stage outcomes.
const (
	StageStatusRan     StageStatus = "ran"
	StageStatusHit     StageStatus = "hit"
	StageStatusMiss    StageStatus = "miss"
	StageStatusSkipped StageStatus = "skipped"
	StageStatusFailed  StageStatus = "failed"
)

// StageReport is one entry in the per-request stage log.
type StageReport struct {
	Stage      Stage       `json:"stage"`
	Status     StageStatus `json:"status"`
	Reason     string      `json:"reason,omitempty"`
	DurationMs float64     `json:"duration_ms"`
}

// stageOrder is the execution order of Process. Keep it in sync with Process.
var stageOrder = []Stage{
	StageSanitize,
	StageRateLimit,
	StageCacheLookup,
	StageContext,
	StageSkillMatch,
	StageMemoryRecall,
	StageGenerate,
	StageCritique,
	StageFeedback,
	StageCacheStore,
	StageScan,
	StageExtract,
	StageCost,
	StageMemoryStore,
	StageMetrics,
}

// StageOrder returns the pipeline's execution order.
func StageOrder() []Stage {
	out := make([]Stage, len(stageOrder))
	copy(out, stageOrder)
	return out
}

// PipelineConfig holds middleware pipeline configuration.
type PipelineConfig struct {
	CriticConfig     *critic.Config         `json:"critic_config"`
	ContextConfig    *contextbuilder.Config `json:"context_config"`
	CacheConfig      *cache.Config          `json:"cache_config"`
	RetryPolicy      *retry.Policy          `json:"retry_policy"`
	EnableCritique   bool                   `json:"enable_critique"`
	EnableExtraction bool                   `json:"enable_extraction"`
	EnableMemory     bool                   `json:"enable_memory"`
	EnableCache      bool                   `json:"enable_cache"`
	EnableRateLimit  bool                   `json:"enable_rate_limit"`
	EnableScan       bool                   `json:"enable_scan"`
	// EnableSkillShortcut lets a stored pattern answer the request without an
	// LLM call. Off by default: a pattern's Fix template is a mitigation hint,
	// not a substitute for the requested analysis.
	EnableSkillShortcut bool `json:"enable_skill_shortcut"`
	// MinSkillConfidence is the pattern confidence required for the shortcut.
	MinSkillConfidence float64 `json:"min_skill_confidence"`
	// RateLimitPerWindow / RateLimitWindow size the per-user limiter.
	RateLimitPerWindow int           `json:"rate_limit_per_window"`
	RateLimitWindow    time.Duration `json:"rate_limit_window"`
	// MaxRetries is the critique-driven regeneration budget.
	MaxRetries int `json:"max_retries"`
}

// DefaultPipelineConfig returns a production-ready middleware configuration.
func DefaultPipelineConfig() *PipelineConfig {
	return &PipelineConfig{
		CriticConfig:  critic.DefaultConfig(),
		ContextConfig: contextbuilder.DefaultConfig(),
		CacheConfig: &cache.Config{
			MaxSize:    10000,
			DefaultTTL: 24 * time.Hour,
			KeyPrefix:  "llm:",
		},
		RetryPolicy:         retryPolicy(),
		EnableCritique:      true,
		EnableExtraction:    true,
		EnableMemory:        true,
		EnableCache:         true,
		EnableRateLimit:     true,
		EnableScan:          true,
		EnableSkillShortcut: false,
		MinSkillConfidence:  0.8,
		RateLimitPerWindow:  100,
		RateLimitWindow:     time.Minute,
		MaxRetries:          3,
	}
}

func retryPolicy() *retry.Policy {
	p := retry.DefaultPolicy()
	return &p
}

// Pipeline is the unified VigilAgent middleware integrating all components.
type Pipeline struct {
	generator     Generator
	critic        Critic
	extraction    *extraction.Engine
	memory        MemoryStore
	context       *contextbuilder.Builder
	scanner       Scanner
	feedback      *feedback.Engine
	responseCache *cache.ResponseCache
	rateLimiter   *ratelimit.Limiter
	costIntel     *costintel.Engine
	healthChecker *health.Health
	tracer        *observability.Tracer
	metrics       *observability.PerformanceMetrics
	drift         *configdrift.Detector
	config        *PipelineConfig
	retryPolicy   retry.Policy
	mu            sync.RWMutex
	closeOnce     sync.Once
	// Metrics
	totalRequests    int
	totalRetries     int
	totalCost        float64
	totalDegraded    int
	skillsExtracted  int
	patternsMatched  int
	findingsObserved int
	cacheHits        int
	rateLimitRejects int
}

// NewPipeline creates a new middleware pipeline. Any nil Deps field disables its
// stage; the pipeline itself is always usable and reports what it skipped.
//
// The caller's config is copied, never mutated. A nil config uses
// DefaultPipelineConfig.
func NewPipeline(deps Deps, cfg *PipelineConfig) *Pipeline {
	if cfg == nil {
		cfg = DefaultPipelineConfig()
	}
	cfg = normalizeConfig(cfg)

	p := &Pipeline{
		generator:     nilIfNil(deps.Generator),
		critic:        nilIfNil(deps.Critic),
		extraction:    deps.Extraction,
		memory:        nilIfNil(deps.Memory),
		context:       deps.Context,
		scanner:       nilIfNil(deps.Scanner),
		feedback:      deps.Feedback,
		responseCache: cache.NewResponseCache(*cfg.CacheConfig),
		rateLimiter:   ratelimit.NewLimiter(ratelimit.SlidingWindow, cfg.RateLimitPerWindow, cfg.RateLimitWindow),
		costIntel:     costintel.NewEngine(),
		healthChecker: health.New(30 * time.Second),
		tracer:        observability.NewTracer(),
		metrics:       observability.NewPerformanceMetrics(),
		drift:         configdrift.NewDetector(),
		config:        cfg,
		retryPolicy:   *cfg.RetryPolicy,
	}

	p.registerHealthChecks()
	p.SnapshotConfig("pipeline-startup")

	return p
}

// normalizeConfig returns a copy of cfg with nil sub-configs defaulted, so the
// caller's struct is never mutated by construction.
func normalizeConfig(cfg *PipelineConfig) *PipelineConfig {
	out := *cfg
	if out.CacheConfig == nil {
		out.CacheConfig = &cache.Config{MaxSize: 10000, DefaultTTL: 24 * time.Hour, KeyPrefix: "llm:"}
	} else {
		cacheCfg := *out.CacheConfig
		out.CacheConfig = &cacheCfg
	}
	if out.RetryPolicy == nil {
		out.RetryPolicy = retryPolicy()
	} else {
		policy := *out.RetryPolicy
		out.RetryPolicy = &policy
	}
	if out.ContextConfig == nil {
		out.ContextConfig = contextbuilder.DefaultConfig()
	}
	if out.CriticConfig == nil {
		out.CriticConfig = critic.DefaultConfig()
	}
	if out.MinSkillConfidence <= 0 || out.MinSkillConfidence > 1 {
		out.MinSkillConfidence = 0.8
	}
	if out.RateLimitPerWindow <= 0 {
		out.RateLimitPerWindow = 100
	}
	if out.RateLimitWindow <= 0 {
		out.RateLimitWindow = time.Minute
	}
	if out.MaxRetries < 0 {
		out.MaxRetries = 0
	}
	return &out
}

// nilIfNil converts a typed-nil interface value into a real nil so nil guards
// work. Without this, NewPipeline(fakeNilRouter) would store a non-nil interface
// wrapping a nil pointer and panic on first use.
func nilIfNil[T any](v T) T {
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Ptr, reflect.Interface, reflect.Map, reflect.Slice, reflect.Func, reflect.Chan:
		if rv.IsNil() {
			var zero T
			return zero
		}
	}
	return v
}

// Close releases the background goroutines owned by the pipeline. Safe to call
// more than once.
func (p *Pipeline) Close() {
	if p == nil {
		return
	}
	p.closeOnce.Do(func() {
		if p.rateLimiter != nil {
			p.rateLimiter.Stop()
		}
		if p.healthChecker != nil {
			p.healthChecker.Stop()
		}
	})
}

// recorder accumulates stage reports for one request.
type recorder struct {
	reports []StageReport
}

func (r *recorder) add(stage Stage, status StageStatus, reason string, d time.Duration) {
	r.reports = append(r.reports, StageReport{
		Stage:      stage,
		Status:     status,
		Reason:     reason,
		DurationMs: float64(d.Microseconds()) / 1000,
	})
}

func (r *recorder) ran(stage Stage, start time.Time, notes ...string) {
	reason := ""
	if len(notes) > 0 {
		reason = notes[0]
	}
	r.add(stage, StageStatusRan, reason, time.Since(start))
}

func (r *recorder) skipped(stage Stage, reason string) {
	r.add(stage, StageStatusSkipped, reason, 0)
}

func (r *recorder) failed(stage Stage, start time.Time, err error) {
	reason := ""
	if err != nil {
		reason = err.Error()
	}
	r.add(stage, StageStatusFailed, reason, time.Since(start))
}

// finish attaches the report to resp and computes the degraded flag.
func (r *recorder) finish(resp *Response) {
	resp.Stages = r.reports
	for _, rep := range r.reports {
		if rep.Status == StageStatusFailed {
			resp.Degraded = true
		}
		if rep.Stage == StageGenerate && rep.Status == StageStatusSkipped {
			resp.Degraded = true
		}
	}
}

// Process runs the full middleware pipeline.
//
// ctx is threaded through every stage; the pipeline never creates a background
// context. The returned Response is non-nil on every path (including errors) so
// callers can inspect the stage report of a failed run.
func (p *Pipeline) Process(ctx context.Context, req *Request) (*Response, error) {
	if ctx == nil {
		return &Response{Degraded: true}, ErrNilContext
	}
	if req == nil {
		return &Response{Degraded: true}, ErrNilRequest
	}

	start := time.Now()
	ctx, span := p.tracer.StartSpan(ctx, "middleware.process")
	defer p.tracer.EndSpan(span)
	observability.SetSpanAttr(span, "task_type", req.TaskType)
	observability.SetSpanAttr(span, "user_id", req.UserID)

	// Work on a copy: sanitisation and memory-context merging must not mutate
	// the caller's request struct.
	local := *req
	r := &local

	rec := &recorder{}
	resp := &Response{ID: r.ID}

	// fail finishes the run on an error path: records the failing stage, marks
	// the span, stores the metrics and returns the (non-nil) response.
	fail := func(stage Stage, err error) (*Response, error) {
		p.tracer.SetSpanError(span, err)
		rec.finish(resp)
		p.recordMetrics(resp, start)
		return resp, err
	}

	// abortIfDone reports ctx cancellation before a stage starts.
	abortIfDone := func(stage Stage) error {
		if err := ctx.Err(); err != nil {
			rec.skipped(stage, "context cancelled")
			return fmt.Errorf("middleware: stage %s aborted: %w", stage, err)
		}
		return nil
	}

	// #nosec log_injection: structured key-value logging (the rule's own recommended safe pattern) - no format-string interpolation of user input
	slog.Info("middleware: processing request", "id", r.ID, "type", r.TaskType)

	// Stage 0: sanitize input.
	st := time.Now()
	if err := abortIfDone(StageSanitize); err != nil {
		return fail(StageSanitize, err)
	}
	r.Description = security.SanitizeInput(r.Description)
	if r.Filename != "" {
		r.Filename = security.SanitizeFilename(r.Filename)
	}
	rec.ran(StageSanitize, st)

	// Stage 1: rate limiting.
	if !p.config.EnableRateLimit || p.rateLimiter == nil {
		rec.skipped(StageRateLimit, "rate limiting disabled")
	} else {
		if err := abortIfDone(StageRateLimit); err != nil {
			return fail(StageRateLimit, err)
		}
		st = time.Now()
		key := p.rateLimitKey(r)
		allowed := p.rateLimiter.AllowKey(key)
		resp.RateLimit = p.rateLimitInfo(key)
		if !allowed {
			p.mu.Lock()
			p.rateLimitRejects++
			p.mu.Unlock()
			resp.RateLimited = true
			resp.Accepted = false
			resp.Grade = "rate_limited"
			err := fmt.Errorf("%w for user %q", ErrRateLimited, r.UserID)
			rec.failed(StageRateLimit, st, err)
			return fail(StageRateLimit, err)
		}
		rec.ran(StageRateLimit, st, fmt.Sprintf("remaining=%d", resp.RateLimit.Remaining))
	}

	// Stage 2: cache lookup.
	cacheable := p.config.EnableCache && p.responseCache != nil
	cacheKey := ""
	if !cacheable {
		rec.skipped(StageCacheLookup, "cache disabled")
	} else {
		if err := abortIfDone(StageCacheLookup); err != nil {
			return fail(StageCacheLookup, err)
		}
		cacheKey = p.cacheKey(r)
		st = time.Now()
		if cached := p.responseCache.Get(cacheKey); cached != nil {
			p.mu.Lock()
			p.cacheHits++
			p.mu.Unlock()
			resp.Content = cached.Response
			resp.Model = cached.Model
			resp.Cost = 0 // cached = free
			resp.TokensUsed = cached.TokensUsed
			resp.Cached = true
			resp.Accepted = true
			resp.Grade = "cached"
			rec.add(StageCacheLookup, StageStatusHit, cached.Model, time.Since(st))
			// Deterministic scan still runs: a cache hit must not hide findings.
			p.runScan(ctx, rec, r, resp)
			rec.finish(resp)
			p.recordMetrics(resp, start)
			slog.Info("middleware: cache hit", "id", r.ID, "model", cached.Model)
			return resp, nil
		}
		rec.add(StageCacheLookup, StageStatusMiss, "", time.Since(st))
	}

	// Stage 3: build enhanced context.
	enhancedPrompt := r.Description
	switch {
	case p.context == nil:
		rec.skipped(StageContext, "no context builder")
	case r.Context == nil:
		rec.skipped(StageContext, "no context request")
	default:
		if err := abortIfDone(StageContext); err != nil {
			return fail(StageContext, err)
		}
		st = time.Now()
		pc, err := p.context.BuildContext(ctx, r.Context)
		if err != nil {
			slog.Warn("middleware: context build failed, using raw prompt", "error", err)
			rec.failed(StageContext, st, err)
			enhancedPrompt = r.Description
		} else {
			enhancedPrompt = p.buildPrompt(pc, r.Description)
			rec.ran(StageContext, st, fmt.Sprintf("files=%d", len(pc.Files)))
		}
	}

	// Stage 4: skill pattern shortcut (off by default).
	if err := abortIfDone(StageSkillMatch); err != nil {
		return fail(StageSkillMatch, err)
	}
	switch {
	case p.extraction == nil:
		rec.skipped(StageSkillMatch, "no extraction engine")
	case !p.config.EnableSkillShortcut:
		rec.skipped(StageSkillMatch, "skill shortcut disabled")
	case r.Code == "":
		rec.skipped(StageSkillMatch, "no code supplied")
	default:
		st = time.Now()
		matches := p.extraction.MatchPattern(r.Code, r.Language)
		resp.SkillsMatched = len(matches)
		if len(matches) > 0 && matches[0].Pattern != nil && matches[0].Confidence >= p.config.MinSkillConfidence {
			p.mu.Lock()
			p.patternsMatched++
			p.mu.Unlock()
			p.extraction.RecordOutcome(matches[0].Pattern.ID, true)
			resp.Content = matches[0].Pattern.Fix
			resp.Accepted = true
			resp.Grade = "skill-match"
			rec.ran(StageSkillMatch, st, "shortcut")
			rec.finish(resp)
			p.recordMetrics(resp, start)
			slog.Info("middleware: skill pattern matched",
				"pattern", matches[0].Pattern.Name,
				"confidence", matches[0].Confidence)
			return resp, nil
		}
		rec.ran(StageSkillMatch, st, "no match")
	}

	// Stage 5: recall relevant memory (scoped to the requesting user so one
	// tenant can never pull another tenant's stored interactions). Unscoped
	// requests (empty userID) skip recall entirely — an empty scope would
	// otherwise match every stored row and leak cross-tenant data.
	switch {
	case p.memory == nil:
		rec.skipped(StageMemoryRecall, "no memory manager")
	case !p.config.EnableMemory:
		rec.skipped(StageMemoryRecall, "memory disabled")
	case r.UserID == "":
		rec.skipped(StageMemoryRecall, "unscoped request")
	default:
		if err := abortIfDone(StageMemoryRecall); err != nil {
			return fail(StageMemoryRecall, err)
		}
		st = time.Now()
		memoryResults, err := p.memory.Recall(ctx, r.UserID, r.Description, 5)
		switch {
		case err != nil:
			rec.failed(StageMemoryRecall, st, err)
			slog.Warn("middleware: memory recall failed", "error", err)
		case len(memoryResults) == 0:
			rec.ran(StageMemoryRecall, st, "no matches")
		default:
			snippets := make([]contextbuilder.MemorySnippet, 0, len(memoryResults))
			for _, m := range memoryResults {
				snippets = append(snippets, contextbuilder.MemorySnippet{
					Type:    m.Type,
					Content: m.Content,
					Score:   m.Score,
				})
			}
			if r.Context == nil {
				r.Context = &contextbuilder.BuildRequest{}
			}
			r.Context.MemoryContext = snippets
			if p.context != nil {
				if pc, buildErr := p.context.BuildContext(ctx, r.Context); buildErr == nil {
					enhancedPrompt = p.buildPrompt(pc, r.Description)
				} else {
					slog.Warn("middleware: context rebuild after recall failed", "error", buildErr)
				}
			}
			rec.ran(StageMemoryRecall, st, fmt.Sprintf("snippets=%d", len(snippets)))
		}
	}

	// Stage 6: generate with retry.
	if p.generator == nil {
		rec.skipped(StageGenerate, "no LLM generator")
		return fail(StageGenerate, fmt.Errorf("middleware: generation skipped: %w", ErrNoGenerator))
	}
	if err := abortIfDone(StageGenerate); err != nil {
		return fail(StageGenerate, err)
	}
	st = time.Now()
	generated, attempts, err := p.generateWithRetry(ctx, r, enhancedPrompt)
	if err != nil {
		rec.failed(StageGenerate, st, err)
		return fail(StageGenerate, fmt.Errorf("middleware: generation failed: %w", err))
	}
	resp.Content = generated.Content
	resp.Model = generated.Model
	resp.Provider = generated.Provider
	resp.Cost = generated.Cost
	resp.TokensUsed = generated.TokensUsed
	resp.Accepted = true
	resp.Grade = "pending"
	resp.Retries = attempts
	rec.ran(StageGenerate, st, fmt.Sprintf("attempts=%d", attempts+1))

	// Stage 7: critique (and regenerate with feedback when rejected).
	p.applyCritique(ctx, rec, r, resp, enhancedPrompt)

	// Stage 7b: record feedback outcome for the learning loop.
	if p.feedback == nil {
		rec.skipped(StageFeedback, "no feedback engine")
	} else {
		if err := abortIfDone(StageFeedback); err != nil {
			return fail(StageFeedback, err)
		}
		st = time.Now()
		p.feedback.RecordOutcome(ctx, feedback.Outcome{
			ID:         fmt.Sprintf("fb-%s", r.ID),
			RequestID:  r.ID,
			UserID:     r.UserID,
			Accepted:   resp.Accepted,
			Model:      resp.Model,
			TaskType:   r.TaskType,
			Score:      critiqueScore(resp.Critique),
			Cost:       resp.Cost,
			TokensUsed: resp.TokensUsed,
			DurationMs: float64(time.Since(start).Milliseconds()),
			Tags:       []string{r.TaskType, r.Language},
		})
		rec.ran(StageFeedback, st)
	}

	// Stage 8: cache the (accepted) response. Rejected answers are not stored:
	// caching them would replay a known-bad answer to every later caller.
	if !cacheable || cacheKey == "" {
		rec.skipped(StageCacheStore, "cache disabled")
	} else if !resp.Accepted || resp.Content == "" {
		rec.skipped(StageCacheStore, "response not accepted")
	} else {
		st = time.Now()
		p.responseCache.Put(
			cacheKey,
			resp.Model,
			cacheKeyPrompt(r),
			resp.Content,
			resp.TokensUsed,
			resp.Cost,
			[]string{r.TaskType, r.Language},
		)
		rec.ran(StageCacheStore, st)
	}

	// Stage 9: scan + extract vulnerability patterns.
	p.runScan(ctx, rec, r, resp)

	// Stage 10: record cost intelligence.
	if p.costIntel == nil {
		rec.skipped(StageCost, "no cost engine")
	} else {
		st = time.Now()
		p.costIntel.RecordCost(costintel.CostRecord{
			ID:         r.ID,
			Model:      resp.Model,
			Provider:   resp.Provider,
			CostUSD:    resp.Cost,
			TaskType:   r.TaskType,
			Success:    resp.Accepted,
			DurationMs: float64(time.Since(start).Milliseconds()),
		})
		rec.ran(StageCost, st)
	}

	// Stage 11: store in memory for future recall.
	switch {
	case p.memory == nil:
		rec.skipped(StageMemoryStore, "no memory manager")
	case !p.config.EnableMemory:
		rec.skipped(StageMemoryStore, "memory disabled")
	case r.UserID == "":
		rec.skipped(StageMemoryStore, "unscoped request")
	default:
		if err := abortIfDone(StageMemoryStore); err != nil {
			return fail(StageMemoryStore, err)
		}
		st = time.Now()
		p.storeMemory(ctx, r, resp)
		rec.ran(StageMemoryStore, st)
	}

	// Stage 12: metrics.
	rec.ran(StageMetrics, start, "completed")
	rec.finish(resp)
	p.recordMetrics(resp, start)

	slog.Info("middleware: request complete",
		"id", r.ID,
		"model", resp.Model,
		"cost", resp.Cost,
		"grade", resp.Grade,
		"cached", resp.Cached,
		"degraded", resp.Degraded,
		"latency_ms", resp.LatencyMs,
	)

	return resp, nil
}

// generateWithRetry handles LLM generation using the retry package, returning
// the response and the number of extra attempts used.
func (p *Pipeline) generateWithRetry(ctx context.Context, req *Request, prompt string) (*Response, int, error) {
	attempts := 0

	result, err := retry.Do(ctx, p.retryPolicy, func(callCtx context.Context) (*Response, error) {
		attempts++
		messages := []llm.Message{
			{Role: "user", Content: prompt},
		}
		task := &llm.Task{
			ID:           req.ID,
			Type:         req.TaskType,
			Description:  req.Description,
			FilesChanged: []string{req.Filename},
			Tags:         []string{req.Language},
			Messages:     messages,
		}
		resp, err := p.generator.ExecuteWithFailover(callCtx, task)
		if err != nil {
			slog.Warn("middleware: LLM call failed, retrying", "error", err)
			return nil, err
		}
		return &Response{
			ID:         req.ID,
			Content:    resp.Content,
			Model:      resp.Model,
			Provider:   resp.Provider,
			Cost:       resp.Cost,
			TokensUsed: resp.InputTokens + resp.OutputTokens,
		}, nil
	})
	if err != nil {
		// Multiple %w verbs keep both sentinels reachable via errors.Is.
		return nil, attempts, fmt.Errorf("%w: %w", ErrRetriesExhausted, err)
	}
	if attempts > 0 {
		attempts--
	}
	return result, attempts, nil
}

// applyCritique critiques the response and regenerates with feedback if the
// critic rejects it. The regenerated answer is re-evaluated so the reported
// grade always describes the content actually returned.
func (p *Pipeline) applyCritique(ctx context.Context, rec *recorder, req *Request, resp *Response, prompt string) {
	switch {
	case p.critic == nil:
		rec.skipped(StageCritique, "no critic configured")
		return
	case !p.config.EnableCritique:
		rec.skipped(StageCritique, "critique disabled")
		return
	case p.generator == nil:
		rec.skipped(StageCritique, "no LLM generator")
		return
	}

	budget := p.config.MaxRetries
	for attempt := 0; ; attempt++ {
		if err := ctx.Err(); err != nil {
			rec.skipped(StageCritique, "context cancelled")
			return
		}

		st := time.Now()
		critique, err := p.critic.Evaluate(ctx, req.Description, resp.Content, req.TaskType)
		if err != nil {
			if errors.Is(err, critic.ErrNoRouter) {
				rec.skipped(StageCritique, "critic has no LLM router")
				return
			}
			rec.failed(StageCritique, st, err)
			slog.Warn("middleware: critique failed", "error", err)
			return
		}
		resp.Critique = critique
		resp.Grade = critique.Grade
		resp.Accepted = !critique.Reject
		rec.ran(StageCritique, st, fmt.Sprintf("score=%.2f grade=%s", critique.OverallScore, critique.Grade))

		if !critique.Reject || attempt >= budget {
			return
		}

		slog.Info("middleware: response rejected, retrying with critique feedback",
			"score", critique.OverallScore, "grade", critique.Grade)
		feedbackPrompt := prompt + "\n\n## Previous attempt was rejected. Feedback:\n" + critique.Feedback
		regenStart := time.Now()
		next, attempts, regenErr := p.generateWithRetry(ctx, req, feedbackPrompt)
		if regenErr != nil {
			rec.failed(StageGenerate, regenStart, regenErr)
			slog.Warn("middleware: critique retry failed", "error", regenErr)
			return
		}
		resp.Content = next.Content
		resp.Model = next.Model
		resp.Provider = next.Provider
		resp.Cost += next.Cost
		resp.TokensUsed += next.TokensUsed
		resp.Retries += attempts + 1
		rec.ran(StageGenerate, regenStart, "critique retry")
	}
}

// DeterministicResult is the outcome of the non-LLM half of the pipeline: the
// scanner report, the patterns extracted from it, and the stage log. It exists
// so deterministic callers (endpoints that never generate an LLM answer) run
// the same scan/extract code as Process instead of re-implementing it.
type DeterministicResult struct {
	// Report is the scanner report, nil when the scan stage was skipped.
	Report *scanner.Report
	// Findings / Patterns mirror Response.Findings / Response.Patterns.
	Findings int
	Patterns int
	// Stages is the per-request stage log; Skipped holds just the skipped
	// entries so a caller can surface degraded dependencies.
	Stages  []StageReport
	Skipped []StageReport
	// Degraded mirrors Response.Degraded (a failed stage, not a skipped one).
	Degraded bool
}

// RunDeterministic runs the pipeline stages that need no LLM: input
// sanitisation, the deterministic scan and pattern extraction. It shares the
// scan path with Process, so both report identical findings and patterns.
//
// Every skipped stage is reported (nil or disabled dependency, no code
// supplied, cancelled context) — a degraded run is never silent. ctx is
// threaded through; the pipeline never creates a background context.
func (p *Pipeline) RunDeterministic(ctx context.Context, req *Request) (*DeterministicResult, error) {
	if ctx == nil {
		return &DeterministicResult{Degraded: true}, ErrNilContext
	}
	if req == nil {
		return &DeterministicResult{Degraded: true}, ErrNilRequest
	}

	start := time.Now()
	local := *req
	r := &local
	rec := &recorder{}
	resp := &Response{ID: r.ID}

	st := time.Now()
	if err := ctx.Err(); err != nil {
		rec.skipped(StageSanitize, "context cancelled")
		rec.finish(resp)
		return &DeterministicResult{Stages: rec.reports, Skipped: rec.reports, Degraded: true},
			fmt.Errorf("middleware: stage %s aborted: %w", StageSanitize, err)
	}
	r.Description = security.SanitizeInput(r.Description)
	if r.Filename != "" {
		r.Filename = security.SanitizeFilename(r.Filename)
	}
	rec.ran(StageSanitize, st)

	report, _ := p.runScan(ctx, rec, r, resp)

	rec.ran(StageMetrics, start, "deterministic")
	rec.finish(resp)
	p.recordMetrics(resp, start)

	out := &DeterministicResult{
		Report:   report,
		Findings: resp.Findings,
		Patterns: resp.Patterns,
		Stages:   rec.reports,
		Degraded: resp.Degraded,
	}
	for _, rep := range rec.reports {
		if rep.Status == StageStatusSkipped {
			out.Skipped = append(out.Skipped, rep)
		}
	}

	slog.Info("middleware: deterministic run complete",
		"id", r.ID,
		"findings", out.Findings,
		"patterns", out.Patterns,
		"stages_skipped", len(out.Skipped),
	)

	return out, nil
}

// runScan runs the deterministic scanner and extracts patterns from findings.
// It is a no-op (reported as skipped) when either dependency is absent, in
// which case it returns nil results.
func (p *Pipeline) runScan(ctx context.Context, rec *recorder, req *Request, resp *Response) (*scanner.Report, []*extraction.Pattern) {
	switch {
	case p.scanner == nil:
		rec.skipped(StageScan, "no scanner")
		rec.skipped(StageExtract, "no scanner")
		return nil, nil
	case !p.config.EnableScan:
		rec.skipped(StageScan, "scan disabled")
		rec.skipped(StageExtract, "scan disabled")
		return nil, nil
	case req.Code == "":
		rec.skipped(StageScan, "no code supplied")
		rec.skipped(StageExtract, "no code supplied")
		return nil, nil
	}

	if err := ctx.Err(); err != nil {
		rec.skipped(StageScan, "context cancelled")
		rec.skipped(StageExtract, "context cancelled")
		return nil, nil
	}

	st := time.Now()
	_, span := p.tracer.StartSpan(ctx, "middleware.scan")
	defer p.tracer.EndSpan(span)

	report := p.scanner.Run(ctx, scanner.Input{
		Language: req.Language,
		Code:     req.Code,
		Filename: req.Filename,
	})
	findings := 0
	if report != nil {
		findings = len(report.Findings)
	}
	resp.Findings = findings
	observability.SetSpanAttr(span, "findings", fmt.Sprintf("%d", findings))
	p.mu.Lock()
	p.findingsObserved += findings
	p.mu.Unlock()
	rec.ran(StageScan, st, fmt.Sprintf("findings=%d", findings))

	if p.extraction == nil {
		rec.skipped(StageExtract, "no extraction engine")
		return report, nil
	}
	if report == nil || findings == 0 {
		rec.skipped(StageExtract, "no findings")
		return report, nil
	}
	st = time.Now()
	patterns := p.extraction.ExtractFromFindings(report.Findings)
	resp.Patterns = len(patterns)
	p.mu.Lock()
	p.skillsExtracted += len(patterns)
	p.mu.Unlock()
	rec.ran(StageExtract, st, fmt.Sprintf("patterns=%d", len(patterns)))
	slog.Info("middleware: extracted patterns from scan",
		"findings", findings,
		"patterns", len(patterns))
	return report, patterns
}

// storeMemory stores the interaction in memory for future recall.
func (p *Pipeline) storeMemory(ctx context.Context, req *Request, resp *Response) {
	title := fmt.Sprintf("%s: %s", req.TaskType, util.Truncate(req.Description, 100))
	content := fmt.Sprintf("Request: %s\nResponse: %s\nModel: %s\nGrade: %s",
		util.Truncate(req.Description, 500),
		util.Truncate(resp.Content, 500),
		resp.Model,
		resp.Grade,
	)
	importance := 0.5
	if resp.Grade == "A+" || resp.Grade == "A" {
		importance = 0.9
	} else if resp.Grade == "F" {
		importance = 0.3
	}
	if err := p.memory.StoreEpisode(ctx, req.UserID, "middleware_request", title, content, importance); err != nil {
		slog.Warn("middleware: failed to store memory", "error", err)
	}
}

// recordMetrics updates per-response latency and pipeline counters.
func (p *Pipeline) recordMetrics(resp *Response, start time.Time) {
	resp.LatencyMs = float64(time.Since(start).Milliseconds())
	if p.metrics != nil {
		p.metrics.RecordRequest(int64(resp.LatencyMs), !resp.Accepted)
	}
	p.mu.Lock()
	p.totalRequests++
	p.totalRetries += resp.Retries
	p.totalCost += resp.Cost
	if resp.Degraded {
		p.totalDegraded++
	}
	p.mu.Unlock()
}

// buildPrompt renders a context with the configured token budget.
func (p *Pipeline) buildPrompt(pc *contextbuilder.ProjectContext, description string) string {
	if pc == nil {
		return description
	}
	if p.config.ContextConfig != nil && p.config.ContextConfig.MaxTokenBudget > 0 {
		return p.context.BuildPromptWithBudget(pc, description, p.config.ContextConfig.MaxTokenBudget)
	}
	return p.context.BuildPrompt(pc, description)
}

// cacheKeyModel / cacheKeyPrompt define the cache identity of a request. The
// same pair must be used for lookup and store or every lookup misses.
func cacheKeyModel(req *Request) string {
	return req.TaskType + "|" + req.Language
}

func cacheKeyPrompt(req *Request) string {
	return req.Description + "\n" + req.Code
}

func (p *Pipeline) cacheKey(req *Request) string {
	return p.responseCache.Key(cache.HashPrompt(cacheKeyModel(req), cacheKeyPrompt(req)))
}

// rateLimitKey scopes the limiter per authenticated user, falling back to a
// shared anonymous bucket so unauthenticated traffic is still bounded.
func (p *Pipeline) rateLimitKey(req *Request) string {
	if req.UserID != "" {
		return "user:" + req.UserID
	}
	return "anonymous"
}

// rateLimitInfo exposes the contract's rate-limit state for the key.
func (p *Pipeline) rateLimitInfo(key string) *contract.RateLimitInfo {
	if p.rateLimiter == nil {
		return nil
	}
	info := &contract.RateLimitInfo{
		Limit:     p.rateLimiter.Limit(),
		Remaining: p.rateLimiter.Remaining(key),
	}
	if reset, ok := p.rateLimiter.ResetAt(key); ok {
		info.ResetUnix = reset.Unix()
	} else {
		info.ResetUnix = time.Now().Add(p.rateLimiter.Window()).Unix()
	}
	return info
}

// RateLimitInfo returns the current rate-limit state for a user ID. It is a
// read-only helper for HTTP handlers that want to emit X-RateLimit-* headers.
func (p *Pipeline) RateLimitInfo(userID string) *contract.RateLimitInfo {
	key := "anonymous"
	if userID != "" {
		key = "user:" + userID
	}
	return p.rateLimitInfo(key)
}

// registerHealthChecks wires the pipeline's internal state into the health
// package so GetMetrics reports real component health instead of nothing.
func (p *Pipeline) registerHealthChecks() {
	p.healthChecker.Register("pipeline.cache", func() health.Component {
		stats := p.responseCache.Stats()
		comp := health.Component{Status: health.StatusHealthy,
			Message: fmt.Sprintf("entries=%d/%d hit_rate=%.1f%%", stats.Size, stats.MaxSize, stats.HitRate)}
		if stats.MaxSize > 0 && stats.Size >= stats.MaxSize {
			comp.Status = health.StatusDegraded
			comp.Message += " (at capacity)"
		}
		return comp
	})

	p.healthChecker.Register("pipeline.ratelimit", func() health.Component {
		comp := health.Component{Status: health.StatusHealthy}
		if p.rateLimiter == nil || !p.config.EnableRateLimit {
			comp.Status = health.StatusDegraded
			comp.Message = "rate limiting disabled"
			return comp
		}
		comp.Message = fmt.Sprintf("limit=%d window=%s", p.rateLimiter.Limit(), p.rateLimiter.Window())
		return comp
	})

	p.healthChecker.Register("pipeline.llm", func() health.Component {
		if p.generator == nil {
			return health.Component{Status: health.StatusDegraded, Message: "no generator configured"}
		}
		return health.Component{Status: health.StatusHealthy, Message: "generator configured"}
	})

	p.healthChecker.Register("pipeline.extraction", func() health.Component {
		if p.extraction == nil {
			return health.Component{Status: health.StatusDegraded, Message: "no extraction engine"}
		}
		return health.Component{Status: health.StatusHealthy,
			Message: fmt.Sprintf("patterns=%d", p.extraction.Count())}
	})
}

// configMap renders the pipeline configuration as a flat string map for drift
// detection.
func (p *Pipeline) configMap() map[string]string {
	return map[string]string{
		"enable_critique":       fmt.Sprintf("%t", p.config.EnableCritique),
		"enable_extraction":     fmt.Sprintf("%t", p.config.EnableExtraction),
		"enable_memory":         fmt.Sprintf("%t", p.config.EnableMemory),
		"enable_cache":          fmt.Sprintf("%t", p.config.EnableCache),
		"enable_rate_limit":     fmt.Sprintf("%t", p.config.EnableRateLimit),
		"enable_scan":           fmt.Sprintf("%t", p.config.EnableScan),
		"enable_skill_shortcut": fmt.Sprintf("%t", p.config.EnableSkillShortcut),
		"cache_max_size":        fmt.Sprintf("%d", p.config.CacheConfig.MaxSize),
		"cache_ttl":             p.config.CacheConfig.DefaultTTL.String(),
		"retry_max_retries":     fmt.Sprintf("%d", p.config.RetryPolicy.MaxRetries),
		"rate_limit_per_window": fmt.Sprintf("%d", p.config.RateLimitPerWindow),
		"rate_limit_window":     p.config.RateLimitWindow.String(),
	}
}

// SnapshotConfig records the current configuration under name and returns the
// snapshot ID.
func (p *Pipeline) SnapshotConfig(name string) string {
	p.drift.SetConfig(p.configMap())
	return p.drift.Snapshot(name, time.Now().Unix())
}

// ConfigDrift compares the current configuration against the earliest recorded
// snapshot, exposing configuration drift without importing configdrift at the
// call site.
func (p *Pipeline) ConfigDrift() (*configdrift.DriftReport, error) {
	ids := p.drift.Snapshots()
	if len(ids) == 0 {
		return nil, ErrNoConfigSnapshot
	}
	p.drift.SetConfig(p.configMap())
	return p.drift.Compare(ids[0])
}

// GetMetrics returns comprehensive pipeline metrics.
func (p *Pipeline) GetMetrics() map[string]interface{} {
	// Health checks read cache/limiter state; run them outside the pipeline
	// lock so GetMetrics cannot invert lock order with Process.
	p.healthChecker.RunChecks()
	healthSummary := p.healthChecker.Summary()

	p.mu.RLock()
	metrics := map[string]interface{}{
		"total_requests":     p.totalRequests,
		"total_retries":      p.totalRetries,
		"total_cost":         p.totalCost,
		"degraded_requests":  p.totalDegraded,
		"skills_extracted":   p.skillsExtracted,
		"patterns_matched":   p.patternsMatched,
		"findings_observed":  p.findingsObserved,
		"cache_hits":         p.cacheHits,
		"rate_limit_rejects": p.rateLimitRejects,
	}
	p.mu.RUnlock()

	stageNames := make([]string, 0, len(stageOrder))
	for _, s := range stageOrder {
		stageNames = append(stageNames, string(s))
	}

	metrics["cache_stats"] = p.responseCache.Stats()
	metrics["cost_by_model"] = p.costIntel.CostByModel()
	metrics["performance"] = p.metrics.Summary()
	metrics["health"] = healthSummary
	metrics["stage_order"] = stageNames
	return metrics
}

// critiqueScore extracts the numeric score from a critique result.
func critiqueScore(c *critic.CritiqueResult) float64 {
	if c == nil {
		return 0
	}
	return c.OverallScore
}

// String returns a debug representation.
func (p *Pipeline) String() string {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return fmt.Sprintf("Pipeline{requests=%d, retries=%d, cost=%.4f, skills=%d, cache_hits=%d}",
		p.totalRequests, p.totalRetries, p.totalCost, p.skillsExtracted, p.cacheHits)
}
