# use_supabase.ps1 — point .env at a live Supabase Postgres instance.
#
# Backs up .env, replaces the six active VIGILAGENT_DATABASE_* lines, and never
# prints the password. Then run scripts/verify_supabase.ps1 to apply migrations
# and run the read-only schema check.
#
# Direct connection:
#   -Password 'your-db-password'
# Session pooler (use if the direct host fails / IPv6-only network):
#   -Password 'your-db-password' `
#     -DbHost 'aws-0-<region>.pooler.supabase.com' `
#     -User 'postgres.iimkxdpeqjlgipydgqgn'
#
# Usage:
#   powershell -NoProfile -ExecutionPolicy Bypass -File scripts/use_supabase.ps1 -Password '...'

param(
    [Parameter(Mandatory = $true)][string]$Password,
    [string]$DbHost = "db.iimkxdpeqjlgipydgqgn.supabase.co",
    [int]$Port = 5432,
    [string]$User = "postgres",
    [string]$Name = "postgres",
    [string]$SslMode = "require",
    [string]$EnvFile = ".env"
)

$ErrorActionPreference = "Stop"
$repo = Split-Path -Parent (Split-Path -Parent $MyInvocation.MyCommand.Path)
Set-Location $repo

if (-not (Test-Path $EnvFile)) {
    Write-Output "[BLOCKED] $EnvFile not found; run scripts/overhaul_env.ps1 first."
    exit 2
}
if ([string]::IsNullOrWhiteSpace($Password) -or $Password.Length -lt 8 -or
    $Password -match '^(YOUR|PASTE_|CHANGE_ME|CHANGEME)') {
    Write-Output "[BLOCKED] password is empty, too short, or a placeholder."
    exit 2
}

$stamp = Get-Date -Format "yyyyMMdd-HHmmss"
$backup = "$EnvFile.bak.$stamp"
Copy-Item $EnvFile $backup
Write-Output "[PASS] backup: $backup"

$desired = [ordered]@{
    "VIGILAGENT_DATABASE_HOST"     = $DbHost
    "VIGILAGENT_DATABASE_PORT"     = "$Port"
    "VIGILAGENT_DATABASE_USER"     = $User
    "VIGILAGENT_DATABASE_PASSWORD" = $Password
    "VIGILAGENT_DATABASE_NAME"     = $Name
    "VIGILAGENT_DATABASE_SSLMODE"  = $SslMode
}

$lines = [IO.File]::ReadAllLines((Resolve-Path $EnvFile), [Text.Encoding]::UTF8)
$seen = @{}
$result = New-Object System.Collections.Generic.List[string]
foreach ($line in $lines) {
    $matched = $false
    if ($line -match '^(VIGILAGENT_DATABASE_(?:HOST|PORT|USER|PASSWORD|NAME|SSLMODE))=') {
        $key = $Matches[1]
        $result.Add("$key=$($desired[$key])")
        $seen[$key] = $true
        $matched = $true
    }
    if (-not $matched) { $result.Add($line) }
}
foreach ($key in $desired.Keys) {
    if (-not $seen.ContainsKey($key)) {
        $result.Add("$key=$($desired[$key])")
    }
}

[IO.File]::WriteAllLines((Join-Path (Get-Location) $EnvFile), $result, (New-Object System.Text.UTF8Encoding($false)))
Write-Output "[PASS] switched $EnvFile to Supabase"
Write-Output "       host=$DbHost port=$Port user=$User db=$Name sslmode=$SslMode"
Write-Output "       password=<hidden, $($Password.Length) chars>"
Write-Output ""
Write-Output "Next: powershell -NoProfile -ExecutionPolicy Bypass -File scripts/verify_supabase.ps1"
