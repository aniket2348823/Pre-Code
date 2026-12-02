package proxy

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// groundingSampleCode is deliberately tab-indented so whitespace normalization
// (not exact byte matching) is what makes the snippet comparisons succeed.
const groundingSampleCode = "package main\n\nfunc handler(id string) {\n\tq := \"SELECT * FROM users WHERE id = \" + id\n\tdb.Query(q)\n}\n"

func TestGroundFindings_KeepsGroundedFinding(t *testing.T) {
	findings := []Finding{{
		RuleID:     "llm-sqli",
		Engine:     "llm",
		Severity:   "high",
		Category:   "injection",
		Message:    "SQL injection",
		Line:       5,
		Snippet:    "db.Query(q)",
		Confidence: 0.8,
	}}

	kept, ungrounded := groundFindings(findings, groundingSampleCode)

	require.Len(t, kept, 1, "a finding whose snippet is on the reported line must survive")
	assert.Equal(t, 0, ungrounded)
	assert.Equal(t, 0.8, kept[0].Confidence, "a grounded finding must keep its confidence")
}

func TestGroundFindings_WhitespaceNormalizedSnippet(t *testing.T) {
	findings := []Finding{{
		RuleID:   "llm-sqli",
		Line:     4,
		Category: "injection",
		Snippet:  "q :=   \"SELECT * FROM users WHERE id = \"   + id",
	}}

	kept, ungrounded := groundFindings(findings, groundingSampleCode)

	require.Len(t, kept, 1, "runs of whitespace must be normalized before comparison")
	assert.Equal(t, 0, ungrounded)
}

func TestGroundFindings_AcceptsSnippetOnAdjacentLine(t *testing.T) {
	// The model reports line 4 but the snippet is on line 5: allowed ±1 line.
	findings := []Finding{{
		RuleID:   "llm-sqli",
		Line:     4,
		Category: "injection",
		Snippet:  "db.Query(q)",
	}}

	kept, ungrounded := groundFindings(findings, groundingSampleCode)

	require.Len(t, kept, 1, "a snippet on the line above must be accepted")
	assert.Equal(t, 0, ungrounded)
}

func TestGroundFindings_DropsLineOutOfRange(t *testing.T) {
	findings := []Finding{
		{RuleID: "llm-a", Line: 99, Category: "logic", Snippet: "db.Query(q)"},
		{RuleID: "llm-b", Line: 0, Category: "logic", Snippet: "db.Query(q)"},
		{RuleID: "llm-c", Line: -3, Category: "logic"},
	}

	kept, ungrounded := groundFindings(findings, groundingSampleCode)

	assert.Empty(t, kept, "a hallucinated line number must never survive")
	assert.Equal(t, 3, ungrounded)
}

func TestGroundFindings_DropsSnippetAbsentFromLine(t *testing.T) {
	findings := []Finding{{
		RuleID:   "llm-cmdi",
		Line:     5,
		Category: "injection",
		Snippet:  "exec.Command(name)",
	}}

	kept, ungrounded := groundFindings(findings, groundingSampleCode)

	assert.Empty(t, kept, "a snippet that is not on the reported line is ungrounded")
	assert.Equal(t, 1, ungrounded)
}

func TestGroundFindings_SnippetComparisonIsCaseSensitive(t *testing.T) {
	findings := []Finding{{
		RuleID:   "llm-sqli",
		Line:     5,
		Category: "injection",
		Snippet:  "DB.QUERY(Q)",
	}}

	kept, ungrounded := groundFindings(findings, groundingSampleCode)

	assert.Empty(t, kept, "grounding is case-sensitive; a case-mismatched snippet is ungrounded")
	assert.Equal(t, 1, ungrounded)
}

func TestGroundFindings_EmptySnippetKeptButPenalized(t *testing.T) {
	findings := []Finding{{
		RuleID:     "llm-logic",
		Line:       3,
		Category:   "logic",
		Message:    "missing nil check",
		Confidence: 0.9,
	}}

	kept, ungrounded := groundFindings(findings, groundingSampleCode)

	require.Len(t, kept, 1, "a valid line with no snippet is line-only evidence and is kept")
	assert.Equal(t, 0, ungrounded)
	assert.Less(t, kept[0].Confidence, 0.9, "line-only evidence must lose confidence")
	assert.Greater(t, kept[0].Confidence, 0.0)
}

func TestGroundFindings_CountsMixedResults(t *testing.T) {
	findings := []Finding{
		{RuleID: "llm-good", Line: 5, Category: "injection", Snippet: "db.Query(q)"},
		{RuleID: "llm-bad-line", Line: 99, Category: "injection", Snippet: "db.Query(q)"},
		{RuleID: "llm-bad-snippet", Line: 5, Category: "injection", Snippet: "rm -rf /"},
	}

	kept, ungrounded := groundFindings(findings, groundingSampleCode)

	require.Len(t, kept, 1)
	assert.Equal(t, "llm-good", kept[0].RuleID)
	assert.Equal(t, 2, ungrounded)
}
