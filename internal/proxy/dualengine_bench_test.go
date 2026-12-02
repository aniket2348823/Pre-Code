package proxy

import (
	"encoding/json"
	"fmt"
	"testing"
)

// Package-level sinks keep benchmark results observable and stop the compiler
// from eliminating the call under test.
var (
	benchMergedSink   []Finding
	benchParsedSink   []Finding
	benchParsedOKSink bool
)

// BenchmarkMergeFindings measures a 100-vs-100 finding merge, which exercises
// the O(n*m) same-issue scan, corroboration scoring and the final stable sort.
func BenchmarkMergeFindings(b *testing.B) {
	det := make([]Finding, 100)
	llmFindings := make([]Finding, 100)
	for i := range det {
		det[i] = Finding{
			RuleID:     fmt.Sprintf("det-rule-%d", i),
			Engine:     "deterministic",
			Severity:   "medium",
			Category:   "logic",
			Message:    fmt.Sprintf("deterministic finding %d", i),
			Line:       i + 1,
			Confidence: 0.6,
		}
		llmFindings[i] = Finding{
			RuleID:     fmt.Sprintf("llm-rule-%d", i),
			Engine:     "llm",
			Severity:   "low",
			Category:   "xss",
			Message:    fmt.Sprintf("llm finding %d", i),
			Line:       i + 1000,
			Confidence: 0.5,
		}
	}

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		benchMergedSink = MergeFindings(det, llmFindings)
	}
}

// BenchmarkParseLLMFindings measures parsing of a JSON array of 20 findings,
// including severity/category allowlist normalization and rule-id prefixing.
func BenchmarkParseLLMFindings(b *testing.B) {
	type rawFinding struct {
		RuleID     string  `json:"rule_id"`
		Severity   string  `json:"severity"`
		Category   string  `json:"category"`
		Message    string  `json:"message"`
		Fix        string  `json:"fix"`
		Line       int     `json:"line"`
		Confidence float64 `json:"confidence"`
	}
	raw := make([]rawFinding, 20)
	for i := range raw {
		raw[i] = rawFinding{
			RuleID:     fmt.Sprintf("rule-%d", i),
			Severity:   "high",
			Category:   "injection",
			Message:    fmt.Sprintf("parsed finding %d", i),
			Fix:        "use parameterized queries",
			Line:       i + 1,
			Confidence: 0.75,
		}
	}
	encoded, err := json.Marshal(raw)
	if err != nil {
		b.Fatal(err)
	}
	text := string(encoded) // setup outside the timer

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		benchParsedSink, benchParsedOKSink = ParseLLMFindings(text)
	}
}
