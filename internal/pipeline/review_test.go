package pipeline

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vigilagent/vigilagent/internal/confidence"
	"github.com/vigilagent/vigilagent/internal/llm"
	"github.com/vigilagent/vigilagent/internal/scanner"
	"github.com/vigilagent/vigilagent/internal/skillengine"
)

func TestInferLanguage(t *testing.T) {
	tests := []struct {
		name   string
		prompt string
		code   string
		want   string
	}{
		{"go from code", "", "package main\nfunc main() {}", "go"},
		{"go from fmt", "", `fmt.Println("hello")`, "go"},
		{"python from code", "", "def foo():\n  pass", "python"},
		{"python from prompt", "build a python app", "", "python"},
		{"javascript from code", "", "const x = 1", "javascript"},
		{"javascript from prompt", "build a node app", "", "javascript"},
		{"typescript from code", "", "const x: string = 'hi'", "typescript"},
		{"typescript from prompt", "build a next app", "", "typescript"},
		{"rust from code", "", "fn main() {}", "rust"},
		{"rust from prompt", "build with cargo", "", "rust"},
		{"java from code", "", "public class Main {}", "java"},
		{"java from prompt", "build a spring app", "", "java"},
		{"unknown default", "build something", "", "unknown"},
		{"go takes priority over prompt", "python app", "package main\nfunc main() {}", "go"},
		{"python from import and colon", "", "import os\nx: int = 1", "python"},
		{"rust from fn main only", "", "fn main() {}", "rust"},
		{"java from public static void", "", "public static void main(String[] args) {}", "java"},
		{"typescript from interface", "", "const x: number = 1\ninterface Foo {}", "typescript"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := inferLanguage(tt.prompt, tt.code)
			if got != tt.want {
				t.Errorf("inferLanguage(%q, %q) = %q, want %q", tt.prompt, tt.code, got, tt.want)
			}
		})
	}
}

func TestLanguageToFileExt(t *testing.T) {
	tests := []struct {
		lang string
		want string
	}{
		{"python", "py"},
		{"javascript", "js"},
		{"typescript", "ts"},
		{"rust", "rs"},
		{"java", "java"},
		{"go", "go"},
		{"unknown", "go"},
		{"", "go"},
	}

	for _, tt := range tests {
		t.Run(tt.lang, func(t *testing.T) {
			got := languageToFileExt(tt.lang)
			if got != tt.want {
				t.Errorf("languageToFileExt(%q) = %q, want %q", tt.lang, got, tt.want)
			}
		})
	}
}

func TestInferEntityFromPrompt(t *testing.T) {
	tests := []struct {
		name   string
		prompt string
		want   string
	}{
		{"payment", "build a payment system", "payment"},
		{"billing", "create billing service", "payment"},
		{"auth", "implement auth flow", "auth"},
		{"login", "build login page", "auth"},
		{"api", "design REST API", "api"},
		{"database", "optimize database queries", "database"},
		{"db", "create db schema", "database"},
		{"default", "build a tool", "service"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := inferEntityFromPrompt(tt.prompt)
			if got != tt.want {
				t.Errorf("inferEntityFromPrompt(%q) = %q, want %q", tt.prompt, got, tt.want)
			}
		})
	}
}

func TestParseReviewerOutput_VerdictPass(t *testing.T) {
	content := "VERDICT: pass\nNo issues found.\n- Add unit tests\n- Implement error handling"
	verdict, findings, suggestions := parseReviewerOutput(content)
	if verdict != "pass" {
		t.Errorf("verdict = %q, want pass", verdict)
	}
	if len(findings) != 0 {
		t.Errorf("findings = %v, want empty", findings)
	}
	if len(suggestions) != 2 {
		t.Errorf("suggestions = %v, want 2", suggestions)
	}
}

func TestParseReviewerOutput_VerdictFail(t *testing.T) {
	content := "verdict: fail\n- Critical SQL injection found\n- Missing auth check"
	verdict, findings, _ := parseReviewerOutput(content)
	if verdict != "fail" {
		t.Errorf("verdict = %q, want fail", verdict)
	}
	if len(findings) != 2 {
		t.Errorf("findings = %v, want 2 findings", findings)
	}
}

func TestParseReviewerOutput_VerdictWarn(t *testing.T) {
	content := "VERDICT: warn\n- Medium severity issue"
	verdict, _, _ := parseReviewerOutput(content)
	if verdict != "warn" {
		t.Errorf("verdict = %q, want warn", verdict)
	}
}

func TestParseReviewerOutput_KeywordFallback_Fail(t *testing.T) {
	content := "Critical vulnerability found in authentication"
	verdict, _, _ := parseReviewerOutput(content)
	if verdict != "fail" {
		t.Errorf("verdict = %q, want fail", verdict)
	}
}

func TestParseReviewerOutput_KeywordFallback_Warn(t *testing.T) {
	content := "Warning: medium severity issue detected"
	verdict, _, _ := parseReviewerOutput(content)
	if verdict != "warn" {
		t.Errorf("verdict = %q, want warn", verdict)
	}
}

func TestParseReviewerOutput_KeywordFallback_Pass(t *testing.T) {
	content := "No critical issues found. Looks good overall."
	verdict, _, _ := parseReviewerOutput(content)
	if verdict != "pass" {
		t.Errorf("verdict = %q, want pass", verdict)
	}
}

func TestParseReviewerOutput_Suggestions(t *testing.T) {
	content := "- Add input validation\n- Implement rate limiting\n- Fix SQL injection"
	_, findings, suggestions := parseReviewerOutput(content)
	if len(suggestions) != 2 {
		t.Errorf("suggestions = %d, want 2 (Add, Implement)", len(suggestions))
	}
	if len(findings) != 1 {
		t.Errorf("findings = %d, want 1 (Fix SQL injection)", len(findings))
	}
}

func TestParseReviewerOutput_EmptyContent(t *testing.T) {
	verdict, findings, suggestions := parseReviewerOutput("")
	if verdict != "pass" {
		t.Errorf("verdict = %q, want pass", verdict)
	}
	if len(findings) != 0 {
		t.Errorf("findings = %v, want empty", findings)
	}
	if len(suggestions) != 0 {
		t.Errorf("suggestions = %v, want empty", suggestions)
	}
}

func TestParseReviewerOutput_BulletPrefixes(t *testing.T) {
	content := "• Issue one\n* Issue two\n- Issue three"
	_, findings, _ := parseReviewerOutput(content)
	if len(findings) != 3 {
		t.Errorf("findings = %d, want 3", len(findings))
	}
}

func TestParseReviewerOutput_VerdictReject(t *testing.T) {
	content := "verdict: reject\nSomething bad"
	verdict, _, _ := parseReviewerOutput(content)
	if verdict != "fail" {
		t.Errorf("verdict = %q, want fail (reject maps to fail)", verdict)
	}
}

func TestParseReviewerOutput_VerdictCaution(t *testing.T) {
	content := "verdict: caution\nSome warning"
	verdict, _, _ := parseReviewerOutput(content)
	if verdict != "warn" {
		t.Errorf("verdict = %q, want warn (caution maps to warn)", verdict)
	}
}

func TestBuildReviewerContext_NoFindings(t *testing.T) {
	szp := &ShiftZeroPipeline{}
	ctx := szp.buildReviewerContext("main output", nil, "")
	if !strings.Contains(ctx, "MAIN LLM OUTPUT") {
		t.Error("missing MAIN LLM OUTPUT section")
	}
	if strings.Contains(ctx, "DETERMINISTIC ENGINE FINDINGS") {
		t.Error("should not contain findings section when empty")
	}
}

func TestBuildReviewerContext_WithFindings(t *testing.T) {
	szp := &ShiftZeroPipeline{}
	findings := []scanner.Finding{
		{Severity: scanner.SeverityCritical, Message: "critical issue", Line: 10, Snippet: "code", Fix: "fix it", Confidence: 0.95},
		{Severity: scanner.SeverityLow, Message: "low issue", Line: 20, Snippet: "other", Fix: "fix low", Confidence: 0.6},
	}
	ctx := szp.buildReviewerContext("main output", findings, "project ctx")
	if !strings.Contains(ctx, "DETERMINISTIC ENGINE FINDINGS") {
		t.Error("missing findings section")
	}
	if !strings.Contains(ctx, "CRITICAL") {
		t.Error("critical should appear in uppercase")
	}
	if !strings.Contains(ctx, "project ctx") {
		t.Error("missing project context")
	}
}

func TestBuildReviewerContext_MaxFindings(t *testing.T) {
	szp := &ShiftZeroPipeline{}
	findings := make([]scanner.Finding, 20)
	for i := range findings {
		findings[i] = scanner.Finding{
			Severity: scanner.SeverityMedium,
			Message:  "issue",
			Line:     i,
			Fix:      "fix",
		}
	}
	ctx := szp.buildReviewerContext("output", findings, "")
	if !strings.Contains(ctx, "truncated") {
		t.Error("expected truncation message for >10 findings")
	}
}

func TestBuildReviewerContext_NoProjectContext(t *testing.T) {
	szp := &ShiftZeroPipeline{}
	ctx := szp.buildReviewerContext("output", nil, "")
	if strings.Contains(ctx, "PROJECT CONTEXT") {
		t.Error("should not contain project context section when empty")
	}
}

func TestAggregateEvidence_NoFindingsNoReviewers(t *testing.T) {
	szp := &ShiftZeroPipeline{}
	evidence := szp.aggregateEvidence(nil, nil)
	if len(evidence) != 0 {
		t.Errorf("expected 0 evidence, got %d", len(evidence))
	}
}

func TestAggregateEvidence_CriticalFinding(t *testing.T) {
	szp := &ShiftZeroPipeline{}
	findings := []scanner.Finding{
		{Severity: scanner.SeverityCritical, Message: "critical"},
	}
	evidence := szp.aggregateEvidence(findings, nil)
	if len(evidence) != 1 {
		t.Fatalf("expected 1 evidence, got %d", len(evidence))
	}
	if evidence[0].Verdict != "fail" {
		t.Errorf("verdict = %q, want fail", evidence[0].Verdict)
	}
}

func TestAggregateEvidence_HighFinding(t *testing.T) {
	szp := &ShiftZeroPipeline{}
	findings := []scanner.Finding{
		{Severity: scanner.SeverityHigh, Message: "high"},
	}
	evidence := szp.aggregateEvidence(findings, nil)
	if evidence[0].Verdict != "fail" {
		t.Errorf("verdict = %q, want fail", evidence[0].Verdict)
	}
}

func TestAggregateEvidence_MediumFinding(t *testing.T) {
	szp := &ShiftZeroPipeline{}
	findings := []scanner.Finding{
		{Severity: scanner.SeverityMedium, Message: "medium"},
	}
	evidence := szp.aggregateEvidence(findings, nil)
	if evidence[0].Verdict != "warn" {
		t.Errorf("verdict = %q, want warn", evidence[0].Verdict)
	}
}

func TestAggregateEvidence_LowFinding(t *testing.T) {
	szp := &ShiftZeroPipeline{}
	findings := []scanner.Finding{
		{Severity: scanner.SeverityLow, Message: "low"},
	}
	evidence := szp.aggregateEvidence(findings, nil)
	if evidence[0].Verdict != "pass" {
		t.Errorf("verdict = %q, want pass", evidence[0].Verdict)
	}
}

func TestAggregateEvidence_InfoFinding(t *testing.T) {
	szp := &ShiftZeroPipeline{}
	findings := []scanner.Finding{
		{Severity: scanner.SeverityInfo, Message: "info"},
	}
	evidence := szp.aggregateEvidence(findings, nil)
	if evidence[0].Verdict != "pass" {
		t.Errorf("verdict = %q, want pass", evidence[0].Verdict)
	}
}

func TestAggregateEvidence_ReviewerWithWeight(t *testing.T) {
	szp := &ShiftZeroPipeline{}
	reviewers := []ReviewerOutput{
		{Name: "security", Role: "Security Architect", Verdict: "fail", Findings: []string{"issue"}},
	}
	evidence := szp.aggregateEvidence(nil, reviewers)
	if len(evidence) != 1 {
		t.Fatalf("expected 1 evidence, got %d", len(evidence))
	}
	if evidence[0].Weight != 0.85 {
		t.Errorf("weight = %f, want 0.85 for security reviewer", evidence[0].Weight)
	}
}

func TestAggregateEvidence_ReviewerUnknownWeight(t *testing.T) {
	szp := &ShiftZeroPipeline{}
	reviewers := []ReviewerOutput{
		{Name: "unknown_reviewer", Role: "Unknown", Verdict: "pass", Findings: []string{}},
	}
	evidence := szp.aggregateEvidence(nil, reviewers)
	if evidence[0].Weight != 0.6 {
		t.Errorf("weight = %f, want 0.6 default", evidence[0].Weight)
	}
}

func TestAggregateEvidence_AllReviewerWeights(t *testing.T) {
	szp := &ShiftZeroPipeline{}
	expectedWeights := map[string]float64{
		"security":     0.85,
		"architecture": 0.70,
		"compliance":   0.75,
		"cost":         0.50,
		"red_team":     0.90,
	}
	for name, expected := range expectedWeights {
		reviewers := []ReviewerOutput{
			{Name: name, Role: name, Verdict: "pass", Findings: []string{}},
		}
		evidence := szp.aggregateEvidence(nil, reviewers)
		if evidence[0].Weight != expected {
			t.Errorf("%s weight = %f, want %f", name, evidence[0].Weight, expected)
		}
	}
}

func TestBuildSummary_EmptyReport(t *testing.T) {
	szp := &ShiftZeroPipeline{}
	report := &ReviewReport{
		Duration: 100 * time.Millisecond,
	}
	summary := szp.buildSummary(report)
	if !strings.Contains(summary, "100ms") {
		t.Errorf("summary missing duration: %s", summary)
	}
	if !strings.Contains(summary, "0 findings") {
		t.Errorf("summary missing findings count: %s", summary)
	}
}

func TestBuildSummary_WithConfidence(t *testing.T) {
	szp := &ShiftZeroPipeline{}
	report := &ReviewReport{
		Duration: 200 * time.Millisecond,
		Confidence: &confidence.Score{
			Grade:      "A+",
			Confidence: 0.98,
			Reason:     "all clear",
		},
	}
	summary := szp.buildSummary(report)
	if !strings.Contains(summary, "A+") {
		t.Errorf("summary missing grade: %s", summary)
	}
	if !strings.Contains(summary, "98%") {
		t.Errorf("summary missing confidence percentage: %s", summary)
	}
}

func TestBuildSummary_WithReviewers(t *testing.T) {
	szp := &ShiftZeroPipeline{}
	report := &ReviewReport{
		Duration: 100 * time.Millisecond,
		// Scanned/Verdict are part of the report contract: a summary only
		// prints pass counts for a review that actually happened.
		Scanned: true,
		Verdict: "fail",
		Reviewers: []ReviewerOutput{
			{Verdict: "pass"},
			{Verdict: "fail"},
			{Verdict: "warn"},
		},
	}
	summary := szp.buildSummary(report)
	if !strings.Contains(summary, "1 passed") {
		t.Errorf("summary missing pass count: %s", summary)
	}
	if !strings.Contains(summary, "1 failed") {
		t.Errorf("summary missing fail count: %s", summary)
	}
	if !strings.Contains(summary, "1 warnings") {
		t.Errorf("summary missing warn count: %s", summary)
	}
}

func TestBuildSummary_WithFindings(t *testing.T) {
	szp := &ShiftZeroPipeline{}
	report := &ReviewReport{
		Duration: 100 * time.Millisecond,
		DeterministicFindings: []scanner.Finding{
			{Severity: scanner.SeverityCritical},
			{Severity: scanner.SeverityHigh},
			{Severity: scanner.SeverityLow},
		},
	}
	summary := szp.buildSummary(report)
	if !strings.Contains(summary, "3 findings") {
		t.Errorf("summary missing total findings: %s", summary)
	}
	if !strings.Contains(summary, "1 critical") {
		t.Errorf("summary missing critical count: %s", summary)
	}
	if !strings.Contains(summary, "1 high") {
		t.Errorf("summary missing high count: %s", summary)
	}
}

func TestBuildSummary_WithRetries(t *testing.T) {
	szp := &ShiftZeroPipeline{}
	report := &ReviewReport{
		Duration: 100 * time.Millisecond,
		Retries:  2,
	}
	summary := szp.buildSummary(report)
	if !strings.Contains(summary, "2") {
		t.Errorf("summary missing retry count: %s", summary)
	}
}

func TestBuildSummary_WithSkills(t *testing.T) {
	szp := &ShiftZeroPipeline{}
	report := &ReviewReport{
		Duration: 100 * time.Millisecond,
		Skills:   make([]*skillengine.Skill, 3),
	}
	summary := szp.buildSummary(report)
	if !strings.Contains(summary, "3") {
		t.Errorf("summary missing skill count: %s", summary)
	}
}

func TestReviewerWeightMap_AllExpectedKeys(t *testing.T) {
	expectedKeys := []string{"security", "architecture", "compliance", "cost", "red_team"}
	for _, key := range expectedKeys {
		if _, ok := reviewerWeightMap[key]; !ok {
			t.Errorf("missing key %q in reviewerWeightMap", key)
		}
	}
}

func TestParseReviewerOutput_VerdictWithContext(t *testing.T) {
	content := "Review Results:\n\nverdict: pass\n\nAll checks passed.\n- Ensure tests are added\n- Use table-driven tests"
	verdict, _, suggestions := parseReviewerOutput(content)
	if verdict != "pass" {
		t.Errorf("verdict = %q, want pass", verdict)
	}
	if len(suggestions) != 2 {
		t.Errorf("suggestions = %d, want 2", len(suggestions))
	}
}

func TestParseReviewerOutput_NoNegativeSignals(t *testing.T) {
	content := "Critical issue: SQL injection vulnerability found in user query handler"
	verdict, _, _ := parseReviewerOutput(content)
	if verdict != "fail" {
		t.Errorf("verdict = %q, want fail", verdict)
	}
}

func TestParseReviewerOutput_NegativeSignals(t *testing.T) {
	content := "No critical issues found. No high severity issues. The code looks good."
	verdict, _, _ := parseReviewerOutput(content)
	if verdict != "pass" {
		t.Errorf("verdict = %q, want pass", verdict)
	}
}

// ─── Single-call 5-role reviewers ─────────────────────────────────────────

// mockReviewProvider returns fixed content and counts how many times Chat was called.
type mockReviewProvider struct {
	content   string
	callCount int32
}

func (m *mockReviewProvider) Chat(_ context.Context, _ *llm.ChatRequest) (*llm.ChatResponse, error) {
	atomic.AddInt32(&m.callCount, 1)
	return &llm.ChatResponse{Content: m.content, Model: "mock-model", Cost: 0.001}, nil
}

func (m *mockReviewProvider) Stream(_ context.Context, _ *llm.ChatRequest) (<-chan *llm.ChatChunk, error) {
	ch := make(chan *llm.ChatChunk, 1)
	ch <- &llm.ChatChunk{Content: m.content, Finish: true}
	close(ch)
	return ch, nil
}

func (m *mockReviewProvider) HealthCheck(_ context.Context) error { return nil }

func (m *mockReviewProvider) Name() string { return "mock" }

func mockCalls(m *mockReviewProvider) int { return int(atomic.LoadInt32(&m.callCount)) }

// newHealthyRouter builds a ModelRouter with the mock provider marked healthy.
func newHealthyRouter(t *testing.T, mock llm.Provider) *llm.ModelRouter {
	t.Helper()
	router := llm.NewModelRouter(&llm.RouterConfig{DefaultModel: "gpt-4o-mini"})
	router.RegisterProvider("openai", mock)
	router.GetHealthMonitor().RecordSuccess("openai", time.Millisecond)
	return router
}

// fiveRoleContract is the strict JSON contract the single-call reviewer must
// return — one entry per role, with line-anchored findings.
const fiveRoleContract = `{"roles": [
  {"role": "security", "verdict": "fail", "findings": [
    {"severity": "critical", "line_start": 3, "line_end": 3, "message": "SQL injection", "replacement": "db.Query(ctx, sql, id)", "confidence": 0.9}
  ]},
  {"role": "architecture", "verdict": "pass", "findings": []},
  {"role": "compliance", "verdict": "warn", "findings": [
    {"severity": "medium", "line_start": 8, "line_end": 8, "message": "Missing audit log", "replacement": "", "confidence": 0.6}
  ]},
  {"role": "cost", "verdict": "pass", "findings": []},
  {"role": "red_team", "verdict": "fail", "findings": [
    {"severity": "high", "line_start": 12, "line_end": 13, "message": "Privilege escalation", "replacement": "if user.Role == admin", "confidence": 0.8}
  ]}
]}`

func TestParseSingleCallReviewContent(t *testing.T) {
	outputs, suggestions, ok := parseSingleCallReviewContent(fiveRoleContract)
	if !ok {
		t.Fatal("expected parse success")
	}
	if len(outputs) != 5 {
		t.Fatalf("expected 5 role outputs, got %d", len(outputs))
	}
	if outputs[0].Name != "security" || outputs[0].Verdict != "fail" {
		t.Errorf("security output mismatch: %+v", outputs[0])
	}
	if outputs[2].Name != "compliance" || outputs[2].Verdict != "warn" {
		t.Errorf("compliance output mismatch: %+v", outputs[2])
	}
	if len(suggestions) != 3 {
		t.Fatalf("expected 3 suggestions, got %d", len(suggestions))
	}
	var rt *Suggestion
	for i := range suggestions {
		if suggestions[i].Role == "red_team" {
			rt = &suggestions[i]
		}
	}
	if rt == nil {
		t.Fatal("missing red_team suggestion")
	}
	if rt.LineStart != 12 || rt.LineEnd != 13 || rt.Replacement != "if user.Role == admin" {
		t.Errorf("red_team suggestion mismatch: %+v", *rt)
	}
}

func TestParseSingleCallReviewContent_Malformed(t *testing.T) {
	for _, content := range []string{"", "garbage", "no json here", `{"roles": []}`, `[1,2,3]`} {
		if _, _, ok := parseSingleCallReviewContent(content); ok {
			t.Errorf("expected parse failure for %q", content)
		}
	}
}

func TestParseSingleCallReviewContent_RoleNormalization(t *testing.T) {
	content := `{"roles": [
	  {"role": "Principal Security Architect", "verdict": "fail", "findings": [{"severity": "high", "line_start": 1, "line_end": 1, "message": "x"}]},
	  {"role": "Red Team", "verdict": "warn", "findings": []},
	  {"role": "hr", "verdict": "fail", "findings": []}
	]}`
	outputs, suggestions, ok := parseSingleCallReviewContent(content)
	if !ok {
		t.Fatal("expected parse success")
	}
	if len(outputs) != 2 {
		t.Fatalf("expected 2 recognized roles (hr dropped), got %d", len(outputs))
	}
	if outputs[0].Name != "security" || outputs[1].Name != "red_team" {
		t.Errorf("role normalization failed: %+v", outputs)
	}
	if len(suggestions) != 1 || suggestions[0].Role != "security" {
		t.Errorf("suggestion role attribution failed: %+v", suggestions)
	}
}

func TestRunSingleCallReviewers_SingleCall(t *testing.T) {
	mock := &mockReviewProvider{content: fiveRoleContract}
	router := newHealthyRouter(t, mock)
	szp := &ShiftZeroPipeline{llmRouter: router}

	outputs, suggestions := szp.runSingleCallReviewers(context.Background(), "reviewer context", "original prompt")

	if mockCalls(mock) != 1 {
		t.Errorf("expected exactly 1 LLM call for all 5 roles, got %d", mockCalls(mock))
	}
	if len(outputs) != 5 {
		t.Fatalf("expected 5 reviewer outputs, got %d", len(outputs))
	}
	if len(suggestions) != 3 {
		t.Errorf("expected 3 suggestions, got %d", len(suggestions))
	}
	// Every suggestion must be attributed to its owning reviewer output.
	total := 0
	for _, o := range outputs {
		total += len(o.LineSuggestions)
	}
	if total != 3 {
		t.Errorf("expected 3 line suggestions attached to reviewer outputs, got %d", total)
	}
}

func TestRunSingleCallReviewers_MalformedReturnsSingleWarn(t *testing.T) {
	// The single-call contract is not retried in parallel: a malformed reply
	// must not multiply into five more billable calls. The raw output is kept
	// on one warn entry so the caller can see what the model actually said.
	mock := &mockReviewProvider{content: "the model ignored the JSON contract"}
	router := newHealthyRouter(t, mock)
	szp := &ShiftZeroPipeline{llmRouter: router}

	outputs, _ := szp.runSingleCallReviewers(context.Background(), "ctx", "prompt")
	if len(outputs) != 1 {
		t.Fatalf("expected single warn reviewer for malformed output, got %d", len(outputs))
	}
	if outputs[0].Verdict != "warn" {
		t.Errorf("expected warn verdict, got %q", outputs[0].Verdict)
	}
	if outputs[0].RawOutput != "the model ignored the JSON contract" {
		t.Errorf("raw output not preserved: %q", outputs[0].RawOutput)
	}
}

func TestRunSingleCallReviewers_NilRouter(t *testing.T) {
	szp := &ShiftZeroPipeline{}
	outputs, _ := szp.runSingleCallReviewers(context.Background(), "ctx", "prompt")
	if len(outputs) != 5 {
		t.Fatalf("expected 5 error-verdict reviewers with nil router, got %d", len(outputs))
	}
	for _, o := range outputs {
		if o.Verdict != "error" {
			t.Errorf("expected error verdict with nil router, got %q", o.Verdict)
		}
	}
}

// ─── Suggestions ──────────────────────────────────────────────────────────

func TestBuildSuggestions_DeterministicOnly(t *testing.T) {
	szp := &ShiftZeroPipeline{}
	findings := []scanner.Finding{
		{RuleID: "secrets-001", Severity: scanner.SeverityCritical, Message: "hardcoded secret", Line: 4, Fix: "use env var", Confidence: 0.95},
		{RuleID: "secrets-002", Severity: scanner.SeverityHigh, Message: "no line number", Line: 0, Fix: "n/a"},
	}
	suggestions := szp.buildSuggestions(findings, nil)
	if len(suggestions) != 1 {
		t.Fatalf("expected 1 suggestion (line-less finding skipped), got %d", len(suggestions))
	}
	s := suggestions[0]
	if s.Role != "deterministic" || s.LineStart != 4 || s.LineEnd != 4 || s.Replacement != "use env var" {
		t.Errorf("deterministic suggestion mismatch: %+v", s)
	}
}

func TestBuildSuggestions_Corroboration(t *testing.T) {
	szp := &ShiftZeroPipeline{}
	findings := []scanner.Finding{
		{RuleID: "sqli-001", Severity: scanner.SeverityCritical, Message: "SQL injection", Line: 5, Confidence: 0.9},
	}
	reviewers := []ReviewerOutput{
		{
			Name: "security",
			LineSuggestions: []Suggestion{
				{ID: "security:5:5", Role: "security", Severity: "critical", LineStart: 5, LineEnd: 5, Message: "SQL injection", Replacement: "param query", Confidence: 0.7},
			},
		},
	}
	suggestions := szp.buildSuggestions(findings, reviewers)
	if len(suggestions) != 2 {
		t.Fatalf("expected 2 suggestions (1 deterministic + 1 LLM), got %d", len(suggestions))
	}
	var llm *Suggestion
	for i := range suggestions {
		if suggestions[i].Role == "security" {
			llm = &suggestions[i]
		}
	}
	if llm == nil {
		t.Fatal("missing LLM suggestion")
	}
	if !llm.Corroborated {
		t.Error("expected corroborated=true when deterministic engine flagged line 5")
	}
	if llm.Confidence != 0.85 {
		t.Errorf("expected corroboration boost to 0.85, got %v", llm.Confidence)
	}
}

func TestBuildSuggestions_Deduplicates(t *testing.T) {
	szp := &ShiftZeroPipeline{}
	reviewers := []ReviewerOutput{
		{Name: "security", LineSuggestions: []Suggestion{
			{ID: "security:3:3", Role: "security", LineStart: 3, LineEnd: 3, Message: "a"},
			{ID: "security:3:3", Role: "security", LineStart: 3, LineEnd: 3, Message: "b"},
		}},
	}
	suggestions := szp.buildSuggestions(nil, reviewers)
	if len(suggestions) != 1 {
		t.Errorf("expected dedup to 1 suggestion, got %d", len(suggestions))
	}
}

// TestRunSuggestionMode_ReturnsSuggestions runs the full pipeline in suggestion
// mode with failing reviewer verdicts and asserts: suggestions are returned and
// the auto-rewrite re-validation loop is skipped (Retries == 0).
func TestRunSuggestionMode_ReturnsSuggestions(t *testing.T) {
	mock := &mockReviewProvider{content: fiveRoleContract}
	router := newHealthyRouter(t, mock)
	szp := NewShiftZeroPipeline(router, nil, nil, nil, nil, nil, nil)
	szp.SuggestionMode = true

	report, err := szp.Run(context.Background(), &ReviewRequest{
		Code:     "package main\n\nfunc main() {}\n",
		Language: "go",
	})
	if err != nil {
		t.Fatalf("Run failed: %v", err)
	}
	if len(report.Suggestions) == 0 {
		t.Error("expected line-anchored suggestions in report")
	}
	if report.Retries != 0 {
		t.Errorf("suggestion mode must skip auto-rewrite loop, got %d retries", report.Retries)
	}
	if report.FinalOutput != report.MainLLMResponse {
		t.Error("suggestion mode must not rewrite the main response")
	}
	// Failing reviewer verdicts must still surface.
	hasFail := false
	for _, r := range report.Reviewers {
		if r.Verdict == "fail" {
			hasFail = true
		}
	}
	if !hasFail {
		t.Error("expected at least one failing reviewer verdict from the contract")
	}
}

func TestNewShiftZeroPipeline_NilComponents(t *testing.T) {
	p := NewShiftZeroPipeline(nil, nil, nil, nil, nil, nil, nil)
	if p == nil {
		t.Fatal("expected non-nil pipeline")
	}
	if p.engine == nil {
		t.Error("engine should be initialized")
	}
	if p.knowledge == nil {
		t.Error("knowledge should be initialized")
	}
	if p.skills == nil {
		t.Error("skills should be initialized")
	}
	if p.attackGraph == nil {
		t.Error("attackGraph should be initialized")
	}
	if p.confidence == nil {
		t.Error("confidence should be initialized")
	}
}

func TestRunMainLLM_NilRouter(t *testing.T) {
	szp := &ShiftZeroPipeline{}
	_, err := szp.runMainLLM(nil, &ReviewRequest{Prompt: "test"})
	if err == nil {
		t.Error("expected error with nil router")
	}
}

func TestRunSingleReviewer_NilRouter(t *testing.T) {
	szp := &ShiftZeroPipeline{}
	def := reviewerDef{name: "security", role: "Security Architect", instruction: "test"}
	output := szp.runSingleReviewer(nil, "code context", "prompt", def)
	if output.Verdict != "error" {
		t.Errorf("verdict = %q, want error", output.Verdict)
	}
	if len(output.Findings) != 1 || output.Findings[0] != "LLM router not configured" {
		t.Errorf("findings = %v, want [LLM router not configured]", output.Findings)
	}
}

func TestRunSecurityFix_NilRouter(t *testing.T) {
	szp := &ShiftZeroPipeline{}
	_, err := szp.runSecurityFix(nil, "original prompt", "code", nil, nil)
	if err == nil {
		t.Error("expected error with nil router")
	}
}

func TestExtractSkills_EmptyFindings(t *testing.T) {
	szp := &ShiftZeroPipeline{}
	skills := szp.extractSkills(nil, nil)
	if len(skills) != 0 {
		t.Errorf("expected 0 skills, got %d", len(skills))
	}
}

func TestValidateKnowledgeGraph_EmptyPrompt(t *testing.T) {
	szp := &ShiftZeroPipeline{}
	result := szp.validateKnowledgeGraph(nil, "", "")
	// Should return empty since "payment"/"auth"/etc not in prompt
	if result != "" {
		t.Errorf("expected empty result for generic prompt, got %q", result)
	}
}

func TestValidateKnowledgeGraph_PaymentRequiresControls(t *testing.T) {
	szp := &ShiftZeroPipeline{}
	result := szp.validateKnowledgeGraph(nil, "build a payment system", "code here")
	if !strings.Contains(result, "audit_log") {
		t.Errorf("expected audit_log warning for payment, got %q", result)
	}
	if !strings.Contains(result, "encryption") {
		t.Errorf("expected encryption warning for payment, got %q", result)
	}
}

func TestValidateKnowledgeGraph_AuthRequiresControls(t *testing.T) {
	szp := &ShiftZeroPipeline{}
	result := szp.validateKnowledgeGraph(nil, "build an auth system", "code here")
	if !strings.Contains(result, "session_management") {
		t.Errorf("expected session_management warning, got %q", result)
	}
}

func TestValidateKnowledgeGraph_AdminsRequiresControls(t *testing.T) {
	szp := &ShiftZeroPipeline{}
	result := szp.validateKnowledgeGraph(nil, "build admin panel", "code here")
	if !strings.Contains(result, "access_control") {
		t.Errorf("expected access_control warning, got %q", result)
	}
}

func TestValidateKnowledgeGraph_DatabaseRequiresControls(t *testing.T) {
	szp := &ShiftZeroPipeline{}
	result := szp.validateKnowledgeGraph(nil, "setup database", "code here")
	if !strings.Contains(result, "encryption_at_rest") {
		t.Errorf("expected encryption_at_rest warning, got %q", result)
	}
}

func TestValidateKnowledgeGraph_ApiRequiresControls(t *testing.T) {
	szp := &ShiftZeroPipeline{}
	result := szp.validateKnowledgeGraph(nil, "build an api", "code here")
	if !strings.Contains(result, "rate_limiting") {
		t.Errorf("expected rate_limiting warning, got %q", result)
	}
}

func TestValidateKnowledgeGraph_AllControlsDeclared(t *testing.T) {
	szp := &ShiftZeroPipeline{}
	result := szp.validateKnowledgeGraph(nil, "build payment system", "audit log, encryption, rate limiting, fraud detection implemented")
	if result != "" {
		t.Errorf("expected empty when all controls declared, got %q", result)
	}
}

func TestValidateKnowledgeGraph_AllControlsDeclaredWithDash(t *testing.T) {
	szp := &ShiftZeroPipeline{}
	result := szp.validateKnowledgeGraph(nil, "build payment system", "audit-log, encryption, rate-limiting, fraud-detection implemented")
	if result != "" {
		t.Errorf("expected empty when all controls declared with dashes, got %q", result)
	}
}

func TestRunReviewersInParallel_NilRouter(t *testing.T) {
	szp := &ShiftZeroPipeline{}
	outputs := szp.runReviewersInParallel(nil, "context", "prompt")
	// Should return 5 reviewer outputs (one per reviewer def), all with error verdict
	if len(outputs) != 5 {
		t.Errorf("expected 5 outputs, got %d", len(outputs))
	}
	for _, o := range outputs {
		if o.Verdict != "error" {
			t.Errorf("reviewer %s verdict = %q, want error", o.Name, o.Verdict)
		}
	}
}

// ─── Degraded / incomplete review reporting ───────────────────────────────

// mockFailProvider always fails, simulating an unavailable reviewer LLM.
type mockFailProvider struct{}

func (m *mockFailProvider) Chat(_ context.Context, _ *llm.ChatRequest) (*llm.ChatResponse, error) {
	return nil, errors.New("provider unavailable")
}

func (m *mockFailProvider) Stream(_ context.Context, _ *llm.ChatRequest) (<-chan *llm.ChatChunk, error) {
	return nil, errors.New("provider unavailable")
}

func (m *mockFailProvider) HealthCheck(_ context.Context) error { return nil }

func (m *mockFailProvider) Name() string { return "mock-fail" }

// stubAnalyzer is a scanner analyzer with controllable availability/failure.
type stubAnalyzer struct {
	name      string
	available bool
	err       error
}

func (a *stubAnalyzer) Name() string    { return a.name }
func (a *stubAnalyzer) Available() bool { return a.available }
func (a *stubAnalyzer) Analyze(_ context.Context, _ scanner.Input) ([]scanner.Finding, error) {
	return nil, a.err
}

func TestReviewerCoverage(t *testing.T) {
	tests := []struct {
		name       string
		reviewers  []ReviewerOutput
		wantVer    string
		wantScan   bool
		wantDegrad []string
	}{
		{
			name: "all five pass",
			reviewers: []ReviewerOutput{
				{Name: "security", Verdict: "pass"},
				{Name: "architecture", Verdict: "pass"},
				{Name: "compliance", Verdict: "pass"},
				{Name: "cost", Verdict: "pass"},
				{Name: "red_team", Verdict: "pass"},
			},
			wantVer:  "pass",
			wantScan: true,
		},
		{
			name: "all five error",
			reviewers: []ReviewerOutput{
				{Name: "security", Verdict: "error"},
				{Name: "architecture", Verdict: "error"},
				{Name: "compliance", Verdict: "error"},
				{Name: "cost", Verdict: "error"},
				{Name: "red_team", Verdict: "error"},
			},
			wantVer:    "no_verdict",
			wantScan:   false,
			wantDegrad: []string{"reviewers_unavailable"},
		},
		{
			name:      "one warn counts as partial",
			reviewers: []ReviewerOutput{{Name: "security", Verdict: "warn"}},
			wantVer:   "warn",
			wantScan:  true,
			// 1 of 5 reviewers returned a usable verdict.
			wantDegrad: []string{"reviewers_partial: 1/5"},
		},
		{
			name: "fail wins over warn",
			reviewers: []ReviewerOutput{
				{Name: "security", Verdict: "fail"},
				{Name: "architecture", Verdict: "warn"},
				{Name: "compliance", Verdict: "pass"},
				{Name: "cost", Verdict: "pass"},
				{Name: "red_team", Verdict: "pass"},
			},
			wantVer:  "fail",
			wantScan: true,
		},
		{
			name:       "no reviewers at all",
			reviewers:  nil,
			wantVer:    "no_verdict",
			wantScan:   false,
			wantDegrad: []string{"reviewers_unavailable"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			verdict, scanned, degraded := reviewerCoverage(tc.reviewers)
			if verdict != tc.wantVer {
				t.Errorf("verdict = %q, want %q", verdict, tc.wantVer)
			}
			if scanned != tc.wantScan {
				t.Errorf("scanned = %v, want %v", scanned, tc.wantScan)
			}
			if len(degraded) != len(tc.wantDegrad) {
				t.Fatalf("degraded = %v, want %v", degraded, tc.wantDegrad)
			}
			for i := range tc.wantDegrad {
				if degraded[i] != tc.wantDegrad[i] {
					t.Errorf("degraded[%d] = %q, want %q", i, degraded[i], tc.wantDegrad[i])
				}
			}
		})
	}
}

// TestRun_ZeroReviewersIsNotAPass covers the failure mode where every reviewer
// LLM call fails: the report must say no_verdict/scanned=false and must not
// read as a pass.
func TestRun_ZeroReviewersIsNotAPass(t *testing.T) {
	router := llm.NewModelRouter(&llm.RouterConfig{DefaultModel: "gpt-4o-mini"})
	router.RegisterProvider("openai", &mockFailProvider{})
	router.GetHealthMonitor().RecordSuccess("openai", time.Millisecond)

	szp := NewShiftZeroPipeline(router, nil, nil, nil, nil, nil, nil)
	report, err := szp.Run(context.Background(), &ReviewRequest{
		Code:     "package main\n\nfunc main() {}\n",
		Language: "go",
	})
	if err != nil {
		t.Fatalf("Run failed: %v", err)
	}
	if report.Scanned {
		t.Error("scanned must be false when no reviewer returned a verdict")
	}
	if report.Verdict != "no_verdict" {
		t.Errorf("verdict = %q, want no_verdict", report.Verdict)
	}
	if len(report.Degraded) == 0 || report.Degraded[0] != "reviewers_unavailable" {
		t.Errorf("degraded = %v, want reviewers_unavailable", report.Degraded)
	}
	if strings.Contains(report.Summary, "Reviewers: 0 passed") && !strings.Contains(report.Summary, "NO VERDICT") {
		t.Errorf("summary reads like a pass: %q", report.Summary)
	}
	if !strings.Contains(report.Summary, "NO VERDICT") {
		t.Errorf("summary must flag the missing verdict: %q", report.Summary)
	}
	if !strings.Contains(report.Summary, "not a clean pass") {
		t.Errorf("summary must flag degraded coverage: %q", report.Summary)
	}
}

// TestRun_UnparseableReviewersIsPartial covers the 1-of-5 case: the surviving
// warn verdict is kept, but the report is marked degraded.
func TestRun_UnparseableReviewersIsPartial(t *testing.T) {
	mock := &mockReviewProvider{content: "the model ignored the JSON contract"}
	router := newHealthyRouter(t, mock)

	szp := NewShiftZeroPipeline(router, nil, nil, nil, nil, nil, nil)
	report, err := szp.Run(context.Background(), &ReviewRequest{
		Code:     "package main\n\nfunc main() {}\n",
		Language: "go",
	})
	if err != nil {
		t.Fatalf("Run failed: %v", err)
	}
	if !report.Scanned {
		t.Error("scanned should be true when one reviewer produced a verdict")
	}
	if report.Verdict != "warn" {
		t.Errorf("verdict = %q, want warn", report.Verdict)
	}
	if len(report.Degraded) != 1 || report.Degraded[0] != "reviewers_partial: 1/5" {
		t.Errorf("degraded = %v, want [reviewers_partial: 1/5]", report.Degraded)
	}
	if !strings.Contains(report.Summary, "reviewers_partial") {
		t.Errorf("summary must surface partial reviewer coverage: %q", report.Summary)
	}
}

// TestRun_AnalyzerCoverageSurfaces covers /review claiming "0 findings" while
// semgrep crashed and bandit never ran.
func TestRun_AnalyzerCoverageSurfaces(t *testing.T) {
	engine := scanner.NewEngine(
		&stubAnalyzer{name: "semgrep", available: true, err: errors.New("crashed")},
		&stubAnalyzer{name: "bandit", available: false},
	)
	mock := &mockReviewProvider{content: fiveRoleContract}
	router := newHealthyRouter(t, mock)

	szp := NewShiftZeroPipeline(router, engine, nil, nil, nil, nil, nil)
	report, err := szp.Run(context.Background(), &ReviewRequest{
		Code:     "package main\n\nfunc main() {}\n",
		Language: "go",
	})
	if err != nil {
		t.Fatalf("Run failed: %v", err)
	}
	if got := report.AnalyzerErrors["semgrep"]; got == "" {
		t.Errorf("analyzer_errors must carry semgrep, got %v", report.AnalyzerErrors)
	}
	if _, ok := report.AnalyzersSkipped["bandit"]; !ok {
		t.Errorf("analyzers_skipped must carry bandit, got %v", report.AnalyzersSkipped)
	}
	foundSkipped, foundErrors := false, false
	for _, d := range report.Degraded {
		if strings.HasPrefix(d, "analyzers_skipped:") {
			foundSkipped = true
		}
		if strings.HasPrefix(d, "analyzer_errors:") {
			foundErrors = true
		}
	}
	if !foundSkipped || !foundErrors {
		t.Errorf("degraded must include analyzer coverage, got %v", report.Degraded)
	}
	if !strings.Contains(report.Summary, "DEGRADED") {
		t.Errorf("summary must surface degraded analyzer coverage: %q", report.Summary)
	}
}

// ─── D1-D2 regression coverage ─────────────────────────────────────────────

// findingAnalyzer returns a fixed set of findings regardless of input, so a
// re-validation loop keeps seeing the same issue.
type findingAnalyzer struct {
	findings []scanner.Finding
}

func (a *findingAnalyzer) Name() string    { return "stub-finding" }
func (a *findingAnalyzer) Available() bool { return true }
func (a *findingAnalyzer) Analyze(_ context.Context, _ scanner.Input) ([]scanner.Finding, error) {
	return a.findings, nil
}

func criticalFinding() []scanner.Finding {
	return []scanner.Finding{{
		RuleID:      "stub-critical",
		Severity:    scanner.SeverityCritical,
		Message:     "stub critical issue",
		Filename:    "input.go",
		Line:        2,
		Snippet:     "func main() {}",
		Fingerprint: "stub-critical-fingerprint",
		Confidence:  0.95,
	}}
}

// roleAwareProvider answers reviewer calls with reviewContent and fix calls
// (recognised by the "code improvement engine" system prompt) with fixContent.
// It also captures the fix request so prompt threading can be asserted.
type roleAwareProvider struct {
	mu            sync.Mutex
	reviewContent string
	fixContent    string
	fixPromptSeen string
	calls         int
}

func (p *roleAwareProvider) Chat(_ context.Context, req *llm.ChatRequest) (*llm.ChatResponse, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.calls++
	isFix := false
	var userContent string
	for _, m := range req.Messages {
		if strings.Contains(m.Content, "code improvement engine") {
			isFix = true
		}
		if m.Role == "user" {
			userContent = m.Content
		}
	}
	if isFix {
		p.fixPromptSeen = userContent
		return &llm.ChatResponse{Content: p.fixContent, Model: "mock"}, nil
	}
	return &llm.ChatResponse{Content: p.reviewContent, Model: "mock"}, nil
}

func (p *roleAwareProvider) Stream(_ context.Context, _ *llm.ChatRequest) (<-chan *llm.ChatChunk, error) {
	ch := make(chan *llm.ChatChunk, 1)
	ch <- &llm.ChatChunk{Content: p.reviewContent, Finish: true}
	close(ch)
	return ch, nil
}
func (p *roleAwareProvider) HealthCheck(_ context.Context) error { return nil }
func (p *roleAwareProvider) Name() string                        { return "role-aware-mock" }

const allPassRoleContract = `{"roles":[
 {"role":"security","verdict":"pass","findings":[]},
 {"role":"architecture","verdict":"pass","findings":[]},
 {"role":"compliance","verdict":"pass","findings":[]},
 {"role":"cost","verdict":"pass","findings":[]},
 {"role":"red_team","verdict":"pass","findings":[]}
]}`

const originalCodeForFixTests = "package main\n\nfunc main() {}\n"

// D1: a failing validation pipeline must not duplicate the scan findings that
// are already in the report.
func TestRun_PipelineFailureDoesNotDuplicateScanFindings(t *testing.T) {
	const scanFP = "stub-critical-fingerprint"
	engine := scanner.NewEngine(&findingAnalyzer{findings: criticalFinding()})
	valPipeline := NewPipeline(nil, nil, nil, nil)
	szp := NewShiftZeroPipeline(nil, engine, nil, nil, nil, nil, valPipeline)

	report, err := szp.Run(context.Background(), &ReviewRequest{
		Prompt:   "Build a payment processing API that stores card data",
		Code:     originalCodeForFixTests,
		Language: "go",
	})
	if err != nil {
		t.Fatalf("Run failed: %v", err)
	}

	scanCount, pipelineReasonCount := 0, 0
	seen := make(map[string]int)
	for _, f := range report.DeterministicFindings {
		seen[f.Fingerprint]++
		if f.Fingerprint == scanFP {
			scanCount++
		}
		if strings.HasPrefix(f.RuleID, "pipeline-reason-") {
			pipelineReasonCount++
		}
	}
	if scanCount != 1 {
		t.Fatalf("scan finding fingerprint appears %d times, want exactly 1; findings: %+v", scanCount, report.DeterministicFindings)
	}
	if pipelineReasonCount == 0 {
		t.Fatal("expected pipeline-derived reason findings to be present")
	}
	for fp, n := range seen {
		if n > 1 && fp == scanFP {
			t.Errorf("duplicate fingerprint %q (%d times)", fp, n)
		}
	}
}

// D2a: the security fix prompt must carry the original developer prompt.
func TestRunSecurityFix_ThreadsOriginalPrompt(t *testing.T) {
	const intent = "UNIQUE_ORIGINAL_INTENT_TOKEN"
	provider := &roleAwareProvider{
		reviewContent: allPassRoleContract,
		fixContent:    "package main\n\nfunc fixed() { /* patched */ }\n",
	}
	router := newHealthyRouter(t, provider)
	engine := scanner.NewEngine(&findingAnalyzer{findings: criticalFinding()})
	szp := NewShiftZeroPipeline(router, engine, nil, nil, nil, nil, nil)

	if _, err := szp.Run(context.Background(), &ReviewRequest{
		Prompt: intent, Code: originalCodeForFixTests, Language: "go",
	}); err != nil {
		t.Fatalf("Run failed: %v", err)
	}

	provider.mu.Lock()
	seen := provider.fixPromptSeen
	provider.mu.Unlock()
	if seen == "" {
		t.Fatal("security fix call never happened")
	}
	if !strings.Contains(seen, intent) {
		t.Errorf("fix prompt missing original prompt %q: %s", intent, seen)
	}
	if !strings.Contains(seen, "PRESERVE THIS INTENT") {
		t.Errorf("fix prompt missing preserve-intent instruction: %s", seen)
	}
}

// D2b: an empty/whitespace fix must not erase the previous answer.
func TestRun_EmptyFixKeepsPreviousOutput(t *testing.T) {
	provider := &roleAwareProvider{
		reviewContent: fiveRoleContract,
		fixContent:    " \n\t  \n",
	}
	router := newHealthyRouter(t, provider)
	engine := scanner.NewEngine(&findingAnalyzer{findings: criticalFinding()})
	szp := NewShiftZeroPipeline(router, engine, nil, nil, nil, nil, nil)

	report, err := szp.Run(context.Background(), &ReviewRequest{
		Prompt: "build a payment api", Code: originalCodeForFixTests, Language: "go",
	})
	if err != nil {
		t.Fatalf("Run failed: %v", err)
	}
	if report.Retries != 0 {
		t.Errorf("retries = %d, want 0 (no fix was accepted)", report.Retries)
	}
	if report.FinalOutput != originalCodeForFixTests {
		t.Errorf("FinalOutput was overwritten: %q", report.FinalOutput)
	}
	if report.MainLLMResponse != originalCodeForFixTests {
		t.Errorf("MainLLMResponse was overwritten: %q", report.MainLLMResponse)
	}

	foundEvidence := false
	for _, e := range report.Evidence {
		if e.Source == "revalidation" && e.Verdict == "fail" && strings.Contains(e.Detail, "empty or unreasonably short") {
			foundEvidence = true
		}
	}
	if !foundEvidence {
		t.Errorf("missing degraded/fail revalidation evidence: %+v", report.Evidence)
	}
	foundDegraded := false
	for _, d := range report.Degraded {
		if strings.HasPrefix(d, "security_fix_empty_or_short:") {
			foundDegraded = true
		}
	}
	if !foundDegraded {
		t.Errorf("missing security_fix degraded entry: %v", report.Degraded)
	}
}

// D2c: a run whose last revalidation still has critical findings must not be
// reported as a pass, even when every initial reviewer said pass.
func TestRun_VerdictNotPassWhenFinalScanStillCritical(t *testing.T) {
	provider := &roleAwareProvider{
		reviewContent: allPassRoleContract,
		fixContent:    "package main\n\nfunc fixed() { /* security patch applied */ }\n",
	}
	router := newHealthyRouter(t, provider)
	engine := scanner.NewEngine(&findingAnalyzer{findings: criticalFinding()})
	szp := NewShiftZeroPipeline(router, engine, nil, nil, nil, nil, nil)

	report, err := szp.Run(context.Background(), &ReviewRequest{
		Prompt: "build a payment api", Code: originalCodeForFixTests, Language: "go",
	})
	if err != nil {
		t.Fatalf("Run failed: %v", err)
	}
	if report.Retries != 2 {
		t.Errorf("retries = %d, want 2", report.Retries)
	}
	if report.Verdict == "pass" {
		t.Error("verdict must not be pass when final revalidation still has critical findings")
	}
	if report.Verdict != "fail" {
		t.Errorf("verdict = %q, want fail", report.Verdict)
	}
	if !report.Scanned {
		t.Error("reviewers did return verdicts; scanned should be true")
	}
}

// The strict-verdict helper must never upgrade an incomplete review.
func TestVerdictWithFindings_NoVerdictStaysIncomplete(t *testing.T) {
	if got := verdictWithFindings("no_verdict", criticalFinding()); got != "no_verdict" {
		t.Errorf("verdict = %q, want no_verdict", got)
	}
	if got := verdictWithFindings("pass", criticalFinding()); got != "fail" {
		t.Errorf("verdict = %q, want fail", got)
	}
	medium := []scanner.Finding{{Severity: scanner.SeverityMedium}}
	if got := verdictWithFindings("pass", medium); got != "warn" {
		t.Errorf("verdict = %q, want warn", got)
	}
	if got := verdictWithFindings("fail", nil); got != "fail" {
		t.Errorf("verdict = %q, want fail", got)
	}
}
