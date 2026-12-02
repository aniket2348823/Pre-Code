package main

import (
	"context"
	"fmt"
	"os"

	"github.com/jackc/pgx/v5/pgxpool"
)

// requiredTables are the tables every VigilAgent deployment must have after the
// migrations in migrations/*.up.sql have been applied.
var requiredTables = []string{
	"users",
	"api_keys",
	"skills",
	"skill_installs",
	"skill_ratings",
	"skill_embeddings",
	"tasks",
	"sessions",
	"events",
	"organizations",
	"organization_members",
	"projects",
	"agents",
	"alerts",
	"audit_logs",
	"schema_migrations",
}

// rlsTables must have row-level security enabled.
var rlsTables = []string{"users", "api_keys", "tasks", "skills", "sessions"}

// checkSchema is a read-only deployment check. It never mutates the database,
// so it is safe to run against a live Supabase project.
func checkSchema(ctx context.Context, pool *pgxpool.Pool) error {
	failures := 0
	pass := func(format string, args ...any) { fmt.Printf("[PASS] "+format+"\n", args...) }
	fail := func(format string, args ...any) {
		fmt.Printf("[FAIL] "+format+"\n", args...)
		failures++
	}

	var version int
	if err := pool.QueryRow(ctx, "SELECT COALESCE(MAX(version),0) FROM schema_migrations").Scan(&version); err != nil {
		fail("schema_migrations readable: %v", err)
	} else {
		pass("schema_migrations version=%d", version)
	}

	for _, table := range requiredTables {
		var exists bool
		if err := pool.QueryRow(ctx, "SELECT to_regclass('public.'||$1) IS NOT NULL", table).Scan(&exists); err != nil {
			fail("table %s: query error: %v", table, err)
			continue
		}
		if exists {
			pass("table %s", table)
		} else {
			fail("table %s missing", table)
		}
	}

	var hasVector bool
	if err := pool.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM pg_extension WHERE extname='vector')").Scan(&hasVector); err != nil {
		fail("vector extension: query error: %v", err)
	} else if hasVector {
		pass("extension vector")
	} else {
		fail("extension vector missing")
	}

	for _, table := range rlsTables {
		var rls bool
		if err := pool.QueryRow(ctx, `
			SELECT COALESCE(c.relrowsecurity, false)
			FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
			WHERE n.nspname='public' AND c.relname=$1
		`, table).Scan(&rls); err != nil {
			fail("rls %s: query error: %v", table, err)
			continue
		}
		if rls {
			pass("rls enabled %s", table)
		} else {
			fail("rls NOT enabled %s", table)
		}
	}

	var authFns int
	if err := pool.QueryRow(ctx, `
		SELECT COUNT(*) FROM pg_proc p JOIN pg_namespace n ON n.oid = p.pronamespace
		WHERE n.nspname='app_auth'
	`).Scan(&authFns); err != nil {
		fail("app_auth functions: query error: %v", err)
	} else if authFns > 0 {
		pass("app_auth functions=%d", authFns)
	} else {
		fail("app_auth schema/functions missing")
	}

	fmt.Printf("\nSummary: %d failure(s)\n", failures)
	if failures > 0 {
		return fmt.Errorf("%d schema check(s) failed", failures)
	}
	return nil
}

// runCheck opens the configured database and runs the read-only schema check.
func runCheck(ctx context.Context, pool *pgxpool.Pool) {
	if err := checkSchema(ctx, pool); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
