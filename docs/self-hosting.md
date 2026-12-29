# Self-hosting cronpad

cronpad ships as a single Go binary (and container image) with an embedded dashboard,
REST API, and MCP server. All state lives in SQLite on local or block storage—no
Postgres, Redis, or external queue is required.

## Quick start (Docker Compose)

For a local evaluation with development login (never expose `dev_login` on a public host):

```sh
mkdir cronpad && cd cronpad
curl -fsSLO https://raw.githubusercontent.com/gowthamgts/cronpad/main/docker-compose.yml
printf 'CRONPAD_AUTH__DEV_LOGIN=true\nCRONPAD_SECRETS__ENCRYPTION_KEY=%s\n' "$(openssl rand -base64 32)" > .env
docker compose up -d
```

Open `http://localhost:8080/` and sign in to create the first account and workspace.

## Production setup

Create a `.env` file beside `docker-compose.yml` (or supply a `cronpad.toml` based on
[`config.example.toml`](../config.example.toml)):

```dotenv
CRONPAD_SERVER__PUBLIC_URL=https://cron.example.com
CRONPAD_SECRETS__ENCRYPTION_KEY=<32-byte-base64-key>

# Configure at least one sign-in provider (GitHub, Google, or generic OIDC)
CRONPAD_AUTH__GITHUB__CLIENT_ID=<client-id>
CRONPAD_AUTH__GITHUB__CLIENT_SECRET=<client-secret>

# Optional: restrict sign-up (false by default after the first account is created)
# CRONPAD_AUTH__ALLOW_SIGNUP=false
# CRONPAD_AUTH__ALLOWED_EMAIL_DOMAINS=example.com

# Optional: enable shell command jobs (disabled by default in docker-compose.yml)
# CRONPAD_SINKS__COMMAND__ENABLED=true
```

### Authentication providers

| Provider | Required environment variables | OAuth callback URL |
|---|---|---|
| GitHub | `CRONPAD_AUTH__GITHUB__CLIENT_ID`, `CRONPAD_AUTH__GITHUB__CLIENT_SECRET` | `<public_url>/auth/github/callback` |
| Google | `CRONPAD_AUTH__GOOGLE__CLIENT_ID`, `CRONPAD_AUTH__GOOGLE__CLIENT_SECRET` | `<public_url>/auth/google/callback` |
| Generic OIDC | `CRONPAD_AUTH__OIDC__ISSUER`, `CRONPAD_AUTH__OIDC__CLIENT_ID`, `CRONPAD_AUTH__OIDC__CLIENT_SECRET` | `<public_url>/auth/oidc:default/callback` |

The first person who signs in creates the initial account and workspace. By default
`auth.allow_signup = false`, so sign-up closes automatically once that account exists.

### Reverse proxies

When running behind Caddy, Nginx, Traefik, or Cloudflare:

- Set `CRONPAD_SERVER__PUBLIC_URL` to the external HTTPS origin (used for OAuth callbacks,
  alert links, and `Secure` cookies).
- Set `CRONPAD_SERVER__TRUSTED_PROXIES` to the CIDR(s) of your proxy hops so rate limiting
  and request logs record the real client IP.

## Storage and backups

cronpad uses three SQLite files in `/data` (or beside `database.path`):

| File | Contents | Back up? |
|---|---|---|
| `cronpad.db` | Control database: users, workspaces, jobs, API keys, encrypted secrets, alert rules | **Yes** |
| `history.db` | Run history, attempt logs, audit log, alert outbox, daily stats | **Yes** (optional if history loss is acceptable) |
| `cronpad-queue.db` | Rebuildable delivery queue index | **No** (rebuilt from `cronpad.db` on startup) |

Rules for safe storage:
- Run **exactly one** `cronpad` process per data directory.
- Use local disk or block storage (EBS, GCE PD, DigitalOcean Volume). **Never** put SQLite on NFS or SMB.
- Keep your `CRONPAD_SECRETS__ENCRYPTION_KEY` backed up separately from the database; stored
  secrets and webhook signing secrets cannot be decrypted without it.

### Continuous backups with Litestream

The container image bundles Litestream. Backups stay off by default and turn on automatically
when `LITESTREAM_REPLICA_URL` is set:

```dotenv
LITESTREAM_REPLICA_URL=s3://your-bucket/cronpad
LITESTREAM_ACCESS_KEY_ID=<key-id>
LITESTREAM_SECRET_ACCESS_KEY=<secret-key>
```

On an empty volume, the container entrypoint restores `cronpad.db` (and `history.db`) from
the replica before starting `cronpad serve`. Without Litestream, use `sqlite3 .backup` or
volume snapshots of `cronpad.db` and `history.db`.

## Health checks and observability

- `GET /healthz` returns `200 ok` while the HTTP server is up.
- `GET /readyz` returns JSON with `dispatcher` (`starting`, `active`, `standby`, `stopped`),
  `queue`, `sqlite_writable`, `heartbeat`, and `writer_backpressure`.
- Set `CRONPAD_TELEMETRY__PROMETHEUS_ADDR=:9090` to expose `/metrics`.
- Set `CRONPAD_TELEMETRY__OTLP_ENDPOINT` to export OpenTelemetry traces, metrics, and
  optionally logs (`CRONPAD_TELEMETRY__OTLP_LOGS=true`).
- Sample Prometheus alerts and a Grafana dashboard live in [`deploy/`](../deploy/README.md).

## Production checklist

- [ ] `CRONPAD_AUTH__DEV_LOGIN` is unset or `false`.
- [ ] `CRONPAD_SERVER__PUBLIC_URL` uses `https://` behind TLS termination.
- [ ] `CRONPAD_SECRETS__ENCRYPTION_KEY` is generated and stored in your password manager / secret store.
- [ ] Backups are configured (Litestream or scheduled `sqlite3 .backup` / volume snapshots) and tested.
- [ ] `CRONPAD_SINKS__COMMAND__ENABLED` stays `false` unless you explicitly need local shell jobs (and consider setting `sinks.command.allowed_commands`).
- [ ] At least one alert channel (SMTP email or Slack/Discord/generic webhook) is configured and tested.
