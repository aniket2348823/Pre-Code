package scanner

import (
	"context"
	"math"
	"testing"
)

func almostEqual(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

func TestCalibration_EmptyTableIsIdentity(t *testing.T) {
	SetRulePrecision(nil)
	t.Cleanup(func() { SetRulePrecision(nil) })

	for _, base := range []float64{0.05, 0.30, 0.42, 0.65, 0.99} {
		if got := CalibrateConfidence("any_rule", base); !almostEqual(got, base) {
			t.Errorf("empty table: CalibrateConfidence(%v) = %v; want identity", base, got)
		}
	}
}

func TestCalibration_NoDataEntryIsIdentity(t *testing.T) {
	SetRulePrecision(map[string]Precision{"rule": {TP: 0, FP: 0}})
	t.Cleanup(func() { SetRulePrecision(nil) })

	if got := CalibrateConfidence("rule", 0.5); !almostEqual(got, 0.5) {
		t.Fatalf("zero-observation entry should be identity, got %v", got)
	}
}

func TestCalibration_HighPrecisionShrinksGently(t *testing.T) {
	SetRulePrecision(map[string]Precision{"rule": {TP: 9, FP: 1}})
	t.Cleanup(func() { SetRulePrecision(nil) })

	// (9 + 1.4) / (10 + 2) = 0.8666...
	want := 0.5 * 10.4 / 12.0
	if got := CalibrateConfidence("rule", 0.5); !almostEqual(got, want) {
		t.Fatalf("CalibrateConfidence = %v; want %v", got, want)
	}
}

func TestCalibration_LowPrecisionFalls(t *testing.T) {
	SetRulePrecision(map[string]Precision{"rule": {TP: 1, FP: 9}})
	t.Cleanup(func() { SetRulePrecision(nil) })

	// (1 + 1.4) / (10 + 2) = 0.2
	want := 0.5 * 2.4 / 12.0
	got := CalibrateConfidence("rule", 0.5)
	if !almostEqual(got, want) {
		t.Fatalf("CalibrateConfidence = %v; want %v", got, want)
	}
	if got >= 0.5 {
		t.Fatalf("low-precision rule should lose confidence, got %v", got)
	}
}

func TestCalibration_ClampedToRange(t *testing.T) {
	SetRulePrecision(map[string]Precision{"bad": {TP: 0, FP: 1000}})
	t.Cleanup(func() { SetRulePrecision(nil) })

	if got := CalibrateConfidence("bad", 0.5); !almostEqual(got, 0.05) {
		t.Fatalf("expected clamp to 0.05, got %v", got)
	}
	if got := CalibrateConfidence("unknown", 2.0); !almostEqual(got, 0.99) {
		t.Fatalf("expected clamp to 0.99, got %v", got)
	}
	if got := CalibrateConfidence("unknown", -1); !almostEqual(got, 0.05) {
		t.Fatalf("expected clamp to 0.05, got %v", got)
	}
}

func TestCalibration_UnknownRuleUnchanged(t *testing.T) {
	SetRulePrecision(map[string]Precision{"known": {TP: 1, FP: 9}})
	t.Cleanup(func() { SetRulePrecision(nil) })

	if got := CalibrateConfidence("other", 0.65); !almostEqual(got, 0.65) {
		t.Fatalf("unknown rule should be unchanged, got %v", got)
	}
}

func TestCalibration_TableIsCopied(t *testing.T) {
	table := map[string]Precision{"rule": {TP: 9, FP: 1}}
	SetRulePrecision(table)
	t.Cleanup(func() { SetRulePrecision(nil) })

	table["rule"] = Precision{TP: 0, FP: 1000} // must not affect the stored table

	want := 0.5 * 10.4 / 12.0
	if got := CalibrateConfidence("rule", 0.5); !almostEqual(got, want) {
		t.Fatalf("stored table should be a copy; got %v want %v", got, want)
	}
}

func TestCalibration_NegativeCountsTreatedAsZero(t *testing.T) {
	SetRulePrecision(map[string]Precision{"rule": {TP: -5, FP: -5}})
	t.Cleanup(func() { SetRulePrecision(nil) })

	if got := CalibrateConfidence("rule", 0.5); !almostEqual(got, 0.5) {
		t.Fatalf("negative counts should be treated as no data, got %v", got)
	}
}

// TestCalibration_EmptyTablePreservesAccuracy is the regression guard: with no
// precision table installed, every engine confidence must equal the value
// ConfidenceWithFile produces today.
func TestCalibration_EmptyTablePreservesAccuracy(t *testing.T) {
	SetRulePrecision(nil)
	t.Cleanup(func() { SetRulePrecision(nil) })

	code := `package main
import (
	"crypto/md5"
	"net/http"
)
func handler(r *http.Request) {
	var password = "hunter2supersecret123"
	h := md5.New()
	http.Get(r.URL.Query().Get("url"))
	_ = password
	_ = h
}`
	eng := NewEngine(NewBuiltinAnalyzer())
	rep := eng.Run(context.Background(), Input{Language: "go", Code: code, Filename: "handler.go"})
	if len(rep.Findings) == 0 {
		t.Fatal("expected findings for regression fixture")
	}
	for _, f := range rep.Findings {
		want := ConfidenceWithFile(f.Severity, f.Analyzers, f.Filename, f.Snippet)
		if !almostEqual(f.Confidence, want) {
			t.Errorf("rule %s: confidence %v, want uncalibrated %v", f.RuleID, f.Confidence, want)
		}
	}
}

func TestCalibration_EngineAppliesTable(t *testing.T) {
	SetRulePrecision(map[string]Precision{"hardcoded_password": {TP: 9, FP: 1}})
	t.Cleanup(func() { SetRulePrecision(nil) })

	code := `package main
func handler() {
	var password = "hunter2supersecret123"
	_ = password
}`
	eng := NewEngine(NewBuiltinAnalyzer())
	WithMinConfidence(0.01)(eng)
	rep := eng.Run(context.Background(), Input{Language: "go", Code: code, Filename: "handler.go"})

	var found bool
	for _, f := range rep.Findings {
		if f.RuleID != "hardcoded_password" {
			continue
		}
		found = true
		uncalibrated := ConfidenceWithFile(f.Severity, f.Analyzers, f.Filename, f.Snippet)
		if f.Confidence >= uncalibrated {
			t.Errorf("expected calibrated confidence below %v, got %v", uncalibrated, f.Confidence)
		}
	}
	if !found {
		t.Fatal("hardcoded_password finding missing")
	}
}
