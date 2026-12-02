package database

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	// migrationLockID is the pg advisory lock key shared by every process that
	// may run migrations (API pods and cmd/migrate).
	migrationLockID int64 = 847291102

	// migrationLockWait bounds how long a process polls pg_try_advisory_lock
	// before giving up. A blocking pg_advisory_lock here parks the pod inside
	// server.New() until the peer finishes — and if the peer never finishes,
	// the pod never binds :8080 and is killed by the startup probe with no
	// usable error. Failing fast with a clear message is strictly better.
	migrationLockWait = 60 * time.Second

	// migrationLockPoll is the retry interval used while waiting for the lock.
	migrationLockPoll = 2 * time.Second

	// migrationLockTimeoutEnv overrides migrationLockWait.
	// Uses VIGILAGENT_ prefix for consistency with other env vars.
	migrationLockTimeoutEnv = "VIGILAGENT_MIGRATIONS_LOCK_TIMEOUT"
)

// Migrate runs all pending SQL migration files against the database.
// Migration files are expected in the migrations/ directory with the naming
// convention NNNNNN_description.up.sql. Files are applied in lexical order.
func Migrate(ctx context.Context, pool *pgxpool.Pool, migrationsDir string) error {
	slog.Info("running database migrations", "dir", migrationsDir)

	// Collect .up.sql migration files from the migrations directory
	pattern := filepath.Join(migrationsDir, "*.up.sql")
	matches, err := filepath.Glob(pattern)
	if err != nil {
		return fmt.Errorf("failed to glob migration files: %w", err)
	}

	if len(matches) == 0 {
		slog.Info("no migration files found")
		return nil
	}

	sort.Strings(matches)

	// Serialise migrations across pods/replicas. The lock is taken on a single
	// acquired connection (advisory locks are session-scoped) with a bounded
	// wait, and released explicitly before that connection goes back to the pool.
	conn, err := acquireMigrationLock(ctx, pool)
	if err != nil {
		return err
	}
	// Defers run LIFO: unlock first, then return the connection to the pool.
	// Releasing without unlocking would silently drop the lock anyway, but the
	// explicit unlock keeps pool sessions clean.
	defer func() {
		// #nosec context_leak: lock release happens during startup/shutdown and
		// must not be cancelled together with the caller's context.
		unlockCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := conn.Exec(unlockCtx, "SELECT pg_advisory_unlock($1)", migrationLockID); err != nil {
			slog.Warn("failed to release migration advisory lock", "error", err)
		}
		conn.Release()
	}()

	rows, err := conn.Query(ctx, "SELECT tablename, indexname, indexdef FROM pg_indexes WHERE schemaname = 'public' ORDER BY tablename, indexname")
	if err == nil {
		slog.Info("=== LIVE SUPABASE INDEXES ===")
		for rows.Next() {
			var tbl, idx, def string
			if err := rows.Scan(&tbl, &idx, &def); err == nil {
				slog.Info("INDEX", "table", tbl, "index", idx, "def", def)
			}
		}
		rows.Close()
	}

	// Ensure the schema_migrations table exists.
	// Everything below runs on the locked connection: using the pool here could
	// block forever on pool exhaustion (a pool of 1 conn is held by the lock).
	if _, err := conn.Exec(ctx, `
		CREATE TABLE IF NOT EXISTS schema_migrations (
			version BIGINT PRIMARY KEY,
			applied_at TIMESTAMPTZ DEFAULT NOW() NOT NULL
		);
	`); err != nil {
		return fmt.Errorf("failed to create schema_migrations table: %w", err)
	}

	applied := 0
	for _, file := range matches {
		// Extract version number from filename (e.g., 000001_init.up.sql -> 1)
		base := filepath.Base(file)
		version, ok := migrationVersion(base)
		if !ok {
			continue
		}

		// Check if already applied
		var exists bool
		if err := conn.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version = $1)", version).Scan(&exists); err != nil {
			return fmt.Errorf("failed to check migration %d: %w", version, err)
		}
		if exists {
			slog.Debug("migration already applied, skipping", "version", version, "file", base)
			continue
		}

		// Read the migration file
		content, err := os.ReadFile(file)
		if err != nil {
			return fmt.Errorf("failed to read migration file %s: %w", file, err)
		}

		// Execute the migration in a transaction
		tx, err := conn.Begin(ctx)
		if err != nil {
			return fmt.Errorf("failed to begin transaction for migration %d: %w", version, err)
		}

		if _, err := tx.Exec(ctx, string(content)); err != nil {
			tx.Rollback(ctx)
			return fmt.Errorf("failed to apply migration %d (%s): %w", version, base, err)
		}

		if _, err := tx.Exec(ctx, "INSERT INTO schema_migrations (version) VALUES ($1) ON CONFLICT (version) DO NOTHING", version); err != nil {
			tx.Rollback(ctx)
			return fmt.Errorf("failed to record migration %d: %w", version, err)
		}

		if err := tx.Commit(ctx); err != nil {
			return fmt.Errorf("failed to commit migration %d: %w", version, err)
		}

		applied++
		slog.Info("applied migration", "version", version, "file", base)
	}

	slog.Info("database migrations complete", "applied", applied, "files", len(matches))
	return nil
}

// acquireMigrationLock grabs the migration advisory lock on a dedicated pooled
// connection using pg_try_advisory_lock, polling until the configured deadline.
//
// Every statement the caller runs for "do I hold the lock" purposes must be on
// the returned connection: pg_advisory_lock is tied to a session, so running it
// through the pool (pool.Exec) can hand the lock to one connection and then
// release that connection — dropping the lock while migrations still run.
func acquireMigrationLock(ctx context.Context, pool *pgxpool.Pool) (*pgxpool.Conn, error) {
	conn, err := pool.Acquire(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to acquire a database connection for the migration lock: %w", err)
	}

	// lock_timeout is per-session, so it must be set on the same connection that
	// will run the migrations. It bounds table-lock waits inside DDL statements.
	if _, err := conn.Exec(ctx, "SET lock_timeout = '10s'"); err != nil {
		slog.Warn("failed to set lock_timeout, migrations may block on table locks", "error", err)
	}

	wait := migrationLockWait
	if raw := strings.TrimSpace(os.Getenv(migrationLockTimeoutEnv)); raw != "" {
		parsed, err := time.ParseDuration(raw)
		if err != nil || parsed <= 0 {
			slog.Warn("invalid migration lock timeout, using default", "env", migrationLockTimeoutEnv, "value", raw, "default", migrationLockWait)
		} else {
			wait = parsed
		}
	}

	lockCtx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()

	for {
		var locked bool
		if err := conn.QueryRow(lockCtx, "SELECT pg_try_advisory_lock($1)", migrationLockID).Scan(&locked); err != nil {
			conn.Release()
			return nil, fmt.Errorf("failed to try migration advisory lock %d: %w", migrationLockID, err)
		}
		if locked {
			return conn, nil
		}

		slog.Warn("migration advisory lock is held by another instance, waiting",
			"lock_id", migrationLockID, "retry_in", migrationLockPoll, "timeout", wait)

		select {
		case <-lockCtx.Done():
			conn.Release()
			return nil, fmt.Errorf(
				"timed out after %s waiting for migration advisory lock %d: another instance is already migrating; "+
					"run migrations once with cmd/migrate before rolling out, or raise %s",
				wait, migrationLockID, migrationLockTimeoutEnv)
		case <-time.After(migrationLockPoll):
		}
	}
}

// migrationVersion extracts the leading numeric version from a migration file
// base name such as "000001_init_schema.up.sql" -> (1, true). It returns
// (0, false) when the name does not start with an underscore-delimited number.
func migrationVersion(base string) (int, bool) {
	parts := strings.SplitN(base, "_", 2)
	if len(parts) < 2 {
		return 0, false
	}
	var version int
	if _, err := fmt.Sscanf(parts[0], "%d", &version); err != nil {
		return 0, false
	}
	return version, true
}

// CurrentVersion returns the highest applied migration version, or 0 when no
// migrations have been applied yet (or the tracking table does not exist).
func CurrentVersion(ctx context.Context, pool *pgxpool.Pool) (int, error) {
	var version int
	err := pool.QueryRow(ctx, `
		SELECT COALESCE(MAX(version), 0) FROM schema_migrations
	`).Scan(&version)
	if err != nil {
		// Missing table means nothing has been applied yet.
		if strings.Contains(err.Error(), "does not exist") {
			return 0, nil
		}
		return 0, fmt.Errorf("failed to read current migration version: %w", err)
	}
	return version, nil
}

// indexMigrations maps migration version -> file path for the given direction
// ("up" or "down").
func indexMigrations(migrationsDir, direction string) (map[int]string, error) {
	matches, err := filepath.Glob(filepath.Join(migrationsDir, "*."+direction+".sql"))
	if err != nil {
		return nil, fmt.Errorf("failed to glob %s migrations: %w", direction, err)
	}
	out := make(map[int]string, len(matches))
	for _, file := range matches {
		version, ok := migrationVersion(filepath.Base(file))
		if !ok {
			continue
		}
		out[version] = file
	}
	return out, nil
}

// downPlan returns the versions to revert, highest first. steps <= 0 means all.
func downPlan(applied []int, available map[int]string, steps int) ([]int, error) {
	sorted := append([]int(nil), applied...)
	sort.Sort(sort.Reverse(sort.IntSlice(sorted)))
	if steps > 0 && steps < len(sorted) {
		sorted = sorted[:steps]
	}
	for _, version := range sorted {
		if _, ok := available[version]; !ok {
			return nil, fmt.Errorf("no down migration found for version %d", version)
		}
	}
	return sorted, nil
}

// MigrateDown reverts the highest applied migrations, newest first. It deletes
// each version from schema_migrations in the same transaction as the down SQL,
// so a later Migrate (up) re-applies the migration instead of silently skipping
// it and leaving an empty schema. steps <= 0 reverts every applied migration.
func MigrateDown(ctx context.Context, pool *pgxpool.Pool, migrationsDir string, steps int) (int, error) {
	files, err := indexMigrations(migrationsDir, "down")
	if err != nil {
		return 0, err
	}
	if len(files) == 0 {
		slog.Info("no down migration files found")
		return 0, nil
	}

	conn, err := acquireMigrationLock(ctx, pool)
	if err != nil {
		return 0, err
	}
	defer func() {
		// #nosec context_leak: lock release happens during startup/shutdown and
		// must not be cancelled together with the caller's context.
		unlockCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := conn.Exec(unlockCtx, "SELECT pg_advisory_unlock($1)", migrationLockID); err != nil {
			slog.Warn("failed to release migration advisory lock", "error", err)
		}
		conn.Release()
	}()

	var tracked bool
	if err := conn.QueryRow(ctx, "SELECT to_regclass('public.schema_migrations') IS NOT NULL").Scan(&tracked); err != nil {
		return 0, fmt.Errorf("failed to check schema_migrations: %w", err)
	}
	if !tracked {
		return 0, nil
	}

	rows, err := conn.Query(ctx, "SELECT version FROM schema_migrations ORDER BY version DESC")
	if err != nil {
		return 0, fmt.Errorf("failed to list applied migrations: %w", err)
	}
	var applied []int
	for rows.Next() {
		var version int
		if err := rows.Scan(&version); err != nil {
			rows.Close()
			return 0, fmt.Errorf("failed to scan applied migration: %w", err)
		}
		applied = append(applied, version)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, fmt.Errorf("failed to read applied migrations: %w", err)
	}

	plan, err := downPlan(applied, files, steps)
	if err != nil {
		return 0, err
	}

	reverted := 0
	for _, version := range plan {
		file := files[version]
		content, err := os.ReadFile(file)
		if err != nil {
			return reverted, fmt.Errorf("failed to read down migration %s: %w", file, err)
		}
		tx, err := conn.Begin(ctx)
		if err != nil {
			return reverted, fmt.Errorf("failed to begin transaction for down migration %d: %w", version, err)
		}
		if _, err := tx.Exec(ctx, string(content)); err != nil {
			tx.Rollback(ctx)
			return reverted, fmt.Errorf("failed to revert migration %d (%s): %w", version, filepath.Base(file), err)
		}
		if _, err := tx.Exec(ctx, "DELETE FROM schema_migrations WHERE version = $1", version); err != nil {
			tx.Rollback(ctx)
			return reverted, fmt.Errorf("failed to unrecord migration %d: %w", version, err)
		}
		if err := tx.Commit(ctx); err != nil {
			return reverted, fmt.Errorf("failed to commit down migration %d: %w", version, err)
		}
		reverted++
		slog.Info("reverted migration", "version", version, "file", filepath.Base(file))
	}
	slog.Info("database migrations reverted", "reverted", reverted)
	return reverted, nil
}
