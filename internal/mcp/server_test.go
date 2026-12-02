package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/mark3labs/mcp-go/mcp"
)

// ─── Mock Backend Server ──────────────────────────────────────────────────

// capturedLLMKey stores the X-LLM-Key header received by the mock backend.
// Tests read this to verify the header was forwarded correctly.
var capturedLLMKey atomic.Value

// capturedReviewBody stores the JSON body of the last /api/v1/review request
// so tests can verify the payload the MCP server forwarded to the backend.
var capturedReviewBody atomic.Value

func mockBackend(t *testing.T) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()

	mux.HandleFunc("/api/v1/review", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		// Capture X-LLM-Key for test assertions
		capturedLLMKey.Store(r.Header.Get("X-LLM-Key"))
		// Capture the forwarded body (prompt/code forwarding assertions).
		if body, err := io.ReadAll(r.Body); err == nil {
			capturedReviewBody.Store(string(body))
		}

		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]interface{}{
			"original_prompt":   "test prompt",
			"main_llm_response": "func main() {}",
			"confidence": map[string]interface{}{
				"grade":      "A",
				"confidence": 0.95,
				"passed":     4.0,
				"failed":     0.0,
				"warned":     0.0,
				"reason":     "All checks passed",
			},
			"reviewers": []map[string]interface{}{
				{
					"name":        "security",
					"role":        "Principal Security Architect",
					"verdict":     "pass",
					"findings":    []string{},
					"suggestions": []string{},
				},
			},
			"deterministic_findings": []interface{}{},
			"final_output":           "func main() {}",
			"summary":                "Review completed in 100ms.",
			"suggestions": []interface{}{
				map[string]interface{}{
					"id":           "security:3:3",
					"role":         "security",
					"severity":     "critical",
					"line_start":   3,
					"line_end":     3,
					"message":      "SQL injection: string concatenation with user input",
					"replacement":  "rows, err := db.Query(ctx, sql, id)",
					"confidence":   0.9,
					"corroborated": true,
				},
			},
		})
	})

	mux.HandleFunc("/api/v1/middleware/process", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]interface{}{
			"description": "test",
			"task_type":   "scan",
			"scan_result": map[string]interface{}{
				"findings":      []interface{}{},
				"analyzers_run": []string{"builtin"},
			},
			"pipeline_result": map[string]interface{}{
				"passed":     true,
				"confidence": 1.0,
				"layers": []map[string]interface{}{
					{"name": "requirements", "passed": true},
				},
			},
			"skills_extracted": []interface{}{},
			"metrics": map[string]interface{}{
				"findings_count":   0.0,
				"skills_extracted": 0.0,
				"pipeline_passed":  true,
			},
		})
	})

	// Dual-engine analysis (used by analyze_code_security, analyze_design_security,
	// validate_generated_diff).
	mux.HandleFunc("/api/v1/deep-analyze", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]interface{}{
			"result": map[string]interface{}{
				"grade":    "A",
				"score":    95,
				"findings": []interface{}{},
				"engine_stats": map[string]interface{}{
					"deterministic": map[string]interface{}{"findings_count": 0.0, "latency_ms": 1.0},
					"llm":           map[string]interface{}{"findings_count": 0.0, "latency_ms": 2.0, "model": "gpt-4o-mini"},
				},
			},
		})
	})

	// Gateway provenance/audit service endpoints.
	mux.HandleFunc("/v1/provenance/verify", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]interface{}{"valid": true, "reason": ""})
	})

	mux.HandleFunc("/v1/provenance/attest", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]interface{}{
			"record": map[string]interface{}{
				"scan_id":           "scan_mcp_1",
				"provider":          "vigilagent-mcp",
				"model":             "review-pipeline",
				"decision":          "allow",
				"provenance_status": "verified",
				"response_hash":     "abc123",
			},
			"signature": "signed-hex",
		})
	})

	return httptest.NewServer(mux)
}

// ─── Helpers ──────────────────────────────────────────────────────────────

// extractText pulls the text content from an MCP tool result.
func extractText(t *testing.T, result *mcp.CallToolResult) string {
	t.Helper()
	for _, content := range result.Content {
		if tc, ok := content.(mcp.TextContent); ok {
			return tc.Text
		}
	}
	t.Fatal("result has no text content")
	return ""
}

// newTestRequest creates a CallToolRequest with the given arguments.
// Uses mcp.CallToolParams directly for proper API compatibility.
func newTestRequest(toolName string, args map[string]interface{}) mcp.CallToolRequest {
	return mcp.CallToolRequest{
		Params: mcp.CallToolParams{
			Name:      toolName,
			Arguments: args,
		},
	}
}

// ─── Unit Tests ───────────────────────────────────────────────────────────

// ─── BYOK Provider-Key Rejection Self-Heal ───────────────────────────────

func TestIsProviderKeyRejection(t *testing.T) {
	tests := []struct {
		name string
		body string
		want bool
	}{
		{"nvidia 403 authorization failed", `{"error":{"message":"nvidia nim returned status 403: {\"status\":403,\"title\":\"Forbidden\",\"detail\":\"Authorization failed\"}"}}`, true},
		{"openai incorrect api key", `main LLM failed: openai chat failed: Incorrect API key provided: sk-***`, true},
		{"anthropic invalid x-api-key", `anthropic returned status 401: invalid x-api-key`, true},
		{"gemini api key not valid", `gemini: API key not valid. Please pass a valid API key.`, true},
		{"nvidia model access 403", `nvidia nim returned status 403: {\"status\":403,\"title\":\"Forbidden\",\"detail\":\"The model meta/llama-3.1-8b-instruct does not exist or you do not have access to it\"}`, true},
		{"status 403 bare", `provider returned status 403`, true},
		{"status 401 bare", `provider returned status 401`, true},
		{"backend auth 401 (AUTH_011) NOT key rejection", `{\"code\":\"AUTH_011\",\"message\":\"invalid API key\"}`, false},
		{"authentication failed alone NOT matched", `backend: authentication failed`, false},
		{"unrelated 500", `review pipeline failed: deterministic engine timeout`, false},
		{"empty body", ``, false},
		{"plain 500 no provider", `backend exploded`, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := isProviderKeyRejection(tt.body); got != tt.want {
				t.Errorf("isProviderKeyRejection(%q) = %v, want %v", tt.body, got, tt.want)
			}
		})
	}
}

// TestDoCallSelfHealsProviderKeyRejection verifies the BYOK self-heal: when
// the backend rejects the passed LLM key (provider auth failure), doCall
// retries ONCE without X-LLM-Key and succeeds with the backend's own key.
func TestDoCallSelfHealsProviderKeyRejection(t *testing.T) {
	var (
		calls        atomic.Int32
		keysReceived atomic.Value // []string of X-LLM-Key per call
	)
	keysReceived.Store([]string{})

	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		call := calls.Add(1)
		// Record which key each attempt carried.
		prev := keysReceived.Load().([]string)
		keysReceived.Store(append(prev, r.Header.Get("X-LLM-Key")))

		if call == 1 {
			// First attempt: backend forwards the stale BYOK key to the
			// provider, which rejects it — the exact error shape from NVIDIA.
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusInternalServerError)
			fmt.Fprintf(w, `{"success":false,"error":{"code":"ERROR","message":"review pipeline failed: main LLM failed: all providers failed for task shift-zero-main: nvidia nim returned status 403: {\"status\":403,\"title\":\"Forbidden\",\"detail\":\"Authorization failed\"}"}}`)
			return
		}
		// Second attempt (self-heal): backend uses its own key — success.
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]interface{}{
			"success":    true,
			"confidence": map[string]interface{}{"grade": "A", "confidence": 0.95},
		})
	}))
	defer backend.Close()

	srv := NewServer(backend.URL, "va_test_key", "")
	resp, err := srv.doCall(context.Background(), backend.URL, "/api/v1/review",
		map[string]interface{}{"code": "x"}, "stale-nvapi-key")
	if err != nil {
		t.Fatalf("doCall should self-heal and succeed, got error: %v", err)
	}
	if calls.Load() != 2 {
		t.Errorf("expected exactly 2 backend calls (fail + self-heal retry), got %d", calls.Load())
	}
	result, ok := resp.(map[string]interface{})
	if !ok || result["success"] != true {
		t.Errorf("expected success result from self-healed call, got %v", resp)
	}

	keys := keysReceived.Load().([]string)
	if len(keys) != 2 || keys[0] != "stale-nvapi-key" || keys[1] != "" {
		t.Errorf("expected first call with stale key then retry WITHOUT key, got %v", keys)
	}
}

// TestDoCallNoSelfHealWithoutKey verifies a provider rejection does NOT retry
// when no BYOK key was sent (the error surfaces as-is).
func TestDoCallNoSelfHealWithoutKey(t *testing.T) {
	var calls atomic.Int32
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		http.Error(w, `{"error":"Authorization failed"}`, http.StatusInternalServerError)
	}))
	defer backend.Close()

	srv := NewServer(backend.URL, "va_test_key", "")
	_, err := srv.doCall(context.Background(), backend.URL, "/api/v1/review",
		map[string]interface{}{"code": "x"}, "")
	if err == nil {
		t.Fatal("expected error when no key was sent")
	}
	if calls.Load() != 1 {
		t.Errorf("expected exactly 1 backend call (no retry without key), got %d", calls.Load())
	}
}

func TestResolveLLMKey(t *testing.T) {
	tests := []struct {
		name     string
		server   *Server
		toolKey  string
		expected string
	}{
		{"tool key takes priority", &Server{llmKey: "env-key"}, "tool-key", "tool-key"},
		{"falls back to env key", &Server{llmKey: "env-key"}, "", "env-key"},
		{"both empty", &Server{llmKey: ""}, "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.server.resolveLLMKey(tt.toolKey); got != tt.expected {
				t.Errorf("resolveLLMKey(%q) = %q, want %q", tt.toolKey, got, tt.expected)
			}
		})
	}
}

// ─── Handler Tests: Happy Path ────────────────────────────────────────────

func TestHandleVerify(t *testing.T) {
	backend := mockBackend(t)
	defer backend.Close()
	srv := NewServer(backend.URL, "va_test_key", "")

	result, err := srv.handleVerify(context.Background(), newTestRequest("vigil_verify", map[string]interface{}{
		"code":     "func main() {}",
		"language": "go",
	}))
	if err != nil {
		t.Fatalf("handleVerify error: %v", err)
	}

	text := extractText(t, result)
	var parsed map[string]interface{}
	if err := json.Unmarshal([]byte(text), &parsed); err != nil {
		t.Fatalf("parse response: %v", err)
	}
	confidence, _ := parsed["confidence"].(map[string]interface{})
	if confidence["grade"] != "A" {
		t.Errorf("expected grade A, got %v", confidence["grade"])
	}
}

func TestHandleVerifyWithLLMKey(t *testing.T) {
	backend := mockBackend(t)
	defer backend.Close()
	capturedLLMKey.Store("")

	srv := NewServer(backend.URL, "va_test_key", "")
	_, err := srv.handleVerify(context.Background(), newTestRequest("vigil_verify", map[string]interface{}{
		"code":    "func main() {}",
		"api_key": "sk-user-llm-key",
	}))
	if err != nil {
		t.Fatalf("handleVerify error: %v", err)
	}

	// Verify the X-LLM-Key header was forwarded to the backend
	if got := capturedLLMKey.Load().(string); got != "sk-user-llm-key" {
		t.Errorf("expected X-LLM-Key 'sk-user-llm-key', got %q", got)
	}
}

func TestHandleScan(t *testing.T) {
	backend := mockBackend(t)
	defer backend.Close()
	srv := NewServer(backend.URL, "va_test_key", "")

	result, err := srv.handleScan(context.Background(), newTestRequest("vigil_scan", map[string]interface{}{
		"code":     "func main() {}",
		"language": "go",
		"filename": "main.go",
	}))
	if err != nil {
		t.Fatalf("handleScan error: %v", err)
	}

	text := extractText(t, result)
	var parsed map[string]interface{}
	json.Unmarshal([]byte(text), &parsed)
	if parsed["description"] != "test" {
		t.Errorf("expected description 'test', got %v", parsed["description"])
	}
}

func TestHandleReview(t *testing.T) {
	backend := mockBackend(t)
	defer backend.Close()
	srv := NewServer(backend.URL, "va_test_key", "")

	result, err := srv.handleReview(context.Background(), newTestRequest("vigil_review", map[string]interface{}{
		"code":     "func main() {}",
		"language": "go",
	}))
	if err != nil {
		t.Fatalf("handleReview error: %v", err)
	}

	text := extractText(t, result)
	if !strings.Contains(text, "Confidence") {
		t.Errorf("expected 'Confidence' in review summary, got: %s", text)
	}
}

func TestHandleConfidence(t *testing.T) {
	backend := mockBackend(t)
	defer backend.Close()
	srv := NewServer(backend.URL, "va_test_key", "")

	result, err := srv.handleConfidence(context.Background(), newTestRequest("vigil_confidence", map[string]interface{}{
		"code":     "func main() {}",
		"language": "go",
	}))
	if err != nil {
		t.Fatalf("handleConfidence error: %v", err)
	}

	text := extractText(t, result)
	if !strings.Contains(text, "Grade") {
		t.Errorf("expected 'Grade' in confidence summary, got: %s", text)
	}
}

func TestHandleSuggest(t *testing.T) {
	backend := mockBackend(t)
	defer backend.Close()
	srv := NewServer(backend.URL, "va_test_key", "")

	result, err := srv.handleSuggest(context.Background(), newTestRequest("vigil_suggest", map[string]interface{}{
		"code":     "func main() {}",
		"language": "go",
	}))
	if err != nil {
		t.Fatalf("handleSuggest error: %v", err)
	}

	text := extractText(t, result)
	if !strings.Contains(text, "Suggestions") {
		t.Errorf("expected 'Suggestions' header, got: %s", text)
	}
	if !strings.Contains(text, "lines 3–3") {
		t.Errorf("expected line range in output, got: %s", text)
	}
	if !strings.Contains(text, "SQL injection") {
		t.Errorf("expected suggestion message in output, got: %s", text)
	}
}

func TestHandleSuggestMissingCode(t *testing.T) {
	srv := NewServer("http://localhost:9999", "va_test_key", "")
	result, err := srv.handleSuggest(context.Background(), newTestRequest("vigil_suggest", map[string]interface{}{
		"language": "go",
	}))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !result.IsError {
		t.Error("expected error result for missing code")
	}
	text := extractText(t, result)
	if !strings.Contains(text, "code is required") {
		t.Errorf("expected 'code is required' error, got: %s", text)
	}
}

func TestFormatSuggestionsSummary(t *testing.T) {
	result := map[string]interface{}{
		"confidence": map[string]interface{}{
			"grade": "C", "confidence": 0.6,
		},
		"suggestions": []interface{}{
			map[string]interface{}{
				"id": "security:3:3", "role": "security", "severity": "critical",
				"line_start": 3, "line_end": 3, "message": "SQL injection",
				"replacement": "db.Query(ctx, sql, id)", "confidence": 0.9, "corroborated": true,
			},
			map[string]interface{}{
				"id": "cost:9:9", "role": "cost", "severity": "low",
				"line_start": 9, "line_end": 9, "message": "Over-provisioned",
				"replacement": "", "confidence": 0.5, "corroborated": false,
			},
		},
		"summary": "Review completed in 1s.",
	}

	summary := formatSuggestionsSummary(result)
	for _, want := range []string{"Suggestions", "🔴", "SQL injection", "corroborated", "db.Query", "Over-provisioned"} {
		if !strings.Contains(summary, want) {
			t.Errorf("summary missing %q", want)
		}
	}
}

func TestFormatSuggestionsSummaryNoSuggestions(t *testing.T) {
	summary := formatSuggestionsSummary(map[string]interface{}{
		"confidence":  map[string]interface{}{"grade": "A", "confidence": 0.98},
		"suggestions": []interface{}{},
	})
	if !strings.Contains(summary, "No suggestions") {
		t.Errorf("expected 'No suggestions' message, got: %s", summary)
	}
}

func TestHandleProcess(t *testing.T) {
	backend := mockBackend(t)
	defer backend.Close()
	srv := NewServer(backend.URL, "va_test_key", "")

	result, err := srv.handleProcess(context.Background(), newTestRequest("vigil_process", map[string]interface{}{
		"description": "test scan",
		"code":        "func main() {}",
		"language":    "go",
	}))
	if err != nil {
		t.Fatalf("handleProcess error: %v", err)
	}

	text := extractText(t, result)
	var parsed map[string]interface{}
	json.Unmarshal([]byte(text), &parsed)
	if parsed["description"] != "test" {
		t.Errorf("expected description 'test', got %v", parsed["description"])
	}
}

// ─── Spec-Named Tools (analyze_code_security, analyze_design_security, …) ──

func TestHandleAnalyzeCodeSecurity(t *testing.T) {
	backend := mockBackend(t)
	defer backend.Close()
	srv := NewServer(backend.URL, "va_test_key", "")

	result, err := srv.handleDualEngine(context.Background(), newTestRequest("analyze_code_security", map[string]interface{}{
		"code":     "func main() {}",
		"language": "go",
	}))
	if err != nil {
		t.Fatalf("analyze_code_security error: %v", err)
	}
	text := extractText(t, result)
	if !strings.Contains(text, "Dual-Engine Analysis") {
		t.Errorf("expected dual-engine header, got: %s", text)
	}
}

func TestHandleAnalyzeDesignSecurity(t *testing.T) {
	backend := mockBackend(t)
	defer backend.Close()
	srv := NewServer(backend.URL, "va_test_key", "")

	result, err := srv.handleAnalyzeDesignSecurity(context.Background(), newTestRequest("analyze_design_security", map[string]interface{}{
		"design": "Design an auth system with password: \"hunter2secret\"",
	}))
	if err != nil {
		t.Fatalf("analyze_design_security error: %v", err)
	}
	text := extractText(t, result)
	if !strings.Contains(text, "Dual-Engine Analysis") {
		t.Errorf("expected dual-engine header, got: %s", text)
	}
}

func TestHandleAnalyzeDesignSecurityMissingDesign(t *testing.T) {
	srv := NewServer("http://localhost:9999", "va_test_key", "")
	result, err := srv.handleAnalyzeDesignSecurity(context.Background(), newTestRequest("analyze_design_security", map[string]interface{}{}))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !result.IsError {
		t.Error("expected error result for missing design")
	}
}

func TestHandleValidateGeneratedDiff(t *testing.T) {
	backend := mockBackend(t)
	defer backend.Close()
	srv := NewServer(backend.URL, "va_test_key", "")

	diff := "--- a/main.go\n+++ b/main.go\n@@ -1,3 +1,4 @@\n func main() {\n+    rows, err := db.Query(ctx, sql)\n+    if err != nil { panic(err) }\n }\n"
	result, err := srv.handleValidateGeneratedDiff(context.Background(), newTestRequest("validate_generated_diff", map[string]interface{}{
		"diff":     diff,
		"language": "go",
	}))
	if err != nil {
		t.Fatalf("validate_generated_diff error: %v", err)
	}
	text := extractText(t, result)
	if !strings.Contains(text, "Dual-Engine Analysis") {
		t.Errorf("expected dual-engine header, got: %s", text)
	}
}

func TestHandleValidateGeneratedDiffNoAdditions(t *testing.T) {
	backend := mockBackend(t)
	defer backend.Close()
	srv := NewServer(backend.URL, "va_test_key", "")

	result, err := srv.handleValidateGeneratedDiff(context.Background(), newTestRequest("validate_generated_diff", map[string]interface{}{
		"diff": "--- a/x.go\n+++ b/x.go\n@@ -1 +1 @@\n-func main() {}\n",
	}))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	text := extractText(t, result)
	if !strings.Contains(text, "No added lines") {
		t.Errorf("expected 'No added lines' message, got: %s", text)
	}
}

func TestExtractAddedLinesFromDiff(t *testing.T) {
	diff := "+++ b/main.go\n+good line\n-removed\n+another\n context\n"
	added := extractAddedLinesFromDiff(diff)
	if strings.Contains(added, "removed") {
		t.Error("removed lines must not be included")
	}
	if !strings.Contains(added, "good line") || !strings.Contains(added, "another") {
		t.Errorf("expected added lines, got: %q", added)
	}
}

func TestHandleVerifyProvenance(t *testing.T) {
	backend := mockBackend(t)
	defer backend.Close()
	srv := NewServer(backend.URL, "va_test_key", "")

	result, err := srv.handleVerifyProvenance(context.Background(), newTestRequest("verify_provenance", map[string]interface{}{
		"scan_id":   "scan_1",
		"signature": "hexsig",
	}))
	if err != nil {
		t.Fatalf("verify_provenance error: %v", err)
	}
	text := extractText(t, result)
	if !strings.Contains(text, "verified") {
		t.Errorf("expected verification success, got: %s", text)
	}
}

func TestCallGatewayPrefersGatewayURL(t *testing.T) {
	var gatewayHit atomic.Bool
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gatewayHit.Store(true)
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]interface{}{"valid": true, "reason": ""})
	}))
	defer gateway.Close()

	backend := mockBackend(t)
	defer backend.Close()

	srv := NewServer(backend.URL, "va_test_key", "")
	srv.SetGatewayURL(gateway.URL)
	_, err := srv.handleVerifyProvenance(context.Background(), newTestRequest("verify_provenance", map[string]interface{}{
		"scan_id":   "scan_1",
		"signature": "sig",
	}))
	if err != nil {
		t.Fatalf("verify_provenance error: %v", err)
	}
	if !gatewayHit.Load() {
		t.Error("expected the gateway URL to receive the provenance call")
	}
}

func TestHandleVerifyProvenanceMissingArgs(t *testing.T) {
	srv := NewServer("http://localhost:9999", "va_test_key", "")
	result, err := srv.handleVerifyProvenance(context.Background(), newTestRequest("verify_provenance", map[string]interface{}{
		"scan_id": "scan_1",
	}))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !result.IsError {
		t.Error("expected error result for missing signature")
	}
}

func TestHandleCreateScanAttestation(t *testing.T) {
	backend := mockBackend(t)
	defer backend.Close()
	srv := NewServer(backend.URL, "va_test_key", "")

	result, err := srv.handleCreateScanAttestation(context.Background(), newTestRequest("create_scan_attestation", map[string]interface{}{
		"code":     "func main() {}",
		"language": "go",
	}))
	if err != nil {
		t.Fatalf("create_scan_attestation error: %v", err)
	}
	text := extractText(t, result)
	if !strings.Contains(text, "scan_id") || !strings.Contains(text, "signature") {
		t.Errorf("expected signed record in output, got: %s", text)
	}
}

func TestHandleCreateScanAttestationMissingCode(t *testing.T) {
	srv := NewServer("http://localhost:9999", "va_test_key", "")
	result, err := srv.handleCreateScanAttestation(context.Background(), newTestRequest("create_scan_attestation", map[string]interface{}{
		"language": "go",
	}))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !result.IsError {
		t.Error("expected error result for missing code")
	}
}

func TestDeriveAttestationDecision(t *testing.T) {
	grade := func(g string) map[string]interface{} {
		return map[string]interface{}{"confidence": map[string]interface{}{"grade": g}}
	}
	if got := deriveAttestationDecision(grade("A")); got != "allow" {
		t.Errorf("A → allow, got %s", got)
	}
	if got := deriveAttestationDecision(grade("C")); got != "allow_with_notice" {
		t.Errorf("C → allow_with_notice, got %s", got)
	}
	if got := deriveAttestationDecision(grade("F")); got != "hold_for_review" {
		t.Errorf("F → hold_for_review, got %s", got)
	}
	if got := deriveAttestationDecision(map[string]interface{}{}); got != "hold_for_review" {
		t.Errorf("missing grade → hold_for_review, got %s", got)
	}
}

// ─── Handler Tests: Missing Required Args ─────────────────────────────────

func TestHandleVerifyPromptOnly(t *testing.T) {
	backend := mockBackend(t)
	defer backend.Close()
	capturedReviewBody.Store("")
	srv := NewServer(backend.URL, "va_test_key", "")

	// Prompt-only: the backend generates the code from the prompt and the MCP
	// server must forward the prompt (with empty code) untouched.
	result, err := srv.handleVerify(context.Background(), newTestRequest("vigil_verify", map[string]interface{}{
		"prompt":   "generate a function to add two numbers",
		"language": "go",
	}))
	if err != nil {
		t.Fatalf("handleVerify (prompt-only) error: %v", err)
	}
	if result.IsError {
		t.Fatalf("prompt-only verify should succeed, got error: %s", extractText(t, result))
	}

	text := extractText(t, result)
	var parsed map[string]interface{}
	if err := json.Unmarshal([]byte(text), &parsed); err != nil {
		t.Fatalf("parse response: %v", err)
	}
	confidence, _ := parsed["confidence"].(map[string]interface{})
	if confidence["grade"] != "A" {
		t.Errorf("expected grade A, got %v", confidence["grade"])
	}

	// The forwarded payload must carry the prompt and an EMPTY code so the
	// backend knows to generate (code empty ⇒ Main LLM generates from prompt).
	body := capturedReviewBody.Load().(string)
	var payload map[string]interface{}
	if err := json.Unmarshal([]byte(body), &payload); err != nil {
		t.Fatalf("parse forwarded body: %v", err)
	}
	if payload["prompt"] != "generate a function to add two numbers" {
		t.Errorf("expected prompt forwarded to backend, got %v", payload["prompt"])
	}
	if code, _ := payload["code"].(string); code != "" {
		t.Errorf("expected empty code forwarded (backend generates), got %q", code)
	}
}

func TestHandleVerifyMissingCode(t *testing.T) {
	srv := NewServer("http://localhost:9999", "va_test_key", "")
	result, err := srv.handleVerify(context.Background(), newTestRequest("vigil_verify", map[string]interface{}{
		"language": "go",
	}))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !result.IsError {
		t.Error("expected error result for missing code and prompt")
	}
	text := extractText(t, result)
	if !strings.Contains(text, "code or prompt is required") {
		t.Errorf("expected 'code or prompt is required' error, got: %s", text)
	}
}

func TestHandleScanMissingCode(t *testing.T) {
	srv := NewServer("http://localhost:9999", "va_test_key", "")
	result, err := srv.handleScan(context.Background(), newTestRequest("vigil_scan", map[string]interface{}{
		"language": "go",
	}))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !result.IsError {
		t.Error("expected error result for missing code")
	}
	text := extractText(t, result)
	if !strings.Contains(text, "code is required") {
		t.Errorf("expected 'code is required' error, got: %s", text)
	}
}

func TestHandleReviewMissingCode(t *testing.T) {
	srv := NewServer("http://localhost:9999", "va_test_key", "")
	result, err := srv.handleReview(context.Background(), newTestRequest("vigil_review", map[string]interface{}{
		"language": "go",
	}))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !result.IsError {
		t.Error("expected error result for missing code")
	}
	text := extractText(t, result)
	if !strings.Contains(text, "code is required") {
		t.Errorf("expected 'code is required' error, got: %s", text)
	}
}

func TestHandleConfidenceMissingCode(t *testing.T) {
	srv := NewServer("http://localhost:9999", "va_test_key", "")
	result, err := srv.handleConfidence(context.Background(), newTestRequest("vigil_confidence", map[string]interface{}{
		"language": "go",
	}))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !result.IsError {
		t.Error("expected error result for missing code")
	}
	text := extractText(t, result)
	if !strings.Contains(text, "code is required") {
		t.Errorf("expected 'code is required' error, got: %s", text)
	}
}

func TestHandleProcessMissingDescription(t *testing.T) {
	srv := NewServer("http://localhost:9999", "va_test_key", "")
	result, err := srv.handleProcess(context.Background(), newTestRequest("vigil_process", map[string]interface{}{
		"code": "func main() {}",
	}))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !result.IsError {
		t.Error("expected error result for missing description")
	}
	text := extractText(t, result)
	if !strings.Contains(text, "description is required") {
		t.Errorf("expected 'description is required' error, got: %s", text)
	}
}

// ─── Handler Tests: Backend Errors ────────────────────────────────────────

func TestHandleVerifyBackendError(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "internal error", http.StatusInternalServerError)
	}))
	defer backend.Close()

	srv := NewServer(backend.URL, "va_test_key", "")
	result, err := srv.handleVerify(context.Background(), newTestRequest("vigil_verify", map[string]interface{}{
		"code": "func main() {}",
	}))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if !result.IsError {
		t.Error("expected error result for backend error")
	}
	text := extractText(t, result)
	if !strings.Contains(text, "VigilAgent review failed") {
		t.Errorf("expected 'VigilAgent review failed' in error, got: %s", text)
	}
	if !strings.Contains(text, "500") {
		t.Errorf("expected status 500 in error message, got: %s", text)
	}
}

func TestHandleScanBackendError(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "service unavailable", http.StatusServiceUnavailable)
	}))
	defer backend.Close()

	srv := NewServer(backend.URL, "va_test_key", "")
	result, err := srv.handleScan(context.Background(), newTestRequest("vigil_scan", map[string]interface{}{
		"code": "func main() {}",
	}))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if !result.IsError {
		t.Error("expected error result for backend error")
	}
	text := extractText(t, result)
	if !strings.Contains(text, "VigilAgent scan failed") {
		t.Errorf("expected 'VigilAgent scan failed' in error, got: %s", text)
	}
	if !strings.Contains(text, "503") {
		t.Errorf("expected status 503 in error message, got: %s", text)
	}
}

// ─── Formatting Tests ─────────────────────────────────────────────────────

func TestFormatReviewSummary(t *testing.T) {
	result := map[string]interface{}{
		"confidence": map[string]interface{}{
			"grade": "B", "confidence": 0.85, "reason": "Good but warnings",
		},
		"reviewers": []interface{}{
			map[string]interface{}{
				"name": "security", "verdict": "pass",
				"findings": []interface{}{}, "suggestions": []interface{}{"Add rate limiting"},
			},
			map[string]interface{}{
				"name": "cost", "verdict": "warn",
				"findings": []interface{}{"Over-provisioned"}, "suggestions": []interface{}{},
			},
		},
		"deterministic_findings": []interface{}{
			map[string]interface{}{"severity": "medium", "message": "Missing validation", "fix": "Add middleware"},
		},
		"final_output": "func main() {}",
	}

	summary := formatReviewSummary(result)
	for _, want := range []string{"Confidence", "Reviewer Verdicts", "✅", "⚠️", "Deterministic Findings", "Final Output"} {
		if !strings.Contains(summary, want) {
			t.Errorf("summary missing %q", want)
		}
	}
}

func TestFormatConfidenceSummary(t *testing.T) {
	result := map[string]interface{}{
		"confidence": map[string]interface{}{
			"grade": "A", "confidence": 0.95, "reason": "All passed",
			"passed": 4.0, "failed": 0.0, "warned": 1.0,
		},
	}
	summary := formatConfidenceSummary(result)
	for _, want := range []string{"Grade", "A", "Passed"} {
		if !strings.Contains(summary, want) {
			t.Errorf("summary missing %q", want)
		}
	}
}

func TestFormatConfidenceSummaryNoData(t *testing.T) {
	summary := formatConfidenceSummary(map[string]interface{}{})
	if !strings.Contains(summary, "No confidence data") {
		t.Error("expected 'No confidence data' message")
	}
}

// ─── Failed Analysis Is Never A Pass ─────────────────────────────────────

// TestBackendErrorBodyNeverReachesToolOutput: a non-200 upstream body can
// carry provider prose and key fragments. Only status + error code may be
// surfaced to the host agent (the body goes to the server-side debug log).
func TestBackendErrorBodyNeverReachesToolOutput(t *testing.T) {
	const leakedBody = "provider sk-live-SECRET-4242: Authorization failed for project acme"
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		json.NewEncoder(w).Encode(map[string]interface{}{
			"error": map[string]interface{}{
				"code":    "AUTH_011",
				"message": leakedBody,
			},
		})
	}))
	defer backend.Close()

	srv := NewServer(backend.URL, "va_test_key", "")
	result, err := srv.handleVerify(context.Background(), newTestRequest("vigil_verify", map[string]interface{}{
		"code": "func main() {}",
	}))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !result.IsError {
		t.Fatal("expected an error result for the failed analysis")
	}

	text := extractText(t, result)
	if !strings.Contains(text, "backend error: 403 (AUTH_011)") {
		t.Errorf("expected 'backend error: 403 (AUTH_011)', got: %s", text)
	}
	for _, leak := range []string{"SECRET-4242", "sk-live", "Authorization failed", "acme", leakedBody} {
		if strings.Contains(text, leak) {
			t.Errorf("upstream body leaked into tool output (%q): %s", leak, text)
		}
	}
}

// TestBackendErrorFallsBackToStatusCode: when the body carries no usable code
// (or only provider prose), the status-derived code is used.
func TestBackendErrorFallsBackToStatus(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "boom: sk-live-SECRET-9999 exploded", http.StatusBadGateway)
	}))
	defer backend.Close()

	srv := NewServer(backend.URL, "va_test_key", "")
	result, err := srv.handleScan(context.Background(), newTestRequest("vigil_scan", map[string]interface{}{
		"code": "func main() {}",
	}))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	text := extractText(t, result)
	if !strings.Contains(text, "backend error: 502 (bad_gateway)") {
		t.Errorf("expected status fallback code, got: %s", text)
	}
	if strings.Contains(text, "SECRET-9999") || strings.Contains(text, "exploded") {
		t.Errorf("upstream body leaked into tool output: %s", text)
	}
}

// degradedReviewJSON is a review response from a run where the deterministic
// scanner did not run and no reviewer produced a verdict.
const degradedReviewJSON = `{
  "scanned": false,
  "verdict": "no_verdict",
  "degraded": ["reviewers: provider unavailable (nvidia_nim timeout)", "scan: engine skipped"],
  "suggestions": [],
  "deterministic_findings": [],
  "reviewers": [{"name": "security", "role": "Principal Security Architect", "verdict": "no_verdict", "findings": [], "suggestions": []}],
  "confidence": {"grade": "A", "confidence": 0.99, "reason": "no evidence"},
  "summary": "Review completed."
}`

func degradedBackend(t *testing.T) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, degradedReviewJSON)
	}))
}

func assertIncomplete(t *testing.T, tool, text string) {
	t.Helper()
	if !strings.Contains(strings.ToLower(text), "analysis incomplete") {
		t.Errorf("%s: expected an 'analysis incomplete' notice, got: %s", tool, text)
	}
	if !strings.Contains(text, "provider unavailable (nvidia_nim timeout)") {
		t.Errorf("%s: expected degraded reason in output, got: %s", tool, text)
	}
	if !strings.Contains(text, "engine skipped") {
		t.Errorf("%s: expected every degraded reason in output, got: %s", tool, text)
	}
	if strings.Contains(text, "✅ No suggestions") || strings.Contains(text, "✅ No issues found") {
		t.Errorf("%s: degraded run reported as a pass: %s", tool, text)
	}
}

// TestDegradedReviewToolsSayIncomplete: vigil_verify, vigil_review,
// vigil_confidence, vigil_improve and vigil_suggest must all flag a degraded
// run instead of rendering it as a pass.
func TestDegradedReviewToolsSayIncomplete(t *testing.T) {
	backend := degradedBackend(t)
	defer backend.Close()
	srv := NewServer(backend.URL, "va_test_key", "")
	ctx := context.Background()

	verifyRes, err := srv.handleVerify(ctx, newTestRequest("vigil_verify", map[string]interface{}{"code": "func main() {}"}))
	if err != nil {
		t.Fatalf("handleVerify: %v", err)
	}
	assertIncomplete(t, "vigil_verify", extractText(t, verifyRes))

	// Structured verify output must also carry the machine-readable signals.
	var parsed map[string]interface{}
	if err := json.Unmarshal([]byte(extractText(t, verifyRes)), &parsed); err != nil {
		t.Fatalf("vigil_verify output is not JSON: %v", err)
	}
	if parsed["incomplete"] != true {
		t.Errorf("expected incomplete=true, got %v", parsed["incomplete"])
	}
	if parsed["status"] != "incomplete" {
		t.Errorf("expected status=incomplete, got %v", parsed["status"])
	}
	if parsed["verdict"] != "no_verdict" {
		t.Errorf("expected verdict=no_verdict, got %v", parsed["verdict"])
	}

	reviewRes, err := srv.handleReview(ctx, newTestRequest("vigil_review", map[string]interface{}{"code": "func main() {}"}))
	if err != nil {
		t.Fatalf("handleReview: %v", err)
	}
	assertIncomplete(t, "vigil_review", extractText(t, reviewRes))

	confRes, err := srv.handleConfidence(ctx, newTestRequest("vigil_confidence", map[string]interface{}{"code": "func main() {}"}))
	if err != nil {
		t.Fatalf("handleConfidence: %v", err)
	}
	assertIncomplete(t, "vigil_confidence", extractText(t, confRes))

	suggestRes, err := srv.handleSuggest(ctx, newTestRequest("vigil_suggest", map[string]interface{}{"code": "func main() {}"}))
	if err != nil {
		t.Fatalf("handleSuggest: %v", err)
	}
	assertIncomplete(t, "vigil_suggest", extractText(t, suggestRes))

	improveRes, err := srv.handleImprove(ctx, newTestRequest("vigil_improve", map[string]interface{}{"code": "func main() {}"}))
	if err != nil {
		t.Fatalf("handleImprove: %v", err)
	}
	assertIncomplete(t, "vigil_improve", extractText(t, improveRes))
}

// TestCompleteReviewStillPasses: the incompleteness guard must not turn a
// clean, fully-executed run into a warning.
func TestCompleteReviewStillPasses(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"scanned": true, "verdict": "pass", "suggestions": [],
			"confidence": {"grade": "A", "confidence": 0.97},
			"reviewers": [{"name": "security", "verdict": "pass", "findings": []}]}`)
	}))
	defer backend.Close()

	srv := NewServer(backend.URL, "va_test_key", "")
	result, err := srv.handleSuggest(context.Background(), newTestRequest("vigil_suggest", map[string]interface{}{"code": "func main() {}"}))
	if err != nil {
		t.Fatalf("handleSuggest: %v", err)
	}
	text := extractText(t, result)
	if strings.Contains(strings.ToLower(text), "incomplete") {
		t.Errorf("clean run wrongly flagged incomplete: %s", text)
	}
	if !strings.Contains(text, "No suggestions") {
		t.Errorf("expected the pass message for a complete clean run, got: %s", text)
	}
}

// TestHandleVerifyStableOutputShape: prompt-only verify returns the documented
// shape — findings, confidence{grade,score,corroborated}, scan_id — not raw
// backend JSON.
func TestHandleVerifyStableOutputShape(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{
			"scan_id": "scan_prompt_123",
			"scanned": true,
			"verdict": "warn",
			"deterministic_findings": [
				{"rule_id": "go_sql_injection", "analyzers": ["builtin", "semgrep"],
				 "severity": "high", "line": 12, "message": "SQL injection", "fix": "use params"}
			],
			"suggestions": [
				{"id": "security:12:12", "role": "security", "severity": "high",
				 "line_start": 12, "line_end": 12, "message": "Use parameters", "corroborated": true}
			],
			"reviewers": [{"name": "security", "role": "Principal Security Architect", "verdict": "warn", "findings": ["sql injection"]}],
			"confidence": {"grade": "B", "confidence": 0.82, "reason": "one high finding"},
			"final_output": "func safe() {}",
			"summary": "Review completed in 120ms."
		}`)
	}))
	defer backend.Close()

	srv := NewServer(backend.URL, "va_test_key", "")
	result, err := srv.handleVerify(context.Background(), newTestRequest("vigil_verify", map[string]interface{}{
		"prompt":   "generate a query helper",
		"language": "go",
	}))
	if err != nil {
		t.Fatalf("handleVerify: %v", err)
	}
	if result.IsError {
		t.Fatalf("prompt-only verify should succeed, got: %s", extractText(t, result))
	}

	var parsed map[string]interface{}
	if err := json.Unmarshal([]byte(extractText(t, result)), &parsed); err != nil {
		t.Fatalf("verify output is not JSON: %v", err)
	}
	if parsed["scan_id"] != "scan_prompt_123" {
		t.Errorf("expected scan_id in output, got %v", parsed["scan_id"])
	}
	for _, key := range []string{"status", "incomplete", "verdict", "degraded", "notice", "findings", "confidence", "reviewers", "code", "summary"} {
		if _, ok := parsed[key]; !ok {
			t.Errorf("stable output missing key %q", key)
		}
	}

	findings, _ := parsed["findings"].([]interface{})
	if len(findings) != 2 {
		t.Fatalf("expected 2 findings (deterministic + llm), got %d: %v", len(findings), findings)
	}
	first, _ := findings[0].(map[string]interface{})
	for _, key := range []string{"rule_id", "engine", "severity", "line", "message"} {
		if _, ok := first[key]; !ok {
			t.Errorf("finding missing %q: %v", key, first)
		}
	}
	if first["rule_id"] != "go_sql_injection" || first["engine"] != "builtin" ||
		first["severity"] != "high" || first["line"] != float64(12) || first["message"] != "SQL injection" {
		t.Errorf("unexpected deterministic finding: %v", first)
	}

	confidence, _ := parsed["confidence"].(map[string]interface{})
	if confidence["grade"] != "B" {
		t.Errorf("expected grade B, got %v", confidence["grade"])
	}
	if confidence["score"] != 0.82 {
		t.Errorf("expected score 0.82, got %v", confidence["score"])
	}
	if confidence["corroborated"] != float64(2) {
		t.Errorf("expected 2 corroborated findings, got %v", confidence["corroborated"])
	}

	// Raw backend fields must not be dumped verbatim.
	if _, ok := parsed["deterministic_findings"]; ok {
		t.Error("raw deterministic_findings dumped in output")
	}
	if _, ok := parsed["final_output"]; ok {
		t.Error("raw final_output dumped in output")
	}
}

// TestDualEngineDoesNotSendLLMKey: /api/v1/deep-analyze ignores X-LLM-Key, so
// the key must never leave this server for that route. The caller instead gets
// a hint on the result.
func TestDualEngineDoesNotSendLLMKey(t *testing.T) {
	var receivedKey atomic.Value
	receivedKey.Store("unset")
	var receivedDesignKey atomic.Value
	receivedDesignKey.Store("unset")

	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		receivedKey.Store(r.Header.Get("X-LLM-Key"))
		receivedDesignKey.Store(r.Header.Get("X-LLM-Key"))
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"result": {"grade": "A", "score": 95, "findings": []}}`)
	}))
	defer backend.Close()

	srv := NewServer(backend.URL, "va_test_key", "")
	ctx := context.Background()

	result, err := srv.handleDualEngine(ctx, newTestRequest("vigil_dual_engine", map[string]interface{}{
		"code": "func main() {}", "api_key": "sk-user-llm-key",
	}))
	if err != nil {
		t.Fatalf("handleDualEngine: %v", err)
	}
	if got := receivedKey.Load().(string); got != "" {
		t.Errorf("X-LLM-Key must not be sent to deep-analyze, got %q", got)
	}
	text := extractText(t, result)
	if !strings.Contains(text, "deterministic-only; provider key is used by vigil_verify") {
		t.Errorf("expected deterministic-only hint, got: %s", text)
	}
	if strings.Contains(text, "sk-user-llm-key") {
		t.Errorf("key material leaked into tool output: %s", text)
	}

	// JSON clients get the hint as a stable "note" field.
	jsonRes, err := srv.handleDualEngine(ctx, newTestRequest("vigil_dual_engine", map[string]interface{}{
		"code": "func main() {}", "api_key": "sk-user-llm-key", "format": "json",
	}))
	if err != nil {
		t.Fatalf("handleDualEngine(json): %v", err)
	}
	var parsed map[string]interface{}
	if err := json.Unmarshal([]byte(extractText(t, jsonRes)), &parsed); err != nil {
		t.Fatalf("json output is not JSON: %v", err)
	}
	if parsed["note"] != "deterministic-only; provider key is used by vigil_verify" {
		t.Errorf("expected note field, got %v", parsed["note"])
	}

	// Alias analyze_design_security shares the deterministic-only route.
	designRes, err := srv.handleAnalyzeDesignSecurity(ctx, newTestRequest("analyze_design_security", map[string]interface{}{
		"design": "public bucket, no auth", "api_key": "sk-user-llm-key",
	}))
	if err != nil {
		t.Fatalf("handleAnalyzeDesignSecurity: %v", err)
	}
	if got := receivedDesignKey.Load().(string); got != "" {
		t.Errorf("X-LLM-Key must not be sent to deep-analyze (alias), got %q", got)
	}
	if !strings.Contains(extractText(t, designRes), "deterministic-only; provider key is used by vigil_verify") {
		t.Errorf("alias missing deterministic-only hint: %s", extractText(t, designRes))
	}

	// No key supplied ⇒ no hint.
	plainRes, err := srv.handleDualEngine(ctx, newTestRequest("vigil_dual_engine", map[string]interface{}{"code": "func main() {}"}))
	if err != nil {
		t.Fatalf("handleDualEngine(no key): %v", err)
	}
	if strings.Contains(extractText(t, plainRes), "deterministic-only") {
		t.Errorf("hint must only appear when a key was supplied: %s", extractText(t, plainRes))
	}
}
