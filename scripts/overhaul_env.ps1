# overhaul_env.ps1 — regenerate .env from the canonical .env.example while
# preserving values that already exist in .env. Secrets are never printed.
#
# - Backs up the current .env to .env.bak.<timestamp>
# - Keeps every existing non-placeholder value for a key in the template
# - Fills missing keys from the template defaults
# - Preserves extra keys that the app reads directly but the template comments
#   (e.g. NVIDIA_API_KEY), in a clearly marked section
# - Drops placeholder values (YOUR_..., PASTE_..., CHANGE_ME, <...>)
#
# Usage:
#   powershell -NoProfile -ExecutionPolicy Bypass -File scripts/overhaul_env.ps1
#   powershell -NoProfile -ExecutionPolicy Bypass -File scripts/overhaul_env.ps1 -DryRun

param(
    [string]$EnvFile = ".env",
    [string]$Template = ".env.example",
    [switch]$DryRun
)

$ErrorActionPreference = "Stop"
$repo = Split-Path -Parent (Split-Path -Parent $MyInvocation.MyCommand.Path)
Set-Location $repo

function Test-Placeholder([string]$value) {
    if ([string]::IsNullOrWhiteSpace($value)) { return $true }
    return $value -match '^(YOUR|PASTE_|CHANGE_ME|CHANGEME|<.*>|xxx|sk-xxx|placeholder)' -or
           $value -match '^PASTE_.*_HERE$'
}

$utf8 = New-Object System.Text.UTF8Encoding($false)
$old = @{}
if (Test-Path $EnvFile) {
    foreach ($line in [IO.File]::ReadAllLines((Resolve-Path $EnvFile), [Text.Encoding]::UTF8)) {
        if ($line -match '^\s*([A-Za-z_][A-Za-z0-9_]*)\s*=(.*)$') {
            $old[$Matches[1]] = $Matches[2].Trim()
        }
    }
}

if (-not (Test-Path $Template)) {
    Write-Error "template not found: $Template"
    exit 2
}

$templateKeys = @{}
$out = New-Object System.Collections.Generic.List[string]
$preserved = 0
$filled = 0

foreach ($line in [IO.File]::ReadAllLines((Resolve-Path $Template), [Text.Encoding]::UTF8)) {
    if ($line -match '^([A-Za-z_][A-Za-z0-9_]*)=(.*)$') {
        $key = $Matches[1]
        $default = $Matches[2]
        $templateKeys[$key] = $true
        $value = $default
        if ($old.ContainsKey($key) -and -not (Test-Placeholder $old[$key])) {
            $value = $old[$key]
            $preserved++
        } else {
            $filled++
        }
        $out.Add("$key=$value")
    } else {
        $out.Add($line)
    }
}

$extras = @($old.Keys | Where-Object { -not $templateKeys.ContainsKey($_) } | Sort-Object)
$keptExtras = @()
$droppedExtras = @()
foreach ($key in $extras) {
    if (Test-Placeholder $old[$key]) { $droppedExtras += $key } else { $keptExtras += $key }
}

if ($keptExtras.Count -gt 0) {
    $out.Add("")
    $out.Add("# =============================================================================")
    $out.Add("# 15. PRESERVED EXTRA KEYS (read directly by the app, not Viper keys)")
    $out.Add("# =============================================================================")
    foreach ($key in $keptExtras) {
        $out.Add("$key=$($old[$key])")
    }
}

if ($DryRun) {
    Write-Output "[DRY-RUN] would write $($out.Count) lines to $EnvFile"
} else {
    if (Test-Path $EnvFile) {
        $stamp = Get-Date -Format "yyyyMMdd-HHmmss"
        $backup = "$EnvFile.bak.$stamp"
        Copy-Item $EnvFile $backup
        Write-Output "[PASS] backup: $backup"
    }
    [IO.File]::WriteAllLines((Join-Path (Get-Location) $EnvFile), $out, $utf8)
    Write-Output "[PASS] wrote $EnvFile ($($out.Count) lines)"
}

Write-Output "[INFO] preserved=$preserved filled-from-template=$filled"
Write-Output "[INFO] preserved extras: $($keptExtras -join ', ')"
if ($droppedExtras.Count -gt 0) {
    Write-Output "[INFO] dropped placeholder extras: $($droppedExtras -join ', ')"
}

# --- Validate required core keys ---------------------------------------------
$new = @{}
$validationLines = if ($DryRun) { $out } else { [IO.File]::ReadAllLines((Resolve-Path $EnvFile), [Text.Encoding]::UTF8) }
foreach ($line in $validationLines) {
    if ($line -match '^([A-Za-z_][A-Za-z0-9_]*)=(.*)$') { $new[$Matches[1]] = $Matches[2] }
}
$required = @(
    "VIGILAGENT_SERVER_ENV",
    "VIGILAGENT_SERVER_HOST",
    "VIGILAGENT_SERVER_PORT",
    "VIGILAGENT_AUTH_JWT_SECRET"
)
$missing = @($required | Where-Object { -not $new.ContainsKey($_) -or [string]::IsNullOrWhiteSpace($new[$_]) })

# Database: either a full connection URL, or the individual fields.
$urlOk = $new.ContainsKey("VIGILAGENT_DATABASE_URL") -and
         -not [string]::IsNullOrWhiteSpace($new["VIGILAGENT_DATABASE_URL"]) -and
         -not (Test-Placeholder $new["VIGILAGENT_DATABASE_URL"])
if (-not $urlOk) {
    $fieldRequired = @(
        "VIGILAGENT_DATABASE_HOST",
        "VIGILAGENT_DATABASE_PORT",
        "VIGILAGENT_DATABASE_USER",
        "VIGILAGENT_DATABASE_PASSWORD",
        "VIGILAGENT_DATABASE_NAME",
        "VIGILAGENT_DATABASE_SSLMODE"
    )
    $missing += @($fieldRequired | Where-Object { -not $new.ContainsKey($_) -or [string]::IsNullOrWhiteSpace($new[$_]) })
}

if ($missing.Count -gt 0) {
    Write-Output "[FAIL] required keys missing or empty: $($missing -join ', ')"
    Write-Output "       set VIGILAGENT_DATABASE_URL, or the six VIGILAGENT_DATABASE_* fields"
    exit 1
}
if ($urlOk) {
    Write-Output "[PASS] required core keys present (database via VIGILAGENT_DATABASE_URL)"
} else {
    Write-Output "[PASS] required core keys present (database via VIGILAGENT_DATABASE_* fields)"
}
exit 0
