package security

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

// countingRecorder records how many body bytes reached the client, so a test
// can tell "buffered until the handler returned" from "streamed at the cap".
type countingRecorder struct {
	*httptest.ResponseRecorder
	written int
}

func (c *countingRecorder) Write(b []byte) (int, error) {
	n, err := c.ResponseRecorder.Write(b)
	c.written += n
	return n, err
}

// An oversized non-streaming body must not be buffered in full: once the cap is
// hit, what is buffered is redacted and committed, the rest passes through and
// the response is marked as truncated.
func TestRedactorWriter_OversizedBodyIsBounded(t *testing.T) {
	scanner := NewCredentialScanner()
	rec := &countingRecorder{ResponseRecorder: httptest.NewRecorder()}

	const secretPrefix = `{"aws_access_key_id":"AKIAIOSFODNN7EXAMPLE"}`
	const chunkSize = 1 << 20
	const chunks = 9 // 9 MiB > 8 MiB cap

	headSize := 0
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if _, err := io.WriteString(w, secretPrefix); err != nil {
			t.Errorf("write prefix: %v", err)
			return
		}
		chunk := bytes.Repeat([]byte("a"), chunkSize)
		for i := 0; i < chunks; i++ {
			if _, err := w.Write(chunk); err != nil {
				t.Errorf("write chunk %d: %v", i, err)
				return
			}
			// Bytes already sent downstream while the handler is still running
			// prove the buffer stopped growing at the cap.
			if headSize == 0 && rec.written > 0 {
				headSize = rec.written
			}
		}
	})

	CredentialLeakMiddleware(scanner)(handler).ServeHTTP(rec, httptest.NewRequest("GET", "/api/v1/export", nil))

	if headSize == 0 {
		t.Fatal("oversized body was buffered in full until the handler returned")
	}
	if headSize > maxBufferedResponse+2*chunkSize {
		t.Errorf("first flush committed %d bytes, expected roughly the %d cap", headSize, maxBufferedResponse)
	}

	if got := rec.Result().Header.Get(RedactionTruncatedHeader); got != "truncated" {
		t.Errorf("%s = %q, want \"truncated\"", RedactionTruncatedHeader, got)
	}

	body := rec.Body.Bytes()
	if bytes.Contains(body, []byte("AKIAIOSFODNN7EXAMPLE")) {
		t.Error("secret in the buffered prefix must still be redacted")
	}
	if !bytes.Contains(body, []byte("[REDACTED_AWS_KEY]")) {
		t.Error("expected redaction marker for the buffered prefix")
	}
	// The pass-through tail must actually reach the client: nothing is dropped
	// (only the redaction of the prefix changes the byte count).
	if want := chunks * chunkSize; len(body) < want {
		t.Errorf("body truncated on the wire: got %d bytes, want at least %d", len(body), want)
	}
	if maxWire := len(secretPrefix) + chunks*chunkSize; len(body) > maxWire {
		t.Errorf("body grew beyond what the handler wrote: got %d bytes, want at most %d", len(body), maxWire)
	}
}

// A body under the cap keeps the existing behaviour: fully redacted, no marker.
func TestRedactorWriter_UnderCapIsFullyRedacted(t *testing.T) {
	scanner := NewCredentialScanner()
	rec := httptest.NewRecorder()

	body := `{"aws_access_key_id":"AKIAIOSFODNN7EXAMPLE","note":"small"}`
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, body)
	})

	CredentialLeakMiddleware(scanner)(handler).ServeHTTP(rec, httptest.NewRequest("GET", "/api/v1/export", nil))

	if got := rec.Result().Header.Get(RedactionTruncatedHeader); got != "" {
		t.Errorf("small response must not be marked truncated, got %q", got)
	}
	if bytes.Contains(rec.Body.Bytes(), []byte("AKIAIOSFODNN7EXAMPLE")) {
		t.Error("secret must be redacted")
	}
}
