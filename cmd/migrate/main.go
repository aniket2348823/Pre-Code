// Command vigil-migrate applies (or reports) VigilAgent database migrations.
//
// Usage:
//
//	vigil-migrate up        # apply all pending .up.sql migrations (default)
//	vigil-migrate version   # print the highest applied migration version
//
// The database connection is read from the same configuration/env vars as the
// API server (VIGILAGENT_DATABASE_*). Migrations live in ./migrations by
// default, or wherever MIGRATIONS_DIR points.
package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"time"

	"github.com/vigilagent/vigilagent/internal/config"
	"github.com/vigilagent/vigilagent/internal/database"
)

func main() {
	command := "up"
	if len(os.Args) > 1 {
		command = os.Args[1]
	}

	cfg, err := config.Load()
	if err != nil {
		slog.Error("failed to load config", "error", err)
		os.Exit(1)
	}

	// #nosec context_leak: background context for long-running startup/worker/lifecycle code - no request context exists here
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	pg, err := database.NewPostgres(ctx, &cfg.Database)
	if err != nil {
		slog.Error("failed to connect to database", "error", err)
		os.Exit(1)
	}
	defer pg.Close()

	migrationsDir := os.Getenv("MIGRATIONS_DIR")
	if migrationsDir == "" {
		migrationsDir = "migrations"
	}

	switch command {
	case "up":
		version, _ := database.CurrentVersion(ctx, pg.Pool)
		if err := database.Migrate(ctx, pg.Pool, migrationsDir); err != nil {
			slog.Error("migration failed", "error", err)
			os.Exit(1)
		}
		newVersion, _ := database.CurrentVersion(ctx, pg.Pool)
		slog.Info("migrations applied successfully", "from_version", version, "to_version", newVersion)
	case "down":
		version, _ := database.CurrentVersion(ctx, pg.Pool)
		reverted, err := database.MigrateDown(ctx, pg.Pool, migrationsDir, 1)
		if err != nil {
			slog.Error("down migration failed", "error", err)
			os.Exit(1)
		}
		newVersion, _ := database.CurrentVersion(ctx, pg.Pool)
		slog.Info("migration reverted", "reverted", reverted, "from_version", version, "to_version", newVersion)
	case "down-all":
		version, _ := database.CurrentVersion(ctx, pg.Pool)
		reverted, err := database.MigrateDown(ctx, pg.Pool, migrationsDir, 0)
		if err != nil {
			slog.Error("down migration failed", "error", err)
			os.Exit(1)
		}
		newVersion, _ := database.CurrentVersion(ctx, pg.Pool)
		slog.Info("all migrations reverted", "reverted", reverted, "from_version", version, "to_version", newVersion)
	case "check":
		runCheck(ctx, pg.Pool)
	case "version":
		version, err := database.CurrentVersion(ctx, pg.Pool)
		if err != nil {
			slog.Error("failed to read migration version", "error", err)
			os.Exit(1)
		}
		fmt.Printf("current migration version: %d\n", version)
	case "status":
		version, err := database.CurrentVersion(ctx, pg.Pool)
		if err != nil {
			slog.Error("failed to read migration version", "error", err)
			os.Exit(1)
		}
		fmt.Printf("current migration version: %d\n", version)
		fmt.Println("\nChecking schema...")
		var tableExists bool
		err = pg.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM information_schema.tables WHERE table_schema = 'public' AND table_name = 'audit_logs')`).Scan(&tableExists)
		if err != nil {
			fmt.Printf("error checking tables: %v\n", err)
		} else if tableExists {
			fmt.Println("  ✅ audit_logs table exists")
		} else {
			fmt.Println("  ❌ audit_logs table NOT found — run 'up' to apply migrations")
		}
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q (expected: up, down, down-all, check, version, status)\n", command)
		os.Exit(2)
	}
}
