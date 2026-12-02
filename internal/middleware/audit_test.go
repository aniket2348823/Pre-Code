package middleware

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/vigilagent/vigilagent/internal/auth"
)

// Non-UUID principals are real (the opt-in "local-dev" dev key, service
// accounts). Inserting them raw failed the whole audit row with SQLSTATE
// 22P02, so those events vanished from the trail.
func TestAuditUserID_NormalisesNonUUIDPrincipals(t *testing.T) {
	const validUUID = "3f0c1d2e-4b5a-4c6d-8e7f-9a0b1c2d3e4f"

	if got, detail := auditUserID(validUUID); got != validUUID || detail != "" {
		t.Fatalf("uuid principal must pass through: got=%q detail=%q", got, detail)
	}
	if got, detail := auditUserID(""); got != "" || detail != "" {
		t.Fatalf("empty principal stays empty: got=%q detail=%q", got, detail)
	}

	got, detail := auditUserID("local-dev")
	if got != "" {
		t.Fatalf("non-uuid principal must not reach the uuid column, got %q", got)
	}
	if detail != `{"principal":"local-dev"}` {
		t.Fatalf("principal must be preserved as valid JSON detail, got %q", detail)
	}

	// The detail must stay parseable JSON so auditors can query it.
	var parsed map[string]string
	if err := json.Unmarshal([]byte(detail), &parsed); err != nil {
		t.Fatalf("detail is not valid JSON: %v", err)
	}
	if parsed["principal"] != "local-dev" {
		t.Fatalf("principal lost: %v", parsed)
	}

	// A quote in the principal must not produce broken JSON.
	_, quoted := auditUserID(`we"ird`)
	var q map[string]string
	if err := json.Unmarshal([]byte(quoted), &q); err != nil {
		t.Fatalf("quoted principal produced invalid JSON %q: %v", quoted, err)
	}
}

// An SSE handler behind the audit middleware type-asserts on http.Flusher.
// If the recorder hides it, streaming silently degrades to a 500.
func TestAuditStatusRecorderKeepsFlusher(t *testing.T) {
	rec := httptest.NewRecorder()
	w := &auditStatusRecorder{ResponseWriter: rec}

	f, ok := any(w).(http.Flusher)
	if !ok {
		t.Fatal("auditStatusRecorder must implement http.Flusher")
	}

	f.Flush()

	if !rec.Flushed {
		t.Fatal("Flush did not reach the underlying ResponseWriter")
	}
	if got := any(w).(interface{ Unwrap() http.ResponseWriter }).Unwrap(); got != rec {
		t.Fatal("Unwrap must return the underlying ResponseWriter")
	}
}

// Audit rows are only attributable if the middleware sees the claims the auth
// middleware put in the context — i.e. it must be mounted after auth.
func TestAuditMiddlewareRecordsAuthenticatedUserID(t *testing.T) {
	var events []AuditEvent
	logger := &mockAuditLogger{onLog: func(e AuditEvent) { events = append(events, e) }}

	handler := AuditMiddleware(logger)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusCreated)
	}))

	req := httptest.NewRequest("POST", "/api/v1/projects", nil)
	req.Header.Set("User-Agent", "audit-test")
	req = req.WithContext(auth.ContextWithClaims(req.Context(), &auth.Claims{UserID: "user-42"}))

	handler.ServeHTTP(httptest.NewRecorder(), req)

	if len(events) != 1 {
		t.Fatalf("expected exactly 1 audit event, got %d", len(events))
	}
	if events[0].UserID != "user-42" {
		t.Errorf("audit event user_id = %q, want user-42", events[0].UserID)
	}
	if events[0].Action != "POST /api/v1/projects" {
		t.Errorf("audit action = %q", events[0].Action)
	}
	if events[0].Status != "success" {
		t.Errorf("audit status = %q, want success", events[0].Status)
	}
}

// Without claims (only possible for the unauthenticated auth endpoints) the
// row must still be written, just without a user.
func TestAuditMiddlewareUnauthenticatedRowHasNoUser(t *testing.T) {
	var events []AuditEvent
	logger := &mockAuditLogger{onLog: func(e AuditEvent) { events = append(events, e) }}

	handler := AuditMiddleware(logger)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("POST", "/api/v1/auth/login", nil))

	if len(events) != 1 {
		t.Fatalf("expected exactly 1 audit event, got %d", len(events))
	}
	if events[0].UserID != "" {
		t.Errorf("unauthenticated audit row must not invent a user, got %q", events[0].UserID)
	}
}

// A nil sink must not panic and must not audit (mounting is conditional, but
// the guard keeps a nil *AuditLogger from taking the process down).
func TestAuditMiddlewareNilLoggerIsNoop(t *testing.T) {
	var called bool
	handler := AuditMiddleware(nil)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		w.WriteHeader(http.StatusOK)
	}))

	handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("POST", "/api/v1/projects", nil))
	if !called {
		t.Fatal("request must still reach the handler when auditing is disabled")
	}
}

// A logger with no database must degrade to a log line instead of panicking in
// the background goroutine.
func TestAuditLoggerNilPoolDoesNotPanic(t *testing.T) {
	logger := NewAuditLogger(nil)
	logger.Log(t.Context(), AuditEvent{UserID: "user-1", Action: "POST /x"})
	logger.LogAuthEvent(t.Context(), "user-1", "logout", "127.0.0.1", "test")
}
