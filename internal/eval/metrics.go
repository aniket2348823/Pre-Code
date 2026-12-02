package eval

import (
	"context"
	"sort"
	"strconv"
	"strings"

	"github.com/vigilagent/vigilagent/internal/scanner"
)

// lineTolerance is how far a reported line may be from the labeled line and
// still count as the same finding. A ±2 window absorbs small line drift
// (imports, blank lines) without letting a finding on an unrelated statement
// satisfy an expectation.
const lineTolerance = 2

// llmRuleSuffix marks a finding corroborated by the LLM engine. The deterministic
// eval compares rule identity, so the marker is stripped before matching.
const llmRuleSuffix = "+llm"

// Observation is one rule firing at a line, independent of which engine
// produced it. Keeping scoring engine-agnostic lets the offline deterministic
// run and the opt-in live LLM run share the same math.
type Observation struct {
	RuleID string
	Line   int
}

// RuleScore is the per-rule breakdown of a Report.
type RuleScore struct {
	TP        int
	FP        int
	FN        int
	Precision float64
	Recall    float64
	F1        float64
}

// CaseScore is the per-case breakdown, including the evidence needed to report
// exactly what was missed and what fired unexpectedly.
type CaseScore struct {
	Name       string
	TP         int
	FP         int
	FN         int
	Missing    []Expectation
	Unexpected []Observation
}

// Report is the measured accuracy over a corpus.
type Report struct {
	Precision  float64
	Recall     float64
	F1         float64
	TP         int
	FP         int
	FN         int
	PerRule    map[string]RuleScore
	Cases      int
	CaseScores []CaseScore
}

// engineFactory builds the engine under evaluation. It is a variable so the
// deterministic test can pin an offline engine (see TestDeterministicAccuracy)
// while production callers get scanner.DefaultEngine.
var engineFactory = func() *scanner.Engine { return scanner.DefaultEngine() }

// Run executes every case through the deterministic engine and scores the
// result. It is deterministic and offline when engineFactory is pinned to the
// always-available built-in analyzer.
func Run(cases []Case) Report {
	engine := engineFactory()

	observations := make(map[string][]Observation, len(cases))
	for _, c := range cases {
		rep := engine.Run(context.Background(), scanner.Input{
			Language: c.Language,
			Code:     c.Code,
			Filename: c.FilenameOrDefault(),
		})
		list := make([]Observation, 0, len(rep.Findings))
		for _, f := range rep.Findings {
			list = append(list, Observation{RuleID: f.RuleID, Line: f.Line})
		}
		observations[c.Name] = list
	}
	return Score(cases, observations)
}

// Score compares expected findings against observed ones.
//
// Matching rules:
//   - a finding matches an expectation when the rule ids are equal after
//     stripping the "+llm" marker and the line is within lineTolerance;
//   - each finding satisfies at most one expectation, and each expectation is
//     satisfied at most once (no double counting);
//   - a rule listed in Forbid is never allowed to satisfy an expectation, and
//     any firing of it is a false positive;
//   - repeated findings (same rule at the same line) are deduplicated per case
//     before scoring, so overlapping analyzers cannot inflate the FP count.
func Score(cases []Case, observations map[string][]Observation) Report {
	rep := Report{
		PerRule:    make(map[string]RuleScore, len(cases)),
		Cases:      len(cases),
		CaseScores: make([]CaseScore, 0, len(cases)),
	}
	agg := make(map[string]*ruleCounts)

	for _, c := range cases {
		cs, perRule := scoreCase(c, observations[c.Name])
		rep.CaseScores = append(rep.CaseScores, cs)
		rep.TP += cs.TP
		rep.FP += cs.FP
		rep.FN += cs.FN

		for rule, rc := range perRule {
			total := agg[rule]
			if total == nil {
				total = &ruleCounts{}
				agg[rule] = total
			}
			total.tp += rc.tp
			total.fp += rc.fp
			total.fn += rc.fn
		}
	}

	rep.Precision, rep.Recall, rep.F1 = precisionRecallF1(rep.TP, rep.FP, rep.FN)

	for rule, rc := range agg {
		p, r, f := precisionRecallF1(rc.tp, rc.fp, rc.fn)
		rep.PerRule[rule] = RuleScore{
			TP:        rc.tp,
			FP:        rc.fp,
			FN:        rc.fn,
			Precision: p,
			Recall:    r,
			F1:        f,
		}
	}
	return rep
}

// FailedCases returns the per-case scores for every case that missed an
// expectation or produced an unexpected finding.
func (r Report) FailedCases() []CaseScore {
	var failed []CaseScore
	for _, cs := range r.CaseScores {
		if cs.FN > 0 || cs.FP > 0 {
			failed = append(failed, cs)
		}
	}
	return failed
}

// ruleCounts is the mutable per-rule accumulator used during scoring.
type ruleCounts struct {
	tp, fp, fn int
}

// scoreCase scores one case and returns its per-rule counts.
func scoreCase(c Case, raw []Observation) (CaseScore, map[string]*ruleCounts) {
	cs := CaseScore{Name: c.Name}
	perRule := make(map[string]*ruleCounts)

	get := func(rule string) *ruleCounts {
		rc := perRule[rule]
		if rc == nil {
			rc = &ruleCounts{}
			perRule[rule] = rc
		}
		return rc
	}

	observations := dedupeObservations(raw)

	forbidden := make(map[string]bool, len(c.Forbid))
	for _, rule := range c.Forbid {
		forbidden[normalizeRuleID(rule)] = true
	}

	used := make([]bool, len(observations))
	for _, e := range dedupeExpectations(c.Expect) {
		rule := normalizeRuleID(e.RuleID)
		matched := -1
		for i, o := range observations {
			if used[i] {
				continue
			}
			oRule := normalizeRuleID(o.RuleID)
			if forbidden[oRule] || oRule != rule {
				continue
			}
			if lineMatches(e.Line, o.Line) {
				matched = i
				break
			}
		}
		if matched >= 0 {
			used[matched] = true
			cs.TP++
			get(rule).tp++
			continue
		}
		cs.FN++
		cs.Missing = append(cs.Missing, e)
		get(rule).fn++
	}

	for i, o := range observations {
		if used[i] {
			continue
		}
		cs.FP++
		cs.Unexpected = append(cs.Unexpected, o)
		get(normalizeRuleID(o.RuleID)).fp++
	}

	return cs, perRule
}

// dedupeObservations collapses findings that repeat the same rule at the same
// line. Two different rules on one line are distinct findings and are kept.
func dedupeObservations(in []Observation) []Observation {
	seen := make(map[string]bool, len(in))
	out := make([]Observation, 0, len(in))
	for _, o := range in {
		key := normalizeRuleID(o.RuleID) + ":" + strconv.Itoa(o.Line)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, o)
	}
	return out
}

// dedupeExpectations collapses duplicate labels so a copy-paste mistake cannot
// weight one rule twice.
func dedupeExpectations(in []Expectation) []Expectation {
	seen := make(map[string]bool, len(in))
	out := make([]Expectation, 0, len(in))
	for _, e := range in {
		key := normalizeRuleID(e.RuleID) + ":" + strconv.Itoa(e.Line)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, e)
	}
	return out
}

// normalizeRuleID strips the LLM corroboration marker so deterministic and
// merged findings compare equal.
func normalizeRuleID(ruleID string) string {
	return strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(ruleID), llmRuleSuffix))
}

// lineMatches reports whether an observed line satisfies an expectation.
// A non-positive expectation line means "any line".
func lineMatches(expectLine, observedLine int) bool {
	if expectLine <= 0 {
		return true
	}
	delta := observedLine - expectLine
	if delta < 0 {
		delta = -delta
	}
	return delta <= lineTolerance
}

// precisionRecallF1 computes the standard metrics, returning 0 for undefined
// ratios instead of NaN.
func precisionRecallF1(tp, fp, fn int) (precision, recall, f1 float64) {
	if tp+fp > 0 {
		precision = float64(tp) / float64(tp+fp)
	}
	if tp+fn > 0 {
		recall = float64(tp) / float64(tp+fn)
	}
	if precision+recall > 0 {
		f1 = 2 * precision * recall / (precision + recall)
	}
	return precision, recall, f1
}

// SortedRuleIDs returns the rule ids in a report ordered lexicographically, so
// logs and docs are stable.
func (r Report) SortedRuleIDs() []string {
	ids := make([]string, 0, len(r.PerRule))
	for id := range r.PerRule {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}
