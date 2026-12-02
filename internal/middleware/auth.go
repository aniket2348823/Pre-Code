package middleware

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/vigilagent/vigilagent/internal/auth"
	"github.com/vigilagent/vigilagent/internal/config"
	"github.com/vigilagent/vigilagent/internal/database"
	"github.com/vigilagent/vigilagent/pkg/response"
)

// --- API Key Authentication ---

// localDevKey is the literal API key the VS Code extension wizard stores when
// the user picks "Local development (no API key needed)".
const localDevKey = "local-dev"

const (
	// allowLocalDevEnv is the explicit opt-in required before the "local-dev"
	// bypass is honored. Without it the bypass is inert even when the server
	// enables it for a development build.
	allowLocalDevEnv = "VIGILAGENT_ALLOW_LOCAL_DEV"
	// rotationGraceEnv overrides the rotation grace window as a Go duration
	// (e.g. "15m", "1h").
	rotationGraceEnv = "VIGILAGENT_API_KEY_ROTATION_GRACE"
	// defaultRotationGrace keeps a rotated-out key usable for a bounded window
	// after rotation so in-flight clients can pick up the new key.
	defaultRotationGrace = 15 * time.Minute
)

// errNoKeyStore is returned when the middleware was built without a database
// handle (nil pool). Callers fail closed.
var errNoKeyStore = errors.New("api-key: no database handle configured")

// apiKeyStore is the subset of *database.Conn used to authenticate API keys.
// It exists so tests can inject a fake that observes query shape and row count.
type apiKeyStore interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// APIKeyAuth provides DB-backed API key authentication.
type APIKeyAuth struct {
	pool *database.Conn
	// store is the query surface. It is a.pool in production and a fake in
	// tests; keeping it separate lets the lookup strategy be exercised without
	// a live PostgreSQL.
	store apiKeyStore

	// allowLocalDev accepts the literal key "local-dev" without a DB lookup.
	// This backs the extension's "Local development (no API key needed)"
	// wizard option. It is only one of two gates: the environment must opt in
	// via VIGILAGENT_ALLOW_LOCAL_DEV=true AND the request must originate from a
	// loopback address (see localDevPermitted).
	allowLocalDev bool

	// rotationGrace bounds how long a rotated-out key remains valid.
	rotationGrace time.Duration

	// compare is the bcrypt verification used as the final, constant-time check.
	// It is auth.APIKeyService.VerifyKey in production; tests replace it to count
	// comparisons (bcrypt cost is deliberately expensive, so callers must not run
	// it once per stored row).
	compare func(plaintext, hash string) bool

	// lookup column bootstrap state. The DDL below is idempotent and applied
	// lazily on first use so no migration rewrite/ordering change is needed.
	schemaMu    sync.Mutex
	schemaTried time.Time
	lookupReady bool
	schemaErr   error
}

// NewAPIKeyAuth creates a new API key auth middleware.
func NewAPIKeyAuth(pool *database.Conn) *APIKeyAuth {
	a := &APIKeyAuth{
		pool:          pool,
		rotationGrace: rotationGraceFromEnv(),
	}
	if pool != nil {
		a.store = pool
	}
	return a
}

// newAPIKeyAuthWithStore builds a middleware over an explicit query surface.
// Used by tests to assert query shape/row counts without a live database.
func newAPIKeyAuthWithStore(store apiKeyStore) *APIKeyAuth {
	a := &APIKeyAuth{rotationGrace: rotationGraceFromEnv()}
	if c, ok := store.(*database.Conn); ok {
		a.pool = c
	}
	a.store = store
	return a
}

// AllowLocalDev enables the "local-dev" development key bypass. Enabling it is
// necessary but not sufficient: Authenticate additionally requires
// VIGILAGENT_ALLOW_LOCAL_DEV=true and a loopback RemoteAddr.
func (a *APIKeyAuth) AllowLocalDev() {
	a.allowLocalDev = true
}

// SetRotationGrace overrides how long a rotated-out key stays valid during the
// rotation grace window. A non-positive duration restores the default (15m).
// Configuration wiring lives in rotationGraceFromEnv so the middleware needs no
// new config field.
func (a *APIKeyAuth) SetRotationGrace(d time.Duration) {
	if d <= 0 {
		d = defaultRotationGrace
	}
	a.rotationGrace = d
}

// rotationGraceFromEnv reads VIGILAGENT_API_KEY_ROTATION_GRACE, defaulting to
// 15 minutes when unset or unparseable.
func rotationGraceFromEnv() time.Duration {
	if raw := strings.TrimSpace(os.Getenv(rotationGraceEnv)); raw != "" {
		if d, err := time.ParseDuration(raw); err == nil && d > 0 {
			return d
		}
		slog.Warn("api-key: ignoring invalid rotation grace", "env", rotationGraceEnv, "value", raw)
	}
	return defaultRotationGrace
}

// grace returns the configured grace window, never zero.
func (a *APIKeyAuth) grace() time.Duration {
	if a.rotationGrace <= 0 {
		return defaultRotationGrace
	}
	return a.rotationGrace
}

// localDevPermitted applies the two additional gates for the "local-dev" key:
// an explicit environment opt-in and a loopback peer.
func localDevPermitted(remoteAddr string) bool {
	v := strings.ToLower(strings.TrimSpace(os.Getenv(allowLocalDevEnv)))
	if v != "true" && v != "1" {
		return false
	}
	return isLoopbackAddr(remoteAddr)
}

// isLoopbackAddr reports whether remoteAddr (host:port, or a bare host) is a
// loopback peer: 127.0.0.0/8, ::1, or an IPv4-mapped loopback address.
func isLoopbackAddr(remoteAddr string) bool {
	host := strings.TrimSpace(remoteAddr)
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	ip := net.ParseIP(strings.Trim(host, "[]"))
	if ip == nil {
		return false
	}
	if ip4 := ip.To4(); ip4 != nil {
		return ip4[0] == 127
	}
	return ip.Equal(net.IPv6loopback)
}

// hashKey returns the plain SHA-256 hex digest of a key. Retained for test
// compatibility; the database stores bcrypt(SHA-256(plaintext)) via
// auth.APIKeyService.GenerateKey, so authentication uses bcrypt comparison
// (findAPIKeyByHash) rather than this digest.
func hashKey(plaintext string) string {
	h := sha256.Sum256([]byte(plaintext))
	return hex.EncodeToString(h[:])
}

// compareKey runs the constant-time bcrypt comparison of a presented key
// against a stored hash.
func (a *APIKeyAuth) compareKey(plaintext, hash string) bool {
	if a.compare != nil {
		return a.compare(plaintext, hash)
	}
	return auth.NewAPIKeyService("").VerifyKey(plaintext, hash)
}

// ensureLookupSchema adds the nullable key_lookup column and its indexes when
// absent. It is idempotent (ADD COLUMN IF NOT EXISTS / CREATE INDEX IF NOT
// EXISTS), runs at most once per 5 minutes, and degrades gracefully: if the DDL
// fails (e.g. the runtime role cannot ALTER the table) the middleware keeps the
// legacy bcrypt scan, so no feature is lost.
//
// The same objects are now created canonically by migration 000003. This
// idempotent bootstrap is retained as a defensive fallback for databases set
// up outside the migration runner (e.g. the 1-click Supabase script) and
// because the middleware test contract asserts these three statements.
func (a *APIKeyAuth) ensureLookupSchema(ctx context.Context) error {
	a.schemaMu.Lock()
	defer a.schemaMu.Unlock()

	if a.lookupReady {
		return nil
	}
	if !a.schemaTried.IsZero() && time.Since(a.schemaTried) < 5*time.Minute {
		return a.schemaErr
	}
	a.schemaTried = time.Now()

	if a.store == nil {
		a.schemaErr = errNoKeyStore
		return a.schemaErr
	}

	// The bootstrap must not be cancelled by the first caller's request, and a
	// stuck ALTER must not hold the request forever.
	ddlCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()

	statements := []string{
		`ALTER TABLE api_keys ADD COLUMN IF NOT EXISTS key_lookup VARCHAR(64)`,
		`CREATE INDEX IF NOT EXISTS idx_api_keys_key_lookup ON api_keys (key_lookup) WHERE key_lookup IS NOT NULL`,
		`CREATE INDEX IF NOT EXISTS idx_api_keys_key_lookup_pending ON api_keys (is_active) WHERE key_lookup IS NULL`,
	}
	for _, stmt := range statements {
		if _, err := a.store.Exec(ddlCtx, stmt); err != nil {
			a.schemaErr = err
			slog.Warn("api-key: key_lookup bootstrap failed, using legacy bcrypt scan", "error", err)
			return err
		}
	}
	a.schemaErr = nil
	a.lookupReady = true
	return nil
}

// disableLookup permanently falls back to the legacy scan for this process
// when the column turns out to be missing (schema drift after a successful DDL
// probe, e.g. a rollback in another environment).
func (a *APIKeyAuth) disableLookup(err error) {
	a.schemaMu.Lock()
	a.lookupReady = false
	a.schemaErr = err
	a.schemaTried = time.Now()
	a.schemaMu.Unlock()
}

// isUndefinedColumn reports PostgreSQL error 42703 (undefined_column).
func isUndefinedColumn(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "42703"
}

// findAPIKeyByHash resolves the stored key row for a presented plaintext key.
//
// Fast path: key_lookup = HMAC-SHA256(plaintext) (peppered, see
// auth.SHA256Hash) is an indexed equality lookup returning at most one row,
// followed by exactly one bcrypt verify as the authoritative check. A single
// round trip also reports whether any row still lacks a key_lookup value, so an
// unknown key costs one indexed query and no bcrypt. Rows created before the
// column existed (or by a writer that has not been taught the column) have
// key_lookup = NULL; they are found by the legacy scan, which only runs while
// such rows exist, and are backfilled on the successful request so every key
// converges on the fast path.
//
// Returns (rowFound, row, err); rowFound=false + nil means no match.
func (a *APIKeyAuth) findAPIKeyByHash(ctx context.Context, plaintext string) (bool, apiKeyRow, error) {
	store := a.store
	if store == nil {
		return false, apiKeyRow{}, errNoKeyStore
	}

	if err := a.ensureLookupSchema(ctx); err == nil {
		row, pending, err := a.lookupKey(ctx, store, auth.SHA256Hash(plaintext))
		switch {
		case err == nil && row != nil:
			// Final, constant-time verification against the bcrypt hash. The
			// lookup digest is only an index; bcrypt stays authoritative.
			if a.compareKey(plaintext, row.keyHash) {
				return true, *row, nil
			}
			return false, apiKeyRow{}, nil
		case err == nil:
			// Indexed miss. Authoritative when every row is backfilled.
			if !pending {
				return false, apiKeyRow{}, nil
			}
		case isUndefinedColumn(err):
			a.disableLookup(err)
		default:
			return false, apiKeyRow{}, err
		}
	}

	return a.legacyScan(ctx, store, plaintext)
}

// lookupKey runs the indexed equality lookup against key_lookup and reports
// whether unbackfilled rows remain. Both answers come from one statement so an
// unknown key never costs more than a single indexed round trip.
func (a *APIKeyAuth) lookupKey(ctx context.Context, store apiKeyStore, lookup string) (*apiKeyRow, bool, error) {
	var (
		id      string
		userID  string
		keyHash string
		active  bool
		expires *time.Time
		scopes  []string
		pending bool
	)
	err := store.QueryRow(ctx, `
		WITH m AS (
			SELECT id, user_id, key_hash, is_active, expires_at, scopes
			FROM api_keys
			WHERE key_lookup = $1 AND is_active = TRUE
			LIMIT 1
		), p AS (
			SELECT EXISTS (SELECT 1 FROM api_keys WHERE key_lookup IS NULL) AS pending
		)
		SELECT COALESCE(m.id::text, ''), COALESCE(m.user_id::text, ''),
		       COALESCE(m.key_hash, ''), COALESCE(m.is_active, FALSE),
		       m.expires_at, COALESCE(m.scopes, '[]'::jsonb), p.pending
		FROM p LEFT JOIN m ON TRUE
	`, lookup).Scan(&id, &userID, &keyHash, &active, &expires, &scopes, &pending)
	if err != nil {
		return nil, false, err
	}
	if id == "" {
		return nil, pending, nil
	}
	return &apiKeyRow{
		id:       id,
		userID:   userID,
		keyHash:  keyHash,
		isActive: active,
		expires:  expires,
		scopes:   scopes,
	}, pending, nil
}

// legacyScan bcrypt-compares the presented key against every candidate row.
//
// This is the original behaviour and is retained for keys created before the
// key_lookup column existed. It is scoped to rows with key_lookup IS NULL so
// the candidate set shrinks monotonically as keys are backfilled; only when the
// column is unavailable does it degrade to a full scan of active keys.
func (a *APIKeyAuth) legacyScan(ctx context.Context, store apiKeyStore, plaintext string) (bool, apiKeyRow, error) {
	query := `
		SELECT id, user_id, key_hash, is_active, expires_at, scopes
		FROM api_keys
		WHERE is_active = TRUE
	`
	a.schemaMu.Lock()
	ready := a.lookupReady
	a.schemaMu.Unlock()
	if ready {
		query = `
			SELECT id, user_id, key_hash, is_active, expires_at, scopes
			FROM api_keys
			WHERE is_active = TRUE AND key_lookup IS NULL
		`
	}

	rows, err := store.Query(ctx, query)
	if err != nil {
		return false, apiKeyRow{}, err
	}
	defer rows.Close()

	for rows.Next() {
		var row apiKeyRow
		if err := rows.Scan(&row.id, &row.userID, &row.keyHash, &row.isActive, &row.expires, &row.scopes); err != nil {
			return false, apiKeyRow{}, err
		}
		// Constant-time bcrypt comparison against the stored hash. The digest is
		// pre-hashed with SHA-256 before bcrypt by auth.GenerateKey; VerifyKey
		// recomputes that digest internally.
		if a.compareKey(plaintext, row.keyHash) {
			a.backfillLookup(ctx, store, row.id, plaintext, ready)
			return true, row, nil
		}
	}
	if err := rows.Err(); err != nil {
		return false, apiKeyRow{}, err
	}
	return false, apiKeyRow{}, nil
}

// backfillLookup writes the deterministic lookup digest for a key that was
// matched by the legacy scan, so the next request takes the indexed path.
// Best effort: a failure only means the next request scans again.
func (a *APIKeyAuth) backfillLookup(ctx context.Context, store apiKeyStore, id, plaintext string, columnExists bool) {
	if !columnExists {
		return
	}
	wCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	if _, err := store.Exec(wCtx,
		`UPDATE api_keys SET key_lookup = $1 WHERE id = $2 AND key_lookup IS NULL`,
		auth.SHA256Hash(plaintext), id,
	); err != nil {
		slog.Debug("api-key: key_lookup backfill failed", "error", err, "key_id", id)
	}
}

// apiKeyRow is the minimal set of columns needed to authenticate an API key.
type apiKeyRow struct {
	id       string
	userID   string
	keyHash  string
	isActive bool
	expires  *time.Time
	scopes   []string
}

// db returns the query surface, preferring an injected store (tests) and
// falling back to the pool handle.
func (a *APIKeyAuth) db() apiKeyStore {
	if a.store != nil {
		return a.store
	}
	if a.pool != nil {
		return a.pool
	}
	return nil
}

// Authenticate validates an API key and returns user claims.
// Returns nil, nil if no API key was presented.
// During rotation grace period, also accepts the old key via rotation_token_hash lookup.
func (a *APIKeyAuth) Authenticate(r *http.Request) (*auth.Claims, error) {
	plaintext := extractAPIKey(r)
	if plaintext == "" {
		return nil, nil
	}

	// Local-development mode: the extension's wizard stores the literal key
	// "local-dev" when "Local development (no API key needed)" is selected.
	// Accept it without a DB lookup only when the bypass was enabled AND the
	// environment explicitly opted in (VIGILAGENT_ALLOW_LOCAL_DEV=true) AND the
	// peer is loopback. Wildcard scope so the full extension surface
	// (scan/review/deep-analyze) is usable locally; the two extra gates keep a
	// default-configured non-production deployment from exposing admin to the
	// network.
	if plaintext == localDevKey {
		if !a.allowLocalDev {
			return nil, ErrInvalidAPIKey
		}
		if !localDevPermitted(r.RemoteAddr) {
			slog.Warn("api-key: local-dev key rejected (requires "+allowLocalDevEnv+"=true and a loopback peer)",
				"remote_addr", r.RemoteAddr)
			return nil, ErrInvalidAPIKey
		}
		slog.Debug("api-key: local development key accepted", "key", localDevKey)
		return &auth.Claims{
			UserID:   "local-dev",
			Email:    "local-dev@vigilagent",
			Role:     "admin",
			Scopes:   []string{"*"},
			IsAPIKey: true,
		}, nil
	}

	store := a.db()
	if store == nil {
		return nil, ErrInvalidAPIKey
	}

	// Resolve the key: one indexed key_lookup query + one bcrypt verify for
	// every key created since the lookup column exists, legacy scan otherwise.
	found, row, err := a.findAPIKeyByHash(r.Context(), plaintext)
	if err != nil {
		slog.Warn("api-key: lookup failed", "error", err)
		return nil, ErrInvalidAPIKey
	}

	id, userID, isActive, expires, scopes := row.id, row.userID, row.isActive, row.expires, row.scopes

	if !found {
		// Key hash not found — could be an old rotated key still valid during the
		// rotation grace window. The rotation token is stored as HMAC(SHA-256(plaintext));
		// compare directly. The window is enforced in SQL so a rotated row cannot
		// stay valid forever, and inactive rows are excluded.
		rotHash := auth.SHA256Hash(plaintext)
		rotQuery := `
			SELECT id, user_id, is_active, expires_at, scopes
			FROM api_keys
			WHERE rotation_token_hash = $1
			  AND rotated_at IS NOT NULL
			  AND rotated_at > NOW() - $2::interval
			  AND is_active = TRUE
		`
		grace := a.grace()
		err2 := store.QueryRow(r.Context(), rotQuery, rotHash,
			fmt.Sprintf("%d seconds", int64(grace/time.Second))).Scan(
			&id, &userID, &isActive, &expires, &scopes,
		)
		if err2 != nil {
			return nil, ErrInvalidAPIKey
		}
	}

	if !isActive {
		return nil, ErrInvalidAPIKey
	}

	if expires != nil && expires.Before(time.Now()) {
		return nil, ErrExpiredAPIKey
	}

	go func() {
		// Never let a background bookkeeping failure crash the process.
		defer func() {
			if r := recover(); r != nil {
				slog.Error("api-key: last_used_at update panicked", "panic", r)
			}
		}()
		// #nosec context_leak: background context for long-running startup/worker/lifecycle code - no request context exists here
		bgCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, _ = store.Exec(bgCtx, `UPDATE api_keys SET last_used_at = NOW() WHERE id = $1`, id)
	}()

	var role string
	err = store.QueryRow(r.Context(), `SELECT role FROM users WHERE id = $1`, userID).Scan(&role)
	if err != nil {
		// Fail closed: a DB error while resolving the role must not silently
		// downgrade (or widen) access. Return the error to reject the request.
		slog.Warn("api-key: failed to resolve user role", "error", err, "user_id", userID)
		return nil, err
	}

	return &auth.Claims{
		UserID:   userID,
		Email:    "",
		Role:     role,
		Scopes:   scopes,
		IsAPIKey: true,
	}, nil
}

var (
	ErrInvalidAPIKey = &APIKeyAuthError{"invalid or unknown API key"}
	ErrExpiredAPIKey = &APIKeyAuthError{"API key has expired"}
)

type APIKeyAuthError struct {
	msg string
}

func (e *APIKeyAuthError) Error() string { return e.msg }

func extractAPIKey(r *http.Request) string {
	if key := r.Header.Get("X-API-Key"); key != "" {
		return key
	}

	authHeader := r.Header.Get("Authorization")
	if authHeader != "" {
		parts := strings.SplitN(authHeader, " ", 2)
		if len(parts) == 2 && strings.EqualFold(parts[0], "Bearer") {
			token := parts[1]
			// API keys are marked by an underscore-containing prefix and are never
			// JWTs (which always contain '.'). This mirrors isAPIKeyRequest in
			// security.go and stays correct for any configured key prefix. The
			// literal "local-dev" development key is also an API key, not a JWT.
			if token == localDevKey || (strings.Contains(token, "_") && !strings.Contains(token, ".")) {
				return token
			}
		}
	}

	return ""
}

// WrapIntoChiMiddleware wraps APIKeyAuth into a chi-compatible middleware.
func (a *APIKeyAuth) WrapIntoChiMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		claims, err := a.Authenticate(r)
		if err != nil {
			response.Unauthorized(w, err.Error())
			return
		}
		if claims != nil {
			ctx := auth.ContextWithClaims(r.Context(), claims)
			next.ServeHTTP(w, r.WithContext(ctx))
			return
		}
		next.ServeHTTP(w, r)
	})
}

// --- Auth Session Middleware ---

// AuthSessionMiddleware sets the PostgreSQL session variable app.current_user_id.
type AuthSessionMiddleware struct {
	conn *database.Conn
}

// NewAuthSessionMiddleware creates a middleware that sets the DB session user.
func NewAuthSessionMiddleware(conn *database.Conn) *AuthSessionMiddleware {
	return &AuthSessionMiddleware{conn: conn}
}

// Middleware wraps an http.Handler and sets the DB session user after auth.
func (m *AuthSessionMiddleware) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		claims, ok := auth.ClaimsFromContext(r.Context())
		if !ok {
			next.ServeHTTP(w, r)
			return
		}

		poolConn, err := m.conn.Pool().Acquire(r.Context())
		if err != nil {
			slog.Warn("auth-session: failed to acquire connection", "error", err)
			next.ServeHTTP(w, r)
			return
		} // Set the session variable at SESSION scope. The app_auth.set_current_user_id
		// function uses set_config(..., is_local=true), so a standalone autocommit
		// call would be discarded as soon as its implicit transaction commits.
		// The pool's AfterRelease hook resets the variable on release, so no stale
		// identity survives to the next request.
		_, err = poolConn.Exec(r.Context(), "SELECT set_config('app.current_user_id', $1::text, false)", claims.UserID)
		if err != nil {
			poolConn.Release()
			slog.Warn("auth-session: failed to set user ID", "error", err, "user_id", claims.UserID)
			next.ServeHTTP(w, r)
			return
		}

		// Keep the dedicated connection in the request context for the whole
		// request so RLS sees app.current_user_id on every query (the Conn
		// wrapper routes through ConnFromContext). Release it afterwards — a
		// session variable set on a released pooled connection is a no-op.
		ctx := database.WithConn(r.Context(), poolConn)
		defer poolConn.Release()

		slog.Debug("auth-session: set user ID", "user_id", claims.UserID)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// AuthSessionCheckHandler checks if the session variable is set correctly.
func (m *AuthSessionMiddleware) AuthSessionCheckHandler(w http.ResponseWriter, r *http.Request) {
	claims, ok := auth.ClaimsFromContext(r.Context())
	if !ok {
		response.Unauthorized(w, "missing authentication")
		return
	}

	poolConn, err := m.conn.Pool().Acquire(r.Context())
	if err != nil {
		response.InternalError(w, "failed to acquire connection")
		return
	}
	defer poolConn.Release()

	_, err = poolConn.Exec(r.Context(), "SELECT set_config('app.current_user_id', $1::text, false)", claims.UserID)
	if err != nil {
		response.InternalError(w, "failed to set session: "+err.Error())
		return
	}

	var sessionUser string
	err = poolConn.QueryRow(r.Context(), "SELECT app_auth.current_user_id()::text").Scan(&sessionUser)
	if err != nil {
		response.InternalError(w, "failed to read session: "+err.Error())
		return
	}

	response.JSON(w, http.StatusOK, map[string]interface{}{
		"session_valid": sessionUser == claims.UserID,
	})
}

// --- JWT Rotation ---

// JWTRotationConfig configures JWT rotation behavior.
type JWTRotationConfig struct {
	MaxTokenAge       time.Duration
	RotateOnEndpoints []string
}

// DefaultJWTRotationConfig returns sensible defaults.
func DefaultJWTRotationConfig() *JWTRotationConfig {
	return &JWTRotationConfig{
		MaxTokenAge:       15 * time.Minute,
		RotateOnEndpoints: []string{"/auth/refresh", "/users/me"},
	}
}

// JWTRotationMiddleware issues a new token when the current one is near expiry.
func JWTRotationMiddleware(cfg *JWTRotationConfig, jwtSvc *auth.JWT) func(http.Handler) http.Handler {
	if cfg == nil {
		cfg = DefaultJWTRotationConfig()
	}

	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			claims, ok := auth.ClaimsFromContext(r.Context())
			if !ok {
				next.ServeHTTP(w, r)
				return
			}

			shouldRotate := false
			path := r.URL.Path
			for _, endpoint := range cfg.RotateOnEndpoints {
				if strings.HasPrefix(path, endpoint) {
					shouldRotate = true
					break
				}
			}

			if shouldRotate {
				newToken, err := jwtSvc.GenerateToken(claims.UserID, claims.Email, claims.Role, claims.OrgID)
				if err == nil {
					w.Header().Set("X-New-Token", newToken)
					w.Header().Set("X-Token-Rotated", "true")
				}
			}

			next.ServeHTTP(w, r)
		})
	}
}

// RequireJWTRefresh forces token refresh on specific operations.
func RequireJWTRefresh(jwtSvc *auth.JWT) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			claims, ok := auth.ClaimsFromContext(r.Context())
			if !ok {
				response.Unauthorized(w, "missing authentication")
				return
			}

			newToken, err := jwtSvc.GenerateToken(claims.UserID, claims.Email, claims.Role, claims.OrgID)
			if err != nil {
				response.InternalError(w, "failed to rotate token")
				return
			}

			w.Header().Set("X-New-Token", newToken)
			next.ServeHTTP(w, r)
		})
	}
}

// FingerprintBindingConfig configures IP + User-Agent binding for JWT tokens.
type FingerprintBindingConfig struct {
	BindToIP        bool
	BindToUserAgent bool
}

// NewFingerprintBindingConfig creates config from AuthConfig.
func NewFingerprintBindingConfig(cfg *config.AuthConfig) *FingerprintBindingConfig {
	return &FingerprintBindingConfig{
		BindToIP:        cfg.JWTBindToIP,
		BindToUserAgent: cfg.JWTBindToUserAgent,
	}
}

// FingerprintBindingMiddleware verifies that the JWT fingerprint matches the current request's IP + User-Agent.
// Must run AFTER auth middleware has placed claims in context.
func FingerprintBindingMiddleware(cfg *FingerprintBindingConfig) func(http.Handler) http.Handler {
	if cfg == nil || (!cfg.BindToIP && !cfg.BindToUserAgent) {
		return func(next http.Handler) http.Handler { return next }
	}

	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			claims, ok := auth.ClaimsFromContext(r.Context())
			if !ok {
				next.ServeHTTP(w, r)
				return
			}

			// Skip fingerprint check for API keys (they don't have fingerprints)
			if claims.IsAPIKey {
				next.ServeHTTP(w, r)
				return
			}

			if claims.Fingerprint == "" {
				next.ServeHTTP(w, r)
				return
			}

			ip := r.RemoteAddr
			if idx := strings.LastIndex(ip, ":"); idx > 0 {
				ip = ip[:idx]
			}
			ua := r.UserAgent()

			var expected string
			switch {
			case cfg.BindToIP && cfg.BindToUserAgent:
				expected = auth.ComputeFingerprint(ip, ua)
			case cfg.BindToIP:
				expected = auth.ComputeFingerprint(ip, "")
			case cfg.BindToUserAgent:
				expected = auth.ComputeFingerprint("", ua)
			}

			if claims.Fingerprint != expected {
				slog.Warn("fingerprint-binding: mismatch",
					"user_id", claims.UserID,
					"expected", expected,
					"got", claims.Fingerprint,
				)
				response.Unauthorized(w, "token fingerprint mismatch — IP or User-Agent changed")
				return
			}

			next.ServeHTTP(w, r)
		})
	}
}
