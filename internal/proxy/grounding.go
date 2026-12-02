package proxy

import "strings"

// emptySnippetConfidencePenalty is applied to an LLM finding that names a valid
// line but supplies no snippet. Line-only evidence is weaker than a finding
// whose snippet was actually found in the source, so it is kept but discounted.
const emptySnippetConfidencePenalty = 0.8

// groundFindings verifies LLM findings against the scanned code. A finding is
// grounded only when:
//
//   - its Line is a valid 1-based line in code, AND
//   - its Snippet, after whitespace normalization, appears in that line or an
//     adjacent line (±1). Comparison is case-sensitive.
//
// A finding with an empty snippet is line-only evidence: it is kept but its
// confidence is penalized. Anything else is dropped and counted in ungrounded,
// so callers can distinguish "model found nothing" from "model hallucinated".
func groundFindings(findings []Finding, code string) (kept []Finding, ungrounded int) {
	lines := splitCodeLines(code)
	kept = make([]Finding, 0, len(findings))

	for _, f := range findings {
		if f.Line < 1 || f.Line > len(lines) {
			ungrounded++
			continue
		}

		snippet := normalizeGroundingText(f.Snippet)
		if snippet == "" {
			f.Confidence = clampFloat(f.Confidence*emptySnippetConfidencePenalty, 0.0, 1.0)
			kept = append(kept, f)
			continue
		}

		if !snippetFoundNearLine(lines, f.Line, snippet) {
			ungrounded++
			continue
		}
		kept = append(kept, f)
	}

	return kept, ungrounded
}

// splitCodeLines normalizes line endings so CRLF files index the same way as LF
// files. A trailing newline yields a final empty line, matching editor numbering.
func splitCodeLines(code string) []string {
	normalized := strings.ReplaceAll(code, "\r\n", "\n")
	normalized = strings.ReplaceAll(normalized, "\r", "\n")
	return strings.Split(normalized, "\n")
}

// normalizeGroundingText collapses every run of whitespace to a single space
// and trims the ends. Case is intentionally preserved: grounding must not be
// satisfied by a differently-cased guess.
func normalizeGroundingText(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

// snippetFoundNearLine reports whether snippet appears on line or line±1.
func snippetFoundNearLine(lines []string, line int, snippet string) bool {
	for offset := -1; offset <= 1; offset++ {
		idx := line - 1 + offset
		if idx < 0 || idx >= len(lines) {
			continue
		}
		if strings.Contains(normalizeGroundingText(lines[idx]), snippet) {
			return true
		}
	}
	return false
}
