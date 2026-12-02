# Configuration Reference

> Complete reference for all VigilAgent configuration options.

---

## Table of Contents

- [Overview](#overview)
- [Configuration Sources](#configuration-sources)
- [Server Configuration](#server-configuration)
- [Database Configuration](#database-configuration)
- [Redis Configuration](#redis-configuration)
- [NATS Configuration](#nats-configuration)
- [Authentication Configuration](#authentication-configuration)
- [LLM Provider Configuration](#llm-provider-configuration)
- [CORS Configuration](#cors-configuration)
- [Rate Limiting Configuration](#rate-limiting-configuration)
- [IP Filtering Configuration](#ip-filtering-configuration)
- [Logging Configuration](#logging-configuration)
- [Audit Configuration](#audit-configuration)
- [Security Headers Configuration](#security-headers-configuration)
- [Body Size Configuration](#body-size-configuration)
- [Feature Flags](#feature-flags)
- [YAML Configuration Files](#yaml-configuration-files)

---

## Overview

VigilAgent uses [Viper](https://github.com/spf13/viper) for configuration management. Configuration values are resolved in the following priority order (highest first):

1. **Environment variables** (prefixed with `VIGILAGENT_`)
2. **YAML configuration files** (`configs/config.yaml`)
3. **Default values** (hardcoded in `internal/config/`)

---

## Configuration Sources

### Environment Variables

All environment variables use the `VIGILAGENT_` prefix. Nested keys use `_` as separator:

```bash
# Example: Server configuration
VIGILAGENT_SERVER_PORT=8080
VIGILAGENT_SERVER_ENV=production

# Example: Database configuration
VIGILAGENT_DATABASE_HOST=localhost
VIGILAGENT_DATABASE_PORT=5432
```

### YAML Files

```yaml
# configs/config.yaml
server:
  port: 8080
  env: development

database:
  host: localhost
  port: 5432
```

### .env File

Copy `.env.example` to `.env` for local development:
```bash
cp .env.example .env
```

---

## Server Configuration

| Variable                             | YAML Key                     | Type     | Default       | Description                                |
|--------------------------------------|------------------------------|----------|---------------|--------------------------------------------|
| `VIGILAGENT_SERVER_PORT`             | `server.port`                | int      | `8080`        | HTTP server listening port                 |
| `VIGILAGENT_SERVER_HOST`             | `server.host`                | string   | `0.0.0.0`     | HTTP server bind address                   |
| `VIGILAGENT_SERVER_ENV`              | `server.env`                 | string   | `development` | Environment: `development`, `staging`, `production` |
| `VIGILAGENT_SERVER_BASE_URL`         | `server.base_url`            | string   | `http://localhost:8080` | Public-facing base URL           |
| `VIGILAGENT_SERVER_RATE_LIMIT_PER_MIN`| `server.rate_limit_per_min`  | int      | `10000`       | Global rate limit per minute per user      |
| `VIGILAGENT_SERVER_READ_TIMEOUT`     | `server.read_timeout`        | duration | `30s`         | Maximum duration for reading request       |
| `VIGILAGENT_SERVER_WRITE_TIMEOUT`    | `server.write_timeout`       | duration | `60s`         | Maximum duration for writing response      |
| `VIGILAGENT_SERVER_IDLE_TIMEOUT`     | `server.idle_timeout`        | duration | `120s`        | Maximum duration for idle keep-alive       |

---

## Database Configuration

| Variable                              | YAML Key                       | Type     | Default       | Description                            |
|---------------------------------------|--------------------------------|----------|---------------|----------------------------------------|
| `VIGILAGENT_DATABASE_HOST`                  | `database.host`               | string   | `localhost`   | PostgreSQL server hostname             |
| `VIGILAGENT_DATABASE_PORT`                  | `database.port`               | int      | `5432`        | PostgreSQL server port                 |
| `VIGILAGENT_DATABASE_USER`                  | `database.user`               | string   | `vigilagent`  | Database username                      |
| `VIGILAGENT_DATABASE_PASSWORD`              | `database.password`           | string   | `vigilagent`  | Database password                      |
| `VIGILAGENT_DATABASE_NAME`                  | `database.name`               | string   | `vigilagent`  | Database name                          |
| `VIGILAGENT_DATABASE_SSLMODE`              | `database.sslmode`           | string   | `disable`     | SSL mode: `disable`, `require`, `verify-full` |
| `VIGILAGENT_DATABASE_MAX_OPEN_CONNS`       | `database.max_open_conns`     | int      | `25`          | Maximum open connections in pool       |
| `VIGILAGENT_DATABASE_MAX_IDLE_CONNS`       | `database.max_idle_conns`     | int      | `10`          | Maximum idle connections in pool       |
| `VIGILAGENT_DATABASE_MAX_LIFETIME`         | `database.max_lifetime`       | duration | `5m`          | Maximum connection lifetime            |
| `VIGILAGENT_DATABASE_SLOW_QUERY_THRESHOLD` | `database.slow_query_threshold`| duration | `200ms`       | Queries slower than this are logged    |
| `VIGILAGENT_DATABASE_STATEMENT_TIMEOUT`    | `database.statement_timeout`  | duration | `30s`         | Maximum query execution time           |

> **Important**: PostgreSQL must have the `pgvector` extension installed for the memory system's vector embedding storage.

---

## Redis Configuration

| Variable                   | YAML Key       | Type   | Default     | Description              |
|----------------------------|----------------|--------|-------------|--------------------------|
| `VIGILAGENT_REDIS_HOST`    | `redis.host`   | string | `localhost` | Redis server hostname    |
| `VIGILAGENT_REDIS_PORT`    | `redis.port`   | int    | `6379`      | Redis server port        |
| `VIGILAGENT_REDIS_PASSWORD`| `redis.password`| string | `""`        | Redis password           |
| `VIGILAGENT_REDIS_DB`      | `redis.db`     | int    | `0`         | Redis database index     |

Redis is used for:
- Response caching with TTL
- Rate limiting (token bucket and sliding window)
- Session blacklisting
- Idempotency key storage
- Distributed locks

---

## NATS Configuration

| Variable              | YAML Key      | Type   | Default                   | Description                     |
|-----------------------|---------------|--------|---------------------------|---------------------------------|
| `VIGILAGENT_NATS_URL` | `nats.url`   | string | `nats://localhost:4222`   | NATS server connection URL      |

NATS JetStream is used for:
- Asynchronous task execution queue (`vigilagent.tasks.execute`)
- Dead-letter retry support
- Durable consumer subscriptions

---

## Authentication Configuration

| Variable                                 | YAML Key                     | Type     | Default       | Description                             |
|------------------------------------------|------------------------------|----------|---------------|-----------------------------------------|
| `VIGILAGENT_AUTH_JWT_SECRET`             | `auth.jwt_secret`            | string   | **Required**  | HMAC-SHA256 signing key for JWTs        |
| `VIGILAGENT_AUTH_JWT_EXPIRATION`         | `auth.jwt_expiration`        | duration | `24h`         | JWT token lifetime                      |
| `VIGILAGENT_AUTH_JWT_AUDIENCE`           | `auth.jwt_audience`          | string   | `vigilagent-api` | Expected JWT audience claim          |
| `VIGILAGENT_AUTH_JWT_BIND_TO_IP`         | `auth.jwt_bind_to_ip`        | bool     | `false`       | Bind JWT to client IP address           |
| `VIGILAGENT_AUTH_JWT_BIND_TO_USER_AGENT` | `auth.jwt_bind_to_user_agent`| bool     | `false`       | Bind JWT to client User-Agent           |
| `VIGILAGENT_AUTH_API_KEY_PREFIX`         | `auth.api_key_prefix`        | string   | `va_`         | Prefix for generated API keys           |

> **Warning**: The `VIGILAGENT_AUTH_JWT_SECRET` must be changed from any default value before deploying to production. Use a cryptographically random 256-bit (32-byte) value.

---

## LLM Provider Configuration

| Variable                            | YAML Key               | Type   | Default                       | Description                              |
|-------------------------------------|------------------------|--------|-------------------------------|------------------------------------------|
| `VIGILAGENT_LLM_OPENAI_KEY`         | `llm.openai_key`       | string | —                             | OpenAI API key                           |
| `VIGILAGENT_LLM_ANTHROPIC_KEY`      | `llm.anthropic_key`    | string | —                             | Anthropic API key                        |
| `VIGILAGENT_LLM_GEMINI_KEY`         | `llm.gemini_key`       | string | —                             | Google Gemini API key                    |
| `VIGILAGENT_LLM_OPENROUTER_KEY`     | `llm.openrouter_key`   | string | —                             | OpenRouter API key                       |
| `VIGILAGENT_LLM_MISTRAL_KEY`        | `llm.mistral_key`      | string | —                             | Mistral AI API key                       |
| `VIGILAGENT_LLM_GROQ_KEY`           | `llm.groq_key`         | string | —                             | Groq API key                             |
| `VIGILAGENT_LLM_NVIDIA_NIM_KEY`     | `llm.nvidia_nim_key`   | string | —                             | NVIDIA NIM API key                       |
| `VIGILAGENT_LLM_COHERE_KEY`         | `llm.cohere_key`       | string | —                             | Cohere API key                           |
| `VIGILAGENT_LLM_CUSTOM_KEY`         | `llm.custom_key`       | string | —                             | Key for a custom OpenAI-compatible endpoint (optional) |
| `VIGILAGENT_LLM_CUSTOM_BASE_URL`    | `llm.custom_base_url`  | string | `http://127.0.0.1:31415/v1`  | Base URL for the custom endpoint         |
| `VIGILAGENT_LLM_CUSTOM_MODEL`       | `llm.custom_model`     | string | `custom`                      | Model name for the custom endpoint       |
| `VIGILAGENT_LLM_DEFAULT_MODEL`      | `llm.default_model`    | string | `claude-sonnet-4-20250514`    | Default model for new tasks              |
| `VIGILAGENT_LLM_BUDGET_PER_TASK`    | `llm.budget_per_task`  | float  | `1.00`                        | Maximum cost (USD) per agent task        |
| `VIGILAGENT_LLM_MAX_TOKENS`         | `llm.max_tokens`       | int    | `8192`                        | Default max tokens for completions       |

> At least one LLM provider API key must be configured. The router will only include providers with valid keys.

---

## CORS Configuration

| Variable                           | YAML Key                   | Type     | Default       | Description                          |
|------------------------------------|----------------------------|----------|---------------|--------------------------------------|
| `VIGILAGENT_CORS_ALLOWED_ORIGINS`  | `cors.allowed_origins`     | []string | `["*"]`       | Allowed origin domains               |
| `VIGILAGENT_CORS_ALLOWED_METHODS`  | `cors.allowed_methods`     | []string | `["GET","POST","PUT","PATCH","DELETE","OPTIONS"]` | Allowed HTTP methods |
| `VIGILAGENT_CORS_ALLOWED_HEADERS`  | `cors.allowed_headers`     | []string | `["Accept","Authorization","Content-Type","X-API-Key","X-Request-ID"]` | Allowed request headers |
| `VIGILAGENT_CORS_ALLOW_CREDENTIALS`| `cors.allow_credentials`   | bool     | `false`       | Allow credentials (cookies, auth)    |
| `VIGILAGENT_CORS_MAX_AGE`          | `cors.max_age`             | int      | `86400`       | Preflight cache duration (seconds)   |

> **Production**: Replace `["*"]` with your specific frontend domains (e.g., `["https://app.yourdomain.com"]`).

---

## Rate Limiting Configuration

Rate limits are configured per-user using Redis-backed algorithms:

| Variable                          | YAML Key                  | Type | Default | Description                     |
|-----------------------------------|---------------------------|------|---------|---------------------------------|
| `VIGILAGENT_SERVER_RATE_LIMIT_PER_MIN` | `server.rate_limit_per_min` | int | `10000` | Requests per minute per user |

Tier-based rate limits are enforced via RBAC:
| Tier    | Requests/Minute |
|---------|-----------------|
| Free    | 60              |
| Pro     | 300             |
| Admin   | Unlimited       |

---

## IP Filtering Configuration

IP filtering is wired in Go with `internal/middleware.NewIPFilter(allow, deny, trustedProxies)`. There are no `VIGILAGENT_*` environment variables for the CIDR lists.

---

## Logging Configuration

| Variable                    | YAML Key          | Type   | Default       | Description                          |
|-----------------------------|-------------------|--------|---------------|--------------------------------------|
| `VIGILAGENT_LOG_LEVEL`      | `log.level`      | string | `info`        | Log level: `debug`, `info`, `warn`, `error` |
| `VIGILAGENT_LOG_FORMAT`     | `log.format`     | string | `json`        | Log format: `json` or `text`         |

### Log Output

- **Format**: Structured JSON (production) or human-readable text (development)
- **Destination**: `stdout` (designed for container log aggregation)
- **Context Fields**: `request_id` and `trace_id` are automatically injected into all log entries from HTTP request context

---

## Audit Configuration

| Variable                              | YAML Key                  | Type     | Default | Description                         |
|---------------------------------------|---------------------------|----------|---------|-------------------------------------|
| `VIGILAGENT_AUDIT_RETENTION_DAYS`     | `audit.retention_days`   | int      | `90`    | Days to retain audit logs           |

---

## Security Headers Configuration

| Variable                                    | YAML Key                        | Type   | Default | Description                    |
|---------------------------------------------|---------------------------------|--------|---------|--------------------------------|
| `VIGILAGENT_SECURITY_HEADERS_ENABLED`       | `security_headers.enabled`      | bool   | `true`  | Enable security headers        |
| `VIGILAGENT_SECURITY_HEADERS_HSTS_MAX_AGE`  | `security_headers.hsts_max_age` | int    | `63072000` | HSTS max age (seconds)      |
| `VIGILAGENT_SECURITY_HEADERS_X_FRAME_OPTIONS`| `security_headers.x_frame_options` | string | `DENY` | X-Frame-Options value        |

---

## Body Size Configuration

| Variable                               | YAML Key                | Type | Default   | Description                          |
|----------------------------------------|-------------------------|------|-----------|--------------------------------------|
| `VIGILAGENT_BODY_SIZE_MAX_BODY_SIZE`    | `body_size.max_body_size` | int | `10485760`| Max request body size (bytes, 10MB) |

---

## Feature Flags

Feature flags are managed in the PostgreSQL `feature_flags` table and cached in-memory with a 5-minute TTL.

### Management via API

```bash
# List all flags
GET /api/v1/feature-flags

# Enable a flag
PUT /api/v1/feature-flags
{"name": "new-scanner-v2", "enabled": true}

# Check a flag
GET /api/v1/feature-flags/check?name=new-scanner-v2

# Remove a flag
DELETE /api/v1/feature-flags?name=new-scanner-v2
```

---

## YAML Configuration Files

### Default Configuration (`configs/config.yaml`)

```yaml
server:
  port: 8080
  host: 0.0.0.0
  env: development
  rate_limit_per_min: 10000
  read_timeout: 30s
  read_header_timeout: 10s
  write_timeout: 60s
  idle_timeout: 120s

database:
  host: localhost
  port: 5432
  user: vigilagent
  password: vigilagent
  name: vigilagent
  sslmode: disable
  max_open_conns: 25
  max_idle_conns: 10
  max_lifetime: 5m

redis:
  host: localhost
  port: 6379
  password: ""
  db: 0

nats:
  url: nats://localhost:4222

auth:
  jwt_expiration: 24h
  jwt_audience: vigilagent-api
  api_key_prefix: va_

llm:
  default_model: claude-sonnet-4-20250514
  budget_per_task: 1.00
  max_tokens: 8192
  # Custom OpenAI-compatible endpoint (optional); supply the key via env
  custom_base_url: http://127.0.0.1:31415/v1
  custom_model: custom

log:
  level: debug
  format: text

cors:
  allowed_origins: ["*"]
  allow_credentials: true
  max_age: 86400
```

