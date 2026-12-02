# Deployment Guide

> Complete guide for deploying VigilAgent across all supported environments.

---

## Table of Contents

- [Overview](#overview)
- [Prerequisites](#prerequisites)
- [Environment Configuration](#environment-configuration)
- [Local Development](#local-development)
- [Docker Deployment](#docker-deployment)
- [Kubernetes Deployment](#kubernetes-deployment)
- [Database Migrations](#database-migrations)
- [MCP Server Distribution](#mcp-server-distribution)
- [VS Code Extension Publishing](#vs-code-extension-publishing)
- [Health Checks & Monitoring](#health-checks--monitoring)
- [Production Checklist](#production-checklist)
- [Branch Protection — Block Merges on Failed Security CI](#branch-protection--block-merges-on-failed-security-ci)
- [Troubleshooting](#troubleshooting)

---

## Overview

VigilAgent supports multiple deployment models:

| Model          | Best For                            | Complexity |
|----------------|-------------------------------------|------------|
| Local (`make`) | Development and debugging           | Low        |
| Docker         | Single-server or staging            | Medium     |
| Kubernetes     | Production multi-node clusters      | High       |

---

## Prerequisites

| Dependency        | Minimum Version | Purpose                            |
|-------------------|-----------------|------------------------------------|
| Go                | 1.26+           | Building from source               |
| Docker            | 24.0+           | Container builds                   |
| Docker Compose    | 2.20+           | Local infrastructure stack         |
| kubectl           | 1.28+           | Kubernetes deployments             |
| PostgreSQL        | 16              | Primary database (with pgvector)   |
| Redis             | 7.0+            | Caching and rate limiting          |
| NATS              | 2.10+           | Message queue (JetStream enabled)  |

---

## Environment Configuration

### Step 1: Copy the Environment Template

```bash
cp .env.example .env
```

### Step 2: Configure Required Variables

Variable names are derived mechanically from the config keys in
`internal/config/config.go`: prefix `VIGILAGENT_` plus the config path with
`.` replaced by `_` (`server.env` → `VIGILAGENT_SERVER_ENV`,
`auth.jwt_secret` → `VIGILAGENT_AUTH_JWT_SECRET`). Viper silently ignores
anything that does not match a config key, so a typo fails without an error —
it just falls back to the default.

#### Server
```env
VIGILAGENT_SERVER_PORT=8080
VIGILAGENT_SERVER_ENV=production          # development | staging | production
VIGILAGENT_SERVER_BASE_URL=https://api.yourdomain.com
VIGILAGENT_SERVER_RATE_LIMIT_PER_MIN=300
```

#### Database (PostgreSQL + pgvector)
```env
VIGILAGENT_DATABASE_HOST=localhost
VIGILAGENT_DATABASE_PORT=5432
VIGILAGENT_DATABASE_USER=vigilagent
VIGILAGENT_DATABASE_PASSWORD=your-secure-password
VIGILAGENT_DATABASE_NAME=vigilagent
VIGILAGENT_DATABASE_SSLMODE=require      # disable | require | verify-ca | verify-full
VIGILAGENT_DATABASE_MAX_OPEN_CONNS=25
VIGILAGENT_DATABASE_MAX_IDLE_CONNS=10
VIGILAGENT_DATABASE_MAX_LIFETIME=5m
VIGILAGENT_DATABASE_SLOW_QUERY_THRESHOLD=200ms
```

> `VIGILAGENT_DATABASE_SSLMODE=disable` is rejected when
> `VIGILAGENT_SERVER_ENV=production` (`Config.Validate`), so production startup
> fails before the listener binds. Set `require` (or stricter).

#### Redis
```env
VIGILAGENT_REDIS_HOST=localhost
VIGILAGENT_REDIS_PORT=6379
VIGILAGENT_REDIS_PASSWORD=
VIGILAGENT_REDIS_DB=0
```

#### NATS JetStream
```env
VIGILAGENT_NATS_URL=nats://localhost:4222
VIGILAGENT_NATS_STREAM=vigilagent
```

> The code reads a full NATS **URL** (`nats.url`). There is no
> `VIGILAGENT_NATS_HOST` variable — setting one has no effect.

#### Authentication
```env
VIGILAGENT_AUTH_JWT_SECRET=your-256-bit-secret-key   # MUST be changed in production, >= 32 chars
VIGILAGENT_AUTH_JWT_EXPIRATION=24h
VIGILAGENT_AUTH_JWT_AUDIENCE=vigilagent-api
VIGILAGENT_AUTH_JWT_BIND_TO_IP=true
VIGILAGENT_AUTH_JWT_BIND_TO_USER_AGENT=true
VIGILAGENT_AUTH_API_KEY_PREFIX=vgl_sk_
```

#### LLM Provider API Keys
At least one provider key is required when `VIGILAGENT_SERVER_ENV=production`.
```env
VIGILAGENT_LLM_OPENAI_KEY=sk-...
VIGILAGENT_LLM_ANTHROPIC_KEY=sk-ant-...
VIGILAGENT_LLM_GEMINI_KEY=AIza...
VIGILAGENT_LLM_OPENROUTER_KEY=sk-or-...
VIGILAGENT_LLM_MISTRAL_KEY=...
VIGILAGENT_LLM_GROQ_KEY=gsk_...
VIGILAGENT_LLM_NVIDIA_NIM_KEY=nvapi-...
VIGILAGENT_LLM_COHERE_KEY=...
VIGILAGENT_LLM_DEFAULT_MODEL=gpt-4o
VIGILAGENT_LLM_BUDGET_PER_TASK=1.00
VIGILAGENT_LLM_MAX_TOKENS=4096
```

#### CORS
```env
# Comma-separated. "*" is rejected in production.
VIGILAGENT_CORS_ALLOWED_ORIGINS=https://app.yourdomain.com
```

#### Logging
```env
VIGILAGENT_LOG_LEVEL=info           # debug | info | warn | error
VIGILAGENT_LOG_FORMAT=json          # json | text
```

#### Migrations
```env
# Apply pending migrations inside the API process at startup.
# true for local development; false in production (use cmd/migrate instead).
VIGILAGENT_RUN_MIGRATIONS=true
# Directory with NNNNNN_description.up.sql files (default: ./migrations)
MIGRATIONS_DIR=migrations
# How long to wait for the migration advisory lock before failing (default 60s)
MIGRATIONS_LOCK_TIMEOUT=60s
```

### YAML Configuration

Alternatively, use YAML config files in `configs/`:
- `configs/config.yaml` — Default local configuration

---

## Local Development

### Start Infrastructure Services

```bash
docker compose -f docker-compose.dev.yml up -d
```

This starts:
| Service    | Address           |
|------------|-------------------|
| PostgreSQL | `localhost:5432`  |
| Redis      | `localhost:6379`  |
| NATS       | `localhost:4222`  |
| NATS Mgmt  | `localhost:8222`  |

### Run Database Migrations

```bash
make migrate
```

### Start the API Server

```bash
make run
```

Server starts on `http://localhost:8080`.

### Start the LLM Proxy (Optional)

```bash
go run ./cmd/proxy
```

Proxy starts on `http://localhost:9090`.

### Verify

```bash
curl http://localhost:8080/api/v1/health
# {"status":"healthy","timestamp":"..."}

curl http://localhost:8080/api/v1/ready
# {"status":"ready","dependencies":{"postgres":"ok","redis":"ok","nats":"ok"}}
```

---

## Docker Deployment

### Build the Production Image

```bash
make docker-build
```

This executes a multi-stage Docker build:
1. **Builder stage** (`golang:1.26-alpine`): Compiles static Go binaries (`vigil-api`, `healthcheck`, `vigil-migrate`) with CGO disabled and debug symbols stripped
2. **Production stage** (`alpine:3.23`): Minimal image with `ca-certificates` and `tzdata`, the three binaries above, `/app/migrations`, running as `nobody`

The image ships a `HEALTHCHECK` that runs `/app/healthcheck` (TCP dial to
`127.0.0.1:8080`, override with `HEALTHCHECK_ADDR`) and `vigil-migrate`, which
is the production migration path (`vigil-migrate up`).

### Run the Container

```bash
make docker-run
```

Or manually:

```bash
docker run -d \
  --name vigilagent \
  -p 8080:8080 \
  --env-file .env \
  vigilagent:latest
```

### Docker Compose (Full Stack)

For a complete production-like deployment, create a `docker-compose.yml`:

```yaml
version: "3.9"
services:
  api:
    build:
      context: .
      target: prod
    ports:
      - "8080:8080"
    env_file: .env
    depends_on:
      postgres:
        condition: service_healthy
      redis:
        condition: service_healthy
      nats:
        condition: service_started
    healthcheck:
      # /app/healthcheck takes no arguments; it dials 127.0.0.1:8080 by default
      # (override with the HEALTHCHECK_ADDR env var).
      test: ["CMD", "/app/healthcheck"]
      interval: 30s
      timeout: 5s
      retries: 3

  postgres:
    image: pgvector/pgvector:pg16
    environment:
      POSTGRES_DB: vigilagent
      POSTGRES_USER: vigilagent
      POSTGRES_PASSWORD: ${VIGILAGENT_DATABASE_PASSWORD}
    volumes:
      - pgdata:/var/lib/postgresql/data
    healthcheck:
      test: ["CMD-SHELL", "pg_isready -U vigilagent"]
      interval: 10s
      timeout: 5s
      retries: 5

  redis:
    image: redis:7-alpine
    healthcheck:
      test: ["CMD", "redis-cli", "ping"]
      interval: 10s
      timeout: 5s
      retries: 3

  nats:
    image: nats:2.10
    command: ["--jetstream"]

volumes:
  pgdata:
```

---

## Kubernetes Deployment

Raw Kubernetes manifests are provided in the `k8s/` directory.

### Apply Manifests

Order matters: the Secret and ConfigMap must exist before the Deployment
schedules pods (a missing `secretKeyRef` parks pods in
`CreateContainerConfigError`).

```bash
kubectl create namespace vigilagent

# 1. Secret — must contain the keys the Deployment references:
#    db-host, db-password, jwt-secret, openai-key
#    (optional: db-user, db-name, redis-host, redis-password)
kubectl -n vigilagent create secret generic vigilagent-secrets \
  --from-literal=db-host=postgres.example.internal \
  --from-literal=db-user=vigilagent \
  --from-literal=db-password='...' \
  --from-literal=db-name=vigilagent \
  --from-literal=redis-host=redis.example.internal \
  --from-literal=redis-password='...' \
  --from-literal=jwt-secret="$(openssl rand -base64 48)" \
  --from-literal=openai-key=sk-...

# 2. Config + workload
kubectl apply -f k8s/configmap.yaml
kubectl apply -f k8s/
```

### Key Manifests

| File                    | Resource                                |
|-------------------------|-----------------------------------------|
| `deployment.yaml`       | API server deployment with replicas     |
| `service.yaml`          | ClusterIP/LoadBalancer service          |
| `configmap.yaml`        | Non-sensitive configuration (wired in via `envFrom`) |
| `ingress.yaml`          | Ingress rules for external access       |
| `hpa.yaml`              | Horizontal Pod Autoscaler               |

### How configuration reaches the container

`k8s/configmap.yaml` is loaded with `envFrom.configMapRef`, `k8s/deployment.yaml`
adds the secrets with `secretKeyRef`, and a small number of boot-critical
non-secrets (server env, `sslmode`, CORS origins, NATS URL, `RUN_MIGRATIONS`)
are set directly in the Deployment. Plain `env` entries win over `envFrom`, so
editing the ConfigMap cannot silently reintroduce a default that production
validation rejects (`sslmode=disable`, `cors "*"`).

Every key in the ConfigMap must be the env form of a real Viper key, otherwise
Viper ignores it. Notably:

| Correct key                                  | Common mistake (ignored)              |
|----------------------------------------------|---------------------------------------|
| `VIGILAGENT_SERVER_ENV`                      | `VIGILAGENT_ENV`                      |
| `VIGILAGENT_SERVER_RATE_LIMIT_PER_MIN`       | `VIGILAGENT_RATE_LIMIT_PER_MINUTE`    |
| `VIGILAGENT_AUTH_JWT_SECRET`                 | `VIGILAGENT_JWT_SECRET`               |
| `VIGILAGENT_DATABASE_SSLMODE`                | `VIGILAGENT_DB_SSL_MODE`              |
| `VIGILAGENT_NATS_URL`                        | `VIGILAGENT_NATS_HOST`                |
| `VIGILAGENT_LLM_OPENAI_KEY`                  | `VIGILAGENT_OPENAI_API_KEY`           |
| `VIGILAGENT_CORS_ALLOWED_ORIGINS`            | `CORS_ORIGINS`                        |

### Image tag

The Deployment pins `image: vigilagent/api:1.0.0` with
`imagePullPolicy: IfNotPresent`. Bump the tag for each release; do not use
`latest` — with `Always` every restart silently pulls whatever is published,
which makes rollbacks non-reproducible.

### Health Probes

The Deployment configures three probes. The **startup** probe absorbs slow
boots (dependency retry backoff, and migrations if
`VIGILAGENT_RUN_MIGRATIONS=true`); liveness only starts counting once it
succeeds, so a slow start is not restarted mid-boot.

```yaml
startupProbe:            # 60 * 5s = 5 minutes to become live
  httpGet:
    path: /api/v1/health
    port: http
  periodSeconds: 5
  timeoutSeconds: 3
  failureThreshold: 60

livenessProbe:
  httpGet:
    path: /api/v1/health
    port: http
  initialDelaySeconds: 60
  periodSeconds: 30
  timeoutSeconds: 5
  failureThreshold: 5

readinessProbe:
  httpGet:
    path: /api/v1/ready
    port: http
  initialDelaySeconds: 10
  periodSeconds: 10
  timeoutSeconds: 3
  failureThreshold: 3
```

---

## Database Migrations

### Production: migrate before the rollout

`database.Migrate` takes a PostgreSQL advisory lock so two processes cannot
apply the same migration concurrently. Only one process should run it.

1. Migrations are **not** applied by the API pods: `k8s/deployment.yaml` sets
   `VIGILAGENT_RUN_MIGRATIONS=false`.
2. Run the migration binary once per release, as a Job, using the same image
   and environment as the Deployment:

```yaml
apiVersion: batch/v1
kind: Job
metadata:
  name: vigilagent-migrate
  namespace: vigilagent
spec:
  backoffLimit: 1
  template:
    spec:
      restartPolicy: Never
      containers:
      - name: migrate
        image: vigilagent/api:1.0.0
        imagePullPolicy: IfNotPresent
        command: ["/app/vigil-migrate", "up"]
        envFrom:
        - configMapRef:
            name: vigilagent-config
        env:
        - name: VIGILAGENT_DATABASE_SSLMODE
          value: "require"
        - name: VIGILAGENT_DATABASE_HOST
          valueFrom:
            secretKeyRef: {name: vigilagent-secrets, key: db-host}
        - name: VIGILAGENT_DATABASE_PASSWORD
          valueFrom:
            secretKeyRef: {name: vigilagent-secrets, key: db-password}
```

```bash
kubectl -n vigilagent delete job vigilagent-migrate --ignore-not-found
kubectl apply -f k8s/migrate-job.yaml     # or the snippet above
kubectl -n vigilagent wait --for=condition=complete job/vigilagent-migrate --timeout=600s
kubectl -n vigilagent rollout status deployment/vigilagent-api
```

If a second process starts while the lock is held it polls
`pg_try_advisory_lock` for `MIGRATIONS_LOCK_TIMEOUT` (default `60s`) and then
fails with `timed out ... waiting for migration advisory lock` instead of
blocking forever.

### Run Migrations manually

```bash
# Using Make
make migrate

# Using the binary directly
go run ./cmd/migrate up

# Check current version
go run ./cmd/migrate version

# Check migration status
go run ./cmd/migrate status

# Read-only schema check (tables, pgvector, RLS, app_auth); exits non-zero on failure
go run ./cmd/migrate check

# Revert the newest migration, or every applied migration (DESTRUCTIVE)
go run ./cmd/migrate down
go run ./cmd/migrate down-all
```

`down` and `down-all` delete each reverted version from `schema_migrations` in
the same transaction as the down SQL, so a later `up` re-applies it instead of
silently skipping and leaving an empty schema.

Live verification helpers:

```powershell
# Disposable Postgres+pgvector: up -> check -> down-all -> up (safe)
powershell -NoProfile -ExecutionPolicy Bypass -File scripts/verify_db.ps1

# Live Supabase: up + read-only check only (no down unless -AllowDestructiveDown)
powershell -NoProfile -ExecutionPolicy Bypass -File scripts/verify_supabase.ps1
```

### Local development

Inline migration at API startup is the default
(`VIGILAGENT_RUN_MIGRATIONS=true` when unset), so `go run ./cmd/api` bootstraps
a fresh development database. Set `VIGILAGENT_RUN_MIGRATIONS=false` to require
an explicit `make migrate` step.

### Migration Files

Migrations are stored in `migrations/` using sequential numbering:

```
migrations/
├── 000001_init_schema.up.sql      # Create all tables
└── 000001_init_schema.down.sql    # Drop all tables (rollback)
```

### Supabase Setup

For Supabase-hosted PostgreSQL, use the provided setup script:

```bash
psql $DATABASE_URL < configs/supabase_setup.sql
```

---

## MCP Server Distribution

The MCP server (`cmd/mcp`) is distributed as a cross-platform npm package.

### Build Cross-Platform Binaries

```bash
make mcp-binary
```

Compiles static Go binaries for:
- `linux/amd64`
- `linux/arm64`
- `darwin/amd64`
- `darwin/arm64`
- `windows/amd64`

### Package for npm

```bash
make mcp-package
```

### Publish to npm

```bash
make mcp-publish
```

### IDE Configuration

After installation, configure in your IDE:

**Cursor / Cline:**
```json
{
  "mcpServers": {
    "vigilagent": {
      "command": "vigilagent-mcp",
      "env": {
        "VIGILAGENT_API_URL": "http://localhost:8080",
        "VIGILAGENT_API_KEY": "vgl_sk_..."
      }
    }
  }
}
```

---

## VS Code Extension Publishing

### Build the Extension

```bash
make extension-package
```

Produces a `.vsix` file in the `dist/` directory.

### Install Locally

```bash
code --install-extension dist/vigilagent-*.vsix
```

### Publish to Marketplace

```bash
make extension-publish
```

---

## Health Checks & Monitoring

### Endpoints

| Endpoint          | Purpose                                    | Auth Required |
|-------------------|--------------------------------------------|---------------|
| `GET /api/v1/health` | Liveness probe — is the process alive?  | No            |
| `GET /api/v1/ready`  | Readiness probe — are dependencies up?  | No            |
| `GET /api/v1/metrics` | Prometheus metrics scrape endpoint     | No            |

### Container Health Check

The `cmd/healthcheck` binary performs a lightweight TCP dial. It reads
`HEALTHCHECK_ADDR` (default `127.0.0.1:8080`) and takes no CLI arguments:

```dockerfile
HEALTHCHECK --interval=30s --timeout=5s --start-period=60s --retries=3 \
  CMD ["/app/healthcheck"]
```

The production image builds and copies that binary (see `Dockerfile`), so the
statement above is true for the shipped image — no extra tooling is installed.

### Prometheus Integration

Add to your `prometheus.yml`:

```yaml
scrape_configs:
  - job_name: vigilagent
    scrape_interval: 15s
    static_configs:
      - targets: ["vigilagent:8080"]
    metrics_path: /api/v1/metrics
```

### Key Metrics to Monitor

| Metric                            | Alert Threshold               |
|-----------------------------------|-------------------------------|
| `http_request_duration_seconds`   | P99 > 5s                     |
| `auth_failures_total`             | > 100/min (brute force)      |
| `nats_queue_depth`                | > 1000 (backlog)             |
| `active_sessions`                 | > 80% of capacity            |
| `slow_query_duration`             | P95 > 1s                     |
| `tokens_consumed_total`           | Budget threshold exceeded    |

---

## Production Checklist

### Security
- [ ] Change `VIGILAGENT_AUTH_JWT_SECRET` from default value (>= 32 chars)
- [ ] Enable `VIGILAGENT_AUTH_JWT_BIND_TO_IP=true`
- [ ] Enable `VIGILAGENT_AUTH_JWT_BIND_TO_USER_AGENT=true`
- [ ] Set `VIGILAGENT_DATABASE_SSLMODE=require` or `verify-full`
- [ ] Configure IP allowlisting for admin endpoints
- [ ] Set `VIGILAGENT_CORS_ALLOWED_ORIGINS` to production origins only (`*` is rejected)
- [ ] Rotate all LLM keys from development keys

### Performance
- [ ] Set `VIGILAGENT_DATABASE_MAX_OPEN_CONNS` based on expected load (recommended: 25-50)
- [ ] Configure `VIGILAGENT_SERVER_RATE_LIMIT_PER_MIN` per tier
- [ ] Enable response compression (Gzip/Brotli)
- [ ] Set appropriate `VIGILAGENT_SERVER_READ_TIMEOUT`, `_WRITE_TIMEOUT`, `_IDLE_TIMEOUT`

### Observability
- [ ] Configure Prometheus scraping on `/api/v1/metrics`
- [ ] Set `VIGILAGENT_LOG_FORMAT=json` for structured log aggregation
- [ ] Configure OpenTelemetry exporter for distributed tracing
- [ ] Set up alerting on key metrics

### Infrastructure
- [ ] Run PostgreSQL with pgvector extension enabled
- [ ] Enable NATS JetStream for persistent message delivery
- [ ] Configure Redis with password and TLS in production
- [ ] Enable Docker HEALTHCHECK or Kubernetes probes (startup + liveness + readiness)
- [ ] Set up database backup and recovery procedures

### Deployment
- [ ] Use multi-stage Docker build (production target)
- [ ] Run container as non-root (`nobody`)
- [ ] Pin the image tag (no `latest`) and use `imagePullPolicy: IfNotPresent`
- [ ] Set `VIGILAGENT_RUN_MIGRATIONS=false` and apply migrations with the `vigil-migrate` Job
- [ ] Set resource limits (CPU/memory) in Kubernetes
- [ ] Configure Horizontal Pod Autoscaler
- [ ] Test rollback procedures

---

## Troubleshooting

### Server Won't Start

| Symptom                          | Cause                           | Fix                                   |
|----------------------------------|---------------------------------|---------------------------------------|
| `connection refused` on DB       | PostgreSQL not running          | `docker compose up -d postgres`       |
| `pgvector extension not found`   | pgvector not installed          | Use `pgvector/pgvector:pg16` image    |
| `NATS connection failed`         | NATS not running                | `docker compose up -d nats`           |
| `auth.jwt_secret is required`    | Missing `VIGILAGENT_AUTH_JWT_SECRET` | Set it in `.env` or the Secret   |
| `database.sslmode must not be 'disable' in production` | `VIGILAGENT_DATABASE_SSLMODE` unset (default `disable`) | Set `VIGILAGENT_DATABASE_SSLMODE=require` |
| `cors.allowed_origins must not contain wildcard '*'` | `VIGILAGENT_CORS_ALLOWED_ORIGINS` unset (default `*`) | Set explicit origins |
| `port already in use`            | Another process on 8080         | Change `VIGILAGENT_SERVER_PORT` or kill the process |
| Pods stuck in `CreateContainerConfigError` | Missing Secret key referenced by `secretKeyRef` | Create `vigilagent-secrets` with `db-host`, `db-password`, `jwt-secret`, `openai-key` |
| `timed out ... waiting for migration advisory lock` | Another process is migrating | Wait for it, or raise `MIGRATIONS_LOCK_TIMEOUT` |

### Migration Failures

```bash
# Check current migration version
go run ./cmd/migrate version

# Check migration status
go run ./cmd/migrate status

# Re-run migrations
go run ./cmd/migrate up
```

If `up` reports a timeout waiting for the advisory lock, another instance is
still migrating. Inspect holders with:

```sql
SELECT pid, locktype, objid, granted FROM pg_locks WHERE locktype = 'advisory';
```

### Connection Pool Exhaustion

If you see `too many connections` errors:
1. Increase `VIGILAGENT_DATABASE_MAX_OPEN_CONNS`
2. Decrease `VIGILAGENT_DATABASE_MAX_LIFETIME` to recycle connections faster
3. Check for connection leaks using `VIGILAGENT_DATABASE_SLOW_QUERY_THRESHOLD` logging

## Branch Protection — Block Merges on Failed Security CI

CI gates are only effective if a merge cannot bypass them. Configure GitHub
branch protection on `main` so every PR must pass the security pipeline before
it can be merged.

### One-command setup

`scripts/ci/setup-branch-protection.sh` applies the protection rules via the
GitHub REST API (curl only, no `gh` CLI required). It is idempotent — safe to
re-run anytime.

```bash
# Create a PAT with repo admin scope, then:
export GITHUB_TOKEN=ghp_...
./scripts/ci/setup-branch-protection.sh          # uses origin remote
# or explicit:
./scripts/ci/setup-branch-protection.sh --repo owner/repo --branch main
```

### What it enforces

| Rule | Setting |
|---|---|
| Required status checks | `VigilAgent Policy Scan`, `Static Analysis (SAST)`, `Container Security Scan`, `Dynamic Analysis (DAST)`, `Dependency Security Audit`, `Run Tests & Verification`, `Typecheck, Lint & Package VSIX` |
| Require branches up to date | `true` (strict) |
| Require PR review | 1 approving review, stale approvals dismissed |
| Enforce admins | `true` (admins cannot bypass the checks) |
| Force pushes / deletions | Disabled |

### Why these checks and not others

Only jobs that run on **every** PR are required. Jobs that are frequently
*skipped* do not report success on PRs, so requiring them would block every
merge:

- `Dynamic Analysis (DAST)` — **required**. It is decoupled from
  `container-scan` in `sast.yml` and runs on every PR (ZAP baseline + nuclei
  against a live server started in the job). Its baseline exceptions live in
  `.zap/rules.tsv`.
- Deploy-only jobs (`Build & Push Container Image`, staging/prod rollout) —
  main-branch only; not required.
- `Automated k6 Performance Verification` — runs only when a staging URL is
  configured; not required.

### Manual setup (equivalent, via UI)

Settings → Branches → Add branch protection rule for `main`:

1. **Require a pull request before merging** — require 1 approval, check
   *Dismiss stale pull request approvals when new commits are pushed*.
2. **Require status checks to pass before merging** — enable *Require branches
   to be up to date before merging* and select the seven checks above.
3. **Do not allow bypassing the above settings** (enforce admins).

### Note on CODEOWNERS

The repo ships a `CODEOWNERS` that references `@vigilagent/*` teams. Those
teams must exist in a GitHub **organization** for code-owner review to work.
On a personal account (no teams), leave `require_code_owner_reviews` off — the
setup script defaults to `false`. When you move the repo into an org and create
the teams, re-run with:

```bash
CODE_OWNER_REVIEW=true ./scripts/ci/setup-branch-protection.sh
```

> Moving the repo into an organization? See
> [docs/ORG_MIGRATION.md](ORG_MIGRATION.md) — the step-by-step checklist
> (teams, CODEOWNERS, org secrets, rulesets, verification).

---

## Managed Egress — Plane 2 (policy enforcement at the network layer)

The gateway only *guarantees* scanning for traffic that routes through it
(Plane 1). For enterprise deployments, Plane 2 forces that routing by policy:

### What to block (from developer devices and CI runners)

Block direct outbound access to approved AI provider APIs **except through the
gateway**. Use identity-aware egress controls (firewall / DNS / proxy):

| Provider | Endpoints to allow ONLY via gateway egress IP |
|---|---|
| OpenAI | `api.openai.com` (`*.openai.com`)
| Anthropic | `api.anthropic.com`
| Google Gemini | `generativelanguage.googleapis.com`
| Groq | `api.groq.com`
| Mistral | `api.mistral.ai`
| Cohere | `api.cohere.com`
| NVIDIA NIM | `build.nvidia.com`
| OpenRouter | `openrouter.ai`

Implementation notes:
- Use **identity-aware** egress (e.g. Google BeyondCorp / AWS Network Firewall /
  a forward proxy with mTLS) so rules follow users, not just IPs.
- Route gateway egress through a dedicated, allowlisted egress IP.
- **No transparent TLS inspection is required** for standard operation — the
  gateway terminates TLS, so policy enforcement happens at the application
  layer. Do NOT enable MITM interception; it needs legal approval, user
  notice, enterprise certificates, and a documented exception process.
- Provide an **exception process** for approved tools (e.g. a sandboxed
  environment or a scoped temporary allowlist with an audit record).
- Detect but **do not automatically label** every direct connection as
  malicious — log it, alert on patterns, let policy decide.

### CI enforcement (the final layer)

Even when IDE/gateway traffic was bypassed, CI scans everything before merge:

```bash
# Scan the workspace with the deterministic engine; fail on high/critical
# findings; write SARIF for GitHub code scanning.
go run ./cmd/cli scan --path . --sarif vigilagent.sarif --fail-on high,critical
```

`.github/workflows/sast.yml` runs this on every push/PR (job
`vigilagent-scan`) and uploads the SARIF report. The policy decision logic is
identical to the gateway's (`internal/scanner` + `ComputePolicy` semantics) so
CI and the gateway agree.
