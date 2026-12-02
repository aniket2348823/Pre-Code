package proxy

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The parser must survive the shapes real models produce: fenced blocks,
// leading/trailing prose, trailing commas, and a bare object instead of an
// array. Every accepted finding must carry the required schema fields.

func TestParseLLMFindings_FencedJSONBlock(t *testing.T) {
	text := "Analysis complete.\n```json\n[{\"rule_id\":\"sqli\",\"severity\":\"high\",\"category\":\"injection\",\"message\":\"m\",\"line\":3,\"snippet\":\"db.Query(q)\"}]\n```\nEnd of report."

	findings, ok := ParseLLMFindings(text)

	require.True(t, ok, "a fenced ```json block is valid output")
	require.Len(t, findings, 1)
	assert.Equal(t, "llm-sqli", findings[0].RuleID)
	assert.Equal(t, 3, findings[0].Line)
	assert.Equal(t, "db.Query(q)", findings[0].Snippet, "snippet must be preserved for grounding")
}

func TestParseLLMFindings_LeadingProse(t *testing.T) {
	text := `Here are the findings you asked for:
[{"rule_id":"xss","severity":"medium","category":"xss","message":"m","line":7}]
Let me know if you need more detail.`

	findings, ok := ParseLLMFindings(text)

	require.True(t, ok, "prose around the JSON array must be ignored")
	require.Len(t, findings, 1)
	assert.Equal(t, 7, findings[0].Line)
}

func TestParseLLMFindings_TrailingCommas(t *testing.T) {
	text := `[{"rule_id":"a","severity":"high","category":"logic","message":"m","line":2,},]`

	findings, ok := ParseLLMFindings(text)

	require.True(t, ok, "trailing commas must be repaired")
	require.Len(t, findings, 1)
	assert.Equal(t, 2, findings[0].Line)
}

func TestParseLLMFindings_SingleObjectInsteadOfArray(t *testing.T) {
	text := `{"rule_id":"cmdi","severity":"critical","category":"injection","message":"m","line":4}`

	findings, ok := ParseLLMFindings(text)

	require.True(t, ok, "a single JSON object must be treated as a one-element array")
	require.Len(t, findings, 1)
	assert.Equal(t, "llm-cmdi", findings[0].RuleID)
}

func TestParseLLMFindings_EmptyArrayWithProseIsClean(t *testing.T) {
	text := "No issues found in this file.\n[]\n"

	findings, ok := ParseLLMFindings(text)

	assert.True(t, ok, "[] with surrounding prose is a successful clean parse")
	assert.Empty(t, findings)
}

func TestParseLLMFindings_MalformedIsFailure(t *testing.T) {
	cases := map[string]string{
		"not json":            `I refuse to answer`,
		"truncated array":     `[{"rule_id":"a","severity":"high"`,
		"object without data": `{"rule_id": }`,
		"empty input":         ``,
	}

	for name, text := range cases {
		t.Run(name, func(t *testing.T) {
			findings, ok := ParseLLMFindings(text)
			assert.False(t, ok, "malformed output must be a parse failure")
			assert.Empty(t, findings)
		})
	}
}

func TestParseLLMFindings_RejectsMissingRequiredFields(t *testing.T) {
	cases := map[string]string{
		"missing rule_id":  `[{"severity":"high","category":"logic","message":"m","line":1}]`,
		"blank rule_id":    `[{"rule_id":"   ","severity":"high","category":"logic","message":"m","line":1}]`,
		"missing severity": `[{"rule_id":"a","category":"logic","message":"m","line":1}]`,
		"missing line":     `[{"rule_id":"a","severity":"high","category":"logic","message":"m"}]`,
		"zero line":        `[{"rule_id":"a","severity":"high","category":"logic","message":"m","line":0}]`,
		"negative line":    `[{"rule_id":"a","severity":"high","category":"logic","message":"m","line":-2}]`,
	}

	for name, text := range cases {
		t.Run(name, func(t *testing.T) {
			findings, ok := ParseLLMFindings(text)
			assert.False(t, ok, "a response whose only finding is schema-invalid must not read as clean")
			assert.Empty(t, findings)
		})
	}
}

func TestParseLLMFindings_KeepsValidAndDropsInvalidEntries(t *testing.T) {
	text := `[
		{"rule_id":"good","severity":"high","category":"logic","message":"m","line":3},
		{"rule_id":"bad-no-line","severity":"high","category":"logic","message":"m"}
	]`

	findings, ok := ParseLLMFindings(text)

	require.True(t, ok)
	require.Len(t, findings, 1, "only schema-valid entries are accepted")
	assert.Equal(t, "llm-good", findings[0].RuleID)
}

// L4: fuzzy merge matching.

func TestSameIssue_AdjacentLineSameCategoryAndToken(t *testing.T) {
	a := Finding{RuleID: "det-sql", Category: "injection", Line: 10, Message: "SQL injection via string concatenation"}
	b := Finding{RuleID: "llm-sqli", Category: "injection", Line: 11, Message: "SQL injection in user lookup"}

	assert.True(t, sameIssue(a, b), "±2 lines plus a shared significant token is the same issue")
}

func TestSameIssue_RejectsLineDeltaBeyondTwo(t *testing.T) {
	a := Finding{RuleID: "det-sql", Category: "injection", Line: 10, Message: "SQL injection via string concatenation"}
	b := Finding{RuleID: "llm-sqli", Category: "injection", Line: 13, Message: "SQL injection in user lookup"}

	assert.False(t, sameIssue(a, b), "a delta greater than 2 is a different location")
}

func TestSameIssue_RejectsDifferentCategories(t *testing.T) {
	a := Finding{RuleID: "det-sql", Category: "injection", Line: 10, Message: "SQL injection via string concatenation"}
	b := Finding{RuleID: "llm-logic", Category: "logic", Line: 10, Message: "SQL injection via string concatenation"}

	assert.False(t, sameIssue(a, b), "fuzzy matching must never merge across categories")
}

func TestSameIssue_RejectsWhenNoSignificantTokenShared(t *testing.T) {
	a := Finding{RuleID: "det-a", Category: "logic", Line: 10, Message: "missing nil check on response"}
	b := Finding{RuleID: "llm-b", Category: "logic", Line: 11, Message: "unused variable shadows package"}

	assert.False(t, sameIssue(a, b), "same category is not enough without a shared significant token")
}

func TestSameIssue_ExactRuleIDStillFastPath(t *testing.T) {
	a := Finding{RuleID: "hardcoded-aws-key", Category: "secrets", Line: 1, Message: "AWS key committed"}
	b := Finding{RuleID: "hardcoded-aws-key+llm", Category: "secrets", Line: 90, Message: "unrelated wording"}

	assert.True(t, sameIssue(a, b), "an exact rule-id match (ignoring +llm) is still an exact match")
}

func TestMergeFindings_FuzzyLineDeltaCorroborates(t *testing.T) {
	det := []Finding{{
		RuleID: "det-sql-injection", Engine: "deterministic", Severity: "medium",
		Category: "injection", Line: 10, Message: "SQL injection via string concatenation", Confidence: 0.6,
	}}
	llm := []Finding{{
		RuleID: "llm-sqli", Engine: "llm", Severity: "high",
		Category: "injection", Line: 11, Message: "SQL injection in user lookup", Confidence: 0.5,
	}}

	merged := MergeFindings(det, llm)

	require.Len(t, merged, 1, "an adjacent-line same-category finding must corroborate, not duplicate")
	assert.True(t, merged[0].Corroborated)
	assert.Equal(t, ConfidenceHigh, merged[0].ConfidenceLabel)
}

func TestMergeFindings_FuzzyDoesNotCrossCategories(t *testing.T) {
	det := []Finding{{
		RuleID: "det-sql-injection", Engine: "deterministic", Severity: "medium",
		Category: "injection", Line: 10, Message: "SQL injection via string concatenation", Confidence: 0.6,
	}}
	llm := []Finding{{
		RuleID: "llm-perf", Engine: "llm", Severity: "low",
		Category: "performance", Line: 11, Message: "SQL injection query is slow", Confidence: 0.5,
	}}

	merged := MergeFindings(det, llm)

	require.Len(t, merged, 2, "different categories must stay separate even on adjacent lines")
}
