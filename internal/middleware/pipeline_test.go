package middleware

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/vigilagent/vigilagent/internal/cache"
	"github.com/vigilagent/vigilagent/internal/configdrift"
	"github.com/vigilagent/vigilagent/internal/contextbuilder"
	"github.com/vigilagent/vigilagent/internal/critic"
	"github.com/vigilagent/vigilagent/internal/extraction"
	"github.com/vigilagent/vigilagent/internal/feedback"
	"github.com/vigilagent/vigilagent/internal/llm"
	"github.com/vigilagent/vigilagent/internal/memory"
	"github.com/vigilagent/vigilagent/internal/retry"
	"github.com/vigilagent/vigilagent/internal/scanner"
)

// ─── Fakes ────────────────────────────────────────────────────────────────

var errBoom = errors.New("provider unavailable")

type fakeGenerator struct {
	mu       sync.Mutex
	calls    int
	response string
	err      error
	waitCtx  bool
}

func (f *fakeGenerator) ExecuteWithFailover(ctx context.Context, task *llm.Task) (*llm.ChatResponse, error) {
	f.mu.Lock()
	f.calls++
	wait := f.waitCtx
	err := f.err
	content := f.response
	f.mu.Unlock()

	if wait {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	if err != nil {
		return nil, err
	}
	return &llm.ChatResponse{
		Content:      content,
		Model:        "fake-model",
		Provider:     "fake",
		InputTokens:  10,
		OutputTokens: 20,
		Cost:         0.001,
	}, nil
}

func (f *fakeGenerator) CallCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

type fakeCritic struct {
	reject bool
	grade  string
	err    error
}

func (c *fakeCritic) Evaluate(ctx context.Context, request, response, taskType string) (*critic.CritiqueResult, error) {
	if c.err != nil {
		return nil, c.err
	}
	grade := c.grade
	if grade == "" {
		grade = "A"
	}
	return &critic.CritiqueResult{
		OverallScore: 0.92,
		Grade:        grade,
		Reject:       c.reject,
		Feedback:     "tighten error handling",
	}, nil
}

type fakeMemory struct {
	mu       sync.Mutex
	recalled []memory.MemoryResult
	recall   error
	storeErr error
	stored   int
}

func (m *fakeMemory) Recall(ctx context.Context, userID, query string, limit int) ([]memory.MemoryResult, error) {
	if m.recall != nil {
		return nil, m.recall
	}
	return m.recalled, nil
}

func (m *fakeMemory) StoreEpisode(ctx context.Context, userID, episodeType, title, content string, importance float64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.storeErr != nil {
		return m.storeErr
	}
	m.stored++
	return nil
}

type fakeScanner struct {
	findings []scanner.Finding
}

func (s *fakeScanner) Run(ctx context.Context, in scanner.Input) *scanner.Report {
	if s == nil {
		return nil
	}
	return &scanner.Report{Findings: s.findings}
}

// ─── Fixture ──────────────────────────────────────────────────────────────

type fixture struct {
	deps   Deps
	gen    *fakeGenerator
	critic *fakeCritic
	mem    *fakeMemory
	scan   *fakeScanner
}

func newFixture() *fixture {
	f := &fixture{
		gen:    &fakeGenerator{response: "generated answer"},
		critic: &fakeCritic{},
		mem:    &fakeMemory{},
		scan: &fakeScanner{findings: []scanner.Finding{
			{
				Title:      "SQL Injection",
				Message:    "SQL injection via string concatenation",
				Severity:   scanner.SeverityHigh,
				Snippet:    `db.Query("SELECT * FROM t WHERE id=" + id)`,
				Confidence: 0.9,
			},
		}},
	}
	f.deps = Deps{
		Generator:  f.gen,
		Critic:     f.critic,
		Extraction: extraction.NewEngine(),
		Memory:     f.mem,
		Context:    contextbuilder.NewBuilder(nil),
		Scanner:    f.scan,
		Feedback:   feedback.NewEngine(nil),
	}
	return f
}

func testConfig() *PipelineConfig {
	cfg := DefaultPipelineConfig()
	policy := retry.DefaultPolicy()
	policy.BaseDelay = time.Millisecond
	policy.MaxDelay = 2 * time.Millisecond
	cfg.RetryPolicy = &policy
	cfg.CacheConfig = &cache.Config{MaxSize: 100, DefaultTTL: time.Minute, KeyPrefix: "test:"}
	return cfg
}

func testRequest() *Request {
	return &Request{
		ID:          "req-1",
		UserID:      "user-1",
		TaskType:    "review",
		Description: "review this handler",
		Code:        `db.Query("SELECT * FROM t WHERE id=" + id)`,
		Language:    "go",
		Filename:    "handler.go",
		Context: &contextbuilder.BuildRequest{
			ProjectType: "go",
			Files: []contextbuilder.File{
				{Path: "handler.go", Content: "package main", Language: "go"},
			},
		},
	}
}

func findStage(t *testing.T, resp *Response, stage Stage) StageReport {
	t.Helper()
	for _, rep := range resp.Stages {
		if rep.Stage == stage {
			return rep
		}
	}
	t.Fatalf("stage %q not reported; reports=%+v", stage, resp.Stages)
	return StageReport{}
}

// ─── Tests ────────────────────────────────────────────────────────────────

func TestStageOrder(t *testing.T) {
	order := StageOrder()
	if len(order) == 0 {
		t.Fatal("StageOrder must not be empty")
	}
	if order[0] != StageSanitize {
		t.Errorf("first stage = %q, want %q", order[0], StageSanitize)
	}
	if order[len(order)-1] != StageMetrics {
		t.Errorf("last stage = %q, want %q", order[len(order)-1], StageMetrics)
	}
	// Every stage must be unique so a run report can be keyed by stage.
	seen := map[Stage]bool{}
	for _, s := range order {
		if seen[s] {
			t.Errorf("duplicate stage %q in StageOrder", s)
		}
		seen[s] = true
	}

	// The execution order in Process must match StageOrder for the happy path.
	f := newFixture()
	p := NewPipeline(f.deps, testConfig())
	defer p.Close()

	resp, err := p.Process(context.Background(), testRequest())
	if err != nil {
		t.Fatalf("Process: %v", err)
	}
	got := make([]Stage, 0, len(resp.Stages))
	for _, rep := range resp.Stages {
		got = append(got, rep.Stage)
	}
	if len(got) != len(order) {
		t.Fatalf("reported %d stages, want %d: %v", len(got), len(order), got)
	}
	for i := range order {
		if got[i] != order[i] {
			t.Errorf("stage %d = %q, want %q", i, got[i], order[i])
		}
	}
}

func TestProcess_AllDepsPresent(t *testing.T) {
	f := newFixture()
	p := NewPipeline(f.deps, testConfig())
	defer p.Close()

	resp, err := p.Process(context.Background(), testRequest())
	if err != nil {
		t.Fatalf("Process: %v", err)
	}
	if resp == nil {
		t.Fatal("response must never be nil")
	}
	if resp.Content != "generated answer" {
		t.Errorf("content = %q", resp.Content)
	}
	if !resp.Accepted || resp.Grade != "A" {
		t.Errorf("accepted=%v grade=%q, want true/A", resp.Accepted, resp.Grade)
	}
	if resp.Cached {
		t.Error("first run must not be cached")
	}
	if resp.Degraded {
		t.Errorf("full run must not be degraded: %+v", resp.Stages)
	}
	if resp.Findings != 1 || resp.Patterns != 1 {
		t.Errorf("findings=%d patterns=%d, want 1/1", resp.Findings, resp.Patterns)
	}
	if resp.RateLimit == nil || resp.RateLimit.Limit == 0 {
		t.Errorf("rate limit info missing: %+v", resp.RateLimit)
	}

	wantStatus := map[Stage]StageStatus{
		StageSanitize:     StageStatusRan,
		StageRateLimit:    StageStatusRan,
		StageCacheLookup:  StageStatusMiss,
		StageContext:      StageStatusRan,
		StageSkillMatch:   StageStatusSkipped,
		StageMemoryRecall: StageStatusRan,
		StageGenerate:     StageStatusRan,
		StageCritique:     StageStatusRan,
		StageFeedback:     StageStatusRan,
		StageCacheStore:   StageStatusRan,
		StageScan:         StageStatusRan,
		StageExtract:      StageStatusRan,
		StageCost:         StageStatusRan,
		StageMemoryStore:  StageStatusRan,
		StageMetrics:      StageStatusRan,
	}
	for stage, want := range wantStatus {
		if got := findStage(t, resp, stage); got.Status != want {
			t.Errorf("stage %s status = %q (%s), want %q", stage, got.Status, got.Reason, want)
		}
	}

	// Second identical request must be served from cache without an LLM call.
	before := f.gen.CallCount()
	cached, err := p.Process(context.Background(), testRequest())
	if err != nil {
		t.Fatalf("cached Process: %v", err)
	}
	if !cached.Cached {
		t.Error("second identical request should hit the cache")
	}
	if f.gen.CallCount() != before {
		t.Errorf("cache hit must not call the LLM: calls %d -> %d", before, f.gen.CallCount())
	}
	if got := findStage(t, cached, StageCacheLookup); got.Status != StageStatusHit {
		t.Errorf("cache_lookup status = %q, want hit", got.Status)
	}
	// Scan still runs on a cache hit so findings are never hidden.
	if got := findStage(t, cached, StageScan); got.Status != StageStatusRan {
		t.Errorf("scan on cache hit = %q (%s), want ran", got.Status, got.Reason)
	}
}

func TestProcess_MissingDependency(t *testing.T) {
	tests := []struct {
		name       string
		drop       func(*Deps)
		wantSkip   Stage
		wantReason string
		wantErr    error
	}{
		{
			name:       "no generator",
			drop:       func(d *Deps) { d.Generator = nil },
			wantSkip:   StageGenerate,
			wantReason: "no LLM generator",
			wantErr:    ErrNoGenerator,
		},
		{
			name:       "typed-nil generator",
			drop:       func(d *Deps) { d.Generator = (*fakeGenerator)(nil) },
			wantSkip:   StageGenerate,
			wantReason: "no LLM generator",
			wantErr:    ErrNoGenerator,
		},
		{
			name:       "no critic",
			drop:       func(d *Deps) { d.Critic = nil },
			wantSkip:   StageCritique,
			wantReason: "no critic configured",
		},
		{
			name:       "no extraction engine",
			drop:       func(d *Deps) { d.Extraction = nil },
			wantSkip:   StageExtract,
			wantReason: "no extraction engine",
		},
		{
			name:       "no scanner",
			drop:       func(d *Deps) { d.Scanner = nil },
			wantSkip:   StageScan,
			wantReason: "no scanner",
		},
		{
			name:       "no context builder",
			drop:       func(d *Deps) { d.Context = nil },
			wantSkip:   StageContext,
			wantReason: "no context builder",
		},
		{
			name:       "no memory",
			drop:       func(d *Deps) { d.Memory = nil },
			wantSkip:   StageMemoryRecall,
			wantReason: "no memory manager",
		},
		{
			name:       "no feedback engine",
			drop:       func(d *Deps) { d.Feedback = nil },
			wantSkip:   StageFeedback,
			wantReason: "no feedback engine",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFixture()
			tt.drop(&f.deps)
			p := NewPipeline(f.deps, testConfig())
			defer p.Close()

			resp, err := p.Process(context.Background(), testRequest())
			if tt.wantErr != nil {
				if !errors.Is(err, tt.wantErr) {
					t.Fatalf("err = %v, want errors.Is(%v)", err, tt.wantErr)
				}
			} else if err != nil {
				t.Fatalf("Process: %v", err)
			}
			if resp == nil {
				t.Fatal("response must not be nil on a degraded run")
			}

			got := findStage(t, resp, tt.wantSkip)
			if got.Status != StageStatusSkipped {
				t.Errorf("stage %s status = %q, want skipped", tt.wantSkip, got.Status)
			}
			if got.Reason != tt.wantReason {
				t.Errorf("stage %s reason = %q, want %q", tt.wantSkip, got.Reason, tt.wantReason)
			}
		})
	}
}

func TestProcess_ContextCancelled(t *testing.T) {
	t.Run("before run", func(t *testing.T) {
		p := NewPipeline(newFixture().deps, testConfig())
		defer p.Close()

		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		resp, err := p.Process(ctx, testRequest())
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
		if resp == nil {
			t.Fatal("response must not be nil")
		}
	})

	t.Run("mid generation", func(t *testing.T) {
		f := newFixture()
		f.gen.waitCtx = true
		p := NewPipeline(f.deps, testConfig())
		defer p.Close()

		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() {
			defer close(done)
			time.Sleep(20 * time.Millisecond)
			cancel()
		}()

		start := time.Now()
		resp, err := p.Process(ctx, testRequest())
		<-done
		if elapsed := time.Since(start); elapsed > 5*time.Second {
			t.Fatalf("Process did not return promptly after cancellation: %v", elapsed)
		}
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
		if !errors.Is(err, ErrRetriesExhausted) {
			t.Errorf("err = %v, want it to also wrap ErrRetriesExhausted", err)
		}
		if f.gen.CallCount() == 0 {
			t.Error("generator should have been called before cancellation")
		}
		if got := findStage(t, resp, StageGenerate); got.Status != StageStatusFailed {
			t.Errorf("generate status = %q, want failed", got.Status)
		}
	})
}

func TestProcess_RetryExhaustion(t *testing.T) {
	f := newFixture()
	f.gen.err = errBoom

	cfg := testConfig()
	policy := retry.DefaultPolicy()
	policy.MaxRetries = 2
	policy.BaseDelay = time.Millisecond
	policy.MaxDelay = 2 * time.Millisecond
	cfg.RetryPolicy = &policy

	p := NewPipeline(f.deps, cfg)
	defer p.Close()

	resp, err := p.Process(context.Background(), testRequest())
	if err == nil {
		t.Fatal("expected an error after retry exhaustion")
	}
	if !errors.Is(err, ErrRetriesExhausted) {
		t.Errorf("err = %v, want errors.Is(ErrRetriesExhausted)", err)
	}
	if !errors.Is(err, errBoom) {
		t.Errorf("err = %v, want the provider error to stay wrapped", err)
	}
	if got, want := f.gen.CallCount(), policy.MaxRetries+1; got != want {
		t.Errorf("generator calls = %d, want %d", got, want)
	}
	if got := findStage(t, resp, StageGenerate); got.Status != StageStatusFailed {
		t.Errorf("generate status = %q, want failed", got.Status)
	}
	if !resp.Degraded {
		t.Error("failed run must be reported as degraded")
	}
}

func TestProcess_RateLimited(t *testing.T) {
	cfg := testConfig()
	cfg.RateLimitPerWindow = 1
	cfg.RateLimitWindow = time.Minute

	p := NewPipeline(newFixture().deps, cfg)
	defer p.Close()

	if _, err := p.Process(context.Background(), testRequest()); err != nil {
		t.Fatalf("first request: %v", err)
	}

	resp, err := p.Process(context.Background(), testRequest())
	if !errors.Is(err, ErrRateLimited) {
		t.Fatalf("err = %v, want ErrRateLimited", err)
	}
	if !resp.RateLimited {
		t.Error("response should be flagged rate limited")
	}
	if resp.RateLimit == nil || resp.RateLimit.Remaining != 0 {
		t.Errorf("rate limit info = %+v, want remaining 0", resp.RateLimit)
	}
}

func TestNewPipeline_DoesNotMutateConfig(t *testing.T) {
	cfg := &PipelineConfig{EnableCache: true}
	p := NewPipeline(Deps{}, cfg)
	defer p.Close()

	if cfg.CacheConfig != nil {
		t.Error("NewPipeline must not write defaults back into the caller's config")
	}
	if cfg.RetryPolicy != nil {
		t.Error("NewPipeline must not write a retry policy back into the caller's config")
	}
}

func TestPipeline_ConfigDrift(t *testing.T) {
	p := NewPipeline(newFixture().deps, testConfig())
	defer p.Close()

	report, err := p.ConfigDrift()
	if err != nil {
		t.Fatalf("ConfigDrift: %v", err)
	}
	if !report.Identical {
		t.Errorf("fresh pipeline should have no drift: %+v", report.Drifts)
	}

	// Mutating the live config must show up as drift.
	p.config.RetryPolicy.MaxRetries++
	report, err = p.ConfigDrift()
	if err != nil {
		t.Fatalf("ConfigDrift after change: %v", err)
	}
	if report.Identical || len(report.Drifts) == 0 {
		t.Error("config change should be detected as drift")
	}

	if _, err := configdriftEmpty(p); !errors.Is(err, ErrNoConfigSnapshot) {
		t.Errorf("err = %v, want ErrNoConfigSnapshot", err)
	}
}

// configdriftEmpty exercises the "no snapshot recorded" path on a pipeline whose
// detector was never seeded.
func configdriftEmpty(_ *Pipeline) (interface{}, error) {
	fresh := NewPipeline(Deps{}, testConfig())
	defer fresh.Close()
	fresh.drift = configdrift.NewDetector()
	return fresh.ConfigDrift()
}
