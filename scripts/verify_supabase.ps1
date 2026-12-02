# verify_supabase.ps1 — verify a LIVE Supabase project (read-mostly).
#
# Default behaviour is SAFE: it applies pending up-migrations and runs a
# read-only schema check. It never runs down-migrations unless you pass
# -AllowDestructiveDown AND type the confirmation phrase, because down
# migrations DROP every application table.
#
# Usage:
#   powershell -NoProfile -ExecutionPolicy Bypass -File scripts/verify_supabase.ps1
#   powershell -NoProfile -ExecutionPolicy Bypass -File scripts/verify_supabase.ps1 -AllowDestructiveDown
#
# Required .env values:
#   VIGILAGENT_DATABASE_HOST=db.<ref>.supabase.co   (or <region>.pooler.supabase.com)
#   VIGILAGENT_DATABASE_PORT=5432
#   VIGILAGENT_DATABASE_USER=postgres               (or postgres.<ref> for pooler)
#   VIGILAGENT_DATABASE_PASSWORD=<real password>
#   VIGILAGENT_DATABASE_NAME=postgres
#   VIGILAGENT_DATABASE_SSLMODE=require
#
# Optional:
#   SUPABASE_ANON_KEY=<anon key>  (for paused project detection via REST API)
#   VIGILAGENT_MIGRATIONS_LOCK_TIMEOUT=60s  (override migration lock timeout)

param(
    [string]$EnvFile = ".env",
    [switch]$AllowDestructiveDown
)

$ErrorActionPreference = "Continue"
$repo = Split-Path -Parent (Split-Path -Parent $MyInvocation.MyCommand.Path)
Set-Location $repo

$failures = 0
function Pass([string]$msg) { Write-Output "[PASS] $msg" }
function Fail([string]$msg) { Write-Output "[FAIL] $msg"; $script:failures++ }

if (-not (Test-Path $EnvFile)) {
    Write-Output "[BLOCKED] $EnvFile not found."
    exit 2
}

# Load .env without overwriting variables already set in this shell.
foreach ($line in Get-Content $EnvFile) {
    $line = $line.Trim()
    if ($line -eq "" -or $line.StartsWith("#")) { continue }
    $parts = $line.Split("=", 2)
    if ($parts.Count -ne 2) { continue }
    $k = $parts[0].Trim()
    $v = $parts[1].Trim()
    if ([string]::IsNullOrEmpty([Environment]::GetEnvironmentVariable($k))) {
        [Environment]::SetEnvironmentVariable($k, $v, "Process")
    }
}

# --- Validate credentials before touching anything ---------------------------
# Supports either VIGILAGENT_DATABASE_URL (preferred) or the six individual fields.
$url = [Environment]::GetEnvironmentVariable("VIGILAGENT_DATABASE_URL")
$usingUrl = $false
if (-not [string]::IsNullOrWhiteSpace($url)) {
    try {
        $u = [Uri]$url
        if ($u.Scheme -in @("postgres", "postgresql") -and $u.Host -and $u.AbsolutePath -ne "/" -and $u.UserInfo -match ":") {
            $usingUrl = $true
            $hostName = $u.Host
            $password = $u.UserInfo.Substring($u.UserInfo.IndexOf(":") + 1)
            $sslMode = $u.Query
        }
    } catch { }
}
if (-not $usingUrl) {
    $required = @(
        "VIGILAGENT_DATABASE_HOST",
        "VIGILAGENT_DATABASE_PORT",
        "VIGILAGENT_DATABASE_USER",
        "VIGILAGENT_DATABASE_PASSWORD",
        "VIGILAGENT_DATABASE_NAME",
        "VIGILAGENT_DATABASE_SSLMODE"
    )
    $missing = @()
    foreach ($name in $required) {
        $val = [Environment]::GetEnvironmentVariable($name)
        if ([string]::IsNullOrWhiteSpace($val)) { $missing += $name }
    }
    if ($missing.Count -gt 0) {
        Write-Output "[BLOCKED] missing database settings: $($missing -join ', ')"
        Write-Output "          Set them in $EnvFile (see docs/supabase-setup.md)."
        exit 2
    }
    $hostName = [Environment]::GetEnvironmentVariable("VIGILAGENT_DATABASE_HOST")
    $password = [Environment]::GetEnvironmentVariable("VIGILAGENT_DATABASE_PASSWORD")
}

if ($hostName -match "localhost|127\.0\.0\.1") {
    Write-Output "[BLOCKED] host is '$hostName' (local), not a Supabase host. Refusing to label this a Supabase run."
    exit 2
}
if ($password -match "^YOUR|CHANGEME|placeholder" -or $password.Length -lt 8) {
    Write-Output "[BLOCKED] VIGILAGENT_DATABASE_PASSWORD looks like a placeholder or is too short."
    exit 2
}
if (-not $usingUrl) {
    if ([Environment]::GetEnvironmentVariable("VIGILAGENT_DATABASE_SSLMODE") -ne "require") {
        Write-Output "[WARN] sslmode is not 'require'; Supabase expects TLS. Continuing, but this is not recommended."
    }
} else {
    if ($sslMode -notmatch "sslmode=require") {
        Write-Output "[WARN] VIGILAGENT_DATABASE_URL does not contain sslmode=require; Supabase expects TLS."
    }
}

Write-Output "Target: $hostName : $([Environment]::GetEnvironmentVariable('VIGILAGENT_DATABASE_PORT')) / $([Environment]::GetEnvironmentVariable('VIGILAGENT_DATABASE_NAME')) (user $([Environment]::GetEnvironmentVariable('VIGILAGENT_DATABASE_USER')))"
Write-Output ""

# --- Apply pending migrations (idempotent) -----------------------------------
Write-Output "--- migrate up ---"
& go run ./cmd/migrate up 2>&1 | ForEach-Object { Write-Output "  $_" }
if ($LASTEXITCODE -eq 0) { Pass "supabase-migrate-up" } else { Fail "supabase-migrate-up (exit $LASTEXITCODE)" }

# --- Read-only schema check --------------------------------------------------
Write-Output "--- schema check (read-only) ---"
& go run ./cmd/migrate check 2>&1 | ForEach-Object { Write-Output "  $_" }
if ($LASTEXITCODE -eq 0) { Pass "supabase-schema-check" } else { Fail "supabase-schema-check (exit $LASTEXITCODE)" }

# --- Optional destructive round-trip -----------------------------------------
if ($AllowDestructiveDown) {
    Write-Output ""
    Write-Output "!! -AllowDestructiveDown will DROP every application table on $hostName."
    $answer = Read-Host "Type the project ref to confirm"
    if ($answer -ne "iimkxdpeqjlgipydgqgn") {
        Write-Output "[SKIP] destructive round-trip not confirmed."
    } else {
        Write-Output "--- migrate down-all ---"
        & go run ./cmd/migrate down-all 2>&1 | ForEach-Object { Write-Output "  $_" }
        if ($LASTEXITCODE -eq 0) { Pass "supabase-migrate-down-all" } else { Fail "supabase-migrate-down-all" }

        Write-Output "--- migrate up again ---"
        & go run ./cmd/migrate up 2>&1 | ForEach-Object { Write-Output "  $_" }
        if ($LASTEXITCODE -eq 0) { Pass "supabase-migrate-up-again" } else { Fail "supabase-migrate-up-again" }

        & go run ./cmd/migrate check 2>&1 | ForEach-Object { Write-Output "  $_" }
        if ($LASTEXITCODE -eq 0) { Pass "supabase-schema-check-after-roundtrip" } else { Fail "supabase-schema-check-after-roundtrip" }
    }
} else {
    Write-Output "[SKIP] destructive down/up round-trip (pass -AllowDestructiveDown to enable)"
}

Write-Output ""
Write-Output "Summary: $($failures) failure(s)"
if ($failures -eq 0) { exit 0 } else { exit 1 }
