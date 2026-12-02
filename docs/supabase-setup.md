# Supabase Setup (Postgres) for VigilAgent

The backend uses **Postgres directly** (`VIGILAGENT_DATABASE_*`). Supabase's
REST/Auth keys are only needed if you separately use the Supabase client.

Project ref for this repo: `iimkxdpeqjlgipydgqgn`

**Permanent working connection (session pooler, region `ap-northeast-1`):**
```
VIGILAGENT_DATABASE_URL=postgresql://postgres.iimkxdpeqjlgipydgqgn:<PASSWORD>@aws-0-ap-northeast-1.pooler.supabase.com:5432/postgres
```
> Direct host `db.iimkxdpeqjlgipydgqgn.supabase.co` does not resolve on free tier. Use session pooler.

---

## 1. Where to get the connection details

1. Open the project: <https://supabase.com/dashboard/project/iimkxdpeqjlgipydgqgn>
2. Click **Connect** → **Connection string** → **URI**.
3. Copy the **Session pooler** URI (not Direct, not Transaction). It looks like:
   ```
   postgresql://postgres.iimkxdpeqjlgipydgqgn:<PASSWORD>@aws-0-<region>.pooler.supabase.com:5432/postgres
   ```

**Password location:** Project Settings → Database → Database password → Reset.
Resetting disconnects existing clients but is safe. The password is not the
same as the anon/publishable API key.

**Port facts:**
| Mode | Port | Use for migrations? |
|---|---|---|
| Session pooler | 5432 | **Yes** |
| Transaction pooler | 6543 | **No** (no session state / prepared statements) |

> Direct host `db.iimkxdpeqjlgipydgqgn.supabase.co` does not resolve on free tier. Always use session pooler.

---

## 2. Apply the connection to `.env`

`.env` expects one line (the session pooler URI with your password):

```env
VIGILAGENT_DATABASE_URL=postgresql://postgres.iimkxdpeqjlgipydgqgn:<PASSWORD>@aws-0-ap-northeast-1.pooler.supabase.com:5432/postgres
```

Helper that writes it (backs up `.env`, never echoes the password, rejects
placeholders):

```powershell
powershell -NoProfile -ExecutionPolicy Bypass -File scripts/use_supabase_uri.ps1 `
  -Url 'postgresql://postgres.iimkxdpeqjlgipydgqgn:<PASSWORD>@aws-0-ap-northeast-1.pooler.supabase.com:5432/postgres'
```

Equivalent six-field form (only used when `VIGILAGENT_DATABASE_URL` is empty):

```powershell
powershell -NoProfile -ExecutionPolicy Bypass -File scripts/use_supabase.ps1 -Password '<your-db-password>'
```

---

## 3. Verify

```powershell
powershell -NoProfile -ExecutionPolicy Bypass -File scripts/verify_supabase.ps1
```

This is **safe by default**: it applies pending up-migrations (idempotent) and
runs a read-only schema check (`go run ./cmd/migrate check`) covering tables,
the `vector` extension, RLS on key tables, and the `app_auth` functions.

It never runs down-migrations unless you pass `-AllowDestructiveDown` **and**
type the project ref to confirm — down migrations drop every application table.

---

## 4. Manual checks

```powershell
go run ./cmd/migrate up      # apply pending migrations
go run ./cmd/migrate check   # read-only schema check, non-zero on failure
go run ./cmd/migrate version # current recorded version
go run ./cmd/migrate status  # version + audit_logs presence
```

`VIGILAGENT_RUN_MIGRATIONS=true` also applies migrations at API startup. In
production set it to `false` and run `cmd/migrate up` once before rollout so
replicas do not race for the advisory lock.

---

## 5. Troubleshooting

| Symptom | Cause / fix |
|---|---|
| `connection refused` | Project paused (free tier) — resume it in the dashboard. |
| `ENOTFOUND tenant/user postgres.<ref> not found` | Using session pooler with wrong user format. For session pooler use `postgres.<ref>` as user. For direct connection use `postgres`. |
| `FATAL: password authentication failed` | Wrong password, or pooler user must be `postgres.<ref>` (not `postgres`). |
| Direct host unreachable (IPv6) | Use the session pooler host from section 1. |
| `SSL required` | Set `VIGILAGENT_DATABASE_SSLMODE=require`. |
| `pgvector not found` | Enable **vector** in Database → Extensions, or let migration `000001` create it. |
| `prepared statement ... does not exist` | You are on the transaction pooler (6543). Use 5432. |
| `password authentication failed` | Wrong password, or pooler user must be `postgres.<ref>`. |
| Direct host unreachable (IPv6) | Use the session pooler host from section 1. |
| `schema_migrations` empty but tables exist | The DB was created manually. Baseline it before running `up` (contact the maintainer); do not blindly re-run `000001`. |

---

## 6. API keys (only for Supabase Auth/Storage/REST)

From **Project Settings → API**:

- **Project URL** → `SUPABASE_URL=https://iimkxdpeqjlgipydgqgn.supabase.co`
- **Publishable key** (`sb_publishable_...`) → safe for clients
- **Secret/service key** (`sb_secret_...`) → server only, never commit

> The `SUPABASE_PUBLISHABLE_KEY` that shipped in this repo was a placeholder
> (`YOUR_S…`) and has been removed. Add the real value only if you use the
> Supabase client.
