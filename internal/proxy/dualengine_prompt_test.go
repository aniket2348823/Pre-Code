package proxy

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The prompt is a versioned contract: these assertions pin every clause the
// accuracy work depends on so a later edit cannot silently drop one.

func TestBuildLLMAnalysisPrompt_ContractV2(t *testing.T) {
	prompt, openTag, closeTag, err := buildLLMAnalysisPrompt("go", "package main\nfunc main() {}")
	require.NoError(t, err)

	required := []string{
		"Severity rubric",
		"Only report issues present in the provided code",
		"1-based line number",
		"copied verbatim",
		"Return ONLY a JSON array",
		`"rule_id"`,
		`"severity"`,
		`"snippet"`,
		"Example with one finding",
		"Example with no findings",
	}
	for _, clause := range required {
		assert.Contains(t, prompt, clause, "prompt contract clause must be present")
	}

	assert.Contains(t, prompt, openTag, "nonce opening delimiter must be in the prompt")
	assert.Contains(t, prompt, closeTag, "nonce closing delimiter must be in the prompt")
	assert.Equal(t, 1, strings.Count(prompt, openTag), "opening delimiter must appear exactly once")
	assert.Equal(t, 1, strings.Count(prompt, closeTag), "closing delimiter must appear exactly once")

	assert.Equal(t, "2", llmPromptVersion)
}

func TestLLMPromptVersionRecordedInStats(t *testing.T) {
	router := newTimingRouter(&timingLLMProvider{response: `[]`})
	analyzer := NewDualEngineAnalyzer("http://127.0.0.1:1", "test-key", "")

	_, stats, err := analyzer.runLLMEngine(context.Background(), router, "package main\n", "go")

	require.NoError(t, err)
	assert.Equal(t, llmPromptVersion, stats.PromptVersion, "the prompt version must be recorded on every LLM run")
}

func TestRunLLMEngine_CleanEmptyArrayIsNotDegraded(t *testing.T) {
	router := newTimingRouter(&timingLLMProvider{response: `[]`})
	analyzer := NewDualEngineAnalyzer("http://127.0.0.1:1", "test-key", "")

	findings, stats, err := analyzer.runLLMEngine(context.Background(), router, "package main\nfunc main() {}", "go")

	require.NoError(t, err)
	assert.Empty(t, findings)
	assert.Empty(t, stats.Error, "a clean [] must not degrade the engine")
	assert.Equal(t, 0, stats.Ungrounded)
}

func TestRunLLMEngine_AllUngroundedFindingsDegrade(t *testing.T) {
	router := newTimingRouter(&timingLLMProvider{response: `[
		{"rule_id":"hallucinated","severity":"high","category":"logic","message":"m","line":99,"snippet":"not in the file","confidence":0.9}
	]`})
	analyzer := NewDualEngineAnalyzer("http://127.0.0.1:1", "test-key", "")

	findings, stats, err := analyzer.runLLMEngine(context.Background(), router, "package main\n", "go")

	require.NoError(t, err)
	assert.Empty(t, findings, "a hallucinated finding must be dropped")
	assert.Equal(t, 1, stats.Ungrounded)
	assert.Equal(t, 0, stats.FindingsCount)
	assert.NotEmpty(t, stats.Error, "all findings dropped as ungrounded must mark the engine degraded")
}

func TestRunLLMEngine_GroundedFindingSurvives(t *testing.T) {
	code := "package main\n\nfunc f() {\n\tdb.Query(q)\n}\n"
	router := newTimingRouter(&timingLLMProvider{response: `[
		{"rule_id":"sqli","severity":"high","category":"injection","message":"m","line":4,"snippet":"db.Query(q)","confidence":0.8}
	]`})
	analyzer := NewDualEngineAnalyzer("http://127.0.0.1:1", "test-key", "")

	findings, stats, err := analyzer.runLLMEngine(context.Background(), router, code, "go")

	require.NoError(t, err)
	require.Len(t, findings, 1, "a grounded finding must survive")
	assert.Equal(t, 0, stats.Ungrounded)
	assert.Empty(t, stats.Error)
	assert.Equal(t, 1, stats.FindingsCount)
}

func TestRunLLMEngine_PartiallyUngroundedDoesNotDegrade(t *testing.T) {
	code := "package main\n\nfunc f() {\n\tdb.Query(q)\n}\n"
	router := newTimingRouter(&timingLLMProvider{response: `[
		{"rule_id":"good","severity":"high","category":"injection","message":"m","line":4,"snippet":"db.Query(q)","confidence":0.8},
		{"rule_id":"bad","severity":"high","category":"injection","message":"m","line":77,"snippet":"nope","confidence":0.8}
	]`})
	analyzer := NewDualEngineAnalyzer("http://127.0.0.1:1", "test-key", "")

	findings, stats, err := analyzer.runLLMEngine(context.Background(), router, code, "go")

	require.NoError(t, err)
	require.Len(t, findings, 1)
	assert.Equal(t, 1, stats.Ungrounded)
	assert.Empty(t, stats.Error, "one surviving grounded finding is not a degraded result")
}
