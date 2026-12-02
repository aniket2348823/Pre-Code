# use_supabase_uri.ps1 — set VIGILAGENT_DATABASE_URL from a full Supabase URI.
#
# This is the one-line path: paste the URI from Supabase Dashboard -> Connect ->
# Connection string -> URI. The URL takes precedence over the individual
# VIGILAGENT_DATABASE_* fields, so you do not need to edit six lines.
#
# The password is never printed. Backs up .env first.
#
# Usage:
#   powershell -NoProfile -ExecutionPolicy Bypass -File scripts/use_supabase_uri.ps1 `
#     -Url 'postgresql://postgres:<PASSWORD>@db.iimkxdpeqjlgipydgqgn.supabase.co:5432/postgres?sslmode=require'

param(
    [Parameter(Mandatory = $true)][string]$Url,
    [string]$EnvFile = ".env"
)

$ErrorActionPreference = "Stop"
$repo = Split-Path -Parent (Split-Path -Parent $MyInvocation.MyCommand.Path)
Set-Location $repo

if (-not (Test-Path $EnvFile)) {
    Write-Output "[BLOCKED] $EnvFile not found; run scripts/overhaul_env.ps1 first."
    exit 2
}

# --- Validate the URI --------------------------------------------------------
try {
    $u = [Uri]$Url
} catch {
    Write-Output "[BLOCKED] not a valid URI: $($_.Exception.Message)"
    exit 2
}
if ($u.Scheme -notin @("postgres", "postgresql")) {
    Write-Output "[BLOCKED] scheme must be postgres:// or postgresql://, got '$($u.Scheme)'"
    exit 2
}
if ([string]::IsNullOrWhiteSpace($u.Host)) {
    Write-Output "[BLOCKED] URI has no host."
    exit 2
}
if ([string]::IsNullOrWhiteSpace($u.AbsolutePath) -or $u.AbsolutePath -eq "/") {
    Write-Output "[BLOCKED] URI has no database name in its path."
    exit 2
}
$userInfo = $u.UserInfo
if ($userInfo -notmatch ":") {
    Write-Output "[BLOCKED] URI has no password component."
    exit 2
}
$password = $userInfo.Substring($userInfo.IndexOf(":") + 1)
if ($password -match '^\[' -or $password -match 'YOUR|PASTE_|CHANGE_ME|CHANGEME') {
    Write-Output "[BLOCKED] password is still a placeholder (contains brackets or YOUR/PASTE_)."
    Write-Output "          Replace [YOUR-DATABASE-PASSWORD] with the real password, URL-encoded."
    exit 2
}
if ($u.Query -notmatch "sslmode=require") {
    Write-Output "[WARN] URI does not contain sslmode=require; Supabase expects TLS."
}

# --- Rewrite .env ------------------------------------------------------------
$stamp = Get-Date -Format "yyyyMMdd-HHmmss"
$backup = "$EnvFile.bak.$stamp"
Copy-Item $EnvFile $backup
Write-Output "[PASS] backup: $backup"

$lines = [IO.File]::ReadAllLines((Resolve-Path $EnvFile), [Text.Encoding]::UTF8)
$result = New-Object System.Collections.Generic.List[string]
foreach ($line in $lines) {
    if ($line -match '^VIGILAGENT_DATABASE_URL=') { continue }
    $result.Add($line)
}
$result.Add("VIGILAGENT_DATABASE_URL=$Url")

[IO.File]::WriteAllLines((Join-Path (Get-Location) $EnvFile), $result, (New-Object System.Text.UTF8Encoding($false)))
Write-Output "[PASS] wrote VIGILAGENT_DATABASE_URL to $EnvFile (takes precedence over the field profile)"

$masked = "$($u.Scheme)://$($u.UserInfo.Split(':')[0]):***@$($u.Host):$($u.Port)$($u.AbsolutePath)$($u.Query)"
Write-Output "       $masked"
Write-Output ""
Write-Output "Next: powershell -NoProfile -ExecutionPolicy Bypass -File scripts/verify_supabase.ps1"
