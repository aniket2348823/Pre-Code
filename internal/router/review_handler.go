package router

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"strings"

	"github.com/google/uuid"
	"github.com/vigilagent/vigilagent/internal/auth"
	"github.com/vigilagent/vigilagent/internal/llm"
	mw "github.com/vigilagent/vigilagent/internal/middleware"
	"github.com/vigilagent/vigilagent/internal/pipeline"
	"github.com/vigilagent/vigilagent/internal/telemetry"
	"github.com/vigilagent/vigilagent/pkg/response"
)

// Error codes returned by the review endpoint's BYOK path.
const (
	// errCodeProviderMismatch means X-LLM-Provider contradicts the key prefix.
	errCodeProviderMismatch = "provider_mismatch"
	// errCodeProviderUnknown means neither the header nor the key prefix
	// identified a provider. We never guess: a wrong guess ships the user's
	// key to another vendor.
	errCodeProviderUnknown = "provider_unknown"
	// errCodeProviderConfig means the provider adapter could not be built.
	errCodeProviderConfig = "provider_configuration_error"
	// errCodeLLMUpstreamFailed means the pipeline failed while talking to an
	// upstream provider. Detail stays in the server log only.
	errCodeLLMUpstreamFailed = "LLM_UPSTREAM_FAILED"
)

// reviewErrorBody is the compact error envelope this endpoint returns. It
// deliberately carries no upstream text: provider error bodies can echo a
// truncated Authorization value back to the caller.
type reviewErrorBody struct {
	Code      string `json:"code"`
	RequestID string `json:"request_id,omitempty"`
}

// writeReviewError emits {"error":{"code":"…","request_id":"…"}}.
func writeReviewError(w http.ResponseWriter, status int, code, requestID string) {
	response.JSON(w, status, map[string]reviewErrorBody{
		"error": {Code: code, RequestID: requestID},
	})
}

// reviewRequestID returns the request ID used for support correlation. It
// creates one when the request did not pass through requestid.Middleware so
// the envelope always carries an identifier.
func reviewRequestID(req *http.Request) string {
	if id := mw.RequestIDFromContext(req.Context()); id != "" {
		return id
	}
	if id := req.Header.Get(mw.RequestIDHeader); id != "" {
		return id
	}
	return uuid.NewString()
}

// reviewHandler runs the full Shift-Zero pipeline:
// Main LLM → Deterministic Engine → Parallel Reviewer LLMs → Evidence → Knowledge Graph → Skill Extraction → Confidence → Output
//
// POST /api/v1/review
//
// Supports BYOK (Bring Your Own Key) via the X-LLM-Key header.
// When present, a temporary LLM provider is created from the user's key
// and used for the review pipeline instead of (or as fallback to) the
// backend's configured providers.
//
// Request body:
//
//	{
//	  "prompt": "Create a secure payment system",
//	  "code": "func main() { ... }",    // optional, generates from prompt if empty
//	  "language": "go",                  // optional, defaults to "go"
//	  "filename": "main.go",            // optional, defaults to "input.<lang>"
//	  "context": "existing project..."  // optional
//	}
func (r *Router) reviewHandler(w http.ResponseWriter, req *http.Request) {
	if _, ok := auth.ClaimsFromContext(req.Context()); !ok {
		response.Unauthorized(w, "missing authentication")
		return
	}

	var input pipeline.ReviewRequest
	// #nosec insecure_json_decode: request body is size-limited by the global limitBodySize middleware (router.go:50) or per-handler http.MaxBytesReader
	if err := json.NewDecoder(req.Body).Decode(&input); err != nil {
		response.BadRequest(w, "invalid request body")
		return
	}
	if input.Prompt == "" && input.Code == "" {
		response.BadRequest(w, "prompt or code is required")
		return
	}

	// Validate and normalise language.
	input.Language = strings.TrimSpace(strings.ToLower(input.Language))
	switch input.Language {
	case "":
		// Leave empty so the pipeline infers the language from the prompt and
		// the generated code. This is what makes prompt-only generation work
		// for ANY language (e.g. "generate a python script" is scanned as
		// python, not forced to go by a premature default).
	case "go":
		input.Language = "go"
	case "python", "py":
		input.Language = "python"
	case "javascript", "js":
		input.Language = "javascript"
	case "typescript", "ts":
		input.Language = "typescript"
	case "rust", "rs":
		input.Language = "rust"
	case "java":
		input.Language = "java"
	default:
		response.BadRequest(w, "unsupported language: "+input.Language+" — supported: go, python, javascript, typescript, rust, java")
		return
	}

	// Validate filename (no path traversal, reasonable length).
	if input.Filename != "" {
		input.Filename = strings.TrimSpace(input.Filename)
		if strings.Contains(input.Filename, "..") || strings.ContainsAny(input.Filename, "/\\") {
			response.BadRequest(w, "filename must not contain path separators or '..'")
			return
		}
		if len(input.Filename) > 255 {
			response.BadRequest(w, "filename too long (max 255 characters)")
			return
		}
	}

	// ── BYOK: Read user's LLM key from X-LLM-Key header ──
	// When a client (VS Code extension, MCP server, or direct API caller)
	// sends an LLM provider key via this header, we create a temporary
	// provider and register it on a per-request ModelRouter so the review
	// pipeline uses the user's own key instead of the backend's configured keys.
	//
	// X-LLM-Provider is honoured: "sk-…" alone is ambiguous (OpenAI, DeepSeek
	// and Mistral all issue it), so the prefix cannot be trusted to pick the
	// vendor. A header that contradicts the key prefix is rejected rather than
	// silently routed to the wrong provider — that would disclose the key.
	llmRouter := r.llmRouter // default: use backend-configured router
	if userKey := strings.TrimSpace(req.Header.Get("X-LLM-Key")); userKey != "" {
		byok, code, err := r.buildBYOKRouterForProviderWithBaseURL(
			userKey,
			req.Header.Get("X-LLM-Model"),
			req.Header.Get("X-LLM-Provider"),
			req.Header.Get("X-LLM-Base-URL"),
		)
		if err != nil {
			// #nosec log_injection: structured key-value logging; the key itself is never logged
			slog.Warn("review: BYOK key rejected",
				"error", err,
				"code", code,
				"request_id", mw.RequestIDFromContext(req.Context()),
			)
			writeReviewError(w, http.StatusBadRequest, code, "")
			return
		}
		llmRouter = byok
	}

	// Reject if no LLM router available.
	if llmRouter == nil {
		response.Error(w, http.StatusServiceUnavailable, "LLM router not configured — review endpoint requires an LLM provider (pass X-LLM-Key header or configure backend providers)")
		return
	}

	// Build the full Shift-Zero pipeline.
	szp := pipeline.NewShiftZeroPipeline(
		llmRouter,
		r.engine,
		r.knowledge,
		r.skillEng,
		r.attackGraph,
		r.confidence,
		r.pipeline,
	)
	// Suggestion mode: return line-anchored accept/reject suggestions instead
	// of auto-rewriting the code (the user decides per suggestion).
	szp.SuggestionMode = input.SuggestionMode

	report, err := szp.Run(req.Context(), &input)
	if err != nil {
		// Upstream bodies are logged, never relayed: they can echo a truncated
		// Authorization value back to the caller.
		requestID := reviewRequestID(req)
		// #nosec log_injection: structured key-value logging (no format-string interpolation of user input)
		slog.Error("review pipeline failed",
			"error", err,
			"request_id", requestID,
			"language", input.Language,
		)
		writeReviewError(w, http.StatusInternalServerError, errCodeLLMUpstreamFailed, requestID)
		return
	}

	response.JSON(w, http.StatusOK, report)

	// Observe confidence score for Grafana dashboard.
	if report.Confidence != nil {
		telemetry.VerificationConfidenceTracks.WithLabelValues(input.Language, report.Confidence.Grade).Observe(report.Confidence.Confidence)
	}
}

// buildBYOKRouter creates a temporary ModelRouter from a user-provided API key.
// It auto-detects the provider from the key prefix and registers it. Callers
// that have the X-LLM-Provider header should use buildBYOKRouterForProvider so
// an explicit provider can override an ambiguous prefix (e.g. "sk-", which
// both OpenAI and DeepSeek issue).
//
// Returns nil when the key cannot be attributed to a supported provider: an
// unknown prefix must never fall back to OpenAI.
func (r *Router) buildBYOKRouter(apiKey string, modelOverride string) *llm.ModelRouter {
	router, _, err := r.buildBYOKRouterForProvider(apiKey, modelOverride, "")
	if err != nil {
		slog.Warn("BYOK: unusable key", "error", err)
		return nil
	}
	return router
}

// buildBYOKRouterForProvider creates a temporary ModelRouter for a BYOK key.
//
// providerHeader is the value of X-LLM-Provider (may be empty). When present it
// is authoritative, but it must agree with the key prefix when the prefix
// identifies a provider: routing a DeepSeek/Mistral key to api.openai.com would
// hand the user's credential to the wrong vendor. The second return value is
// the client-facing error code; the error itself is for the server log.
func (r *Router) buildBYOKRouterForProvider(apiKey, modelOverride, providerHeader string) (*llm.ModelRouter, string, error) {
	return r.buildBYOKRouterForProviderWithBaseURL(apiKey, modelOverride, providerHeader, "")
}

// buildBYOKRouterForProviderWithBaseURL also accepts X-LLM-Base-URL. The URL is
// honoured only for the custom OpenAI-compatible provider; a named vendor is
// never redirected by a client-supplied URL.
func (r *Router) buildBYOKRouterForProviderWithBaseURL(apiKey, modelOverride, providerHeader, baseURLHeader string) (*llm.ModelRouter, string, error) {
	declared := normaliseProviderName(providerHeader)
	detected := detectProviderFromKey(apiKey)
	candidates := providersForKeyPrefix(apiKey)

	var provider string
	switch {
	case declared != "":
		if !isSupportedBYOKProvider(declared) {
			return nil, errCodeProviderUnknown, fmt.Errorf(
				"unsupported X-LLM-Provider %q (supported: %s)",
				providerHeader, strings.Join(supportedBYOKProviders(), ", "))
		}
		if len(candidates) > 0 && !containsProvider(candidates, declared) {
			return nil, errCodeProviderMismatch, fmt.Errorf(
				"X-LLM-Provider %q does not match the key prefix (key looks like %s)",
				providerHeader, strings.Join(candidates, " or "))
		}
		provider = declared
	case detected == "" || detected == "unknown":
		// No header and no recognizable prefix. Never guess a vendor.
		return nil, errCodeProviderUnknown, errors.New(
			"cannot determine the LLM provider from the key prefix; send X-LLM-Provider")
	default:
		provider = detected
	}

	// X-LLM-Base-URL is only meaningful for the custom provider. Never let it
	// redirect a key intended for a named vendor.
	baseURLHeader = strings.TrimSpace(baseURLHeader)
	if baseURLHeader != "" {
		if provider != "custom" {
			slog.Warn("BYOK: ignoring X-LLM-Base-URL for non-custom provider")
			baseURLHeader = ""
		} else if err := llm.ValidateCustomBaseURL(baseURLHeader); err != nil {
			return nil, errCodeProviderConfig, fmt.Errorf("invalid X-LLM-Base-URL: %w", err)
		}
	}

	// The BYOK router's default model MUST belong to the user's provider.
	// Priority: explicit X-LLM-Model header > backend default > provider fallback.
	defaultModel := defaultModelForProvider(provider)
	if modelOverride != "" {
		// Client specified a model — use it if it's in the price table and
		// belongs to the same provider; otherwise fall back to the provider default.
		if info, ok := llm.LookupPrice(modelOverride); ok && info.Provider == provider {
			defaultModel = modelOverride
		}
	} else if backend := r.llmRouter; backend != nil {
		if m := backend.DefaultModel(); m != "" {
			if info, ok := llm.LookupPrice(m); ok && info.Provider == provider {
				defaultModel = m
			}
		}
	}

	router := llm.NewModelRouter(&llm.RouterConfig{
		DefaultModel:  defaultModel,
		BudgetPerTask: 5.00, // generous per-request budget for BYOK
	})
	router.SetCacheNamespace(llm.CacheNamespaceForKey(apiKey))

	switch provider {
	case "openai":
		router.RegisterProvider("openai", llm.NewOpenAI(apiKey))
		slog.Info("BYOK: registered temporary OpenAI provider")
	case "anthropic":
		router.RegisterProvider("anthropic", llm.NewAnthropic(apiKey))
		slog.Info("BYOK: registered temporary Anthropic provider")
	case "gemini":
		p, err := llm.NewGemini(apiKey)
		if err != nil {
			slog.Warn("BYOK: failed to create Gemini provider", "error", err)
			return nil, errCodeProviderConfig, err
		}
		router.RegisterProvider("gemini", p)
		slog.Info("BYOK: registered temporary Gemini provider")
	case "openrouter":
		router.RegisterProvider("openrouter", llm.NewOpenRouter(apiKey))
		slog.Info("BYOK: registered temporary OpenRouter provider")
	case "mistral":
		router.RegisterProvider("mistral", llm.NewMistral(apiKey))
		slog.Info("BYOK: registered temporary Mistral provider")
	case "groq":
		router.RegisterProvider("groq", llm.NewGroq(apiKey))
		slog.Info("BYOK: registered temporary Groq provider")
	case "nvidia_nim":
		router.RegisterProvider("nvidia_nim", llm.NewNVIDIANIM(apiKey))
		slog.Info("BYOK: registered temporary NVIDIA NIM provider")
	case "cohere":
		router.RegisterProvider("cohere", llm.NewCohere(apiKey))
		slog.Info("BYOK: registered temporary Cohere provider")
	case "deepseek":
		router.RegisterProvider("deepseek", llm.NewDeepSeek(apiKey))
		slog.Info("BYOK: registered temporary DeepSeek provider")
	case "custom":
		baseURL := os.Getenv("VIGILAGENT_LLM_CUSTOM_BASE_URL")
		if baseURLHeader != "" {
			baseURL = strings.TrimRight(baseURLHeader, "/")
		}
		if baseURL == "" {
			baseURL = llm.DefaultCustomBaseURL
		}
		if modelOverride != "" {
			llm.RegisterCustomModel(modelOverride)
		}
		router.RegisterProvider("custom", llm.NewOpenAIWithBaseURL(apiKey, baseURL))
		slog.Info("BYOK: registered temporary custom OpenAI-compatible provider")
	default:
		// Unreachable: provider is validated above. Kept as a guard so a new
		// case cannot silently fall through to OpenAI.
		return nil, errCodeProviderUnknown, fmt.Errorf("unsupported provider %q", provider)
	}

	return router, "", nil
}

// byokProviderPrefixes maps documented key prefixes to their providers.
// "sk-" appears twice on purpose: OpenAI and DeepSeek keys are identical in
// shape, which is exactly why X-LLM-Provider exists.
var byokProviderPrefixes = []struct {
	prefix   string
	provider string
}{
	{"sk-ant-", "anthropic"},
	{"sk-or-", "openrouter"},
	{"nvapi-", "nvidia_nim"},
	{"AIza", "gemini"},
	{"ms-", "mistral"},
	{"gsk_", "groq"},
	{"co-", "cohere"},
	{"sk-", "openai"},
	{"sk-", "deepseek"},
}

// providersForKeyPrefix returns every provider that issues keys with the
// longest matching prefix. More than one result means the prefix alone cannot
// identify the vendor.
func providersForKeyPrefix(key string) []string {
	longest := 0
	for _, p := range byokProviderPrefixes {
		if strings.HasPrefix(key, p.prefix) && len(p.prefix) > longest {
			longest = len(p.prefix)
		}
	}
	if longest == 0 {
		return nil
	}
	var out []string
	for _, p := range byokProviderPrefixes {
		if len(p.prefix) == longest && strings.HasPrefix(key, p.prefix) {
			out = append(out, p.provider)
		}
	}
	return out
}

// normaliseProviderName lower-cases a provider name from a header and folds the
// spellings clients actually send onto the canonical provider IDs.
func normaliseProviderName(name string) string {
	n := strings.ReplaceAll(strings.ToLower(strings.TrimSpace(name)), "-", "_")
	switch n {
	case "google", "google_gemini", "gemini_google":
		return "gemini"
	case "nvidia", "nim":
		return "nvidia_nim"
	case "mistral_ai", "mistralai":
		return "mistral"
	case "open_ai":
		return "openai"
	case "open_router":
		return "openrouter"
	}
	return n
}

// isSupportedBYOKProvider reports whether provider has a BYOK adapter.
func isSupportedBYOKProvider(provider string) bool {
	return containsProvider(supportedBYOKProviders(), provider)
}

// supportedBYOKProviders lists the providers a BYOK key can be routed to.
func supportedBYOKProviders() []string {
	return []string{"openai", "anthropic", "gemini", "openrouter", "mistral", "groq", "nvidia_nim", "cohere", "deepseek", "custom"}
}

func containsProvider(list []string, want string) bool {
	for _, p := range list {
		if p == want {
			return true
		}
	}
	return false
}

// defaultModelForProvider returns a small, cheap model for the given provider
// that exists in the LLM price table, so a BYOK router always has at least one
// candidate that maps to the provider it registered. Falls back to gpt-4o-mini
// for unknown providers (the historical BYOK behavior).
func defaultModelForProvider(provider string) string {
	switch provider {
	case "openai":
		return "gpt-4o-mini"
	case "anthropic":
		return "claude-haiku-3.5"
	case "gemini":
		return "gemini-2.0-flash"
	case "nvidia_nim":
		return "nvidia/nemotron-3.5-lightning-30b-a3b"
	case "mistral":
		return "mistral-small-latest"
	case "groq":
		return "llama-3.1-8b-instant"
	case "cohere":
		return "command-r"
	case "deepseek":
		return "deepseek-v4-flash"
	case "openrouter":
		// OpenRouter serves many providers; use a generic cheap model name.
		return "gpt-4o-mini"
	case "custom":
		return llm.DefaultCustomModel
	default:
		return "gpt-4o-mini"
	}
}

// detectProviderFromKey infers the LLM provider from the API key prefix.
func detectProviderFromKey(key string) string {
	// Check MORE SPECIFIC prefixes first — sk-ant- and sk-or- both start with sk-
	switch {
	case strings.HasPrefix(key, "sk-ant-"):
		return "anthropic"
	case strings.HasPrefix(key, "sk-or-"):
		return "openrouter"
	case strings.HasPrefix(key, "nvapi-"):
		return "nvidia_nim"
	case strings.HasPrefix(key, "AIza"):
		return "gemini"
	case strings.HasPrefix(key, "ms-"):
		return "mistral"
	case strings.HasPrefix(key, "gsk_"):
		return "groq"
	case strings.HasPrefix(key, "co-"):
		return "cohere"
	case strings.HasPrefix(key, "sk-"):
		return "openai"
	default:
		return "unknown"
	}
}
