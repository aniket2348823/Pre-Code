package scanner

import (
	"context"
	"regexp"
	"strings"
)

// RustASTAnalyzer finds Rust defects using regex-based patterns.
// NOTE: This is a heuristic fallback since CGO is disabled (CGO_ENABLED=0)
// and no mature pure-Go Rust parser (like syn) exists in the Go ecosystem.
// TODO: Replace with a real AST parser when a pure-Go Rust parser becomes available.
type RustASTAnalyzer struct{}

// NewRustASTAnalyzer returns the Rust analyzer. It is always available; it
// self-skips non-Rust or unparsable input.
func NewRustASTAnalyzer() Analyzer { return &RustASTAnalyzer{} }

func (r *RustASTAnalyzer) Name() string    { return "rustast" }
func (r *RustASTAnalyzer) Available() bool { return true }

// looksLikeRust reports whether the input is plausibly Rust source.
func looksLikeRust(in Input) bool {
	if in.Language != "" && !strings.EqualFold(in.Language, "rust") {
		return false
	}
	if in.Filename != "" && in.Language == "" {
		return strings.HasSuffix(strings.ToLower(in.Filename), ".rs")
	}
	return true
}

// rustRule describes one regex rule's static metadata.
type rustRule struct {
	id        string
	severity  Severity
	category  string
	title     string
	message   string
	fix       string
	cwe       string
	owasp     string
	pattern   *regexp.Regexp
	multiline bool // if true, match against full code instead of individual lines
}

var rustRules = []rustRule{
	{
		id:       "rust_sql_injection",
		severity: SeverityCritical,
		category: "injection",
		title:    "SQL injection via format! macro",
		message:  "A SQL query is built with format! from user-controlled input; string interpolation bypasses parameterization.",
		fix:      "Use parameterized queries with sqlx::query! or bind parameters explicitly; never interpolate user input into SQL strings.",
		cwe:      "CWE-89",
		owasp:    "A03:2021",
		// Matches: format!("SELECT * FROM users WHERE id = {}", user_input)
		pattern: regexp.MustCompile(`(?i)format!\s*\(\s*"[^"]*SELECT[^"]*\{\s*\w*\s*\}`),
	},
	{
		id:        "rust_command_injection",
		severity:  SeverityCritical,
		category:  "injection",
		title:     "Command injection via std::process::Command",
		message:   "std::process::Command receives a user-controlled argument, allowing command injection.",
		fix:       "Pass a fixed command with an allowlist of arguments; never pass request input directly to Command::new or as the first argument.",
		cwe:       "CWE-78",
		owasp:     "A03:2021",
		multiline: true,
		// Matches: Command::new("sh").arg("-c").arg(user_input) with optional newlines and trailing calls
		// Simplified: look for Command::new("sh") followed by .arg("-c") followed by .arg(variable)
		pattern: regexp.MustCompile(`(?is)Command::new\s*\(\s*["']sh["']\s*\)\s*(?:\.\s*arg\s*\(\s*["']-c["']\s*\)\s*)+.*\.\s*arg\s*\(\s*\w+\s*\)`),
	},
	{
		id:       "rust_unsafe_deserialization",
		severity: SeverityHigh,
		category: "deserialization",
		title:    "Unsafe deserialization of untrusted input",
		message:  "Deserializing untrusted input without schema validation can lead to arbitrary code execution or denial of service.",
		fix:      "Use serde with strict schema validation (e.g., serde_json::from_str with a defined struct), or use postcard/bincode with trusted data only.",
		cwe:      "CWE-502",
		owasp:    "A08:2021",
		// Matches: serde_json::from_str(untrusted) without ? or schema validation
		// Heuristic: flag when no ? operator or try! macro visible on same line
		pattern: regexp.MustCompile(`(?i)(?:serde_json::from_str|bincode::deserialize|postcard::from_bytes)\s*\(\s*\w+\s*\)\s*(?:;|$)`),
	},
	{
		id:       "rust_hardcoded_secret",
		severity: SeverityCritical,
		category: "secrets",
		title:    "Hardcoded secret in source code",
		message:  "A secret-like constant or variable (API key, password, token, secret) is hardcoded in source code.",
		fix:      "Load secrets from environment variables, secret managers, or configuration files at runtime; never commit secrets to source control.",
		cwe:      "CWE-798",
		owasp:    "A07:2021",
		// Matches: const API_KEY = "...", const API_KEY: &str = "...", let password = "...", etc. with secret-like names
		pattern: regexp.MustCompile(`(?i)(?:const|let|static)\s+(?:API_KEY|SECRET|PASSWORD|TOKEN|ACCESS_KEY|PRIVATE_KEY|AUTH_TOKEN|BEARER_TOKEN|JWT_SECRET|DB_PASSWORD)\s*(?::\s*\S+)?\s*=\s*["'][^"']{8,}["']`),
	},
	{
		id:       "rust_unwrap_expect_panic",
		severity: SeverityMedium,
		category: "quality",
		title:    "Unwrap/expect on Result from external input",
		message:  "Calling .unwrap() or .expect() on a Result from IO, network, or parsing operations can panic on valid error conditions.",
		fix:      "Handle errors explicitly with match, ?, or proper error propagation; reserve unwrap/expect for truly unrecoverable logic errors.",
		cwe:      "CWE-754",
		owasp:    "A09:2021",
		// Matches: .unwrap() or .expect() on calls that can fail from external input
		// Excludes: expect("descriptive message") which indicates intentional panic with context
		pattern: regexp.MustCompile(`(?i)\.(?:unwrap|expect)\s*\(\s*\)`),
	},
	{
		id:       "rust_path_traversal",
		severity: SeverityHigh,
		category: "path_traversal",
		title:    "Path traversal via std::fs read without validation",
		message:  "Reading files with user-controlled paths without validation allows directory traversal attacks.",
		fix:      "Validate and sanitize paths using std::path::Path::clean or similar; restrict to allowed directories; use canonicalize for absolute path resolution.",
		cwe:      "CWE-22",
		owasp:    "A01:2021",
		// Matches: fs::read_to_string(user_input), fs::read(user_input), File::open(user_input)
		// Heuristic: flag direct user_input/path variables; exclude clean_path/validated names
		pattern: regexp.MustCompile(`(?i)(?:std::fs::|fs::)(?:read_to_string|read|File::open)\s*\(\s*(?:user_?input|user_?path|path|file_?path|dir)\s*\)\s*(?:;|$)`),
	},
}

// Analyze parses Rust source and reports findings using regex patterns.
// Non-Rust input returns no findings and no error — external tools own that case.
func (r *RustASTAnalyzer) Analyze(ctx context.Context, in Input) ([]Finding, error) {
	if !looksLikeRust(in) {
		return nil, nil
	}

	lines := strings.Split(in.Code, "\n")
	filename := in.Filename
	if filename == "" {
		filename = "input.rs"
	}

	var out []Finding

	// First pass: line-by-line rules
	for i, line := range lines {
		lineNum := i + 1
		for _, rule := range rustRules {
			if rule.multiline {
				continue // Handle multiline rules separately
			}
			matches := rule.pattern.FindAllStringIndex(line, -1)
			for _, match := range matches {
				_ = match // match indices available for future snippet extraction
				snippet := strings.TrimSpace(line)
				finding := Finding{
					RuleID:      rule.id,
					Analyzers:   []string{"rustast"},
					Severity:    rule.severity,
					Category:    rule.category,
					Title:       rule.title,
					Message:     rule.message,
					Filename:    filename,
					Line:        lineNum,
					Snippet:     snippet,
					Fix:         rule.fix,
					CWE:         rule.cwe,
					OWASP:       rule.owasp,
					Fingerprint: ComputeFingerprint(filename, lineNum, snippet, rule.id),
					Confidence:  0.70,
				}
				out = append(out, finding)
			}
		}
	}

	// Second pass: multiline rules (match against full code)
	for _, rule := range rustRules {
		if !rule.multiline {
			continue
		}
		matches := rule.pattern.FindAllStringIndex(in.Code, -1)
		for _, match := range matches {
			// Find line number for the match start
			lineNum := 1 + strings.Count(in.Code[:match[0]], "\n")
			// Get the line containing the match for snippet
			lineStart := strings.LastIndex(in.Code[:match[0]], "\n") + 1
			lineEnd := strings.Index(in.Code[match[0]:], "\n")
			if lineEnd == -1 {
				lineEnd = len(in.Code)
			} else {
				lineEnd += match[0]
			}
			snippet := strings.TrimSpace(in.Code[lineStart:lineEnd])
			finding := Finding{
				RuleID:      rule.id,
				Analyzers:   []string{"rustast"},
				Severity:    rule.severity,
				Category:    rule.category,
				Title:       rule.title,
				Message:     rule.message,
				Filename:    filename,
				Line:        lineNum,
				Snippet:     snippet,
				Fix:         rule.fix,
				CWE:         rule.cwe,
				OWASP:       rule.owasp,
				Fingerprint: ComputeFingerprint(filename, lineNum, snippet, rule.id),
				Confidence:  0.70,
			}
			out = append(out, finding)
		}
	}

	return out, nil
}
