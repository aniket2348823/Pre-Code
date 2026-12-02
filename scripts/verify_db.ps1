# verify_db.ps1 — live migration verification against a disposable Postgres+pgvector.
#
# Starts a throwaway container, applies every up-migration, checks the schema,
# applies every down-migration in reverse, re-applies up, and reports PASS/FAIL.
# Exits 0 only when every phase succeeded. Exits 2 when Docker is unavailable
# (BLOCKED, never a fake pass).
#
# Usage:
#   powershell -NoProfile -ExecutionPolicy Bypass -File scripts/verify_db.ps1
#   powershell -NoProfile -ExecutionPolicy Bypass -File scripts/verify_db.ps1 -Keep

param(
    [int]$Port = 55432,
    [string]$Container = "vigilagent-verify-pg",
    [switch]$Keep
)

$ErrorActionPreference = "Continue"
$repo = Split-Path -Parent (Split-Path -Parent $MyInvocation.MyCommand.Path)
Set-Location $repo

$failures = 0
function Pass([string]$msg) { Write-Output "[PASS] $msg" }
function Fail([string]$msg) { Write-Output "[FAIL] $msg"; $script:failures++ }
function Skip([string]$msg) { Write-Output "[SKIP] $msg" }

# --- Preconditions -----------------------------------------------------------
& docker info --format '{{.ServerVersion}}' *> $null
if ($LASTEXITCODE -ne 0) {
    Write-Output "[BLOCKED] Docker daemon is not running; cannot start Postgres."
    exit 2
}

# --- Disposable database -----------------------------------------------------
& docker rm -f $Container *> $null
& docker run -d --name $Container `
    -e POSTGRES_USER=vigilagent `
    -e POSTGRES_PASSWORD=vigilagent `
    -e POSTGRES_DB=vigilagent `
    -p "${Port}:5432" `
    pgvector/pgvector:pg16 *> $null
if ($LASTEXITCODE -ne 0) {
    Write-Output "[BLOCKED] could not start pgvector/pgvector:pg16 container."
    exit 2
}

$ready = $false
for ($i = 0; $i -lt 90; $i++) {
    & docker exec $Container pg_isready -U vigilagent -d vigilagent *> $null
    if ($LASTEXITCODE -eq 0) { $ready = $true; break }
    Start-Sleep -Seconds 1
}
if (-not $ready) {
    Write-Output "[FAIL] Postgres did not become ready within 90s."
    & docker logs --tail 30 $Container
    if (-not $Keep) { & docker rm -f $Container *> $null }
    exit 1
}
Pass "postgres-ready"

# Point the app at the disposable instance (loadEnvFile does not overwrite set vars).
$env:VIGILAGENT_DATABASE_HOST = "127.0.0.1"
$env:VIGILAGENT_DATABASE_PORT = "$Port"
$env:VIGILAGENT_DATABASE_USER = "vigilagent"
$env:VIGILAGENT_DATABASE_PASSWORD = "vigilagent"
$env:VIGILAGENT_DATABASE_NAME = "vigilagent"
$env:VIGILAGENT_DATABASE_SSLMODE = "disable"

function Psql([string]$sql) {
    $out = & docker exec $Container psql -U vigilagent -d vigilagent -tAc $sql 2>&1
    return @{ Code = $LASTEXITCODE; Out = ($out -join "`n").Trim() }
}

# --- Up migrations -----------------------------------------------------------
Write-Output "--- migrate up ---"
& go run ./cmd/migrate up 2>&1 | ForEach-Object { Write-Output "  $_" }
if ($LASTEXITCODE -eq 0) { Pass "migrate-up" } else { Fail "migrate-up (exit $LASTEXITCODE)" }

$version = Psql "SELECT COALESCE(MAX(version),0) FROM schema_migrations"
if ($version.Code -eq 0 -and [int]$version.Out -ge 3) {
    Pass "schema-migrations-version=$($version.Out)"
} else {
    Fail "schema_migrations version (got '$($version.Out)')"
}

$requiredTables = @(
    "users", "api_keys", "skills", "skill_installs", "tasks",
    "sessions", "events", "organizations", "projects", "agents", "alerts"
)
foreach ($t in $requiredTables) {
    $r = Psql "SELECT to_regclass('public.$t') IS NOT NULL"
    if ($r.Code -eq 0 -and $r.Out -eq "t") { Pass "table:$t" } else { Fail "table:$t missing" }
}

$vector = Psql "SELECT extname FROM pg_extension WHERE extname='vector'"
if ($vector.Code -eq 0 -and $vector.Out -eq "vector") { Pass "extension:vector" } else { Fail "extension:vector missing" }

# Static schema-contract regression guard (does not need the live DB, runs anyway).
& go test -short -count=1 -run TestSkillsSchemaContract ./internal/repository/... *> $null
if ($LASTEXITCODE -eq 0) { Pass "skills-schema-contract" } else { Fail "skills-schema-contract" }

# --- Down migrations (runner reverts newest first and unrecords each) --------
Write-Output "--- migrate down-all ---"
& go run ./cmd/migrate down-all 2>&1 | ForEach-Object { Write-Output "  $_" }
if ($LASTEXITCODE -eq 0) { Pass "migrate-down-all" } else { Fail "migrate-down-all (exit $LASTEXITCODE)" }

$versionAfterDown = Psql "SELECT COALESCE(MAX(version),0) FROM schema_migrations"
if ($versionAfterDown.Code -eq 0 -and [int]$versionAfterDown.Out -eq 0) {
    Pass "down-unrecords-migrations"
} else {
    Fail "down-unrecords-migrations (version='$($versionAfterDown.Out)')"
}

$remaining = Psql "SELECT COUNT(*) FROM information_schema.tables WHERE table_schema='public' AND table_name NOT LIKE 'schema_migrations'"
if ($remaining.Code -eq 0 -and [int]$remaining.Out -eq 0) {
    Pass "down-leaves-no-application-tables"
} else {
    Fail "down-left-tables (count='$($remaining.Out)')"
}

# --- Re-apply up (idempotent forward path) -----------------------------------
Write-Output "--- migrate up again ---"
$env:MIGRATIONS_DIR = "migrations"
& go run ./cmd/migrate up 2>&1 | ForEach-Object { Write-Output "  $_" }
if ($LASTEXITCODE -eq 0) { Pass "migrate-up-again" } else { Fail "migrate-up-again (exit $LASTEXITCODE)" }

$usersAfter = Psql "SELECT to_regclass('public.users') IS NOT NULL"
if ($usersAfter.Code -eq 0 -and $usersAfter.Out -eq "t") { Pass "reapply-restores-schema" } else { Fail "reapply-restores-schema" }

# --- Teardown ----------------------------------------------------------------
if (-not $Keep) { & docker rm -f $Container *> $null }

Write-Output ""
Write-Output "Summary: $($failures) failure(s)"
if ($failures -eq 0) { exit 0 } else { exit 1 }
