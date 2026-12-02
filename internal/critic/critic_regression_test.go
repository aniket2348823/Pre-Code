package critic

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vigilagent/vigilagent/internal/llm"
)

// scriptedCriticProvider returns the same critique content on every Chat call
// and counts attempts, so retry exhaustion can be asserted precisely.
type scriptedCriticProvider struct {
	mu      sync.Mutex
	content string
	calls   int
}

func (p *scriptedCriticProvider) Chat(_ context.Context, _ *llm.ChatRequest) (*llm.ChatResponse, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.calls++
	return &llm.ChatResponse{Content: p.content, Model: "mock-critic"}, nil
}

func (p *scriptedCriticProvider) Stream(_ context.Context, _ *llm.ChatRequest) (<-chan *llm.ChatChunk, error) {
	ch := make(chan *llm.ChatChunk, 1)
	ch <- &llm.ChatChunk{Content: p.content, Finish: true}
	close(ch)
	return ch, nil
}
func (p *scriptedCriticProvider) HealthCheck(_ context.Context) error { return nil }
func (p *scriptedCriticProvider) Name() string                        { return "scripted-critic" }
func (p *scriptedCriticProvider) callCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.calls
}

func newCriticTestRouter(content string) (*llm.ModelRouter, *scriptedCriticProvider) {
	provider := &scriptedCriticProvider{content: content}
	router := llm.NewModelRouter(&llm.RouterConfig{DefaultModel: "gpt-4o-mini"})
	router.RegisterProvider("openai", provider)
	router.GetHealthMonitor().RecordSuccess("openai", time.Millisecond)
	return router, provider
}

// D3a: unparseable critic output must fail closed, never fabricate a pass.
func TestEvaluate_ParseFailureFailsClosed(t *testing.T) {
	tests := []struct {
		name    string
		content string
	}{
		{"no json", "not json at all"},
		{"empty response", ""},
		{"truncated json", `{"overall_score":`},
		{"markdown junk", "```json\nnot valid json\n```"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			router, _ := newCriticTestRouter(tt.content)
			p := NewPipeline(router, DefaultConfig())

			result, err := p.Evaluate(context.Background(), "original request", "candidate response", "bug_fix")
			if err != nil {
				t.Fatalf("Evaluate returned unexpected error: %v", err)
			}
			if result == nil {
				t.Fatal("result is nil")
			}
			if !result.Reject {
				t.Error("unparseable critique must reject the response")
			}
			if !result.Degraded {
				t.Error("unparseable critique must set Degraded")
			}
			if result.Reason == "" {
				t.Error("unparseable critique must carry a Reason")
			}
			if result.OverallScore == 0.8 || result.Grade == "B+" {
				t.Errorf("fabricated passing score/grade: score=%v grade=%q", result.OverallScore, result.Grade)
			}
			if result.OverallScore >= p.config.Threshold {
				t.Errorf("score %v must be below threshold %v", result.OverallScore, p.config.Threshold)
			}
		})
	}
}

// D3b: exhausting every retry must surface an error and flag the result, so a
// caller cannot silently accept the last rejected response.
func TestEvaluateWithRetry_ExhaustedRetriesReturnsError(t *testing.T) {
	const lowScore = `{"overall_score":0.2,"grade":"F","feedback":"insecure","dimensions":[]}`
	tests := []struct {
		name         string
		content      string
		maxRetries   int
		wantAttempts int
	}{
		{"low score, two retries", lowScore, 2, 3},
		{"low score, zero retries", lowScore, 0, 1},
		{"unparseable critique", "not json at all", 1, 2},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			router, provider := newCriticTestRouter(tt.content)
			cfg := DefaultConfig()
			cfg.MaxRetries = tt.maxRetries
			p := NewPipeline(router, cfg)

			generateCalls := 0
			_, result, err := p.EvaluateWithRetry(
				context.Background(), "original request", "candidate response", "bug_fix",
				func(feedback string) (string, error) {
					generateCalls++
					if !strings.Contains(feedback, "Improvement Suggestions") {
						t.Error("retry feedback missing improvement suggestions")
					}
					return "regenerated response", nil
				},
			)
			if !errors.Is(err, ErrRejectedAfterRetries) {
				t.Fatalf("err = %v, want ErrRejectedAfterRetries", err)
			}
			if result == nil {
				t.Fatal("result is nil")
			}
			if !result.RejectedAfterRetries {
				t.Error("RejectedAfterRetries flag not set")
			}
			if got := provider.callCount(); got != tt.wantAttempts {
				t.Errorf("critic calls = %d, want %d", got, tt.wantAttempts)
			}
			if generateCalls != tt.wantAttempts {
				t.Errorf("generate calls = %d, want %d", generateCalls, tt.wantAttempts)
			}
		})
	}
}

// A genuine accept must remain a clean, error-free path.
func TestEvaluateWithRetry_AcceptedResponseHasNoError(t *testing.T) {
	const highScore = `{"overall_score":0.93,"grade":"A","feedback":"solid","dimensions":[]}`
	router, provider := newCriticTestRouter(highScore)
	p := NewPipeline(router, DefaultConfig())

	response, result, err := p.EvaluateWithRetry(
		context.Background(), "original request", "candidate response", "bug_fix",
		func(string) (string, error) { return "should not be called", nil },
	)
	if err != nil {
		t.Fatalf("accepted response returned error: %v", err)
	}
	if response != "candidate response" || result == nil || result.Reject {
		t.Errorf("unexpected accepted result: response=%q result=%+v", response, result)
	}
	if result.RejectedAfterRetries {
		t.Error("accepted response must not be flagged as rejected")
	}
	if got := provider.callCount(); got != 1 {
		t.Errorf("critic calls = %d, want 1", got)
	}
}

// Compile-time check that the provider still satisfies the llm interface.
var _ llm.Provider = (*scriptedCriticProvider)(nil)
