package router

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/vigilagent/vigilagent/internal/compliance"
	"github.com/vigilagent/vigilagent/internal/extraction"
	mw "github.com/vigilagent/vigilagent/internal/middleware"
	"github.com/vigilagent/vigilagent/internal/pipeline"
	"github.com/vigilagent/vigilagent/internal/requirements"
	"github.com/vigilagent/vigilagent/internal/scanner"
	"github.com/vigilagent/vigilagent/internal/schema"
	"github.com/vigilagent/vigilagent/internal/skillengine"
)

// parityRouter builds a router with deterministic deps wired the way the
// production server wires them. When withPipeline is true the unified
// middleware pipeline is injected (and shares the very same scanner engine),
// otherwise the router-local fallback runs.
func parityRouter(t *testing.T, withPipeline bool) *Router {
	t.Helper()

	engine := scanner.NewEngine(scanner.NewBuiltinAnalyzer())
	r := &Router{
		Mux:               chi.NewMux(),
		engine:            engine,
		requirements:      requirements.NewResolver(),
		complianceChecker: compliance.NewChecker(),
		skillEng:          skillengine.NewEngine(),
	}
	r.pipeline = pipeline.NewPipeline(schema.NewValidator(), r.requirements, r.complianceChecker, engine)
	if withPipeline {
		r.midPipeline = mw.NewPipeline(mw.Deps{
			Scanner:    engine,
			Extraction: extraction.NewEngine(),
		}, nil)
		t.Cleanup(r.midPipeline.Close)
	}
	return r
}

// TestMiddlewarePipelineParity proves the injected unified pipeline and the
// router-local fallback produce the same response for the same input: same
// scan_result, pipeline_result, skills_extracted and metrics.
func TestMiddlewarePipelineParity(t *testing.T) {
	input := middlewareInput{
		TaskType:    "security_review",
		Description: "review this query helper",
		Code: "package main\n\nimport \"database/sql\"\n\n" +
			"func lookup(db *sql.DB, id string) {\n" +
			"\tdb.Query(\"SELECT * FROM users WHERE id = \" + id)\n}\n",
		Language: "go",
		Filename: "main.go",
	}
	req := reqWithClaims("POST", "/api/v1/middleware/process", input, testClaims)

	got := parityRouter(t, true).runMiddlewareRequest(req, input)
	want := parityRouter(t, false).runMiddlewareRequest(req, input)

	if got.ScanResult == nil || len(got.ScanResult.Findings) == 0 {
		t.Fatalf("fixture produced no findings through the pipeline path; parity would be vacuous")
	}

	parityFields := []struct {
		name     string
		pipeline interface{}
		fallback interface{}
	}{
		{"scan_result", got.ScanResult, want.ScanResult},
		{"pipeline_result", got.PipelineResult, want.PipelineResult},
		{"skills_extracted", got.SkillsExtracted, want.SkillsExtracted},
		{"metrics", got.Metrics, want.Metrics},
	}
	for _, f := range parityFields {
		if p, fb := canonicalJSON(t, f.pipeline), canonicalJSON(t, f.fallback); p != fb {
			t.Errorf("%s differs between injected pipeline and fallback:\n pipeline: %s\n fallback: %s",
				f.name, p, fb)
		}
	}

	// Both paths are fully wired and the request carries code, so neither may
	// report a skipped stage.
	if len(got.StagesSkipped) != 0 {
		t.Errorf("injected pipeline reported skipped stages with every dependency wired: %v", got.StagesSkipped)
	}
	if len(want.StagesSkipped) != 0 {
		t.Errorf("fallback reported skipped stages with every dependency wired: %v", want.StagesSkipped)
	}

	// Fail soft: a pipeline without a scanner must not panic, must not invent a
	// scan result, and must say which stage it skipped.
	bare := parityRouter(t, false)
	bare.midPipeline = mw.NewPipeline(mw.Deps{Extraction: extraction.NewEngine()}, nil)
	t.Cleanup(bare.midPipeline.Close)

	degraded := bare.runMiddlewareRequest(req, input)
	if degraded.ScanResult != nil {
		t.Errorf("pipeline without a scanner returned a scan result")
	}
	if !containsStage(degraded.StagesSkipped, "scan") {
		t.Errorf("pipeline without a scanner did not report the skipped scan stage: %v", degraded.StagesSkipped)
	}
	if degraded.Metrics["findings_count"] != 0 {
		t.Errorf("pipeline without a scanner reported findings: %v", degraded.Metrics["findings_count"])
	}
}

// canonicalJSON renders v as JSON with the per-call timestamps stripped, so two
// runs of the same input compare equal while everything that describes the
// answer (ids, names, findings, metrics) still has to match exactly.
func canonicalJSON(t *testing.T, v interface{}) string {
	t.Helper()

	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var generic interface{}
	if err := json.Unmarshal(raw, &generic); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	stripVolatile(generic)

	b, err := json.Marshal(generic)
	if err != nil {
		t.Fatalf("re-marshal: %v", err)
	}
	return string(b)
}

func stripVolatile(v interface{}) {
	switch x := v.(type) {
	case map[string]interface{}:
		delete(x, "created_at")
		delete(x, "updated_at")
		for _, inner := range x {
			stripVolatile(inner)
		}
	case []interface{}:
		for _, inner := range x {
			stripVolatile(inner)
		}
	}
}

func containsStage(skipped []string, stage string) bool {
	for _, s := range skipped {
		if strings.HasPrefix(s, stage+":") {
			return true
		}
	}
	return false
}
