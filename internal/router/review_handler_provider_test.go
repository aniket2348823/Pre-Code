package router

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/vigilagent/vigilagent/internal/llm"
)

// failingProvider is an llm.Provider whose calls fail with a provider-style
// error body, used to prove the handler never relays upstream text.
type failingProvider struct {
	name  string
	calls int32
}

func (p *failingProvider) Chat(_ context.Context, _ *llm.ChatRequest) (*llm.ChatResponse, error) {
	atomic.AddInt32(&p.calls, 1)
	// Shaped like a real upstream body: it echoes a truncated credential.
	return nil, errors.New(`openai: 401 unauthorized: {"error":{"message":"Incorrect API key provided: sk-live-LEAKEDSECRET"}}`)
}

func (p *failingProvider) Stream(_ context.Context, _ *llm.ChatRequest) (<-chan *llm.ChatChunk, error) {
	atomic.AddInt32(&p.calls, 1)
	return nil, errors.New("stream: sk-live-LEAKEDSECRET")
}

func (p *failingProvider) HealthCheck(_ context.Context) error { return nil }
func (p *failingProvider) Name() string                        { return p.name }

func (p *failingProvider) callCount() int { return int(atomic.LoadInt32(&p.calls)) }

func decodeReviewError(t *testing.T, w *httptest.ResponseRecorder) reviewErrorBody {
	t.Helper()
	var body struct {
		Error reviewErrorBody `json:"error"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("response is not the compact error envelope: %v (%s)", err, w.Body.String())
	}
	return body.Error
}

// (a) A declared provider that contradicts the key prefix must be rejected
// before any provider is built: routing it would disclose the key.
func TestBuildBYOKRouterForProvider_MismatchRejected(t *testing.T) {
	r := reviewTestRouter()

	router, code, err := r.buildBYOKRouterForProvider("sk-ant-api03-secret", "", "openai")
	if err == nil {
		t.Fatal("expected a mismatch error for an Anthropic key declared as openai")
	}
	if code != errCodeProviderMismatch {
		t.Errorf("code = %q, want %q", code, errCodeProviderMismatch)
	}
	if router != nil {
		t.Fatal("no router may be built on a provider mismatch")
	}
}

func TestReviewHandler_ProviderMismatchReturns400AndSkipsUpstream(t *testing.T) {
	r := reviewTestRouter()

	req := reqWithClaims("POST", "/review", map[string]interface{}{"prompt": "write a login form"}, testClaims)
	req.Header.Set("X-LLM-Key", "sk-ant-api03-secret")
	req.Header.Set("X-LLM-Provider", "openai")

	w := httptest.NewRecorder()
	r.reviewHandler(w, req)

	if w.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400 (body %s)", w.Code, w.Body.String())
	}
	if got := decodeReviewError(t, w).Code; got != errCodeProviderMismatch {
		t.Errorf("code = %q, want %q", got, errCodeProviderMismatch)
	}
	// The rejection happens before the pipeline is constructed, so the request
	// can never reach a provider (the router here is nil: a 503 would mean the
	// guard was skipped).
	if strings.Contains(w.Body.String(), "LLM router not configured") {
		t.Error("request fell through to the pipeline instead of being rejected")
	}
}

// An unknown key prefix must never be guessed as OpenAI.
func TestBuildBYOKRouterForProvider_UnknownPrefixNeverDefaultsToOpenAI(t *testing.T) {
	r := reviewTestRouter()

	router, code, err := r.buildBYOKRouterForProvider("totally-unknown-key", "", "")
	if err == nil {
		t.Fatal("expected an error for an unrecognizable key prefix")
	}
	if code != errCodeProviderUnknown {
		t.Errorf("code = %q, want %q", code, errCodeProviderUnknown)
	}
	if router != nil {
		t.Fatal("unknown prefixes must not produce an OpenAI router")
	}

	// The legacy helper must not fabricate a router either.
	if legacy := r.buildBYOKRouter("totally-unknown-key", ""); legacy != nil {
		t.Fatal("buildBYOKRouter must return nil for an unknown prefix")
	}
}

func TestReviewHandler_UnknownPrefixReturns400(t *testing.T) {
	r := reviewTestRouter()

	req := reqWithClaims("POST", "/review", map[string]interface{}{"prompt": "write a login form"}, testClaims)
	req.Header.Set("X-LLM-Key", "totally-unknown-key")

	w := httptest.NewRecorder()
	r.reviewHandler(w, req)

	if w.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400 (body %s)", w.Code, w.Body.String())
	}
	if got := decodeReviewError(t, w).Code; got != errCodeProviderUnknown {
		t.Errorf("code = %q, want %q", got, errCodeProviderUnknown)
	}
}

// An explicit provider settles an ambiguous prefix ("sk-" is both OpenAI and
// DeepSeek) instead of being treated as a mismatch.
func TestBuildBYOKRouterForProvider_AmbiguousPrefixResolvedByHeader(t *testing.T) {
	r := reviewTestRouter()

	for _, provider := range []string{"openai", "deepseek"} {
		router, code, err := r.buildBYOKRouterForProvider("sk-abc123def456", "", provider)
		if err != nil {
			t.Fatalf("provider %s: unexpected error %v (code %q)", provider, err, code)
		}
		if router == nil {
			t.Fatalf("provider %s: expected a router", provider)
		}
		if model := router.DefaultModel(); model == "" {
			t.Fatalf("provider %s: router has no default model", provider)
		}
	}

	// Provider names clients actually send are normalized.
	router, _, err := r.buildBYOKRouterForProvider("sk-abc123", "", "OpenAI")
	if err != nil || router == nil {
		t.Fatalf("mixed-case provider header should be accepted: %v", err)
	}
}

// (b) Upstream failure detail stays in the server log.
func TestReviewHandler_UpstreamErrorDetailNotRelayed(t *testing.T) {
	backend := llm.NewModelRouter(&llm.RouterConfig{DefaultModel: "gpt-4o-mini"})
	provider := &failingProvider{name: "openai"}
	backend.RegisterProvider("openai", provider)

	r := &Router{Mux: reviewTestRouter().Mux, llmRouter: backend}

	req := reqWithClaims("POST", "/review", map[string]interface{}{"prompt": "write a login form"}, testClaims)
	w := httptest.NewRecorder()
	r.reviewHandler(w, req)

	if provider.callCount() == 0 {
		t.Fatal("test setup: the upstream provider was never called")
	}
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500 (body %s)", w.Code, w.Body.String())
	}

	body := w.Body.String()
	if strings.Contains(body, "LEAKEDSECRET") {
		t.Errorf("provider error text leaked into the response: %s", body)
	}
	if strings.Contains(body, "Incorrect API key") || strings.Contains(body, "unauthorized:") {
		t.Errorf("provider error body leaked into the response: %s", body)
	}
	if got := decodeReviewError(t, w).Code; got != errCodeLLMUpstreamFailed {
		t.Errorf("code = %q, want %q", got, errCodeLLMUpstreamFailed)
	}
	if !strings.Contains(body, `"request_id"`) {
		t.Errorf("response must carry a request_id for support correlation: %s", body)
	}
}
