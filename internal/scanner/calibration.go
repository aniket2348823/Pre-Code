package scanner

import "sync"

// Precision is the observed true/false positive count for one rule in a labeled
// corpus. It feeds empirical confidence calibration.
type Precision struct {
	TP int
	FP int
}

// shrinkagePrior is the Bayesian prior precision used when a rule has few
// observations. 0.7 is deliberately conservative: a rule needs evidence before
// it can be trusted.
const shrinkagePrior = 0.7

var (
	rulePrecisionMu sync.RWMutex
	rulePrecision   map[string]Precision
)

// SetRulePrecision installs the per-rule precision table used by
// CalibrateConfidence. The table is copied; passing nil or an empty map clears
// it and restores the uncalibrated behavior. Safe for concurrent use.
func SetRulePrecision(table map[string]Precision) {
	rulePrecisionMu.Lock()
	defer rulePrecisionMu.Unlock()

	if len(table) == 0 {
		rulePrecision = nil
		return
	}
	cp := make(map[string]Precision, len(table))
	for rule, p := range table {
		cp[rule] = p
	}
	rulePrecision = cp
}

// CalibrateConfidence scales a heuristic confidence by the rule's empirically
// shrunk precision:
//
//	precision_shrunk = (tp + 2*prior) / (tp + fp + 2)
//	confidence       = clamp(base * precision_shrunk, 0.05, 0.99)
//
// Rules absent from the table, and rules with no observations, are returned
// unchanged (clamped). With no table installed this function is the identity,
// so existing accuracy is preserved.
func CalibrateConfidence(ruleID string, base float64) float64 {
	rulePrecisionMu.RLock()
	p, ok := rulePrecision[ruleID]
	rulePrecisionMu.RUnlock()

	if !ok || (p.TP <= 0 && p.FP <= 0) {
		return clampFloat(base, 0.05, 0.99)
	}

	tp, fp := p.TP, p.FP
	if tp < 0 {
		tp = 0
	}
	if fp < 0 {
		fp = 0
	}
	shrunk := (float64(tp) + 2*shrinkagePrior) / (float64(tp+fp) + 2)
	return clampFloat(base*shrunk, 0.05, 0.99)
}
