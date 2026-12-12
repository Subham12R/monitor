# Monitor — build workflow

Monitor is the "Pulse" VPS health dashboard plan, renamed. This file breaks that plan into
workstreams. Each one ends in something that runs, and security work lands before the page goes public.

| # | Workstream | Code | Done when | State |
|---|------------|------|-----------|-------|
| 1 | Collectors | `internal/collect/*` → `internal/store` | `curl localhost:8080/api/status` (signed in) lists every container with the right state | built |
| 2 | Status rules + page | `internal/status`, `internal/engine`, `web/` | the whole VPS fits on one screen over an SSH tunnel | built |
| 3 | Auth | `internal/auth`, `internal/web` | every route except `/login` (and the login stylesheet) returns 302 without a session | built |
| 4 | Go live | `Dockerfile`, `docker-compose.yml`, Cloudflare dashboard | the launch checklist in the README passes | files built; Cloudflare steps are manual |
| 5 | Extras | PM2, Postgres, Redis, Mongo, Nginx, LiveKit, TLS collectors; Discord alerts; 30-day uptime bars and 7-day drill-down | each target shows up and alerts on red | built |

## 1. Collectors
- `host.go`: CPU, RAM, disk, load, network in/out and uptime, read with gopsutil
- `docker.go`: Docker Engine API over HTTP through the read-only socket proxy. It lists containers and reads inspect (health, restart count) and one-shot stats.
- `http.go`: GET a health URL, 5 s timeout, record the status code and latency
- Writes go to SQLite (`internal/store`): raw samples for 7 days, plus one row per target per day for the uptime bars

## 2. Status rules + page
- `internal/status/rules.go` turns metrics into green, yellow or red. The thresholds are the ones in the plan's table.
- `internal/engine` polls every 15 s, records incidents when a target changes state, and keeps the latest snapshot
- `web/`: a status-page layout. A banner gives the overall verdict, then host gauges, then groups of services with uptime bars and expandable components, then incidents and a footer. The JS and CSS are embedded with `go:embed`, so there is no build step.

## 3. Auth
- `monitor hash-password` prints an argon2id hash (m=64 MB, t=3, p=2, 16-byte salt)
- Sessions use a 32-byte random token kept in memory for 12 h. The cookie is `__Host-`, HttpOnly, Secure and SameSite=Strict.
- Logout is a POST with a CSRF token tied to the session
- Turnstile `siteverify` runs before the password check. The rate limit is 5 attempts per 15 min per IP, then a 15 min lockout, and every failure shows the same message.
- Every attempt is logged to SQLite. A successful sign-in from a new IP sends a Discord alert.
- When `auth.access_team_domain` is set, the `Cf-Access-Jwt-Assertion` header is verified against the team's signing keys

## 4. Go live (manual + compose)
1. Fill in `.env` from `.env.example` and `monitor.yaml` from `monitor.example.yaml`
2. Create the tunnel and put its token in `.env`. Then set up the Access app with Google login (remove One-time PIN), Turnstile, Bot Fight Mode, the WAF rule, and Full (strict) SSL.
3. `docker compose up -d --build`
4. Run the launch checklist in the README

## 5. Extras
PM2 (from `pm2 jlist`, or a JSON snapshot file when Monitor runs in a container), Postgres, Redis, Mongo, Nginx `stub_status`,
LiveKit Prometheus metrics, and TLS expiry. Discord alerts have a per-target cooldown.

## Local test bench
`dev/` holds a mock stack: web apps, one crash-looping container, one unhealthy container, Nginx, Redis,
Mongo, Postgres and PM2 processes. You can watch every status colour on your laptop before deploying. See the README.
