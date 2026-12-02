package proxy

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseMessages_Success(t *testing.T) {
	server := NewServer(Config{BackendURL: "http://localhost:9999"})
	body := []byte(`{"messages":[{"role":"user","content":"hello"},{"role":"assistant","content":"hi"}]}`)

	messages, err := server.parseMessages(body)
	require.NoError(t, err)
	require.Len(t, messages, 2)
	assert.Equal(t, "user", messages[0].Role)
	assert.Equal(t, "hello", messages[0].Content)
	assert.Equal(t, "assistant", messages[1].Role)
	assert.Equal(t, "hi", messages[1].Content)
}

func TestParseMessages_EmptyMessages(t *testing.T) {
	server := NewServer(Config{BackendURL: "http://localhost:9999"})
	body := []byte(`{"messages":[]}`)

	messages, err := server.parseMessages(body)
	require.NoError(t, err)
	assert.Empty(t, messages)
}

func TestParseMessages_NoMessagesKey(t *testing.T) {
	server := NewServer(Config{BackendURL: "http://localhost:9999"})
	body := []byte(`{"model":"gpt-4o"}`)

	messages, err := server.parseMessages(body)
	require.NoError(t, err)
	assert.Empty(t, messages)
}

func TestParseMessages_InvalidJSON(t *testing.T) {
	server := NewServer(Config{BackendURL: "http://localhost:9999"})
	body := []byte(`not json`)

	messages, err := server.parseMessages(body)
	assert.Error(t, err)
	assert.Nil(t, messages)
}

func TestParseMessages_SingleMessage(t *testing.T) {
	server := NewServer(Config{BackendURL: "http://localhost:9999"})
	body := []byte(`{"messages":[{"role":"user","content":"test"}]}`)

	messages, err := server.parseMessages(body)
	require.NoError(t, err)
	require.Len(t, messages, 1)
	assert.Equal(t, "user", messages[0].Role)
	assert.Equal(t, "test", messages[0].Content)
}

func TestParseMessages_MultipleRoles(t *testing.T) {
	server := NewServer(Config{BackendURL: "http://localhost:9999"})
	body := []byte(`{
		"messages":[
			{"role":"system","content":"You are helpful"},
			{"role":"user","content":"hi"},
			{"role":"assistant","content":"hello"},
			{"role":"user","content":"bye"}
		]
	}`)

	messages, err := server.parseMessages(body)
	require.NoError(t, err)
	require.Len(t, messages, 4)
	assert.Equal(t, "system", messages[0].Role)
	assert.Equal(t, "user", messages[1].Role)
	assert.Equal(t, "assistant", messages[2].Role)
	assert.Equal(t, "user", messages[3].Role)
}

func TestParseMessages_EmptyContent(t *testing.T) {
	server := NewServer(Config{BackendURL: "http://localhost:9999"})
	body := []byte(`{"messages":[{"role":"user","content":""}]}`)

	messages, err := server.parseMessages(body)
	require.NoError(t, err)
	require.Len(t, messages, 1)
	assert.Equal(t, "", messages[0].Content)
}

func TestParseMessages_EmptyBody(t *testing.T) {
	server := NewServer(Config{BackendURL: "http://localhost:9999"})
	body := []byte(`{}`)

	messages, err := server.parseMessages(body)
	require.NoError(t, err)
	assert.Empty(t, messages)
}

func TestParseMessages_NilBody(t *testing.T) {
	server := NewServer(Config{BackendURL: "http://localhost:9999"})

	messages, err := server.parseMessages(nil)
	assert.Error(t, err)
	assert.Nil(t, messages)
}

func TestParseMessages_LargeContent(t *testing.T) {
	server := NewServer(Config{BackendURL: "http://localhost:9999"})
	longContent := make([]byte, 10000)
	for i := range longContent {
		longContent[i] = 'a'
	}
	reqBody := map[string]interface{}{
		"messages": []map[string]string{
			{"role": "user", "content": string(longContent)},
		},
	}
	body, _ := json.Marshal(reqBody)

	messages, err := server.parseMessages(body)
	require.NoError(t, err)
	require.Len(t, messages, 1)
	assert.Len(t, messages[0].Content, 10000)
}

func TestServer_NewServer(t *testing.T) {
	cfg := Config{
		Port:       "0",
		BackendURL: "http://localhost:9999",
		APIKey:     "test-key",
	}
	server := NewServer(cfg)
	assert.NotNil(t, server)
	assert.NotNil(t, server.Router())
}

func TestServer_NewServer_WithAuth(t *testing.T) {
	cfg := Config{
		Port:           "0",
		BackendURL:     "http://localhost:9999",
		APIKey:         "test-key",
		AllowedAPIKeys: "key1,key2",
	}
	server := NewServer(cfg)
	assert.NotNil(t, server)
}

func TestServer_HealthEndpoint(t *testing.T) {
	server := NewServer(Config{BackendURL: "http://localhost:9999"})
	req := createTestRequest("GET", "/health", nil)
	w := executeRequest(server, req)
	assert.Equal(t, 200, w.Code)
	assert.Contains(t, w.Body.String(), "healthy")
}

func TestServer_MetricsEndpoint(t *testing.T) {
	server := NewServer(Config{BackendURL: "http://localhost:9999"})
	req := createTestRequest("GET", "/metrics", nil)
	w := executeRequest(server, req)
	assert.Equal(t, 200, w.Code)

	var resp map[string]interface{}
	err := json.NewDecoder(w.Body).Decode(&resp)
	assert.NoError(t, err)
	assert.Contains(t, resp, "requests_total")
	assert.Contains(t, resp, "healthy")
}

func TestServer_UsageEndpoint_Empty(t *testing.T) {
	server := NewServer(Config{BackendURL: "http://localhost:9999", APIKey: "test-backend"})
	req := createTestRequest("GET", "/v1/usage", nil)
	req.Header.Set("X-API-Key", "test-backend")
	w := executeRequest(server, req)
	assert.Equal(t, 200, w.Code)

	var resp map[string]interface{}
	err := json.NewDecoder(w.Body).Decode(&resp)
	assert.NoError(t, err)
	assert.Equal(t, float64(0), resp["count"])
}

func TestServer_ProvidersEndpoint(t *testing.T) {
	server := NewServer(Config{BackendURL: "http://localhost:9999", APIKey: "test-backend"})
	req := createTestRequest("GET", "/v1/providers", nil)
	req.Header.Set("X-API-Key", "test-backend")
	w := executeRequest(server, req)
	assert.Equal(t, 200, w.Code)

	var resp map[string]interface{}
	err := json.NewDecoder(w.Body).Decode(&resp)
	assert.NoError(t, err)
	assert.Contains(t, resp, "providers")
}

func TestServer_ChatCompletions_NoBody(t *testing.T) {
	server := NewServer(Config{
		BackendURL:     "http://localhost:9999",
		AllowedAPIKeys: "",
	})
	req := createTestRequest("POST", "/v1/chat/completions", nil)
	w := executeRequest(server, req)
	// Empty body with no auth: auth is disabled (no keys), so handler runs
	// and rejects empty body with 400
	assert.Contains(t, []int{400, 401}, w.Code)
}

func TestServer_ChatCompletions_InvalidJSON(t *testing.T) {
	server := NewServer(Config{BackendURL: "http://localhost:9999"})
	req := createTestRequest("POST", "/v1/chat/completions", []byte("not json"))
	w := executeRequest(server, req)
	assert.Contains(t, []int{400, 401}, w.Code)
}

func TestServer_AnalyzeEndpoint_NoCode(t *testing.T) {
	server := NewServer(Config{BackendURL: "http://localhost:9999"})
	body := []byte(`{"language":"go"}`)
	req := createTestRequest("POST", "/v1/analyze", body)
	w := executeRequest(server, req)
	// No auth keys configured, so auth is disabled. Handler gets the request
	// but rejects it because "code is required" → 400
	assert.Contains(t, []int{400, 401}, w.Code)
}

func TestServer_RateLimitMiddleware(t *testing.T) {
	server := NewServer(Config{
		BackendURL:     "http://localhost:9999",
		AllowedAPIKeys: "",
	})
	req := createTestRequest("GET", "/health", nil)
	w := executeRequest(server, req)
	assert.Equal(t, 200, w.Code)
}

func TestServer_UsageRecording(t *testing.T) {
	server := NewServer(Config{BackendURL: "http://localhost:9999"})
	server.recordUsage("test-key", 0.10, 100, false)
	server.recordUsage("test-key", 0.05, 50, false)
	server.recordUsage("other-key", 0.20, 200, false)

	server.usageMu.RLock()
	usage := server.usageByKey[usageKeyID("test-key")]
	server.usageMu.RUnlock()

	assert.Equal(t, uint64(2), usage.RequestCount)
	assert.InDelta(t, 0.15, usage.TotalCost, 0.0001)
	assert.Equal(t, 150, usage.TotalTokens)
}

func TestServer_UsageRecording_EmptyKey(t *testing.T) {
	server := NewServer(Config{BackendURL: "http://localhost:9999"})
	server.recordUsage("", 0.10, 100, false)

	server.usageMu.RLock()
	count := len(server.usageByKey)
	server.usageMu.RUnlock()
	assert.Equal(t, 0, count)
}

func TestServer_UsageRecording_Error(t *testing.T) {
	server := NewServer(Config{BackendURL: "http://localhost:9999"})
	server.recordUsage("err-key", 0, 0, true)
	server.recordUsage("err-key", 0, 0, true)

	server.usageMu.RLock()
	usage := server.usageByKey[usageKeyID("err-key")]
	server.usageMu.RUnlock()

	assert.Equal(t, uint64(2), usage.ErrorCount)
	assert.Equal(t, uint64(2), usage.RequestCount)
}

func TestParseAllowedKeys_ComplexCSV(t *testing.T) {
	keys := parseAllowedKeys("key1, key2 , key3")
	assert.Len(t, keys, 3)
	_, ok := keys["key2"]
	assert.True(t, ok)
}

func TestParseAllowedKeys_EmptyString(t *testing.T) {
	keys := parseAllowedKeys("")
	assert.Nil(t, keys)
}

func TestParseAllowedKeys_WhitespaceOnly(t *testing.T) {
	keys := parseAllowedKeys(" , , ")
	assert.Nil(t, keys)
}

func TestParseAllowedKeys_SingleKey(t *testing.T) {
	keys := parseAllowedKeys("only-key")
	assert.Len(t, keys, 1)
	_, ok := keys["only-key"]
	assert.True(t, ok)
}

// Helper functions for testing
func createTestRequest(method, path string, body []byte) *http.Request {
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req := httptest.NewRequest(method, path, reader)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	return req
}

func executeRequest(server *ProxyServer, req *http.Request) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	server.Router().ServeHTTP(w, req)
	return w
}

func TestStreamingIncrementalCodeBlockAnalysis(t *testing.T) {
	// Verify that the incremental analysis goroutine is launched for code blocks
	// during streaming. We can't easily test the goroutine itself, but we can
	// verify that ExtractCodeBlocks works on accumulated content.
	content := "Here is some code:\n\n```go\nfunc main() {\n\tfmt.Println(\"hello\")\n}\n```\n\nAnd more text."
	blocks := ExtractCodeBlocks(content)
	if len(blocks) != 1 {
		t.Fatalf("expected 1 code block, got %d", len(blocks))
	}
	if blocks[0].Language != "go" {
		t.Errorf("expected language 'go', got %q", blocks[0].Language)
	}
	if len(blocks[0].Code) < 10 {
		t.Errorf("expected non-trivial code, got %d bytes", len(blocks[0].Code))
	}
}

func TestStreamingGateIncrementalAnalysis(t *testing.T) {
	// Verify streamingGate properly tracks code block boundaries for
	// incremental analysis decisions.
	gate := newStreamingGate(ModeBalanced)

	// First chunk: prose — should pass through
	out := gate.push("Hello world. ")
	if out != "Hello world. " {
		t.Errorf("expected prose to pass through, got %q", out)
	}

	// Second chunk: opens a code block — should be held
	out = gate.push("```go\n")
	if out != "" {
		t.Errorf("expected code opening to be held, got %q", out)
	}

	// Third chunk: code content — should be held
	out = gate.push("fmt.Println()\n")
	if out != "" {
		t.Errorf("expected code content to be held, got %q", out)
	}

	// Fourth chunk: closes code block — the ``` is held but the trailing \n is prose
	out = gate.push("```\n")
	if out != "\n" {
		t.Errorf("expected trailing newline after closing to pass through, got %q", out)
	}

	// Fifth chunk: prose after code — should pass through
	out = gate.push("Done.")
	if out != "Done." {
		t.Errorf("expected prose after code to pass through, got %q", out)
	}

	// Verify the held code block was captured
	released, redacted := gate.finish(PolicyAllow, ModeBalanced)
	if released == "" {
		t.Error("expected held code to be released on allow policy")
	}
	if redacted {
		t.Error("expected no redaction on allow policy")
	}
}

// ─── Fail-closed streaming ────────────────────────────────────────────────

// (a) strict mode must not fall back to the unscanned direct stream when the
// router cannot stream: it fails closed with 503 instead of emitting SSE.
func TestStreamStrictRouterFailureReturns503NotStream(t *testing.T) {
	server, key := newProvenanceTestServer(t)
	body := `{"model":"gpt-4o-mini","stream":true,"messages":[{"role":"user","content":"write a login handler"}]}`
	req := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(body))
	req.Header.Set("X-API-Key", key)
	req.Header.Set("X-VigilAgent-Mode", "strict")
	w := httptest.NewRecorder()
	server.Router().ServeHTTP(w, req)

	assert.Equal(t, http.StatusServiceUnavailable, w.Code, "strict mode must fail closed, not stream unscanned content")
	assert.NotContains(t, w.Header().Get("Content-Type"), "text/event-stream")
	assert.Equal(t, "true", w.Header().Get("X-VigilAgent-Scanners-Unavailable"))
	assert.Equal(t, "false", w.Header().Get("X-VigilAgent-Scanned"))
	assert.Equal(t, string(PolicyScannerUnavailable), w.Header().Get("X-VigilAgent-Policy"))
	assert.NotContains(t, w.Body.String(), "data: ", "no SSE frames may be emitted")

	var resp map[string]interface{}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Equal(t, string(PolicyScannerUnavailable), resp["decision"])
	assert.Equal(t, false, resp["scanned"])
}

// observe mode may still fall back, but must advertise that nothing was scanned.
func TestStreamObserveRouterFailureMarksUnscanned(t *testing.T) {
	server, key := newProvenanceTestServer(t)
	body := `{"model":"gpt-4o-mini","stream":true,"messages":[{"role":"user","content":"hi"}]}`
	req := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(body))
	req.Header.Set("X-API-Key", key)
	req.Header.Set("X-VigilAgent-Mode", "observe")
	w := httptest.NewRecorder()
	server.Router().ServeHTTP(w, req)

	assert.Equal(t, "unscanned", w.Header().Get("X-VigilAgent-Policy"))
	assert.Equal(t, "false", w.Header().Get("X-VigilAgent-Scanned"))
	assert.Equal(t, "true", w.Header().Get("X-VigilAgent-Scanners-Unavailable"))
}

// (b) a body with no parseable fence is NOT certified clean: the vigilagent
// block reports scan_id "", scanned false, verdict "unscanned".
func TestUnscannedOutcome_NoFenceIsNotClean(t *testing.T) {
	// Non-trivial code without fences — the scanner cannot see a code block.
	content := "Sure, patch the handler like this:\n" +
		"func handler(w http.ResponseWriter) {\n" +
		"\tdb.Exec(\"DELETE FROM users WHERE id=\" + r.URL.Query().Get(\"id\"))\n" +
		"}\n"
	assert.Empty(t, ExtractCodeBlocks(content), "precondition: no fenced block")

	out := unscannedOutcome(content)
	require.NotNil(t, out)
	assert.Equal(t, "unscanned", out.Verdict)
	assert.False(t, out.Scanned)
	assert.Equal(t, "", out.ScanID)
	assert.NotEqual(t, PolicyAllow, ComputePolicy(*out, ModeStrict), "strict must not allow an unanalyzed answer")

	block := vigilagentBlock(out, nil)
	assert.Equal(t, "", block["scan_id"])
	assert.Equal(t, false, block["scanned"])
	assert.Equal(t, "unscanned", block["verdict"])

	b, err := json.Marshal(block)
	require.NoError(t, err)
	assert.Contains(t, string(b), `"scanned":false`)
	assert.Contains(t, string(b), `"scan_id":""`)
}

// A genuinely trivial body keeps the allow decision (nothing to scan).
func TestUnscannedOutcome_TrivialBodyStaysClean(t *testing.T) {
	out := unscannedOutcome("OK")
	require.NotNil(t, out)
	assert.Equal(t, "pass", out.Verdict)
	assert.False(t, out.Scanned)
	assert.Equal(t, PolicyAllow, ComputePolicy(*out, ModeStrict))

	// Long prose without any code-ish content is still trivial.
	prose := strings.Repeat("Thanks for asking about our pricing plans. ", 5)
	assert.True(t, isTrivialContent(prose))
	// Long raw code (>40 chars, no fence) is NOT trivial: it must be reported
	// unscanned rather than certified clean.
	rawCode := "func handler(w http.ResponseWriter) { db.Exec(\"DELETE FROM users\") }"
	assert.False(t, isTrivialContent(rawCode))
}

// (c) a blocked strict stream must carry the merged findings in response.failed.
func TestResponsesFailedCarriesFindings(t *testing.T) {
	findings := MergeFindings(
		[]Finding{{
			RuleID: "det-hardcoded-key", Engine: "deterministic", Severity: "critical",
			Category: "secrets", Line: 12, Confidence: 0.9,
			Message: strings.Repeat("hardcoded private key detected ", 20),
		}},
		nil,
	)
	require.Len(t, findings, 1)

	outcome := ComputeVerdict(findings)
	outcome.Policy = PolicyBlock
	event := responsesFailedEvent("resp_1", 1700000000, "gpt-4o-mini", PolicyBlock, "blocked", &outcome, findings)

	respBody := event["response"].(map[string]interface{})
	errBody := respBody["error"].(map[string]interface{})
	reported := errBody["findings"].([]map[string]interface{})
	require.Len(t, reported, 1)
	assert.Equal(t, "det-hardcoded-key", reported[0]["rule_id"])
	assert.Equal(t, "deterministic", reported[0]["engine"])
	assert.Equal(t, "critical", reported[0]["severity"])
	assert.Equal(t, 12, reported[0]["line"])
	assert.Len(t, []rune(reported[0]["message"].(string)), maxReportedFindingMessage, "message must be truncated to 200 chars")
	assert.Equal(t, "block", errBody["verdict"])

	b, err := json.Marshal(event)
	require.NoError(t, err)
	assert.Contains(t, string(b), `"rule_id":"det-hardcoded-key"`)
	assert.Contains(t, string(b), `"message":"hardcoded private key detected`)
}

// ─── D4: bounded incremental block analysis ────────────────────────────────

// A stream with many code blocks must not spawn one dual-engine goroutine per
// block; the advisory pass is capped.
func TestLimitIncrementalBlocks(t *testing.T) {
	blocks := make([]CodeBlock, 12)
	for i := range blocks {
		blocks[i] = CodeBlock{Language: "go", Code: strings.Repeat("x", 60), StartIndex: i}
	}

	got := limitIncrementalBlocks(blocks, maxIncrementalBlockAnalyses)
	require.Len(t, got, maxIncrementalBlockAnalyses, "block analyses must be capped")
	for i := range got {
		assert.Equal(t, i, got[i].StartIndex, "stream order must be preserved")
	}

	under := limitIncrementalBlocks(blocks[:3], maxIncrementalBlockAnalyses)
	assert.Len(t, under, 3, "smaller streams must be returned unchanged")
	assert.Len(t, limitIncrementalBlocks(blocks, 0), 0, "non-positive cap disables the pass")
}

func TestReuseFinalAnalysis(t *testing.T) {
	tests := []struct {
		name      string
		blocks    int
		hasFinal  bool
		wantReuse bool
	}{
		{"single block, final available", 1, true, true},
		{"single block, no final", 1, false, false},
		{"multiple blocks", 3, true, false},
		{"no blocks", 0, true, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.wantReuse, reuseFinalAnalysis(tt.blocks, tt.hasFinal))
		})
	}
}

// Sanity: the cap is exercised against real extracted blocks too.
func TestIncrementalBlockCap_WithExtractedBlocks(t *testing.T) {
	var sb strings.Builder
	for i := 0; i < 8; i++ {
		sb.WriteString("```go\n")
		sb.WriteString("func handler" + string(rune('a'+i)) + "(w http.ResponseWriter) { fmt.Println(\"block\") }\n")
		sb.WriteString("```\n")
	}
	blocks := ExtractCodeBlocks(sb.String())
	require.Len(t, blocks, 8, "precondition: all blocks extracted")
	assert.Len(t, limitIncrementalBlocks(blocks, maxIncrementalBlockAnalyses), 5)
}
