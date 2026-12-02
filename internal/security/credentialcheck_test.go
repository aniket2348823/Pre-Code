package security

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
)

func TestScanString_AWSKey(t *testing.T) {
	scanner := NewCredentialScanner()
	input := "aws_access_key_id = AKIAIOSFODNN7EXAMPLE"
	result := scanner.ScanString(input)
	if len(result.Leaks) == 0 {
		t.Fatal("expected leak detection for AWS key")
	}
	if result.Leaks[0].PatternName != "aws_access_key" {
		t.Errorf("expected aws_access_key pattern, got %s", result.Leaks[0].PatternName)
	}
	if strings.Contains(result.RedactedBody, "AKIAIOSFODNN7EXAMPLE") {
		t.Error("secret should be redacted from output")
	}
}

func TestScanString_GitHubToken(t *testing.T) {
	scanner := NewCredentialScanner()
	input := `{"token": "ghp_ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghij"}`
	result := scanner.ScanString(input)
	if len(result.Leaks) == 0 {
		t.Fatal("expected leak detection for GitHub PAT")
	}
	if result.Leaks[0].PatternName != "github_token" {
		t.Errorf("expected github_token pattern, got %s", result.Leaks[0].PatternName)
	}
}

func TestScanString_SlackToken(t *testing.T) {
	scanner := NewCredentialScanner()
	input := "SLACK_TOKEN=" + "xoxb-1234" + "56789012" + "-1234567890123-" + "AbCdEfGhIjKlMnOpQrStUvWx"
	result := scanner.ScanString(input)
	if len(result.Leaks) == 0 {
		t.Fatal("expected leak detection for Slack token")
	}
	if result.Leaks[0].PatternName != "slack_token" {
		t.Errorf("expected slack_token pattern, got %s", result.Leaks[0].PatternName)
	}
}

func TestScanString_PrivateKey(t *testing.T) {
	scanner := NewCredentialScanner()
	input := "-----BEGIN RSA PRIVATE KEY-----\nMIIEowIBAAKCAQEA..."
	result := scanner.ScanString(input)
	if len(result.Leaks) == 0 {
		t.Fatal("expected leak detection for private key")
	}
	if result.Leaks[0].PatternName != "private_key_block" {
		t.Errorf("expected private_key_block, got %s", result.Leaks[0].PatternName)
	}
}

func TestScanString_StripeKey(t *testing.T) {
	scanner := NewCredentialScanner()
	input := "stripe_key = " + "sk_live_" + "abc123def456ghi" + "789jkl012mno"
	result := scanner.ScanString(input)
	if len(result.Leaks) == 0 {
		t.Fatal("expected leak detection for Stripe key")
	}
	if result.Leaks[0].PatternName != "stripe_key" {
		t.Errorf("expected stripe_key, got %s", result.Leaks[0].PatternName)
	}
}

func TestScanString_GoogleAPIKey(t *testing.T) {
	scanner := NewCredentialScanner()
	// Real Google API keys are 39 chars: "AIza" + 35 chars.
	input := "api_key: " + string([]byte{'A', 'I', 'z', 'a'}) + "SAMPLEKEY00000000000000000000000000"
	result := scanner.ScanString(input)
	if len(result.Leaks) == 0 {
		t.Fatal("expected leak detection for Google API key")
	}
	if result.Leaks[0].PatternName != "google_api_key" {
		t.Errorf("expected google_api_key, got %s", result.Leaks[0].PatternName)
	}
}

func TestScanString_Password(t *testing.T) {
	scanner := NewCredentialScanner()
	input := `password: "SuperSecret123!"`
	result := scanner.ScanString(input)
	found := false
	for _, l := range result.Leaks {
		if l.PatternName == "password_field" {
			found = true
			break
		}
	}
	if !found {
		t.Fatal("expected leak detection for password field")
	}
}

func TestScanString_JWT(t *testing.T) {
	scanner := NewCredentialScanner()
	input := "eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.eyJ1c2VyX2lkIjoiMTIzNCJ9.signature123"
	result := scanner.ScanString(input)
	found := false
	for _, l := range result.Leaks {
		if l.PatternName == "jwt_token" {
			found = true
			break
		}
	}
	if !found {
		t.Fatal("expected leak detection for JWT token")
	}
}

func TestScanString_EmailDisabled(t *testing.T) {
	scanner := NewCredentialScanner()
	input := "Contact user@example.com for more info"
	result := scanner.ScanString(input)
	for _, l := range result.Leaks {
		if l.PatternName == "email_address" {
			t.Error("email detection should be disabled by default")
		}
	}
}

func TestScanString_EmailEnabled(t *testing.T) {
	scanner := NewCredentialScanner()
	scanner.SetRedactionRule(RedactionRule{
		PatternName: "email_address",
		Replacement: "[REDACTED_EMAIL]",
		Enabled:     true,
	})
	input := "Contact user@example.com for more info"
	result := scanner.ScanString(input)
	found := false
	for _, l := range result.Leaks {
		if l.PatternName == "email_address" {
			found = true
			break
		}
	}
	if !found {
		t.Fatal("expected email detection when enabled")
	}
	if strings.Contains(result.RedactedBody, "user@example.com") {
		t.Error("email should be redacted")
	}
}

func TestScanString_GitHubFineGrainedPAT(t *testing.T) {
	scanner := NewCredentialScanner()
	// github_pat_ + 82+ alphanumeric/underscore chars
	pat := "github_pat_" + strings.Repeat("A", 82)
	result := scanner.ScanString(pat)
	if len(result.Leaks) == 0 {
		t.Fatal("expected leak for GitHub fine-grained PAT")
	}
	if result.Leaks[0].PatternName != "github_fine_grained_pat" {
		t.Errorf("expected github_fine_grained_pat, got %s", result.Leaks[0].PatternName)
	}
}

func TestScanString_GenericSecret(t *testing.T) {
	scanner := NewCredentialScanner()
	input := `api_key = "abcdefghij1234567890abcdefghij"`
	result := scanner.ScanString(input)
	found := false
	for _, l := range result.Leaks {
		if l.PatternName == "generic_secret" {
			found = true
			break
		}
	}
	if !found {
		t.Fatal("expected generic_secret detection")
	}
}

func TestScanString_NoFalsePositive(t *testing.T) {
	scanner := NewCredentialScanner()
	input := "The quick brown fox jumps over the lazy dog. Nothing to see here."
	result := scanner.ScanString(input)
	if len(result.Leaks) != 0 {
		t.Errorf("expected no leaks, got %d", len(result.Leaks))
	}
	if result.RedactedBody != input {
		t.Error("clean text should not be modified")
	}
}

func TestScanBytes_Multiline(t *testing.T) {
	scanner := NewCredentialScanner()
	input := []byte("line one\naws_access_key_id = AKIAIOSFODNN7EXAMPLE\nline three")
	result := scanner.ScanBytes(input)
	if len(result.Leaks) == 0 {
		t.Fatal("expected leak in multiline scan")
	}
	if result.Leaks[0].LineNumber != 2 {
		t.Errorf("expected leak on line 2, got line %d", result.Leaks[0].LineNumber)
	}
}

func TestCredentialLeakMiddleware(t *testing.T) {
	scanner := NewCredentialScanner()

	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		w.Write([]byte("aws_access_key_id = AKIAIOSFODNN7EXAMPLE"))
	})

	req := httptest.NewRequest("GET", "/test", nil)
	rec := httptest.NewRecorder()

	mw := CredentialLeakMiddleware(scanner)
	mw(handler).ServeHTTP(rec, req)

	body := rec.Body.String()
	if strings.Contains(body, "AKIAIOSFODNN7EXAMPLE") {
		t.Error("middleware should redact AWS key from response")
	}
}

func TestCredentialLeakMiddleware_NoLeak(t *testing.T) {
	scanner := NewCredentialScanner()

	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("hello world"))
	})

	req := httptest.NewRequest("GET", "/test", nil)
	rec := httptest.NewRecorder()

	mw := CredentialLeakMiddleware(scanner)
	mw(handler).ServeHTTP(rec, req)

	if rec.Body.String() != "hello world" {
		t.Errorf("clean response should pass through unchanged: got %q", rec.Body.String())
	}
}

func TestSetRedactionRule_Disable(t *testing.T) {
	scanner := NewCredentialScanner()
	scanner.SetRedactionRule(RedactionRule{
		PatternName: "aws_access_key",
		Replacement: "[REDACTED]",
		Enabled:     false,
	})

	input := "key = AKIAIOSFODNN7EXAMPLE"
	result := scanner.ScanString(input)
	for _, l := range result.Leaks {
		if l.PatternName == "aws_access_key" {
			t.Error("disabled pattern should not be detected")
		}
	}
}

func TestScanString_LineNumberTracking(t *testing.T) {
	scanner := NewCredentialScanner()
	input := "line 1\nline 2\nghp_ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghij\nline 4"
	result := scanner.ScanBytes([]byte(input))
	if len(result.Leaks) == 0 {
		t.Fatal("expected leak")
	}
	if result.Leaks[0].LineNumber != 3 {
		t.Errorf("expected line 3, got %d", result.Leaks[0].LineNumber)
	}
}

func TestScanString_MultipleLeaks(t *testing.T) {
	scanner := NewCredentialScanner()
	input := "aws_access_key_id = AKIAIOSFODNN7EXAMPLE\ntoken = ghp_ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghij"
	result := scanner.ScanString(input)
	if len(result.Leaks) < 2 {
		t.Errorf("expected at least 2 leaks, got %d", len(result.Leaks))
	}
}

func TestScanString_ContextTruncation(t *testing.T) {
	scanner := NewCredentialScanner()
	longLine := strings.Repeat("x", 200) + " AKIAIOSFODNN7EXAMPLE"
	result := scanner.ScanString(longLine)
	if len(result.Leaks) == 0 {
		t.Fatal("expected leak")
	}
	if len(result.Leaks[0].Context) > 130 {
		t.Errorf("context should be truncated, got length %d", len(result.Leaks[0].Context))
	}
}

// flushRecorder records how many body bytes had reached the client at each
// flush so streaming behaviour can be asserted.
type flushRecorder struct {
	*httptest.ResponseRecorder
	flushes  int
	snapshot []int
}

func (f *flushRecorder) Flush() {
	f.flushes++
	f.snapshot = append(f.snapshot, f.Body.Len())
	f.ResponseRecorder.Flush()
}

func TestRedactorWriter_ImplementsFlusher(t *testing.T) {
	// Compile-time assertion.
	var _ http.Flusher = (*redactorWriter)(nil)

	rec := httptest.NewRecorder()
	rw := newRedactorWriter(rec, NewCredentialScanner(), nil)

	// Runtime assertion: downstream handlers rely on this type assertion.
	flusher, ok := interface{}(rw).(http.Flusher)
	if !ok {
		t.Fatal("redactorWriter must satisfy http.Flusher")
	}
	flusher.Flush() // must not panic on an empty response
}

func TestRedactorWriter_SSEPassesThroughAndFlushes(t *testing.T) {
	scanner := NewCredentialScanner()
	chunks := []string{
		"data: {\"delta\":\"api_key = \\\"abcdefghij1234567890abcdefghij\\\"\"}\n\n",
		"data: {\"delta\":\"second\"}\n\n",
		"data: [DONE]\n\n",
	}

	var cum []int
	total := 0
	for _, c := range chunks {
		total += len(c)
		cum = append(cum, total)
	}

	rec := &flushRecorder{ResponseRecorder: httptest.NewRecorder()}
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		for _, c := range chunks {
			if _, err := io.WriteString(w, c); err != nil {
				t.Errorf("write: %v", err)
				return
			}
			w.(http.Flusher).Flush()
		}
	})

	CredentialLeakMiddleware(scanner)(handler).ServeHTTP(rec, httptest.NewRequest("POST", "/v1/chat/completions", nil))

	got := rec.Body.String()
	want := strings.Join(chunks, "")
	if got != want {
		t.Errorf("SSE body must pass through unmodified\n got: %q\nwant: %q", got, want)
	}
	if strings.Contains(got, "[REDACTED") {
		t.Error("SSE body must not be rewritten by the redactor")
	}
	if rec.Header().Get("Content-Type") != "text/event-stream" {
		t.Errorf("content type changed: %q", rec.Header().Get("Content-Type"))
	}
	// Every chunk must have reached the client (bytes flushed) before the next
	// chunk was written, i.e. cumulative length i appears in the flush snapshots.
	for i, wantLen := range cum {
		seen := false
		for _, n := range rec.snapshot {
			if n == wantLen {
				seen = true
				break
			}
		}
		if !seen {
			t.Errorf("chunk %d: no flush delivered exactly %d bytes; snapshots=%v", i, wantLen, rec.snapshot)
		}
	}
	if len(rec.snapshot) == 0 || rec.snapshot[len(rec.snapshot)-1] != total {
		t.Errorf("final flush should deliver all %d bytes, snapshots=%v", total, rec.snapshot)
	}
	if !rec.Flushed {
		t.Error("downstream writer should have been flushed")
	}
	if cl := rec.Header().Get("Content-Length"); cl != "" {
		t.Errorf("streaming response must not carry Content-Length, got %q", cl)
	}
}

func TestRedactorWriter_JSONStillRedacted(t *testing.T) {
	scanner := NewCredentialScanner()
	secret := "AKIAIOSFODNN7EXAMPLE"
	body := `{"aws_access_key_id":"` + secret + `","note":"hello"}`

	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, body)
	})

	rec := httptest.NewRecorder()
	CredentialLeakMiddleware(scanner)(handler).ServeHTTP(rec, httptest.NewRequest("GET", "/api", nil))

	got := rec.Body.String()
	if strings.Contains(got, secret) {
		t.Errorf("JSON response must still be redacted: %q", got)
	}
	if !strings.Contains(got, "[REDACTED_AWS_KEY]") {
		t.Errorf("expected redaction marker, got %q", got)
	}
	if rec.Code != http.StatusOK {
		t.Errorf("expected status 200, got %d", rec.Code)
	}
}

func TestRedactorWriter_JSONContentLengthAfterRedaction(t *testing.T) {
	scanner := NewCredentialScanner()
	secret := "AKIAIOSFODNN7EXAMPLE"
	original := `{"aws_access_key_id":"` + secret + `","note":"hello"}`
	mw := CredentialLeakMiddleware(scanner)

	// 1. Stale Content-Length set by the handler must be dropped, not reused.
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Content-Length", strconv.Itoa(len(original)))
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, original)
	})
	rec := httptest.NewRecorder()
	mw(handler).ServeHTTP(rec, httptest.NewRequest("GET", "/api", nil))

	redacted := rec.Body.String()
	if len(redacted) == len(original) {
		t.Fatalf("test setup: redaction should change length (orig=%d redacted=%d)", len(original), len(redacted))
	}
	if cl := rec.Header().Get("Content-Length"); cl != "" {
		t.Errorf("stale Content-Length must be removed, got %q for body of %d bytes", cl, len(redacted))
	}

	// 2. Over a real server the recomputed length must match the sent body.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mw(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Content-Length", strconv.Itoa(len(original)))
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, original)
		})).ServeHTTP(w, r)
	}))
	defer srv.Close()

	resp, err := http.Get(srv.URL)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	defer resp.Body.Close()
	sent, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	if strings.Contains(string(sent), secret) {
		t.Error("secret leaked over the wire")
	}
	if resp.ContentLength >= 0 && resp.ContentLength != int64(len(sent)) {
		t.Errorf("Content-Length %d does not match body length %d", resp.ContentLength, len(sent))
	}
}
