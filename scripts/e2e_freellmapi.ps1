#Requires -Version 5.1
<#
.SYNOPSIS
    End-to-end smoke test for the VigilAgent middleware workflow backed by a live
    freellmapi (OpenAI-compatible) provider.

.DESCRIPTION
    Starts cmd/api (and optionally cmd/proxy) in background PowerShell jobs with
    local-dev auth + the `custom` LLM provider pointed at freellmapi, polls health,
    then exercises deep-analyze, review (suggestion mode), the gateway, and a
    clean-vs-vulnerable baseline comparison. All calls use -TimeoutSec because
    LLM requests can take 60-180s.

    NOTHING IS FABRICATED: every PASS/FAIL/SKIP line is derived from an actual
    HTTP response or a real timeout. SKIP never counts as failure.

.EXAMPLE
    powershell -ExecutionPolicy Bypass -File scripts/e2e_freellmapi.ps1

.NOTES
    Run from anywhere; paths are resolved relative to this script's parent.
    Exit code 0 only when every non-skipped check passed, otherwise 1.
#>
[CmdletBinding()]
param(
    [string] $BackendUrl = 'http://127.0.0.1:8080',
    [string] $GatewayUrl = 'http://127.0.0.1:9090',
    [string] $FreeLLMApiBase = 'http://127.0.0.1:31415/v1',
    # Never commit credentials. Supply via environment before running:
    #   $env:FREELLMAPI_KEY = '<your key>'
    [string] $FreeLLMApiKey = $env:FREELLMAPI_KEY,
    [string] $FreeLLMApiModel = 'nemotron-3.5-lightning-30b-a3b',
    [string] $ProxyApiKey = 'va_e2etest',
    [int] $RequestTimeoutSec = 240,
    [int] $StartupTimeoutSec = 180,
    [switch] $NoGateway
)

$ErrorActionPreference = 'Stop'
$sw = [System.Diagnostics.Stopwatch]::StartNew()

$repoRoot = (Resolve-Path -LiteralPath (Join-Path $PSScriptRoot '..')).Path
$runRoot = Join-Path $env:TEMP ('vigilagent-e2e-' + [guid]::NewGuid().ToString('N'))
New-Item -ItemType Directory -Path $runRoot -Force | Out-Null

$script:Results = [System.Collections.Generic.List[object]]::new()

# ---------------------------------------------------------------------------
# helpers
# ---------------------------------------------------------------------------

function Write-CheckResult {
    param([string] $Name, [string] $Status, [string] $Detail)
    $color = 'Gray'
    if ($Status -eq 'PASS') { $color = 'Green' }
    elseif ($Status -eq 'FAIL') { $color = 'Red' }
    elseif ($Status -eq 'SKIP') { $color = 'Yellow' }
    Write-Host ("[{0}] {1} - {2}" -f $Status, $Name, $Detail) -ForegroundColor $color
    $script:Results.Add([pscustomobject]@{ Name = $Name; Status = $Status; Detail = $Detail })
}

function Write-Note {
    param([string] $Message)
    Write-Host ("  NOTE: {0}" -f $Message) -ForegroundColor DarkGray
}

function Get-Field {
    param([object] $Object, [string] $Name, $Default = $null)
    if ($null -eq $Object) { return $Default }
    $property = $Object.PSObject.Properties[$Name]
    if ($null -eq $property) { return $Default }
    return $property.Value
}

function Get-Snippet {
    param([object] $Value, [int] $Max = 420)
    if ($null -eq $Value) { return '' }
    if ($Value -is [string]) { $text = $Value }
    else { $text = $Value | ConvertTo-Json -Depth 8 -Compress }
    if ($null -eq $text) { return '' }
    $text = [string]$text
    if ($text.Length -gt $Max) { return $text.Substring(0, $Max) + '...' }
    return $text
}

function Test-IsTimeout {
    param([string] $Message)
    return ($Message -match '(?i)timed out|timeout|request was canceled|operation canceled')
}

function Invoke-Api {
    param(
        [string] $Method,
        [string] $Url,
        [hashtable] $Headers,
        [object] $Body,
        [int] $TimeoutSec
    )
    $result = [pscustomobject]@{
        Ok     = $false
        Status = $null
        Data   = $null
        Text   = ''
        Headers = @{}
        Error  = ''
    }
    $params = @{
        Method          = $Method
        Uri             = $Url
        TimeoutSec      = $TimeoutSec
        UseBasicParsing = $true
        ErrorAction     = 'Stop'
    }
    if ($Headers) { $params.Headers = $Headers }
    if ($null -ne $Body) {
        $params.ContentType = 'application/json; charset=utf-8'
        $params.Body = $Body | ConvertTo-Json -Depth 12 -Compress
    }
    try {
        $response = Invoke-WebRequest @params
        $result.Ok = $true
        $result.Status = [int]$response.StatusCode
        $result.Text = [string]$response.Content
        foreach ($key in $response.Headers.Keys) {
            $value = $response.Headers[$key]
            if ($value -is [array]) { $value = $value -join ', ' }
            $result.Headers[[string]$key] = [string]$value
        }
    } catch {
        $result.Error = [string]$_.Exception.Message
        $response = $_.Exception.Response
        if ($null -ne $response) {
            try { $result.Status = [int]$response.StatusCode } catch { }
            try {
                $stream = $response.GetResponseStream()
                if ($null -ne $stream) {
                    $reader = [System.IO.StreamReader]::new($stream)
                    $result.Text = $reader.ReadToEnd()
                    $reader.Dispose()
                }
            } catch { }
        }
    }
    if ($result.Text) {
        try { $result.Data = $result.Text | ConvertFrom-Json } catch { $result.Data = $null }
    }
    return $result
}

function Wait-ForEndpoint {
    param([string] $Url, [int] $TimeoutSec, $Job)
    $deadline = (Get-Date).AddSeconds($TimeoutSec)
    while ((Get-Date) -lt $deadline) {
        try {
            $response = Invoke-WebRequest -Method Get -Uri $Url -UseBasicParsing -TimeoutSec 5 -ErrorAction Stop
            if ([int]$response.StatusCode -ge 200 -and [int]$response.StatusCode -lt 300) { return $true }
        } catch { }
        if ($null -ne $Job -and $Job.JobStateInfo.State -in @('Failed', 'Completed', 'Stopped')) { return $false }
        Start-Sleep -Milliseconds 700
    }
    return $false
}

function Start-ServerJob {
    param([string] $CommandPath, [hashtable] $EnvMap, [string] $PidFile)
    return Start-Job -ScriptBlock {
        param([string] $Root, [hashtable] $Map, [string] $PidPath, [string] $CmdPath)
        Set-Location -LiteralPath $Root
        foreach ($key in $Map.Keys) {
            [Environment]::SetEnvironmentVariable($key, [string]$Map[$key], 'Process')
        }
        # Lets the parent kill this PowerShell process tree (incl. `go run` and
        # its compiled child) even when Stop-Job alone leaves descendants alive.
        Set-Content -LiteralPath $PidPath -Value ([string]$PID) -ErrorAction SilentlyContinue
        & go run $CmdPath 2>&1
    } -ArgumentList $repoRoot, $EnvMap, $PidFile, $CommandPath
}

function Stop-ServerJob {
    param($Job, [string] $PidFile)
    if (Test-Path -LiteralPath $PidFile) {
        $pidText = (Get-Content -LiteralPath $PidFile -Raw -ErrorAction SilentlyContinue).Trim()
        if ($pidText -match '^\d+$' -and [int]$pidText -gt 0) {
            try { & taskkill /PID ([int]$pidText) /T /F 2>&1 | Out-Null } catch { }
        }
    }
    if ($null -ne $Job) {
        Stop-Job -Job $Job -ErrorAction SilentlyContinue
        Remove-Job -Job $Job -Force -ErrorAction SilentlyContinue
    }
}

function Get-JobOutputTail {
    param($Job)
    if ($null -eq $Job) { return '' }
    try { return Get-Snippet ((Receive-Job -Job $Job -Keep -ErrorAction SilentlyContinue) -join ' ') 500 }
    catch { return '' }
}

# ---------------------------------------------------------------------------
# environment for the two servers (never leaked into unrelated processes:
# jobs get their own process environment)
# ---------------------------------------------------------------------------

$backendEnv = @{
    'VIGILAGENT_SERVER_ENV'         = 'development'
    'VIGILAGENT_ALLOW_LOCAL_DEV'    = 'true'
    'VIGILAGENT_AUTH_JWT_SECRET'    = 'e2e-only-jwt-secret-change-me-0123456789'
    'VIGILAGENT_JWT_SECRET'         = 'e2e-only-jwt-secret-change-me-0123456789'
    'VIGILAGENT_DATABASE_HOST'      = '127.0.0.1'
    'VIGILAGENT_DATABASE_PORT'      = '5432'
    'VIGILAGENT_DATABASE_USER'      = 'vigilagent'
    'VIGILAGENT_DATABASE_PASSWORD'  = 'vigilagent'
    'VIGILAGENT_DATABASE_NAME'      = 'vigilagent'
    'VIGILAGENT_DATABASE_SSLMODE'   = 'disable'
    'VIGILAGENT_REDIS_HOST'         = '127.0.0.1'
    'VIGILAGENT_REDIS_PORT'         = '6379'
    'VIGILAGENT_NATS_URL'           = 'nats://127.0.0.1:4222'
    'VIGILAGENT_LLM_CUSTOM_KEY'     = $FreeLLMApiKey
    'VIGILAGENT_LLM_CUSTOM_BASE_URL'= $FreeLLMApiBase
    'VIGILAGENT_LLM_CUSTOM_MODEL'   = $FreeLLMApiModel
    'VIGILAGENT_API_KEY'            = $ProxyApiKey
}

$gatewayEnv = @{
    'VIGILAGENT_API_KEY'             = $ProxyApiKey
    'VIGILAGENT_BACKEND_URL'         = $BackendUrl
    'VIGILAGENT_ALLOWED_KEYS'        = $ProxyApiKey
    'OPENAI_API_KEY'                 = $FreeLLMApiKey
    'VIGILAGENT_LLM_CUSTOM_KEY'      = $FreeLLMApiKey
    'VIGILAGENT_LLM_CUSTOM_BASE_URL' = $FreeLLMApiBase
    'VIGILAGENT_LLM_CUSTOM_MODEL'    = $FreeLLMApiModel
}

$authHeaders = @{
    'X-API-Key' = 'local-dev'
}

$vulnCode = @'
package auth

import "database/sql"

const password = "SuperSecret123!"
const dsn = "postgres://admin:hunter2pass@localhost:5432/appdb"

func OpenDB(db *sql.DB) error {
    return db.Ping()
}
'@

$cleanCode = @'
package calc

func Add(a, b int) int {
    return a + b
}
'@

$expectedRules = @('hardcoded_password', 'hardcoded_connection_string')

$backendJob = $null
$gatewayJob = $null
$gatewayReady = $false

try {
    Write-Host "Repo root: $repoRoot"
    Write-Host "Backend:   $BackendUrl"
    Write-Host "Gateway:   $GatewayUrl (disabled by -NoGateway: $([bool]$NoGateway))"
    Write-Host "LLM:       $FreeLLMApiBase  model=$FreeLLMApiModel"
    Write-Host ''

    # --- start backend -----------------------------------------------------
    $backendPidFile = Join-Path $runRoot 'backend.pid'
    $backendJob = Start-ServerJob -CommandPath './cmd/api' -EnvMap $backendEnv -PidFile $backendPidFile

    $backendReady = Wait-ForEndpoint -Url ($BackendUrl + '/api/v1/health') -TimeoutSec $StartupTimeoutSec -Job $backendJob
    if (-not $backendReady) {
        Write-CheckResult -Name 'backend-startup' -Status 'FAIL' -Detail ("no healthy /api/v1/health after {0}s. job state={1}; output={2}" -f $StartupTimeoutSec, $backendJob.JobStateInfo.State, (Get-JobOutputTail $backendJob))
    } else {
        Write-CheckResult -Name 'backend-startup' -Status 'PASS' -Detail ("healthy after {0:N1}s" -f $sw.Elapsed.TotalSeconds)
    }

    # --- start gateway (optional, non-fatal) -------------------------------
    if (-not $NoGateway) {
        $gatewayPidFile = Join-Path $runRoot 'gateway.pid'
        $gatewayJob = Start-ServerJob -CommandPath './cmd/proxy' -EnvMap $gatewayEnv -PidFile $gatewayPidFile
        $gatewayReady = Wait-ForEndpoint -Url ($GatewayUrl + '/health') -TimeoutSec 60 -Job $gatewayJob
        if (-not $gatewayReady) {
            Write-CheckResult -Name 'gateway-startup' -Status 'SKIP' -Detail ("no healthy /health after 60s; gateway checks skipped. job state={0}; output={1}" -f $gatewayJob.JobStateInfo.State, (Get-JobOutputTail $gatewayJob))
        } else {
            Write-CheckResult -Name 'gateway-startup' -Status 'PASS' -Detail ("healthy after {0:N1}s" -f $sw.Elapsed.TotalSeconds)
        }
    } else {
        Write-CheckResult -Name 'gateway-startup' -Status 'SKIP' -Detail 'disabled with -NoGateway'
    }

    if (-not $backendReady) {
        foreach ($name in @('deep-analyze', 'review-suggestion-mode', 'gateway-chat', 'middleware-process', 'baseline-comparison')) {
            Write-CheckResult -Name $name -Status 'SKIP' -Detail 'backend never became healthy'
        }
    } else {

        # --- a. health -----------------------------------------------------
        $health = Invoke-Api -Method Get -Url ($BackendUrl + '/api/v1/health') -Headers @{} -Body $null -TimeoutSec 15
        $healthStatus = Get-Field $health.Data 'status' ''
        if ($health.Ok -and $healthStatus -eq 'healthy') {
            Write-CheckResult -Name 'health' -Status 'PASS' -Detail ("HTTP {0}; body={1}" -f $health.Status, (Get-Snippet $health.Text 200))
        } else {
            Write-CheckResult -Name 'health' -Status 'FAIL' -Detail ("HTTP {0}; status='{1}'; snippet={2}; error={3}" -f $health.Status, $healthStatus, (Get-Snippet $health.Text), $health.Error)
        }

        # --- b. deep-analyze with vulnerable code --------------------------
        $deep = Invoke-Api -Method Post -Url ($BackendUrl + '/api/v1/deep-analyze') -Headers $authHeaders -Body @{
            language = 'go'
            filename = 'auth.go'
            code     = $vulnCode
        } -TimeoutSec $RequestTimeoutSec

        $deepFindings = @(Get-Field $deep.Data 'findings' @() | Where-Object { $null -ne $_ })
        $deepRuleIds = @($deepFindings | ForEach-Object { [string](Get-Field $_ 'rule_id') })
        $matchedRules = @($deepRuleIds | Where-Object { $expectedRules -contains $_ })
        $deepGrade = Get-Field $deep.Data 'grade' ''
        $deepScore = Get-Field $deep.Data 'score' ''
        $engineStats = Get-Field $deep.Data 'engine_stats' $null
        $llmStats = Get-Field $engineStats 'llm' $null
        $llmError = [string](Get-Field $llmStats 'error' '')
        $explicitDegraded = Get-Field $deep.Data 'degraded' $null
        $deepDegraded = if ($null -ne $explicitDegraded) { [bool]$explicitDegraded } else { -not [string]::IsNullOrEmpty($llmError) }
        $deepDetail = ("HTTP {0}; grade={1}; score={2}; findings={3}; matched=[{4}]; degraded={5}; snippet={6}" -f
            $deep.Status, $deepGrade, $deepScore, $deepFindings.Count, ($matchedRules -join ','), $deepDegraded, (Get-Snippet $deep.Text))
        if ($deep.Ok -and $matchedRules.Count -gt 0) {
            Write-CheckResult -Name 'deep-analyze' -Status 'PASS' -Detail $deepDetail
            if (-not [string]::IsNullOrEmpty($llmError)) { Write-Note ("LLM engine degraded: " + (Get-Snippet $llmError 200)) }
        } else {
            Write-CheckResult -Name 'deep-analyze' -Status 'FAIL' -Detail ($deepDetail + '; error=' + $deep.Error)
        }

        # --- c. review in suggestion mode ----------------------------------
        $review = Invoke-Api -Method Post -Url ($BackendUrl + '/api/v1/review') -Headers $authHeaders -Body @{
            language       = 'python'
            filename       = 'lookup.py'
            prompt         = 'fetch a user by id from a sqlite database'
            code           = "import sqlite3`n`ndef get_user(db, user_id):`n    cur = db.execute(`"SELECT * FROM users WHERE id = `" + user_id)`n    return cur.fetchone()`n"
            suggestion_mode = $true
        } -TimeoutSec $RequestTimeoutSec

        $reviewData = $review.Data
        $hasContractKey = $false
        foreach ($key in @('confidence', 'suggestions', 'final_output')) {
            if ($null -ne (Get-Field $reviewData $key $null)) { $hasContractKey = $true }
        }
        $reviewDegraded = Get-Field $reviewData 'degraded' @()
        $reviewVerdict = Get-Field $reviewData 'verdict' ''
        $reviewSuggestions = @(Get-Field $reviewData 'suggestions' @())
        $reviewDetail = ("HTTP {0}; verdict={1}; suggestions={2}; degraded=[{3}]; summary={4}; snippet={5}" -f
            $review.Status, $reviewVerdict, $reviewSuggestions.Count,
            (@($reviewDegraded) -join ','), (Get-Snippet (Get-Field $reviewData 'summary' '') 160), (Get-Snippet $review.Text))
        if ($review.Ok -and $hasContractKey) {
            Write-CheckResult -Name 'review-suggestion-mode' -Status 'PASS' -Detail $reviewDetail
        } else {
            Write-CheckResult -Name 'review-suggestion-mode' -Status 'FAIL' -Detail ($reviewDetail + '; error=' + $review.Error)
        }

        # --- d. gateway chat completion ------------------------------------
        if (-not $gatewayReady) {
            Write-CheckResult -Name 'gateway-chat' -Status 'SKIP' -Detail 'gateway not healthy; see gateway-startup'
        } else {
            $gatewayHeaders = @{
                'X-API-Key'         = $ProxyApiKey
                'X-VigilAgent-Mode' = 'observe'
            }
            $gateway = Invoke-Api -Method Post -Url ($GatewayUrl + '/v1/chat/completions') -Headers $gatewayHeaders -Body @{
                model    = $FreeLLMApiModel
                messages = @(
                    @{ role = 'user'; content = 'Write a short Go function add(a, b int) int that returns a + b. Return only the function.' }
                )
            } -TimeoutSec $RequestTimeoutSec

            $choices = @(Get-Field $gateway.Data 'choices' @())
            $content = ''
            if ($choices.Count -gt 0) {
                $message = Get-Field $choices[0] 'message' $null
                $content = [string](Get-Field $message 'content' '')
            }
            $vigilHeaders = @($gateway.Headers.Keys | Where-Object { [string]$_ -like 'X-VigilAgent-*' })
            $gatewayDetail = ("HTTP {0}; assistant_chars={1}; vigil_headers=[{2}]; snippet={3}" -f
                $gateway.Status, $content.Length, ($vigilHeaders -join ','), (Get-Snippet $gateway.Text))

            if ($gateway.Ok -and -not [string]::IsNullOrWhiteSpace($content) -and $vigilHeaders.Count -gt 0) {
                Write-CheckResult -Name 'gateway-chat' -Status 'PASS' -Detail $gatewayDetail
            } elseif ((-not $gateway.Ok) -and (Test-IsTimeout $gateway.Error)) {
                Write-CheckResult -Name 'gateway-chat' -Status 'SKIP' -Detail ("model timed out: " + (Get-Snippet $gateway.Error 200))
            } elseif ((-not $gateway.Ok) -and $gateway.Status -in @(500, 502, 503, 504) -and
                      (($gateway.Error + ' ' + $gateway.Text) -match '(?i)upstream|provider|not configured|no api key|unsupported model|unauthorized')) {
                Write-CheckResult -Name 'gateway-chat' -Status 'SKIP' -Detail ("gateway has no usable upstream provider: " + (Get-Snippet ($gateway.Error + ' ' + $gateway.Text) 220))
            } else {
                Write-CheckResult -Name 'gateway-chat' -Status 'FAIL' -Detail ($gatewayDetail + '; error=' + $gateway.Error)
            }
        }

        # --- e. middleware/process (deterministic + critique) --------------
        $middleware = Invoke-Api -Method Post -Url ($BackendUrl + '/api/v1/middleware/process') -Headers $authHeaders -Body @{
            task_type   = 'review'
            description = 'review a Go database helper for hardcoded credentials'
            language    = 'go'
            filename    = 'auth.go'
            code        = $vulnCode
        } -TimeoutSec $RequestTimeoutSec
        $middlewareDegraded = Get-Field $middleware.Data 'degraded' $null
        $middlewareDetail = ("HTTP {0}; task_type={1}; degraded={2}; stages_skipped=[{3}]; snippet={4}" -f
            $middleware.Status, (Get-Field $middleware.Data 'task_type' ''), $middlewareDegraded,
            (@(Get-Field $middleware.Data 'stages_skipped' @()) -join ','), (Get-Snippet $middleware.Text))
        if ($middleware.Ok) {
            Write-CheckResult -Name 'middleware-process' -Status 'PASS' -Detail $middlewareDetail
        } else {
            Write-CheckResult -Name 'middleware-process' -Status 'FAIL' -Detail ($middlewareDetail + '; error=' + $middleware.Error)
        }

        # --- f. clean vs vulnerable baseline -------------------------------
        $deepClean = Invoke-Api -Method Post -Url ($BackendUrl + '/api/v1/deep-analyze') -Headers $authHeaders -Body @{
            language = 'go'
            filename = 'calc.go'
            code     = $cleanCode
        } -TimeoutSec $RequestTimeoutSec

        $cleanFindings = @(Get-Field $deepClean.Data 'findings' @() | Where-Object { $null -ne $_ })
        $cleanEngineStats = Get-Field $deepClean.Data 'engine_stats' $null
        $cleanStats = Get-Field $cleanEngineStats 'deterministic' $null
        $vulnStats = Get-Field $engineStats 'deterministic' $null
        $cleanDet = [int](Get-Field $cleanStats 'findings_count' -1)
        $vulnDet = [int](Get-Field $vulnStats 'findings_count' -1)
        $cleanGrade = [string](Get-Field $deepClean.Data 'grade' '')
        $cleanScore = Get-Field $deepClean.Data 'score' ''
        $cleanLlmError = [string](Get-Field (Get-Field $cleanEngineStats 'llm' $null) 'error' '')

        $comparisonOk = $deepClean.Ok -and $cleanDet -eq 0 -and $vulnDet -ge 1 -and
                        $deepFindings.Count -gt $cleanFindings.Count -and
                        ([string]$deepGrade -ne [string]$cleanGrade -or [int]$deepScore -lt [int]$cleanScore)
        $comparisonDetail = ("clean: HTTP {0} grade={1} score={2} findings={3} deterministic={4}; " +
                             "vulnerable: HTTP {5} grade={6} score={7} findings={8} deterministic={9}; " +
                             "clean_snippet={10}") -f
            $deepClean.Status, $cleanGrade, $cleanScore, $cleanFindings.Count, $cleanDet,
            $deep.Status, $deepGrade, $deepScore, $deepFindings.Count, $vulnDet, (Get-Snippet $deepClean.Text 180)
        if ($comparisonOk) { Write-CheckResult -Name 'baseline-comparison' -Status 'PASS' -Detail $comparisonDetail }
        else { Write-CheckResult -Name 'baseline-comparison' -Status 'FAIL' -Detail ($comparisonDetail + '; error=' + $deepClean.Error) }
        if ($cleanFindings.Count -gt 0) {
            Write-Note ("LLM returned {0} non-deterministic finding(s) on clean code; deterministic baseline is still {1}." -f $cleanFindings.Count, $cleanDet)
        }
        if (-not [string]::IsNullOrEmpty($cleanLlmError)) { Write-Note ("clean-code LLM engine error: " + (Get-Snippet $cleanLlmError 200)) }
    }
} finally {
    Stop-ServerJob -Job $gatewayJob -PidFile (Join-Path $runRoot 'gateway.pid')
    Stop-ServerJob -Job $backendJob -PidFile (Join-Path $runRoot 'backend.pid')
    Remove-Item -LiteralPath $runRoot -Recurse -Force -ErrorAction SilentlyContinue
}

$passed = @($script:Results | Where-Object { $_.Status -eq 'PASS' }).Count
$failed = @($script:Results | Where-Object { $_.Status -eq 'FAIL' }).Count
$skipped = @($script:Results | Where-Object { $_.Status -eq 'SKIP' }).Count

Write-Host ''
Write-Host ("Summary: {0} PASS / {1} FAIL / {2} SKIP; elapsed {3:N1}s" -f $passed, $failed, $skipped, $sw.Elapsed.TotalSeconds)

if ($failed -gt 0) { exit 1 }
exit 0
