package router

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/vigilagent/vigilagent/internal/auth"
	"github.com/vigilagent/vigilagent/internal/config"
	mw "github.com/vigilagent/vigilagent/internal/middleware"
)

// recordingAuditSink captures the events the route-level audit middleware
// emits. It replaces the DB-backed logger, which a unit test cannot run.
type recordingAuditSink struct {
	mu     sync.Mutex
	events []mw.AuditEvent
}

func (s *recordingAuditSink) Log(_ context.Context, event mw.AuditEvent) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.events = append(s.events, event)
}

func (s *recordingAuditSink) snapshot() []mw.AuditEvent {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]mw.AuditEvent(nil), s.events...)
}

// newAuditedTestRouter assembles the real route table (setupRoutes) on a bare
// mux so middleware order can be asserted end-to-end without a database.
func newAuditedTestRouter(t *testing.T, sink mw.AuditEventLogger) *Router {
	t.Helper()

	r := &Router{
		Mux: chi.NewMux(),
		auth: auth.NewJWT(&config.AuthConfig{
			JWTSecret:     "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
			JWTExpiration: time.Hour,
		}),
	}
	r.initSecurityDependencies()
	r.initHandlers()
	r.auditSinkOverride = sink
	r.setupRoutes()
	return r
}

// (c) Audit must be mounted inside the protected group, after auth, so the row
// carries the authenticated user. Mounted globally the claims are not set yet
// and every row was written with an empty user_id.
func TestAuditWiring_ProtectedRequestRecordsUserID(t *testing.T) {
	sink := &recordingAuditSink{}
	r := newAuditedTestRouter(t, sink)

	token, err := r.auth.GenerateToken("user-audited", "audited@example.com", "user", "")
	if err != nil {
		t.Fatalf("GenerateToken: %v", err)
	}

	req := httptest.NewRequest("POST", "/api/v1/auth/logout", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("logout status = %d, want 200 (body %s)", w.Code, w.Body.String())
	}

	events := sink.snapshot()
	if len(events) != 1 {
		t.Fatalf("expected exactly 1 audit event for one state-changing request, got %d: %+v", len(events), events)
	}
	if events[0].UserID != "user-audited" {
		t.Errorf("audit user_id = %q, want user-audited", events[0].UserID)
	}
	if events[0].Action != "POST /api/v1/auth/logout" {
		t.Errorf("audit action = %q", events[0].Action)
	}
}

// No double audit: an unauthenticated state-changing request on an auth route
// still produces one row (and only one), without a user.
func TestAuditWiring_LoginIsAuditedOnceWithoutUser(t *testing.T) {
	sink := &recordingAuditSink{}
	r := newAuditedTestRouter(t, sink)

	req := httptest.NewRequest("POST", "/api/v1/auth/register", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	events := sink.snapshot()
	if len(events) != 1 {
		t.Fatalf("expected exactly 1 audit event for register, got %d: %+v", len(events), events)
	}
	if events[0].UserID != "" {
		t.Errorf("unauthenticated audit row must not carry a user, got %q", events[0].UserID)
	}
}

// A request rejected by auth never reaches the protected audit middleware, so
// it cannot be recorded as a successful authenticated action.
func TestAuditWiring_UnauthenticatedProtectedRequestNotAudited(t *testing.T) {
	sink := &recordingAuditSink{}
	r := newAuditedTestRouter(t, sink)

	req := httptest.NewRequest("POST", "/api/v1/projects", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if w.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", w.Code)
	}
	if events := sink.snapshot(); len(events) != 0 {
		t.Errorf("unauthenticated request must not produce an authenticated audit row, got %+v", events)
	}
}

// Read-only requests are not audited (unchanged behaviour).
func TestAuditWiring_GetIsNotAudited(t *testing.T) {
	sink := &recordingAuditSink{}
	r := newAuditedTestRouter(t, sink)

	r.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/api/v1/health", nil))

	if events := sink.snapshot(); len(events) != 0 {
		t.Errorf("GET must not be audited, got %+v", events)
	}
}
