package eval

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/vigilagent/vigilagent/internal/llm"
	"github.com/vigilagent/vigilagent/internal/proxy"
)

// TestLiveLLMAnalysis is the opt-in live evaluation of the dual engine (plan
// task E2). It is skipped unless BOTH of these gates are set:
//
//	VIGILAGENT_EVAL_LIVE=1   explicit opt-in (never runs in CI or -short)
//	FREELLMAPI_KEY=<key>     the LLM credential
//
// Endpoint environment variables it reads:
//
//	VIGILAGENT_LLM_CUSTOM_BASE_URL  OpenAI-compatible base URL for the LLM.
//	                                Default: http://127.0.0.1:31415/v1
//	VIGILAGENT_LLM_CUSTOM_MODEL     model id to request. Required; the test
//	                                skips rather than guessing a model.
//	VIGILAGENT_EVAL_BACKEND_URL     optional base URL of a running VigilAgent
//	                                API for the deterministic half. When unset
//	                                the dual engine records a degraded
//	                                deterministic run and uses its in-process
//	                                scanner fallback; LLM accuracy is still
//	                                measured, and the degradation is logged.
//
// The test does not assert an accuracy threshold: the plan records the live
// number rather than gating on it. It DOES fail if the LLM engine errored on
// every case, because that is a non-measurement, not a pass.
func TestLiveLLMAnalysis(t *testing.T) {
	t.Parallel()

	if os.Getenv("VIGILAGENT_EVAL_LIVE") != "1" {
		t.Skip("live LLM eval disabled: set VIGILAGENT_EVAL_LIVE=1 and FREELLMAPI_KEY to run")
	}
	apiKey := os.Getenv("FREELLMAPI_KEY")
	if apiKey == "" {
		t.Skip("live LLM eval skipped: FREELLMAPI_KEY is not set")
	}
	if testing.Short() {
		t.Skip("live LLM eval skipped in -short mode")
	}

	model := strings.TrimSpace(os.Getenv("VIGILAGENT_LLM_CUSTOM_MODEL"))
	if model == "" {
		t.Skip("live LLM eval skipped: VIGILAGENT_LLM_CUSTOM_MODEL is not set (refusing to guess a model)")
	}
	baseURL := firstNonEmpty(os.Getenv("VIGILAGENT_LLM_CUSTOM_BASE_URL"), "http://127.0.0.1:31415/v1")
	backendURL := strings.TrimSpace(os.Getenv("VIGILAGENT_EVAL_BACKEND_URL"))

	allCases, err := Load()
	if err != nil {
		t.Fatalf("Load() error: %v", err)
	}

	// Select a subset of cases that benefit from LLM analysis (complex logic,
	// business logic flaws). Target: 5 Go, 3 Python, 2 others (no Rust in corpus).
	liveCases := selectLiveSubset(allCases)
	if len(liveCases) == 0 {
		t.Fatal("no live evaluation cases selected")
	}

	// Register the custom model in the price table before building the router;
	// NewModelRouter snapshots the table, and Route() drops models it cannot
	// price.
	llm.RegisterCustomModel(model)
	router := llm.NewModelRouter(&llm.RouterConfig{
		DefaultModel:        model,
		BudgetPerTask:       1.00,
		DefaultOutputTokens: 1024,
	})
	router.RegisterProvider("custom", llm.NewOpenAIWithBaseURL(apiKey, baseURL))

	analyzer := proxy.NewDualEngineAnalyzer(backendURL, "", apiKey)

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()

	observations := make(map[string][]Observation, len(liveCases))
	ungrounded, degraded, llmErrors := 0, 0, 0
	completed := 0

	for _, c := range liveCases {
		if ctx.Err() != nil {
			t.Logf("stopping after %d/%d cases: %v", completed, len(liveCases), ctx.Err())
			break
		}

		result := analyzer.Analyze(ctx, router, c.Code, c.Language, nil)
		completed++
		ungrounded += result.EngineStats.LLM.Ungrounded
		if result.Degraded {
			degraded++
		}
		if result.EngineStats.LLM.Error != "" {
			llmErrors++
			t.Logf("case %q: LLM error: %s", c.Name, result.EngineStats.LLM.Error)
		}

		// Score LLM-only findings against corpus expectations.
		list := make([]Observation, 0, len(result.Findings))
		for _, f := range result.Findings {
			if f.Engine == "llm" {
				list = append(list, Observation{RuleID: f.RuleID, Line: f.Line})
			}
		}
		observations[c.Name] = list
	}

	if llmErrors == completed && completed > 0 {
		t.Fatalf("LLM engine failed on all %d completed cases (model=%q base_url=%q); no accuracy was measured",
			completed, model, baseURL)
	}

	rep := Score(liveCases, observations)
	t.Logf("live LLM-only: cases=%d/%d precision=%.4f recall=%.4f f1=%.4f tp=%d fp=%d fn=%d ungrounded=%d degraded=%d llm_errors=%d",
		completed, len(liveCases), rep.Precision, rep.Recall, rep.F1, rep.TP, rep.FP, rep.FN, ungrounded, degraded, llmErrors)
	for _, cs := range rep.FailedCases() {
		for _, m := range cs.Missing {
			t.Logf("  MISSED     %-34s %s (line %d)", cs.Name, m.RuleID, m.Line)
		}
		for _, u := range cs.Unexpected {
			t.Logf("  UNEXPECTED %-34s %s (line %d)", cs.Name, u.RuleID, u.Line)
		}
	}
}

// selectLiveSubset picks a representative subset of cases for live LLM evaluation:
// 5 Go, 3 Python, 2 other languages (complex logic / business logic flaws).
func selectLiveSubset(cases []Case) []Case {
	targetNames := map[string]bool{
		// Go (5)
		"go_sqli_sprintf":       true,
		"go_sqli_string_concat": true,
		"go_command_injection":  true,
		"go_hardcoded_password": true,
		"go_insecure_tls":       true,
		// Python (3)
		"python_command_injection":  true,
		"python_eval_request_input": true,
		"python_pickle_untrusted":   true,
		// Other languages (2) - Java & JavaScript
		"java_sqli_concat": true,
		"js_xss_innerhtml": true,
	}

	var selected []Case
	for _, c := range cases {
		if targetNames[c.Name] {
			selected = append(selected, c)
		}
	}
	return selected
}

// firstNonEmpty returns the first non-blank string.
func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}
