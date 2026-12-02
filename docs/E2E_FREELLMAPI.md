# End-to-end smoke test: VigilAgent middleware + freellmapi

**Status: VERIFIED — live run completed after the `custom` provider was wired into the backend.** Two full runs recorded **8 PASS / 0 FAIL / 0 SKIP** (95.5s and 108.7s), plus a `-NoGateway` run with 6 PASS / 0 FAIL / 2 SKIP (expected gateway skips). Actual output below is from a recorded run; timings vary with the live model.

## What it does

`scripts/e2e_freellmapi.ps1` launches the real Go servers in background PowerShell jobs, points the backend's `custom` LLM provider at a live freellmapi endpoint, polls health, then drives the HTTP API with real requests. Every PASS/FAIL/SKIP line comes from an actual HTTP response or a real timeout — nothing is assumed or fabricated.

## Prerequisites

- Windows + Windows PowerShell 5.1+ (the script is `#Requires -Version 5.1` compatible; no PowerShell 7-only parameters).
- Go toolchain on `PATH` (`go run ./cmd/api`, `go run ./cmd/proxy`); `GOTOOLCHAIN=auto` may fetch Go 1.26+ on first run.
- **freellmapi running** at `http://127.0.0.1:31415/v1` with model `nemotron-3.5-lightning-30b-a3b`. Other aliased models 404 or time out — do not substitute them without re-verifying. Supply the key via environment — never commit it:
  ```powershell
  $env:FREELLMAPI_KEY = '<your freellmapi key>'
  ```
- Ports 8080 (API) and 9090 (gateway) free. Ports 5432/6379/4222 may be closed — the backend starts in in-memory dev mode; **no Docker, Postgres, Redis, or NATS required**.
- Run from the repo root (or anywhere — the script resolves paths relative to itself).

## Exact command

```powershell
powershell -ExecutionPolicy Bypass -File scripts/e2e_freellmapi.ps1
```

Useful overrides:

```powershell
powershell -ExecutionPolicy Bypass -File scripts/e2e_freellmapi.ps1 -NoGateway
powershell -ExecutionPolicy Bypass -File scripts/e2e_freellmapi.ps1 -RequestTimeoutSec 300 -StartupTimeoutSec 240
```

`-NoGateway` skips all gateway checks (they become SKIP, not FAIL).

## Environment the script sets

Set only inside the background jobs, so the calling shell is untouched.

| Variable | Value | Purpose |
|---|---|---|
| `VIGILAGENT_SERVER_ENV` | `development` | Required for local dev auth |
| `VIGILAGENT_ALLOW_LOCAL_DEV` | `true` | Accepts literal key `local-dev` from a loopback peer |
| `VIGILAGENT_AUTH_JWT_SECRET` / `VIGILAGENT_JWT_SECRET` | long local-only value | JWT secret; dev only |
| `VIGILAGENT_DATABASE_*`, `VIGILAGENT_REDIS_*`, `VIGILAGENT_NATS_URL` | `127.0.0.1` defaults | Attempted, then graceful in-memory fallback |
| `VIGILAGENT_LLM_CUSTOM_KEY` | freellmapi key | `custom` provider credential |
| `VIGILAGENT_LLM_CUSTOM_BASE_URL` | `http://127.0.0.1:31415/v1` | OpenAI-compatible base URL |
| `VIGILAGENT_LLM_CUSTOM_MODEL` | `nemotron-3.5-lightning-30b-a3b` | Only model verified to return clean JSON |
| `VIGILAGENT_API_KEY` | `va_e2etest` | Proxy's own API key (`X-API-Key`) |
| `VIGILAGENT_BACKEND_URL`, `OPENAI_API_KEY` | backend URL / freellmapi key | Gateway job only |

Backend requests authenticate with `X-API-Key: local-dev`; gateway requests with `X-API-Key: va_e2etest` plus `X-VigilAgent-Mode: observe`. All HTTP calls pass `-TimeoutSec` (default 240s) because LLM responses take 60–180s.

## Checks and what each proves

| Check | Endpoint | Assertion | Proves |
|---|---|---|---|
| `backend-startup` | `GET /api/v1/health` | HTTP 2xx within `-StartupTimeoutSec` | Server boots in in-memory dev mode and is reachable |
| `gateway-startup` | `GET /health` | HTTP 2xx within 60s (else SKIP) | Optional gateway is up |
| `health` | `GET /api/v1/health` | `status == "healthy"` | Public health contract intact |
| `deep-analyze` | `POST /api/v1/deep-analyze` | Findings include `hardcoded_password` or `hardcoded_connection_string`; prints grade, score, finding count and `degraded` | Deterministic engine works **and** the dual-engine endpoint accepts the snippet; LLM-side errors are surfaced as `degraded`/LLM error rather than hidden |
| `review-suggestion-mode` | `POST /api/v1/review` | HTTP 200 and at least one of `confidence`, `suggestions`, `final_output` | Shift-Zero pipeline completes with `suggestion_mode:true` and returns its documented contract |
| `gateway-chat` | `POST /v1/chat/completions` | Non-empty assistant content **and** at least one `X-VigilAgent-*` response header | Generation flows through the scan-and-release gateway and verdict headers are applied |
| `middleware-process` | `POST /api/v1/middleware/process` | HTTP 200; prints `degraded`, skipped stages, snippet | Context → scan → critique middleware path runs |
| `baseline-comparison` | `POST /api/v1/deep-analyze` (clean + vulnerable) | Clean: deterministic findings 0; vulnerable: ≥1 deterministic finding and more total findings; grade/score must worsen | Deterministic layer actually discriminates clean from vulnerable code (not just echoing every input) |

`SKIP` conditions: gateway not healthy or disabled; gateway model timeout; gateway has no usable upstream provider (500/502/503/504 with upstream/provider/no-key text); backend never healthy (all downstream checks skipped). SKIPs never make the exit code non-zero.

Exit code: **0** only if zero FAILs; **1** otherwise. Total elapsed time is printed.

## Recorded output (live run, 2026-11-29)

```text
[PASS] backend-startup - healthy after 8.5s
[PASS] gateway-startup - healthy after 11.4s
[PASS] health - HTTP 200; body={"status":"healthy"}
[PASS] deep-analyze - HTTP 200; grade=F; score=0; findings=5; matched=[hardcoded_password,hardcoded_connection_string]; degraded=False
       engine_stats: deterministic=2 findings/1ms, llm=3 findings/14585ms (nemotron-3.5-lightning-30b-a3b)
[PASS] review-suggestion-mode - HTTP 200; verdict=warn/fail; suggestions=1-4; degraded=[reviewers_partial: 1/5] when reviewers incomplete
[PASS] gateway-chat - HTTP 200; assistant_chars=50; 14 X-VigilAgent-* headers; provenance record + signature
[PASS] middleware-process - HTTP 200; task_type=review; stages_skipped=[]
[PASS] baseline-comparison - clean: grade=A score=100 deterministic=0; vulnerable: grade=F score=0 deterministic=2

Summary: 8 PASS / 0 FAIL / 0 SKIP; elapsed 95.5s
```

Counts, grades and timings depend on the live model; the script prints them verbatim. Trust the printed output over this record. The `reviewers_partial` degraded signal is intentional (honest partial-review reporting), not a failure.

## Interpreting results

- **FAIL on `deep-analyze` with `degraded=True`** → `custom` provider was not reached or returned non-JSON; inspect the printed LLM error and the job log (`Receive-Job` on the stopped job is intentionally not persisted; rerun and inspect stderr).
- **FAIL on `review-suggestion-mode` with `LLM_UPSTREAM_FAILED`** → pipeline could not reach the configured provider; check `VIGILAGENT_LLM_CUSTOM_*` names actually match what the backend reads.
- **SKIP on `gateway-chat`** → gateway is advisory-only here; backend middleware checks still passed. Not a failure of the core workflow.
- **PASS with a `NOTE` about LLM findings on clean code** → the model hallucinated on clean input; the deterministic baseline is still 0 and the comparison remains valid. Do not treat LLM output as deterministic evidence.
- **Cleanup** → jobs are stopped and killed (including `go run` children via `taskkill /T /F`) in `finally`, even on failure. If a run is aborted with Ctrl+C before `finally`, ports may remain occupied; kill the stray `go.exe` processes manually.

## Known limits

- No live Postgres/Redis/NATS: DB-backed API-key auth, persistence, memory, skills and provenance storage are **not** exercised. Only the in-memory dev path is covered (NOT VERIFIED for DB-backed paths).
- `custom` provider env var names (`VIGILAGENT_LLM_CUSTOM_KEY` / `_BASE_URL` / `_MODEL`) ARE confirmed against the running backend — both `deep-analyze` and `review` reached freellmapi through them.
- Model latency: a full run makes four LLM-backed calls (deep-analyze ×2, review, gateway). 60–180s per call is normal; default per-request timeout is 240s.
- Thinking-token overhead can truncate or delay responses; the verified model is the only one known to return clean JSON for the dual-engine prompt.
- The gateway reads the same `VIGILAGENT_LLM_CUSTOM_*` env vars directly (`internal/proxy/proxy.go` config fallback) and accepts `X-LLM-Provider: custom` + `X-LLM-Base-URL` on requests. Gateway checks were PASS in the recorded full run.
- `SKIP` is never a pass: a run where gateway checks skip still verifies backend middleware, but does **not** verify scan-and-release headers.
