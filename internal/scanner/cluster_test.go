package scanner

import (
	"testing"
)

func finding(ruleID string, sev Severity, category string, line int, analyzers ...string) Finding {
	return Finding{
		RuleID:     ruleID,
		Analyzers:  analyzers,
		Severity:   sev,
		Category:   category,
		Filename:   "handler.go",
		Line:       line,
		Snippet:    "snippet",
		Confidence: 0.5,
	}
}

func TestCluster_GroupsSameLineCategory(t *testing.T) {
	in := []Finding{
		finding("sql_injection", SeverityCritical, "injection", 12, "builtin"),
		finding("sql_injection_raw_query", SeverityHigh, "injection", 12, "semgrep"),
	}

	out := ClusterFindings(in)
	if len(out) != 2 {
		t.Fatalf("expected both findings preserved, got %d", len(out))
	}
	if out[0].ClusterID == "" || out[0].ClusterID != out[1].ClusterID {
		t.Fatalf("expected a shared non-empty ClusterID, got %q and %q", out[0].ClusterID, out[1].ClusterID)
	}
	if !containsString(out[0].RuleAliases, "sql_injection_raw_query") {
		t.Errorf("expected sql_injection_raw_query alias, got %v", out[0].RuleAliases)
	}
	if !containsString(out[1].RuleAliases, "sql_injection") {
		t.Errorf("expected sql_injection alias, got %v", out[1].RuleAliases)
	}
}

func TestCluster_PreservesEveryRuleAndSeverity(t *testing.T) {
	in := []Finding{
		finding("alpha_rule", SeverityHigh, "injection", 3, "builtin"),
		finding("zz_specific_rule", SeverityLow, "injection", 3, "builtin"),
	}

	out := ClusterFindings(in)
	if len(out) != 2 {
		t.Fatalf("expected 2 findings, got %d", len(out))
	}
	if out[0].RuleID != "alpha_rule" || out[1].RuleID != "zz_specific_rule" {
		t.Fatalf("rule ids changed: %q, %q", out[0].RuleID, out[1].RuleID)
	}
	if out[0].Severity != SeverityHigh || out[1].Severity != SeverityLow {
		t.Fatalf("severities changed: %q, %q", out[0].Severity, out[1].Severity)
	}
}

func TestCluster_KeepsDifferentLines(t *testing.T) {
	in := []Finding{
		finding("sql_injection", SeverityCritical, "injection", 10, "builtin"),
		finding("sql_injection", SeverityCritical, "injection", 11, "builtin"),
	}

	out := ClusterFindings(in)
	if len(out) != 2 {
		t.Fatalf("expected 2 findings, got %d", len(out))
	}
	if out[0].ClusterID != "" || out[1].ClusterID != "" {
		t.Fatalf("findings on different lines must not share a cluster, got %q and %q", out[0].ClusterID, out[1].ClusterID)
	}
}

func TestCluster_KeepsDifferentCategories(t *testing.T) {
	in := []Finding{
		finding("sql_injection", SeverityCritical, "injection", 10, "builtin"),
		finding("weak_hash_md5", SeverityHigh, "crypto", 10, "builtin"),
	}

	out := ClusterFindings(in)
	if len(out) != 2 {
		t.Fatalf("expected 2 findings, got %d", len(out))
	}
	if out[0].ClusterID != "" || out[1].ClusterID != "" {
		t.Fatalf("different categories must not share a cluster, got %q and %q", out[0].ClusterID, out[1].ClusterID)
	}
}

func TestCluster_KeepsDifferentFiles(t *testing.T) {
	a := finding("sql_injection", SeverityCritical, "injection", 10, "builtin")
	b := finding("sql_injection", SeverityCritical, "injection", 10, "builtin")
	b.Filename = "other.go"

	out := ClusterFindings([]Finding{a, b})
	if len(out) != 2 {
		t.Fatalf("expected 2 findings, got %d", len(out))
	}
	if out[0].ClusterID != "" || out[1].ClusterID != "" {
		t.Fatalf("different files must not share a cluster, got %q and %q", out[0].ClusterID, out[1].ClusterID)
	}
}

func TestCluster_PreservesEmptyAndSingle(t *testing.T) {
	if out := ClusterFindings(nil); len(out) != 0 {
		t.Fatalf("expected no findings for nil input, got %d", len(out))
	}

	in := []Finding{finding("sql_injection", SeverityCritical, "injection", 1, "builtin")}
	out := ClusterFindings(in)
	if len(out) != 1 || out[0].RuleID != "sql_injection" {
		t.Fatalf("expected single finding unchanged, got %+v", out)
	}
	if out[0].ClusterID != "" {
		t.Fatalf("single finding must not get a cluster id, got %q", out[0].ClusterID)
	}
}

func TestCluster_UnionsExistingAliases(t *testing.T) {
	a := finding("alpha_rule", SeverityHigh, "injection", 7, "builtin")
	a.RuleAliases = []string{"old_alias"}
	b := finding("beta_rule", SeverityHigh, "injection", 7, "builtin")

	out := ClusterFindings([]Finding{a, b})
	if len(out) != 2 {
		t.Fatalf("expected 2 findings, got %d", len(out))
	}
	if !containsString(out[0].RuleAliases, "old_alias") || !containsString(out[0].RuleAliases, "beta_rule") {
		t.Errorf("alpha aliases = %v, want old_alias and beta_rule", out[0].RuleAliases)
	}
	if !containsString(out[1].RuleAliases, "old_alias") || !containsString(out[1].RuleAliases, "alpha_rule") {
		t.Errorf("beta aliases = %v, want old_alias and alpha_rule", out[1].RuleAliases)
	}
}

func TestCluster_IDIsDeterministic(t *testing.T) {
	in := []Finding{
		finding("a", SeverityHigh, "injection", 5, "builtin"),
		finding("b", SeverityHigh, "injection", 5, "builtin"),
	}
	first := ClusterFindings(in)[0].ClusterID
	second := ClusterFindings(in)[0].ClusterID
	if first == "" || first != second {
		t.Fatalf("cluster id not deterministic: %q vs %q", first, second)
	}

	other := []Finding{
		finding("a", SeverityHigh, "injection", 6, "builtin"),
		finding("b", SeverityHigh, "injection", 6, "builtin"),
	}
	if ClusterFindings(other)[0].ClusterID == first {
		t.Fatal("different lines produced the same cluster id")
	}
}

func containsString(list []string, s string) bool {
	return indexString(list, s) >= 0
}
