# Local Development

**Last Updated:** 2026-11-29

Real local workflow for VigilAgent. Every statement below is backed by source;
items that could not be executed here are labeled **NOT VERIFIED**.

**Source of truth for config:** `.env.example` + `internal/config/config.go`.
`docs/CONFIGURATION.md` contains stale variable names (see §3) and must not be
used to configure a local build.

---

## 1. Prerequisites

| Requirement | Evidence |
|---|---|
| Go 1.26.5 | `go.mod:3` |
| Docker + Docker Compose (infrastructure only) | `docker-compose.dev.yml:4-52` |
| `bash` (Git Bash / MSYS2 on Windows) for `make run` | `Makefile:42-43`, `scripts/start-dev.sh:11-13` |
| Node/npm only for the VS Code extension | `Makefile:129-132` |

## 2. Infrastructure — **NOT VERIFIED** (Docker daemon not running here)

```bash
docker compose -f docker-compose.dev.yml up -d
```

| Service | Host port | Credentials / notes | Evidence |
|---|---|---|---|
| PostgreSQL 16 + pgvector | `127.0.0.1:5432` | user `vigilagent`, password `vigilagent_dev`, db `vigilagent`; `./migrations` mounted into entrypoint | `docker-compose.dev.yml:5-22` |
| Redis 7 | `127.0.0.1:6379` | no password | `docker-compose.dev.yml:24-36` |
| NATS 2.10 (JetStream) | `127.0.0.1:4222`, mgmt `8222` | `--jetstream --store_dir /data -m 8222` | `docker-compose.dev.yml:38-52` |

These match `.env.example:42-46` (Postgres) and `.env.example:73-81` (Redis/NATS).

## 3. Environment file

```bash
cp .env.example .env
```

- `config.Load()` auto-reads `.env`; it only sets variables **not already present**
  in the OS environment (`internal/config/config.go:193-195`, `669-687`).
- `make run` executes `bash scripts/start-dev.sh`, which **unsets every inherited
  `VIGILAGENT_*` variable** before `go run ./cmd/api` (`Makefile:42-43`,
  `scripts/start-dev.sh:18-25`). Therefore put local changes in `.env`, not in
  shell exports. `make run-legacy` keeps shell exports (`Makefile:45-48`).
- Env naming rule: `VIGILAGENT_` + Viper key with `.` → `_`
  (`internal/config/config.go:303-306`; documented in `.env.example:6-16`).
  **Known stale doc:** `docs/CONFIGURATION.md:100-106,144-149,159-169,221`
  uses `VIGILAGENT_DB_*`, `VIGILAGENT_JWT_*`, `VIGILAGENT_OPENAI_API_KEY`,
  `logging.level`, etc. Actual keys are `VIGILAGENT_DATABASE_*`,
  `VIGILAGENT_AUTH_JWT_*`, `VIGILAGENT_LLM_OPENAI_KEY`, `log.level`
  (`internal/config/config.go:218-306,327-376`).
- `auth.jwt_secret` must be **at least 32 characters** and must not be
  `change-me-in-production`, `secret`, or `default`; `cmd/api` validates config at
  startup (`internal/config/config.go:544-555`, `cmd/api/main.go:25,36`).
  `.env.example` ships a valid ≥32-character **dev-only** placeholder — replace
  it before any non-local deployment.
- Inline migrations run by default. Production should set
  `VIGILAGENT_RUN_MIGRATIONS=false` and run `go run ./cmd/migrate up` first
  (`internal/server/server.go:642-653,104,110`; `Makefile:111-112`).

## 4. Run the API

```bash
make run            # clean-env wrapper, then go run ./cmd/api
# equivalent without the wrapper:
go run ./cmd/api
make test-short     # go test -short -count=1 ./...   (Makefile:55-57)
```

Default listener: `0.0.0.0:8080` (`internal/config/config.go:208-209`).
Health route: `GET /api/v1/health` (`internal/router/middleware_wiring.go:100`).

## 5. VS Code extension local-dev key — **three gates**

The extension wizard option **"Local development (no API key needed)"**
(`vscode-extension/src/extension.ts:568,582`) stores the literal key `local-dev`
(`extension.ts:583`). The extension sends it as `Bearer local-dev`
(`vscode-extension/src/client.test.ts:96`) and forwards it to the MCP server as
`VIGILAGENT_API_KEY` (`vscode-extension/src/mcpClient.ts:126-130`).

The backend accepts that key **only when all three conditions hold**:

| Gate | Requirement | Evidence |
|---|---|---|
| Dev build | `VIGILAGENT_SERVER_ENV=development` or `dev` enables the bypass | `internal/server/server.go:70,220-223` |
| Env opt-in | `VIGILAGENT_ALLOW_LOCAL_DEV=true` or `1` | `internal/middleware/auth.go:35,149-156` |
| Loopback peer | request `RemoteAddr` is `127.0.0.0/8`, `::1`, or IPv4-mapped loopback | `internal/middleware/auth.go:159-169,446-462` |

Accepted claims are `Role: admin`, `Scopes: ["*"]`
(`internal/middleware/auth.go:456-462`).

**Enable it for local work:** add `VIGILAGENT_ALLOW_LOCAL_DEV=true` to `.env`.
It is *not* a Viper config key — it is read directly with `os.Getenv`
(`internal/middleware/auth.go:35,152`) but `.env` values are loaded into the
process environment (`internal/config/config.go:669-687`). Because `make run`
unsets inherited `VIGILAGENT_*` vars, exporting it in the shell **before**
`make run` does not work; use `.env`, or run `go run ./cmd/api` directly with the
export (`make run-legacy`, `Makefile:45-48`).

**Security:** this key grants wildcard/admin access with no DB lookup. Never set
`VIGILAGENT_ALLOW_LOCAL_DEV` in production or expose the API to non-loopback
clients with it enabled. The repository's current `.env` does **not** contain the
key (variable names checked), so the extension's local-dev option fails until it
is added.

Extension settings used here: `vigilagent.backendUrl` default `http://localhost:8080`,
`vigilagent.gatewayUrl` default `http://localhost:9090`
(`vscode-extension/package.json:101-110`).

## 6. MCP server and proxy require an explicit API key

| Binary | Required env | Evidence |
|---|---|---|
| `cmd/mcp` | `VIGILAGENT_API_KEY` — prints error to stderr and exits 1 when empty | `cmd/mcp/main.go:18-22` |
| `cmd/proxy` | `VIGILAGENT_API_KEY` — `log.Fatal` when empty | `cmd/proxy/main.go:30-35` |

Optional vars actually read:

- MCP: `VIGILAGENT_API_URL` (default `http://localhost:8080`),
  `VIGILAGENT_LLM_KEY`, `VIGILAGENT_LLM_MODEL`, `VIGILAGENT_LLM_PROVIDER`,
  `VIGILAGENT_GATEWAY_URL` (`cmd/mcp/main.go:13-36`).
- Proxy: `VIGILAGENT_PROXY_PORT` (default `9090`), `VIGILAGENT_BACKEND_URL`
  (default `http://localhost:8080`), `VIGILAGENT_ALLOWED_KEYS`,
  `VIGILAGENT_TLS_CERT`, `VIGILAGENT_TLS_KEY`, and **unprefixed** provider keys
  `OPENAI_API_KEY`, `ANTHROPIC_API_KEY`, `GEMINI_API_KEY`, `NVIDIA_API_KEY`,
  `GROQ_API_KEY`, `MISTRAL_API_KEY`, `COHERE_API_KEY`, `OPENROUTER_API_KEY`,
  `DEEPSEEK_API_KEY` (`cmd/proxy/main.go:22-52`). These proxy-only variables are
  **not** in `.env.example`; set them in the shell or container env.

## 7. Verification status

| Check | Result |
|---|---|
| All file:line claims above | Verified by reading the referenced source files |
| `go test -short ./internal/config/... ./internal/middleware/...` | **Passed** — both packages `ok`, exit code 0 |
| `docker compose -f docker-compose.dev.yml up -d` | **NOT VERIFIED** — Docker daemon not running in this environment |
| `make run`, full `make test-short`, `make extension-package` | **NOT VERIFIED** — not executed end to end |
| Live HTTP / MCP / VS Code runtime behavior | **NOT VERIFIED** — static evidence only |
