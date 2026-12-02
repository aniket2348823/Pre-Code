package proxy

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vigilagent/vigilagent/internal/llm"
)

// parallelTestDelay is long enough that a serial implementation would take
// ~2x this value and blow the 260ms budget, while a parallel one stays near
// one delay plus merge overhead.
const parallelTestDelay = 150 * time.Millisecond

// timingLLMProvider is a test-local fake implementing llm.Provider. It sleeps
// before returning a valid JSON findings array so the LLM engine's execution
// interval can be measured alongside the deterministic engine's interval.
type timingLLMProvider struct {
	delay    time.Duration
	response string
	calls    atomic.Int32
}

func (p *timingLLMProvider) Chat(ctx context.Context, req *llm.ChatRequest) (*llm.ChatResponse, error) {
	p.calls.Add(1)
	select {
	case <-time.After(p.delay):
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	return &llm.ChatResponse{
		Content:  p.response,
		Model:    req.Model,
		Provider: p.Name(),
		Cost:     0.0001,
		Latency:  p.delay,
	}, nil
}

func (p *timingLLMProvider) Stream(_ context.Context, _ *llm.ChatRequest) (<-chan *llm.ChatChunk, error) {
	ch := make(chan *llm.ChatChunk, 1)
	ch <- &llm.ChatChunk{Content: p.response, Finish: true}
	close(ch)
	return ch, nil
}

func (p *timingLLMProvider) HealthCheck(context.Context) error { return nil }
func (p *timingLLMProvider) Name() string                      { return "timing-fake" }

// newTimingRouter wires a single fake provider as the router's pinned default.
// The dual-engine LLM task has type "security" (complexity 0.7), whose tier
// lists models nobody serves; with only this price entry available the router
// falls back to DefaultModel, so the fake provider is the one and only target.
func newTimingRouter(p llm.Provider) *llm.ModelRouter {
	const model = "timing-fake-model"
	r := llm.NewModelRouter(&llm.RouterConfig{
		DefaultModel:        model,
		BudgetPerTask:       1.0,
		DefaultOutputTokens: 500,
	})
	r.SetPrices(map[string]llm.ModelInfo{
		model: {
			Name:            model,
			Provider:        p.Name(),
			InputCostPer1K:  0.0001,
			OutputCostPer1K: 0.0001,
			MaxTokens:       8192,
			Capabilities:    []string{"tools"},
		},
	})
	r.RegisterProvider(p.Name(), p)
	return r
}

// TestParallelExecutionTiming measures overlapping execution intervals of the
// two engines rather than inspecting code structure. Both engines sleep
// ~150ms; a serial implementation would take ~300ms, so a total under 260ms
// plus a per-engine-latency sum well above the total proves real parallelism.
func TestParallelExecutionTiming(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(parallelTestDelay)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"description":"x","scan_result":{"findings":[{"severity":"high","message":"det timing finding","rule_id":"det-timing-1","category":"logic","line":3,"confidence":0.8}]}}`)
	}))
	defer backend.Close()

	fake := &timingLLMProvider{
		delay: parallelTestDelay,
		response: `[
			{"rule_id":"llm-timing-1","severity":"medium","category":"logic","message":"llm timing finding","fix":"n/a","line":2,"snippet":"func main() {}","confidence":0.6}
		]`,
	}
	router := newTimingRouter(fake)
	analyzer := NewDualEngineAnalyzer(backend.URL, "test-key", "")

	start := time.Now()
	result := analyzer.Analyze(context.Background(), router, "package main\nfunc main() {}", "go", nil)
	wall := time.Since(start)

	require.NotNil(t, result)
	stats := result.EngineStats
	t.Logf("parallel timing: wall=%v total_latency=%v deterministic=%v llm=%v (serial would be ~%v)",
		wall, stats.TotalLatency, stats.Deterministic.Latency, stats.LLM.Latency,
		stats.Deterministic.Latency+stats.LLM.Latency)

	// The headline budget: overlapping engines finish near one delay, not two.
	assert.Less(t, int64(stats.TotalLatency), int64(260*time.Millisecond),
		"engines must overlap; serial execution would cost ~300ms")

	// Both engines really slept, so neither silently fell back / errored out.
	assert.GreaterOrEqual(t, stats.Deterministic.Latency.Nanoseconds(), int64(130*time.Millisecond),
		"deterministic engine must include the backend sleep")
	assert.GreaterOrEqual(t, stats.LLM.Latency.Nanoseconds(), int64(130*time.Millisecond),
		"LLM engine must include the provider sleep")

	// Overlap proof: the sum of the two engine intervals far exceeds the total.
	assert.Greater(t,
		(stats.Deterministic.Latency + stats.LLM.Latency).Nanoseconds(),
		stats.TotalLatency.Nanoseconds()+int64(100*time.Millisecond),
		"engine intervals must overlap (sum >> total)")

	// Both engines contributed findings, and the run was not degraded.
	assert.GreaterOrEqual(t, stats.Deterministic.FindingsCount, 1,
		"deterministic engine must contribute at least one finding")
	assert.GreaterOrEqual(t, stats.LLM.FindingsCount, 1,
		"LLM engine must contribute at least one finding")
	assert.False(t, result.Degraded, "a clean two-engine run must not be degraded")

	// Guard the router wiring itself: the fake provider must have been called
	// exactly once through ModelRouter.ExecuteWithFailover.
	assert.Equal(t, int32(1), fake.calls.Load(), "fake provider must be called once")
}

// A saturated llmSem must not make cancellation wait forever. The old bare
// `d.llmSem <- struct{}{}` had no ctx.Done() escape, so an 11th Analyze() hung
// even after its caller cancelled. This test fails (via timeout) on that code.
func TestLLMSemaphoreCancellationDoesNotHang(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"description":"x","scan_result":{"findings":[]}}`)
	}))
	defer srv.Close()

	analyzer := NewDualEngineAnalyzer(srv.URL, "k", "")
	// Occupy every semaphore slot with holders that never release.
	for i := 0; i < cap(analyzer.llmSem); i++ {
		analyzer.llmSem <- struct{}{}
	}
	defer func() {
		for i := 0; i < cap(analyzer.llmSem); i++ {
			<-analyzer.llmSem
		}
	}()

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan *DualEngineResult, 1)
	go func() {
		done <- analyzer.Analyze(ctx, nil, "x", "go", nil)
	}()
	// Let Analyze reach the blocked semaphore acquire, then cancel.
	time.Sleep(50 * time.Millisecond)
	cancel()

	select {
	case res := <-done:
		require.NotNil(t, res)
		assert.True(t, res.Degraded, "cancelled analysis must be degraded")
	case <-time.After(2 * time.Second):
		t.Fatal("Analyze() hung on a saturated llmSem after cancellation")
	}
	runtime.Gosched()
}
