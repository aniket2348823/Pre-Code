package proxy

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/vigilagent/vigilagent/internal/llm"
)

func TestExtractCodeBlocks(t *testing.T) {
	text := "Here is some code:\n```go\nfmt.Println(\"Hello\")\n```\nAnd more:\n```python\nprint(\"Hi\")\n```"
	blocks := ExtractCodeBlocks(text)
	if len(blocks) != 2 {
		t.Fatalf("Expected 2 blocks, got %d", len(blocks))
	}
	if blocks[0].Language != "go" {
		t.Errorf("Expected go, got %s", blocks[0].Language)
	}
	if !strings.Contains(blocks[0].Code, "fmt.Println") {
		t.Errorf("Expected code to contain fmt.Println, got %s", blocks[0].Code)
	}
}

func TestFormatAnalysisSummary(t *testing.T) {
	res := []*AnalysisResult{
		{
			Grade:          "✅ Grade A",
			Score:          95,
			CriticalIssues: 0,
			Suggestions:    2,
			Reviewers: map[string]string{
				"Security":     "✅",
				"Architecture": "✅",
				"Performance":  "⚠️",
			},
		},
	}
	summary := FormatAnalysisSummary(res)
	if !strings.Contains(summary, "✅ Grade A") {
		t.Errorf("Expected summary to contain grade, got %s", summary)
	}
	if !strings.Contains(summary, "Security ✅") {
		t.Errorf("Expected summary to contain reviewers, got %s", summary)
	}
}

func TestProviderRouting(t *testing.T) {
	cfg := &Config{OpenAIKey: "test-openai", AnthropicKey: "test-anthropic"}
	p := RouteRequest("gpt-4o", cfg)
	if p == nil || p.Name != "openai" {
		t.Errorf("Expected openai provider")
	}

	p = RouteRequest("claude-3-5-sonnet", cfg)
	if p == nil || p.Name != "anthropic" {
		t.Errorf("Expected anthropic provider")
	}
}

func TestProxyHandler(t *testing.T) {
	// Stub for proxy testing
}

func TestStreamingProxy(t *testing.T) {
	// Stub for streaming proxy testing
}

func TestAuthMiddleware_AllowedKeys(t *testing.T) {
	cfg := Config{
		Port:           "0",
		BackendURL:     "http://localhost:9999",
		APIKey:         "test-backend",
		AllowedAPIKeys: "key1,key2,key3",
	}
	server := NewServer(cfg)

	// Request without API key should get 401
	req := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	server.Router().ServeHTTP(w, req)

	if w.Code != http.StatusUnauthorized {
		t.Errorf("Expected 401 without API key, got %d", w.Code)
	}

	// Request with invalid key should get 401
	req = httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-API-Key", "wrong-key")
	w = httptest.NewRecorder()
	server.Router().ServeHTTP(w, req)

	if w.Code != http.StatusUnauthorized {
		t.Errorf("Expected 401 with wrong key, got %d", w.Code)
	}

	// Request with valid key should pass auth (will fail at LLM but not 401)
	req = httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-API-Key", "key1")
	w = httptest.NewRecorder()
	server.Router().ServeHTTP(w, req)

	if w.Code == http.StatusUnauthorized {
		t.Errorf("Expected non-401 with valid key, got %d", w.Code)
	}
}

func TestAuthMiddleware_BearerToken(t *testing.T) {
	cfg := Config{
		Port:           "0",
		BackendURL:     "http://localhost:9999",
		APIKey:         "test-backend",
		AllowedAPIKeys: "my-secret-key",
	}
	server := NewServer(cfg)

	// Bearer token auth
	req := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer my-secret-key")
	w := httptest.NewRecorder()
	server.Router().ServeHTTP(w, req)

	if w.Code == http.StatusUnauthorized {
		t.Errorf("Expected non-401 with valid Bearer token, got %d", w.Code)
	}
}

func TestAuthMiddleware_HealthSkipsAuth(t *testing.T) {
	cfg := Config{
		Port:           "0",
		BackendURL:     "http://localhost:9999",
		APIKey:         "test-backend",
		AllowedAPIKeys: "key1",
	}
	server := NewServer(cfg)

	req := httptest.NewRequest("GET", "/health", nil)
	w := httptest.NewRecorder()
	server.Router().ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("Expected 200 for health (no auth), got %d", w.Code)
	}
}

func TestAuthMiddleware_NoKeysRejectsAll(t *testing.T) {
	cfg := Config{
		Port:           "0",
		BackendURL:     "http://localhost:9999",
		APIKey:         "",
		AllowedAPIKeys: "", // no keys configured
	}
	server := NewServer(cfg)

	req := httptest.NewRequest("GET", "/v1/providers", nil)
	w := httptest.NewRecorder()
	server.Router().ServeHTTP(w, req)

	// Fail closed: with no allowed keys configured, every request is rejected
	// rather than opening an unauthenticated proxy.
	if w.Code != http.StatusUnauthorized {
		t.Errorf("Expected 401 with no keys configured, got %d", w.Code)
	}
}

func TestAuthMiddleware_APIFallsBackToAPIKey(t *testing.T) {
	// When only APIKey is configured, it becomes the accepted credential.
	cfg := Config{
		Port:       "0",
		BackendURL: "http://localhost:9999",
		APIKey:     "test-backend",
	}
	server := NewServer(cfg)

	// Without the key → 401
	req := httptest.NewRequest("GET", "/v1/providers", nil)
	w := httptest.NewRecorder()
	server.Router().ServeHTTP(w, req)
	if w.Code != http.StatusUnauthorized {
		t.Errorf("Expected 401 without key, got %d", w.Code)
	}

	// With the fallback key → 200
	req2 := httptest.NewRequest("GET", "/v1/providers", nil)
	req2.Header.Set("X-API-Key", "test-backend")
	w2 := httptest.NewRecorder()
	server.Router().ServeHTTP(w2, req2)
	if w2.Code != http.StatusOK {
		t.Errorf("Expected 200 with fallback key, got %d", w2.Code)
	}
}

func TestUsageTracking(t *testing.T) {
	cfg := Config{
		Port:       "0",
		BackendURL: "http://localhost:9999",
		APIKey:     "test-backend",
	}
	server := NewServer(cfg)

	// Record some usage
	server.recordUsage("test-key", 0.05, 100, false)
	server.recordUsage("test-key", 0.03, 80, false)
	server.recordUsage("test-key", 0, 0, true) // error

	server.usageMu.RLock()
	usage := server.usageByKey[usageKeyID("test-key")]
	server.usageMu.RUnlock()

	if usage.RequestCount != 3 {
		t.Errorf("Expected 3 requests, got %d", usage.RequestCount)
	}
	if usage.TotalCost != 0.08 {
		t.Errorf("Expected cost 0.08, got %f", usage.TotalCost)
	}
	if usage.TotalTokens != 180 {
		t.Errorf("Expected 180 tokens, got %d", usage.TotalTokens)
	}
	if usage.ErrorCount != 1 {
		t.Errorf("Expected 1 error, got %d", usage.ErrorCount)
	}
}

func TestUsageEndpoint(t *testing.T) {
	cfg := Config{
		Port:       "0",
		BackendURL: "http://localhost:9999",
		APIKey:     "test-backend",
	}
	server := NewServer(cfg)
	server.recordUsage("key-a", 0.10, 200, false)
	server.recordUsage("key-b", 0.05, 100, false)

	req := httptest.NewRequest("GET", "/v1/usage", nil)
	req.Header.Set("X-API-Key", cfg.APIKey) // proxy is fail-closed: authenticated request
	w := httptest.NewRecorder()
	server.Router().ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("Expected 200, got %d", w.Code)
	}

	var resp map[string]interface{}
	json.NewDecoder(w.Body).Decode(&resp)

	count := int(resp["count"].(float64))
	if count != 2 {
		t.Errorf("Expected 2 tracked keys, got %d", count)
	}
}

// Regression: /v1/usage must return one-way key ids, never the raw API keys.
func TestUsageEndpoint_DoesNotLeakRawAPIKeys(t *testing.T) {
	const rawKeyA = "sk-vigilagent-raw-key-a-SECRET123"
	const rawKeyB = "sk-vigilagent-raw-key-b-SECRET456"

	cfg := Config{
		Port:       "0",
		BackendURL: "http://localhost:9999",
		APIKey:     "test-backend",
	}
	server := NewServer(cfg)
	server.recordUsage(rawKeyA, 0.10, 200, false)
	server.recordUsage(rawKeyB, 0.05, 100, true)

	req := httptest.NewRequest("GET", "/v1/usage", nil)
	req.Header.Set("X-API-Key", cfg.APIKey)
	w := httptest.NewRecorder()
	server.Router().ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("Expected 200, got %d; body=%s", w.Code, w.Body.String())
	}

	body := w.Body.String()
	if strings.Contains(body, rawKeyA) || strings.Contains(body, rawKeyB) {
		t.Fatalf("/v1/usage leaked a raw API key: %s", body)
	}

	var resp struct {
		Count int                  `json:"count"`
		Keys  map[string]*KeyUsage `json:"keys"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode /v1/usage: %v", err)
	}
	if resp.Count != 2 || len(resp.Keys) != 2 {
		t.Fatalf("Expected 2 tracked keys, got count=%d keys=%d", resp.Count, len(resp.Keys))
	}
	for id := range resp.Keys {
		if id == rawKeyA || id == rawKeyB {
			t.Fatalf("raw key used as usage id: %q", id)
		}
		if len(id) != 16 {
			t.Errorf("usage id %q is not a 16-char digest prefix", id)
		}
	}
	ua, ok := resp.Keys[usageKeyID(rawKeyA)]
	if !ok {
		t.Fatalf("missing digest-keyed usage for first key: %s", body)
	}
	if ua.RequestCount != 1 || ua.TotalCost != 0.10 || ua.TotalTokens != 200 || ua.ErrorCount != 0 {
		t.Errorf("stats changed for first key: %+v", ua)
	}
	ub, ok := resp.Keys[usageKeyID(rawKeyB)]
	if !ok {
		t.Fatalf("missing digest-keyed usage for second key: %s", body)
	}
	if ub.RequestCount != 1 || ub.TotalCost != 0.05 || ub.TotalTokens != 100 || ub.ErrorCount != 1 {
		t.Errorf("stats changed for second key: %+v", ub)
	}
}

func TestMetricsEndpoint(t *testing.T) {
	cfg := Config{
		Port:       "0",
		BackendURL: "http://localhost:9999",
		APIKey:     "test-backend",
	}
	server := NewServer(cfg)
	server.recordUsage("key1", 0.10, 50, false)

	req := httptest.NewRequest("GET", "/metrics", nil)
	w := httptest.NewRecorder()
	server.Router().ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("Expected 200, got %d", w.Code)
	}

	var resp map[string]interface{}
	json.NewDecoder(w.Body).Decode(&resp)

	usage := resp["usage"].(map[string]interface{})
	totalCost := usage["total_cost"].(float64)
	if totalCost != 0.10 {
		t.Errorf("Expected total cost 0.10, got %f", totalCost)
	}
}

func TestParseAllowedKeys(t *testing.T) {
	keys := parseAllowedKeys("key1,key2,key3")
	if len(keys) != 3 {
		t.Errorf("Expected 3 keys, got %d", len(keys))
	}
	if _, ok := keys["key2"]; !ok {
		t.Error("Expected key2 in set")
	}

	keys = parseAllowedKeys("")
	if keys != nil {
		t.Error("Expected nil for empty string")
	}

	keys = parseAllowedKeys(" , , ")
	if keys != nil {
		t.Error("Expected nil for whitespace-only string")
	}
}

func TestBuildRouter_CacheWired(t *testing.T) {
	cfg := Config{
		Port:       "0",
		BackendURL: "http://localhost:9999",
		APIKey:     "test-backend",
		OpenAIKey:  "sk-test",
	}
	server := NewServer(cfg)

	router := server.buildRouter("", "")
	if router == nil {
		t.Fatal("Expected non-nil router")
	}
	// Verify router is functional by attempting a route (cache should not panic)
	_ = router.GetHealthMonitor()
}

func TestBuildRouter_BYOK(t *testing.T) {
	cfg := Config{
		Port:       "0",
		BackendURL: "http://localhost:9999",
		APIKey:     "test-backend",
	}
	server := NewServer(cfg)

	router := server.buildRouter("sk-test-openai", "")
	if router == nil {
		t.Fatal("Expected non-nil router")
	}
	// Verify router is functional with health monitor
	hm := router.GetHealthMonitor()
	if hm == nil {
		t.Error("Expected non-nil health monitor")
	}
}

func customChatResponse(text string) []byte {
	b, _ := json.Marshal(map[string]interface{}{
		"id":      "chatcmpl-custom",
		"object":  "chat.completion",
		"choices": []map[string]interface{}{{"index": 0, "finish_reason": "stop", "message": map[string]string{"role": "assistant", "content": text}}},
		"usage":   map[string]int{"prompt_tokens": 3, "completion_tokens": 2, "total_tokens": 5},
	})
	return b
}

func TestBuildRouter_CustomProvider(t *testing.T) {
	var gotPath string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		w.Header().Set("Content-Type", "application/json")
		w.Write(customChatResponse("custom-content"))
	}))
	defer ts.Close()

	s := NewServer(Config{
		AllowedAPIKeys: "k",
		CustomKey:      "custom-key",
		CustomBaseURL:  ts.URL + "/v1",
		CustomModel:    "custom-model",
	})
	router := s.buildRouter("", "")
	resp, err := router.ExecuteWithFailover(context.Background(), &llm.Task{
		ID:          "custom-route-test",
		Type:        "security",
		Messages:    []llm.Message{{Role: "user", Content: "hi"}},
		TargetModel: "custom-model",
	})
	if err != nil {
		t.Fatalf("custom provider route failed: %v", err)
	}
	if resp.Content != "custom-content" {
		t.Errorf("content = %q, want custom-content", resp.Content)
	}
	if gotPath != "/v1/chat/completions" {
		t.Errorf("request path = %q, want /v1/chat/completions", gotPath)
	}
}

func TestBuildRouter_CustomProviderFromEnv(t *testing.T) {
	var gotPath string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		w.Header().Set("Content-Type", "application/json")
		w.Write(customChatResponse("env-content"))
	}))
	defer ts.Close()

	t.Setenv("VIGILAGENT_LLM_CUSTOM_KEY", "env-key")
	t.Setenv("VIGILAGENT_LLM_CUSTOM_BASE_URL", ts.URL+"/v1")
	t.Setenv("VIGILAGENT_LLM_CUSTOM_MODEL", "env-custom-model")

	s := NewServer(Config{})
	router := s.buildRouter("", "")
	resp, err := router.ExecuteWithFailover(context.Background(), &llm.Task{
		ID:          "custom-env-route-test",
		Type:        "security",
		Messages:    []llm.Message{{Role: "user", Content: "hi"}},
		TargetModel: "env-custom-model",
	})
	if err != nil {
		t.Fatalf("custom provider from env route failed: %v", err)
	}
	if resp.Content != "env-content" {
		t.Errorf("content = %q, want env-content", resp.Content)
	}
	if gotPath != "/v1/chat/completions" {
		t.Errorf("request path = %q, want /v1/chat/completions", gotPath)
	}
}

func TestHandleProxyRequest_CustomModel(t *testing.T) {
	var gotPath string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		w.Header().Set("Content-Type", "application/json")
		w.Write(customChatResponse("proxy-custom-content"))
	}))
	defer ts.Close()

	s := NewServer(Config{
		AllowedAPIKeys: "k",
		CustomKey:      "custom-key",
		CustomBaseURL:  ts.URL + "/v1",
		CustomModel:    "custom-model",
	})
	req := httptest.NewRequest("POST", "/v1/chat/completions",
		strings.NewReader(`{"model":"custom-model","messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("X-API-Key", "k")
	req.Header.Set("X-VigilAgent-Mode", "passthrough")
	w := httptest.NewRecorder()
	s.Router().ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", w.Code, w.Body.String())
	}
	if gotPath != "/v1/chat/completions" {
		t.Errorf("request path = %q, want /v1/chat/completions", gotPath)
	}
	var resp struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if len(resp.Choices) == 0 || resp.Choices[0].Message.Content != "proxy-custom-content" {
		t.Errorf("unexpected response: %s", w.Body.String())
	}
}

func TestHandleProxyRequest_CustomBaseURLHeader(t *testing.T) {
	var gotPath string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		w.Header().Set("Content-Type", "application/json")
		w.Write(customChatResponse("header-content"))
	}))
	defer ts.Close()

	s := NewServer(Config{AllowedAPIKeys: "k"})
	req := httptest.NewRequest("POST", "/v1/chat/completions",
		strings.NewReader(`{"model":"custom","messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("X-API-Key", "k")
	req.Header.Set("X-LLM-Key", "byok-key")
	req.Header.Set("X-LLM-Provider", "custom")
	req.Header.Set("X-LLM-Base-URL", ts.URL+"/v1")
	req.Header.Set("X-VigilAgent-Mode", "passthrough")
	w := httptest.NewRecorder()
	s.Router().ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", w.Code, w.Body.String())
	}
	if gotPath != "/v1/chat/completions" {
		t.Errorf("header URL not used: request path = %q", gotPath)
	}
	if !strings.Contains(w.Body.String(), "header-content") {
		t.Errorf("response did not come from header URL: %s", w.Body.String())
	}
}

func TestHandleProxyRequest_CustomBaseURLHeaderRejected(t *testing.T) {
	var hits int
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		w.WriteHeader(http.StatusOK)
	}))
	defer ts.Close()

	s := NewServer(Config{AllowedAPIKeys: "k"})
	req := httptest.NewRequest("POST", "/v1/chat/completions",
		strings.NewReader(`{"model":"custom","messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("X-API-Key", "k")
	req.Header.Set("X-LLM-Key", "byok-key")
	req.Header.Set("X-LLM-Provider", "custom")
	req.Header.Set("X-LLM-Base-URL", "http://evil.example.com/v1")
	w := httptest.NewRecorder()
	s.Router().ServeHTTP(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400; body = %s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "X-LLM-Base-URL") {
		t.Errorf("error should name the rejected header: %s", w.Body.String())
	}
	if hits != 0 {
		t.Errorf("remote http:// URL was contacted (%d hits)", hits)
	}
}

func TestBuildRouterWithBaseURL_IgnoresOverrideForNamedProvider(t *testing.T) {
	s := NewServer(Config{OpenAIKey: "sk-real"})
	router := s.buildRouterWithBaseURL("sk-byok", "openai", "http://127.0.0.1:1/v1")
	names := router.GetHealthMonitor().GetHealthyProviders()
	for _, name := range names {
		if strings.EqualFold(name, "custom") {
			t.Errorf("X-LLM-Base-URL must not register custom for a named provider: %v", names)
		}
	}
}
