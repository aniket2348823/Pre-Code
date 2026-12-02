package security

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"strings"
)

// cleanSecretsPattern strips "key = value" pairs from log context. Hoisted to
// package level so it is compiled once instead of once per scanned line.
var cleanSecretsPattern = regexp.MustCompile(`(?i)(password|secret|key|token)\s*[:=]\s*\S+`)

// DetectionPattern defines a regex pattern and its label for credential matching.
type DetectionPattern struct {
	Name    string
	Pattern *regexp.Regexp
}

// DefaultDetectionPatterns returns built-in patterns for common credential formats.
func DefaultDetectionPatterns() []DetectionPattern {
	return []DetectionPattern{
		{
			Name:    "aws_access_key",
			Pattern: regexp.MustCompile(`(?i)(?:aws[_\-]?access[_\-]?key[_\-]?(?:id|Id)?|(?:AKIA|ASIA|ABIA|ACCA)[A-Z0-9]{16})`),
		},
		{
			Name:    "aws_secret_key",
			Pattern: regexp.MustCompile(`(?i)(?:aws[_\-]?secret[_\-]?access[_\-]?key|secret[_\-]?key)\s*[:=]\s*["']?([A-Za-z0-9/+=]{40})["']?`),
		},
		{
			Name:    "github_token",
			Pattern: regexp.MustCompile(`gh[pousr]_[A-Za-z0-9_]{36,255}`),
		},
		{
			Name:    "github_fine_grained_pat",
			Pattern: regexp.MustCompile(`github_pat_[A-Za-z0-9_]{82,255}`),
		},
		{
			Name:    "slack_token",
			Pattern: regexp.MustCompile(`xox[bporas]-[0-9]{10,13}-[0-9]{10,13}-[a-zA-Z0-9]{24,34}`),
		},
		{
			Name:    "google_api_key",
			Pattern: regexp.MustCompile(string([]byte{'A', 'I', 'z', 'a'}) + `[0-9A-Za-z\-_]{35}`),
		},
		{
			Name:    "stripe_key",
			Pattern: regexp.MustCompile(`(?:sk|pk)_(?:live|test)_[0-9a-zA-Z]{24,99}`),
		},
		{
			Name:    "private_key_block",
			Pattern: regexp.MustCompile(`-----BEGIN (?:RSA |EC |DSA )?PRIVATE KEY-----`),
		},
		{
			Name:    "jwt_token",
			Pattern: regexp.MustCompile(`eyJ[A-Za-z0-9_-]{10,}\.eyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]+`),
		},
		{
			Name:    "password_field",
			Pattern: regexp.MustCompile(`(?i)(?:password|passwd|pwd)\s*[:=]\s*["']([^"']{8,})["']`),
		},
		{
			Name:    "email_address",
			Pattern: regexp.MustCompile(`[a-zA-Z0-9._%+\-]+@[a-zA-Z0-9.\-]+\.[a-zA-Z]{2,}`),
		},
		{
			Name:    "generic_secret",
			Pattern: regexp.MustCompile(`(?i)(?:api[_\-]?key|secret[_\-]?key|auth[_\-]?token|access[_\-]?token)\s*[:=]\s*["']([A-Za-z0-9\-_\.]{20,})["']`),
		},
	}
}

// RedactionRule defines how a detected pattern should be redacted.
type RedactionRule struct {
	PatternName string
	Replacement string
	Enabled     bool
}

// DefaultRedactionRules returns the default set of redaction rules.
func DefaultRedactionRules() []RedactionRule {
	return []RedactionRule{
		{PatternName: "aws_access_key", Replacement: "[REDACTED_AWS_KEY]", Enabled: true},
		{PatternName: "aws_secret_key", Replacement: "[REDACTED_AWS_SECRET]", Enabled: true},
		{PatternName: "github_token", Replacement: "[REDACTED_GITHUB_TOKEN]", Enabled: true},
		{PatternName: "github_fine_grained_pat", Replacement: "[REDACTED_GITHUB_TOKEN]", Enabled: true},
		{PatternName: "slack_token", Replacement: "[REDACTED_SLACK_TOKEN]", Enabled: true},
		{PatternName: "google_api_key", Replacement: "[REDACTED_GOOGLE_KEY]", Enabled: true},
		{PatternName: "stripe_key", Replacement: "[REDACTED_STRIPE_KEY]", Enabled: true},
		{PatternName: "private_key_block", Replacement: "[REDACTED_PRIVATE_KEY]", Enabled: true},
		{PatternName: "jwt_token", Replacement: "[REDACTED_JWT]", Enabled: true},
		{PatternName: "password_field", Replacement: "password: [REDACTED]", Enabled: true},
		{PatternName: "email_address", Replacement: "[REDACTED_EMAIL]", Enabled: false},
		{PatternName: "generic_secret", Replacement: "[REDACTED_SECRET]", Enabled: true},
	}
}

// LeakEvent represents a detected credential leak.
type LeakEvent struct {
	PatternName string
	LineNumber  int
	Context     string // surrounding text, secrets stripped
}

// CredentialScanner scans text for credential patterns.
type CredentialScanner struct {
	patterns []DetectionPattern
	rules    map[string]RedactionRule
}

// NewCredentialScanner creates a scanner with default patterns and rules.
func NewCredentialScanner() *CredentialScanner {
	rules := make(map[string]RedactionRule)
	for _, r := range DefaultRedactionRules() {
		rules[r.PatternName] = r
	}
	return &CredentialScanner{
		patterns: DefaultDetectionPatterns(),
		rules:    rules,
	}
}

// SetRedactionRule overrides or adds a redaction rule.
func (s *CredentialScanner) SetRedactionRule(rule RedactionRule) {
	s.rules[rule.PatternName] = rule
}

// ScanResult holds the output of a scan.
type ScanResult struct {
	Leaks        []LeakEvent
	RedactedBody string
}

// ScanBytes scans a byte slice for credential leaks, returns leaks and redacted content.
func (s *CredentialScanner) ScanBytes(data []byte) ScanResult {
	text := string(data)
	lines := strings.Split(text, "\n")
	var leaks []LeakEvent
	var buf bytes.Buffer

	for i, line := range lines {
		scanned := false
		for _, p := range s.patterns {
			if p.Pattern.MatchString(line) {
				rule, ok := s.rules[p.Name]
				if ok && !rule.Enabled {
					continue
				}
				replacement := "[REDACTED]"
				if ok {
					replacement = rule.Replacement
				}
				redacted := p.Pattern.ReplaceAllString(line, replacement)
				if redacted != line {
					leaks = append(leaks, LeakEvent{
						PatternName: p.Name,
						LineNumber:  i + 1,
						Context:     truncate(cleanSecrets(line), 120),
					})
					line = redacted
					scanned = true
				}
			}
		}
		buf.WriteString(line)
		if i < len(lines)-1 {
			buf.WriteByte('\n')
		}
		_ = scanned
	}

	return ScanResult{
		Leaks:        leaks,
		RedactedBody: buf.String(),
	}
}

// ScanString is a convenience wrapper over ScanBytes.
func (s *CredentialScanner) ScanString(text string) ScanResult {
	return s.ScanBytes([]byte(text))
}

// cleanSecrets strips actual secret values from a line for safe logging.
func cleanSecrets(line string) string {
	// Replace anything after : or = that looks like a secret.
	return cleanSecretsPattern.ReplaceAllString(line, `$1=[REDACTED]`)
}

func truncate(s string, max int) string {
	if len(s) > max {
		return s[:max] + "..."
	}
	return s
}

// maxBufferedResponse caps the non-streaming buffer. Responses larger than
// this are flushed through the redactor incrementally and then passed through
// (with an X-VigilAgent-Redaction: truncated marker) instead of being held in
// memory until the handler returns — an unbounded buffer is a trivial
// memory-exhaustion vector for any large body.
const maxBufferedResponse = 8 << 20 // 8 MiB

// RedactionTruncatedHeader marks a response that exceeded maxBufferedResponse:
// only the buffered prefix was scanned for credentials.
const RedactionTruncatedHeader = "X-VigilAgent-Redaction"

// redactorWriter wraps an http.ResponseWriter to scan the body before sending.
//
// Buffered (non-streaming) responses are held until the handler returns so the
// whole body can be redacted and Content-Length corrected. Streaming responses
// (SSE / NDJSON / chunked text) are passed through untouched and flushed on
// every write, because buffering them would both stall the stream and corrupt
// any signature computed over the original bytes. Non-streaming bodies are
// capped at maxBufferedResponse; past the cap the writer switches to
// pass-through.
type redactorWriter struct {
	scanner    *CredentialScanner
	underlying http.ResponseWriter
	buf        bytes.Buffer
	wrote      bool // a flush already committed bytes downstream
	streaming  bool // pass-through mode: no buffering, no rewriting
	truncated  bool // over maxBufferedResponse: buffered prefix flushed, rest pass-through
	headerSent bool
	pending    bool // WriteHeader was called but held back for redaction
	statusCode int
	logFunc    func(LeakEvent)
}

var (
	_ http.ResponseWriter = (*redactorWriter)(nil)
	_ http.Flusher        = (*redactorWriter)(nil)
)

// newRedactorWriter creates a wrapping response writer that intercepts writes.
func newRedactorWriter(w http.ResponseWriter, scanner *CredentialScanner, logFunc func(LeakEvent)) *redactorWriter {
	return &redactorWriter{
		scanner:    scanner,
		underlying: w,
		statusCode: http.StatusOK,
		logFunc:    logFunc,
	}
}

func (rw *redactorWriter) Header() http.Header {
	return rw.underlying.Header()
}

func (rw *redactorWriter) Write(b []byte) (int, error) {
	if rw.truncated {
		// Past the cap: everything after the flushed prefix is pass-through.
		return rw.underlying.Write(b)
	}
	if rw.streaming {
		if !rw.headerSent {
			rw.underlying.WriteHeader(rw.statusCode)
			rw.headerSent = true
		}
		n, err := rw.underlying.Write(b)
		rw.flushDownstream()
		return n, err
	}
	if rw.wrote {
		// After the initial flush, redact each subsequent chunk individually
		// so header-first responses never bypass redaction.
		result := rw.scanner.ScanBytes(b)
		rw.logLeaks(result.Leaks)
		redacted := []byte(result.RedactedBody)
		if _, err := rw.underlying.Write(redacted); err != nil {
			return 0, err
		}
		return len(b), nil
	}
	if isStreamingResponse(rw.Header()) {
		rw.enableStreaming()
		return rw.Write(b)
	}
	if rw.buf.Len()+len(b) > maxBufferedResponse {
		// Would exceed the cap: redact and commit what is buffered, mark the
		// response, then stream the rest through without buffering it.
		rw.truncateBuffer()
		n, err := rw.underlying.Write(b)
		return n, err
	}
	rw.buf.Write(b)
	return len(b), nil
}

// truncateBuffer commits the buffered prefix (redacted) and switches the writer
// to pass-through mode. Called only from Write, before anything was sent, so
// the marker header can still reach the client.
func (rw *redactorWriter) truncateBuffer() {
	rw.truncated = true
	rw.Header().Set(RedactionTruncatedHeader, "truncated")
	// A pass-through tail means the scanned prefix is only part of the body;
	// a handler-declared length no longer describes what we send once the
	// prefix changes size, so leave no stale value behind.
	rw.Header().Del("Content-Length")
	rw.flush()
	rw.wrote = true
}

func (rw *redactorWriter) WriteHeader(code int) {
	if rw.wrote || rw.headerSent {
		return
	}
	rw.statusCode = code
	if rw.streaming || isStreamingResponse(rw.Header()) {
		rw.enableStreaming()
		return
	}
	// Non-streaming: hold the header back until the body has been redacted so
	// Content-Length can be corrected before it goes out.
	rw.pending = true
}

// Flush implements http.Flusher. It commits anything buffered and forwards the
// flush to the wrapped writer, tolerating writers that cannot flush.
func (rw *redactorWriter) Flush() {
	if !rw.streaming {
		if !rw.wrote && isStreamingResponse(rw.Header()) {
			rw.enableStreaming()
		} else {
			rw.flush()
		}
	}
	rw.flushDownstream()
}

// flushDownstream forwards a flush to the wrapped writer via
// http.ResponseController so optional interfaces are resolved correctly.
func (rw *redactorWriter) flushDownstream() {
	if err := http.NewResponseController(rw.underlying).Flush(); err != nil && !errors.Is(err, http.ErrNotSupported) {
		// Best effort: a failed flush must not break the response.
		_ = err
	}
}

// enableStreaming switches the writer to pass-through mode, emitting the
// header and any already-buffered bytes unmodified.
func (rw *redactorWriter) enableStreaming() {
	rw.streaming = true
	// A streamed body has no fixed length; a stale Content-Length would
	// desynchronise the connection.
	rw.Header().Del("Content-Length")
	if !rw.headerSent {
		rw.underlying.WriteHeader(rw.statusCode)
		rw.headerSent = true
	}
	if rw.buf.Len() > 0 {
		_, _ = rw.underlying.Write(rw.buf.Bytes())
		rw.buf.Reset()
	}
	rw.pending = false
	rw.wrote = true
}

// flush redacts the buffered body (non-streaming path) and commits it.
func (rw *redactorWriter) flush() {
	if rw.streaming || rw.wrote {
		return
	}
	if rw.buf.Len() == 0 {
		if rw.pending && !rw.headerSent {
			rw.underlying.WriteHeader(rw.statusCode)
			rw.headerSent = true
		}
		rw.wrote = true
		return
	}
	original := rw.buf.Bytes()
	body := append([]byte(nil), original...)
	result := rw.scanner.ScanBytes(body)
	rw.logLeaks(result.Leaks)
	body = []byte(result.RedactedBody)
	if len(body) != len(original) {
		// Redaction changed the size: drop the stale length and let the
		// server recompute it from the bytes we write.
		rw.Header().Del("Content-Length")
	}
	rw.underlying.WriteHeader(rw.statusCode)
	rw.headerSent = true
	if len(body) > 0 {
		_, _ = rw.underlying.Write(body)
	}
	rw.buf.Reset()
	rw.wrote = true
}

func (rw *redactorWriter) logLeaks(leaks []LeakEvent) {
	if rw.logFunc == nil {
		return
	}
	for _, leak := range leaks {
		rw.logFunc(leak)
	}
}

// isStreamingResponse reports whether the response headers describe a streamed
// body, which must not be buffered or rewritten.
func isStreamingResponse(h http.Header) bool {
	contentType := strings.ToLower(h.Get("Content-Type"))
	if strings.Contains(contentType, "text/event-stream") ||
		strings.Contains(contentType, "application/x-ndjson") ||
		strings.Contains(contentType, "application/ndjson") ||
		strings.Contains(contentType, "application/jsonl") {
		return true
	}
	// Chunked alone is not proof of streaming (many JSON handlers omit
	// Content-Length); only combine it with a text stream content type.
	if strings.Contains(strings.ToLower(h.Get("Transfer-Encoding")), "chunked") {
		return strings.HasPrefix(contentType, "text/") && !strings.Contains(contentType, "html")
	}
	return false
}

// Unwrap returns the underlying ResponseWriter for http.ResponseController.
func (rw *redactorWriter) Unwrap() http.ResponseWriter {
	return rw.underlying
}

// CredentialLeakMiddleware returns middleware that scans response bodies for
// credential leaks and redacts them before sending to the client.
func CredentialLeakMiddleware(scanner *CredentialScanner) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			rw := newRedactorWriter(w, scanner, func(leak LeakEvent) {
				slog.Warn("credential leak detected and redacted",
					"pattern", leak.PatternName,
					"line", leak.LineNumber,
					"path", r.URL.Path,
					"method", r.Method,
				)
			})
			next.ServeHTTP(rw, r)
			if !rw.wrote {
				rw.flush()
			}
		})
	}
}

// ScanResponse is a helper to scan an http.Response body for credential leaks.
// It reads, scans, and replaces the body.
func ScanResponse(resp *http.Response, scanner *CredentialScanner) ([]LeakEvent, error) {
	if resp == nil || resp.Body == nil {
		return nil, nil
	}
	body, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil {
		return nil, err
	}
	result := scanner.ScanBytes(body)
	resp.Body = io.NopCloser(bytes.NewBufferString(result.RedactedBody))
	return result.Leaks, nil
}

// ScanJSONResponse is a helper that scans a JSON-encoded http.Response body,
// redacting any detected credentials while preserving valid JSON structure.
func ScanJSONResponse(resp *http.Response, scanner *CredentialScanner) ([]LeakEvent, error) {
	if resp == nil || resp.Body == nil {
		return nil, nil
	}
	body, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil {
		return nil, err
	}

	// First pass: scan raw bytes.
	rawResult := scanner.ScanBytes(body)

	// Second pass: try to parse as JSON to redact string values.
	var jsonData interface{}
	if json.Unmarshal(body, &jsonData) == nil {
		redacted := scanJSONValue(jsonData, scanner)
		redactedBytes, err := json.Marshal(redacted)
		if err == nil {
			resp.Body = io.NopCloser(bytes.NewBuffer(redactedBytes))
			return rawResult.Leaks, nil
		}
	}

	resp.Body = io.NopCloser(bytes.NewBufferString(rawResult.RedactedBody))
	return rawResult.Leaks, nil
}

func scanJSONValue(v interface{}, scanner *CredentialScanner) interface{} {
	switch val := v.(type) {
	case map[string]interface{}:
		for k, child := range val {
			val[k] = scanJSONValue(child, scanner)
		}
	case []interface{}:
		for i, child := range val {
			val[i] = scanJSONValue(child, scanner)
		}
	case string:
		result := scanner.ScanString(val)
		return result.RedactedBody
	}
	return v
}
