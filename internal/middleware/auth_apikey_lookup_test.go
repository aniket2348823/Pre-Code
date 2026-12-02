package middleware

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/vigilagent/vigilagent/internal/auth"
)

// --- fake query surface -----------------------------------------------------
//
// The API key middleware talks to PostgreSQL through apiKeyStore. These fakes
// implement just enough of pgx to observe the query shape (how many indexed
// lookups, whether the legacy bcrypt scan ran, how many rows were written)
// without a live database.

type fakeRow struct {
	err  error
	vals []any
}

func (r *fakeRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	return scanInto(dest, r.vals)
}

type fakeRows struct {
	data [][]any
	i    int
}

func (r *fakeRows) Close()                                       {}
func (r *fakeRows) Err() error                                   { return nil }
func (r *fakeRows) CommandTag() pgconn.CommandTag                { return pgconn.NewCommandTag("SELECT 0") }
func (r *fakeRows) FieldDescriptions() []pgconn.FieldDescription { return nil }
func (r *fakeRows) Next() bool                                   { r.i++; return r.i <= len(r.data) }
func (r *fakeRows) Values() ([]any, error)                       { return nil, nil }
func (r *fakeRows) RawValues() [][]byte                          { return nil }
func (r *fakeRows) Conn() *pgx.Conn                              { return nil }

func (r *fakeRows) Scan(dest ...any) error {
	if r.i < 1 || r.i > len(r.data) {
		return errors.New("fakeRows: Scan called without Next")
	}
	return scanInto(dest, r.data[r.i-1])
}

func scanInto(dest []any, vals []any) error {
	if len(dest) != len(vals) {
		return fmt.Errorf("fake: scan arity mismatch: %d dest, %d values", len(dest), len(vals))
	}
	for i := range dest {
		switch d := dest[i].(type) {
		case *string:
			v, ok := vals[i].(string)
			if !ok {
				return fmt.Errorf("fake: column %d is not a string", i)
			}
			*d = v
		case *bool:
			v, ok := vals[i].(bool)
			if !ok {
				return fmt.Errorf("fake: column %d is not a bool", i)
			}
			*d = v
		case **time.Time:
			v, ok := vals[i].(*time.Time)
			if !ok {
				return fmt.Errorf("fake: column %d is not a *time.Time", i)
			}
			*d = v
		case *[]string:
			v, ok := vals[i].([]string)
			if !ok {
				return fmt.Errorf("fake: column %d is not []string", i)
			}
			*d = v
		default:
			return fmt.Errorf("fake: unsupported scan target %T", dest[i])
		}
	}
	return nil
}

// fakeKeyStore emulates the three api_keys queries the middleware issues plus
// the schema bootstrap, and records every interaction.
type fakeKeyStore struct {
	mu sync.Mutex

	ddl          []string
	lookupCalls  int
	lookupArgs   []any
	lookupSQL    []string
	legacySQL    []string // multi-row scans (the expensive path)
	rotationSQL  []string
	rotationArgs []any
	backfills    []any

	lookupRow  *apiKeyRow
	pending    bool
	legacyRows []apiKeyRow
	// rotatedAt maps rotation_token_hash -> rotated_at; the fake enforces the
	// grace window from the $2 interval argument exactly like PostgreSQL would.
	rotatedAt  map[string]time.Time
	rotatedRow apiKeyRow
	role       string
}

func (s *fakeKeyStore) Query(_ context.Context, sql string, _ ...any) (pgx.Rows, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !strings.Contains(sql, "api_keys") {
		return &fakeRows{}, nil
	}
	s.legacySQL = append(s.legacySQL, sql)
	var data [][]any
	for _, r := range s.legacyRows {
		data = append(data, []any{r.id, r.userID, r.keyHash, r.isActive, r.expires, r.scopes})
	}
	return &fakeRows{data: data}, nil
}

func (s *fakeKeyStore) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	s.mu.Lock()
	defer s.mu.Unlock()

	switch {
	case strings.Contains(sql, "key_lookup = $1"):
		s.lookupCalls++
		s.lookupArgs = args
		s.lookupSQL = append(s.lookupSQL, sql)
		if s.lookupRow == nil {
			// LEFT JOIN of an empty match: one row of NULLs + the pending flag.
			return &fakeRow{vals: []any{"", "", "", false, (*time.Time)(nil), []string{}, s.pending}}
		}
		r := *s.lookupRow
		return &fakeRow{vals: []any{r.id, r.userID, r.keyHash, r.isActive, r.expires, r.scopes, s.pending}}

	case strings.Contains(sql, "SELECT EXISTS"):
		return &fakeRow{vals: []any{s.pending}}

	case strings.Contains(sql, "rotation_token_hash"):
		s.rotationSQL = append(s.rotationSQL, sql)
		s.rotationArgs = args
		if len(args) != 2 {
			return &fakeRow{err: fmt.Errorf("fake: expected 2 args, got %d", len(args))}
		}
		token, _ := args[0].(string)
		interval, _ := args[1].(string)
		rotated, ok := s.rotatedAt[token]
		if !ok {
			return &fakeRow{err: pgx.ErrNoRows}
		}
		seconds, err := strconv.Atoi(strings.TrimSuffix(strings.TrimSpace(interval), " seconds"))
		if err != nil {
			return &fakeRow{err: fmt.Errorf("fake: bad interval %q", interval)}
		}
		if time.Since(rotated) > time.Duration(seconds)*time.Second {
			return &fakeRow{err: pgx.ErrNoRows} // outside the grace window
		}
		r := s.rotatedRow
		return &fakeRow{vals: []any{r.id, r.userID, r.isActive, r.expires, r.scopes}}

	case strings.Contains(sql, "SELECT role FROM users"):
		return &fakeRow{vals: []any{s.role}}

	default:
		return &fakeRow{err: fmt.Errorf("fake: unexpected QueryRow: %s", strings.TrimSpace(sql))}
	}
}

func (s *fakeKeyStore) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if strings.HasPrefix(strings.TrimSpace(strings.ToUpper(sql)), "ALTER TABLE") ||
		strings.HasPrefix(strings.TrimSpace(strings.ToUpper(sql)), "CREATE INDEX") {
		s.ddl = append(s.ddl, sql)
		return pgconn.NewCommandTag("OK"), nil
	}
	if strings.Contains(sql, "SET key_lookup = $1") {
		s.backfills = append(s.backfills, args...)
		return pgconn.NewCommandTag("UPDATE 1"), nil
	}
	return pgconn.NewCommandTag("UPDATE 0"), nil
}

func (s *fakeKeyStore) snapshot() (lookupCalls int, legacy int, ddl int, rotation int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lookupCalls, len(s.legacySQL), len(s.ddl), len(s.rotationSQL)
}

func newAPIKeyRequest(key string) *http.Request {
	req := httptest.NewRequest(http.MethodGet, "/api/v1/scans", nil)
	req.Header.Set("X-API-Key", key)
	req.RemoteAddr = "127.0.0.1:43210"
	return req
}

// --- (a) unknown key: one indexed lookup, no bcrypt scan --------------------

func TestFindAPIKey_UnknownKeyCostsOneIndexedLookup(t *testing.T) {
	store := &fakeKeyStore{pending: false, role: "user"}
	a := newAPIKeyAuthWithStore(store)

	compares := 0
	a.compare = func(string, string) bool { compares++; return false }

	claims, err := a.Authenticate(newAPIKeyRequest("va_junk0000000000000000000000000"))
	if !errors.Is(err, ErrInvalidAPIKey) {
		t.Fatalf("expected ErrInvalidAPIKey, got %v", err)
	}
	if claims != nil {
		t.Fatalf("expected nil claims, got %+v", claims)
	}

	lookupCalls, legacy, ddl, rotation := store.snapshot()
	if lookupCalls != 1 {
		t.Errorf("unknown key should issue exactly 1 indexed key_lookup query, got %d", lookupCalls)
	}
	if legacy != 0 {
		t.Errorf("unknown key must not trigger the legacy bcrypt scan, got %d scans", legacy)
	}
	if compares != 0 {
		t.Errorf("unknown key must not run bcrypt (legacy scan skipped), got %d compares", compares)
	}
	if rotation != 1 {
		t.Errorf("unknown key should fall through to exactly 1 rotation lookup, got %d", rotation)
	}
	if ddl != 3 {
		t.Errorf("expected 3 idempotent bootstrap statements, got %d", ddl)
	}
	store.mu.Lock()
	lookupSQL := strings.Join(store.lookupSQL, "\n")
	store.mu.Unlock()
	if !strings.Contains(lookupSQL, "key_lookup = $1") {
		t.Errorf("lookup must be an indexed equality on key_lookup, got:\n%s", lookupSQL)
	}
	if !strings.Contains(lookupSQL, "pending") {
		t.Errorf("lookup must report pending backfill rows, got:\n%s", lookupSQL)
	}

	// Second request must not re-run the DDL (sync-once bootstrap).
	if _, err := a.Authenticate(newAPIKeyRequest("va_junk0000000000000000000000001")); !errors.Is(err, ErrInvalidAPIKey) {
		t.Fatalf("expected ErrInvalidAPIKey, got %v", err)
	}
	if _, _, ddl2, _ := store.snapshot(); ddl2 != 3 {
		t.Errorf("bootstrap must run once, DDL executions went from 3 to %d", ddl2)
	}
}

func TestFindAPIKey_KnownKeyCostsOneBcryptCompare(t *testing.T) {
	svc := auth.NewAPIKeyService("va_")
	plaintext, hash, _, err := svc.GenerateKey()
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	row := apiKeyRow{
		id: "11111111-1111-1111-1111-111111111111", userID: "22222222-2222-2222-2222-222222222222",
		keyHash: hash, isActive: true, scopes: []string{"scan:read"},
	}
	store := &fakeKeyStore{lookupRow: &row, pending: false, role: "analyst"}
	a := newAPIKeyAuthWithStore(store)

	compares := 0
	a.compare = func(p, h string) bool {
		compares++
		return auth.NewAPIKeyService("").VerifyKey(p, h)
	}

	claims, err := a.Authenticate(newAPIKeyRequest(plaintext))
	if err != nil {
		t.Fatalf("expected authentication to succeed, got %v", err)
	}
	if claims == nil || claims.UserID != row.userID || claims.Role != "analyst" {
		t.Fatalf("unexpected claims: %+v", claims)
	}
	lookupCalls, legacy, _, _ := store.snapshot()
	if lookupCalls != 1 {
		t.Errorf("expected 1 indexed lookup, got %d", lookupCalls)
	}
	if legacy != 0 {
		t.Errorf("expected no legacy scan, got %d", legacy)
	}
	if compares != 1 {
		t.Errorf("expected exactly 1 bcrypt compare, got %d", compares)
	}
	// The indexed lookup must key off the deterministic digest, not the plaintext.
	if len(store.lookupArgs) != 1 || store.lookupArgs[0] != auth.SHA256Hash(plaintext) {
		t.Errorf("lookup should use HMAC-SHA256(plaintext), got %v", store.lookupArgs)
	}
}

// Lazy backfill: a row created before key_lookup existed must still
// authenticate via the legacy scan, and the successful request must write the
// lookup digest so the next request takes the indexed path.
func TestFindAPIKey_LegacyRowBackfilledOnSuccess(t *testing.T) {
	svc := auth.NewAPIKeyService("va_")
	plaintext, hash, _, err := svc.GenerateKey()
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	store := &fakeKeyStore{
		pending: true,
		legacyRows: []apiKeyRow{{
			id: "33333333-3333-3333-3333-333333333333", userID: "44444444-4444-4444-4444-444444444444",
			keyHash: hash, isActive: true, scopes: []string{"*"},
		}},
		role: "admin",
	}
	a := newAPIKeyAuthWithStore(store)

	claims, err := a.Authenticate(newAPIKeyRequest(plaintext))
	if err != nil {
		t.Fatalf("legacy row should authenticate, got %v", err)
	}
	if claims == nil || claims.Role != "admin" {
		t.Fatalf("unexpected claims: %+v", claims)
	}

	_, legacy, _, _ := store.snapshot()
	if legacy != 1 {
		t.Errorf("expected exactly 1 legacy scan, got %d", legacy)
	}
	store.mu.Lock()
	backfills := append([]any(nil), store.backfills...)
	store.mu.Unlock()
	if len(backfills) != 2 {
		t.Fatalf("expected 1 backfill exec (digest+id), got %v", backfills)
	}
	if backfills[0] != auth.SHA256Hash(plaintext) {
		t.Errorf("backfill digest = %v, want HMAC-SHA256(plaintext)", backfills[0])
	}
}

// --- (b) rotation grace window ---------------------------------------------

func TestRotationGrace_RejectedAfterWindow(t *testing.T) {
	svc := auth.NewAPIKeyService("va_")
	plaintext, _, _, err := svc.GenerateKey()
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	rotHash := auth.SHA256Hash(plaintext)

	store := &fakeKeyStore{
		pending: false,
		role:    "user",
		rotatedRow: apiKeyRow{
			id: "55555555-5555-5555-5555-555555555555", userID: "66666666-6666-6666-6666-666666666666",
			isActive: true, scopes: []string{"scan:read"},
		},
		rotatedAt: map[string]time.Time{rotHash: time.Now().Add(-30 * time.Minute)},
	}
	a := newAPIKeyAuthWithStore(store)
	a.SetRotationGrace(15 * time.Minute)

	claims, err := a.Authenticate(newAPIKeyRequest(plaintext))
	if !errors.Is(err, ErrInvalidAPIKey) {
		t.Fatalf("rotated key older than the grace window must be rejected, got err=%v claims=%+v", err, claims)
	}

	store.mu.Lock()
	sql := strings.Join(store.rotationSQL, "\n")
	args := append([]any(nil), store.rotationArgs...)
	store.mu.Unlock()

	if !strings.Contains(sql, "rotated_at > NOW() - $2::interval") {
		t.Errorf("rotation query must bound the grace window in SQL, got:\n%s", sql)
	}
	if !strings.Contains(sql, "is_active = TRUE") {
		t.Errorf("rotation query must require is_active = TRUE, got:\n%s", sql)
	}
	if len(args) != 2 || args[1] != "900 seconds" {
		t.Errorf("expected grace interval arg '900 seconds', got %v", args)
	}

	// Inside the window the same key is still accepted (feature preserved).
	store.mu.Lock()
	store.rotatedAt[rotHash] = time.Now().Add(-1 * time.Minute)
	store.mu.Unlock()

	claims, err = a.Authenticate(newAPIKeyRequest(plaintext))
	if err != nil {
		t.Fatalf("rotated key inside the grace window should authenticate, got %v", err)
	}
	if claims == nil || claims.UserID != "66666666-6666-6666-6666-666666666666" {
		t.Fatalf("unexpected claims: %+v", claims)
	}
}

func TestRotationGrace_DefaultsAndEnvOverride(t *testing.T) {
	t.Setenv(rotationGraceEnv, "")
	if got := NewAPIKeyAuth(nil).grace(); got != defaultRotationGrace {
		t.Errorf("default grace = %v, want %v", got, defaultRotationGrace)
	}

	t.Setenv(rotationGraceEnv, "1m30s")
	if got := NewAPIKeyAuth(nil).grace(); got != 90*time.Second {
		t.Errorf("env grace = %v, want 90s", got)
	}

	t.Setenv(rotationGraceEnv, "not-a-duration")
	if got := NewAPIKeyAuth(nil).grace(); got != defaultRotationGrace {
		t.Errorf("invalid env grace = %v, want default %v", got, defaultRotationGrace)
	}

	a := newAPIKeyAuthWithStore(&fakeKeyStore{})
	a.SetRotationGrace(time.Hour)
	if got := a.grace(); got != time.Hour {
		t.Errorf("SetRotationGrace = %v, want 1h", got)
	}
	a.SetRotationGrace(0)
	if got := a.grace(); got != defaultRotationGrace {
		t.Errorf("SetRotationGrace(0) = %v, want default", got)
	}
}

// --- (c) local-dev gating ---------------------------------------------------

func TestLocalDev_RequiresEnvOptInAndLoopback(t *testing.T) {
	tests := []struct {
		name       string
		env        string
		remoteAddr string
		allowDev   bool
		wantOK     bool
	}{
		{"enabled but no env opt-in", "", "127.0.0.1:5555", true, false},
		{"env opt-in but public peer", "true", "203.0.113.9:5555", true, false},
		{"env opt-in but empty peer", "true", "", true, false},
		{"env opt-in, IPv4 loopback", "true", "127.0.0.1:5555", true, true},
		{"env opt-in, IPv4 loopback range", "true", "127.42.0.9:5555", true, true},
		{"env opt-in, IPv6 loopback", "true", "[::1]:5555", true, true},
		{"env=1, IPv6 loopback", "1", "[::1]:5555", true, true},
		{"env=false, loopback", "false", "127.0.0.1:5555", true, false},
		{"bypass not enabled", "true", "127.0.0.1:5555", false, false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv(allowLocalDevEnv, tt.env)
			a := NewAPIKeyAuth(nil)
			if tt.allowDev {
				a.AllowLocalDev()
			}
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			req.Header.Set("Authorization", "Bearer "+localDevKey)
			req.RemoteAddr = tt.remoteAddr

			claims, err := a.Authenticate(req)
			if tt.wantOK {
				if err != nil || claims == nil {
					t.Fatalf("expected local-dev to authenticate, got claims=%+v err=%v", claims, err)
				}
				if claims.Role != "admin" || !claims.IsAPIKey {
					t.Errorf("unexpected claims: %+v", claims)
				}
				return
			}
			if err == nil {
				t.Fatalf("expected local-dev to be rejected, got claims=%+v", claims)
			}
			if claims != nil {
				t.Errorf("rejected request must not return claims, got %+v", claims)
			}
		})
	}
}

func TestIsLoopbackAddr(t *testing.T) {
	loopback := []string{"127.0.0.1:80", "127.255.255.254", "[::1]:443", "::1", "127.0.0.1"}
	for _, addr := range loopback {
		if !isLoopbackAddr(addr) {
			t.Errorf("isLoopbackAddr(%q) = false, want true", addr)
		}
	}
	notLoopback := []string{"", "10.0.0.1:80", "203.0.113.7", "::2", "localhost:80", "not-an-ip"}
	for _, addr := range notLoopback {
		if isLoopbackAddr(addr) {
			t.Errorf("isLoopbackAddr(%q) = true, want false", addr)
		}
	}
}
