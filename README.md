# monitor

A one-screen health dashboard for one VPS: host, Docker containers, web apps, PM2,
Postgres, Redis, Mongo, Nginx, LiveKit and TLS certificates. Each target is green, yellow or red.
It is a single Go binary with SQLite storage, behind Cloudflare Access, Turnstile and an
argon2id admin password. It is the "Pulse" plan, renamed; [docs/WORKFLOW.md](docs/WORKFLOW.md)
splits that plan into workstreams.

## Try it locally against mock services

You need Docker (OrbStack works), Go 1.22+ and Node.

```bash
dev/up.sh
```

```bash
dev/run.sh
```

Open http://localhost:8080. The login password is `MONITOR_DEV_PASSWORD` in `dev/.env.dev`, which `dev/up.sh` generates.

`dev/up.sh` starts:

| Mock | Expected state |
|------|----------------|
| `web-ok`, `nginx`, `redis`, `mongo`, `postgres` containers | green |
| `crashloop` container (exits every 20 s) | yellow, then red after 3+ restarts in 10 min |
| `unhealthy` container (health check always fails) | red |
| `stopped-worker` container (exited) | red |
| `one-off-migration` (label `monitor.ignore=true`) | hidden |
| HTTP `web-broken` (503) and `ruse-web` (nothing listening) | yellow after 1 failure, red after 2 |
| PM2 `cycoder-api`, `orge-api`, `queue-worker` | green |
| PM2 `flaky-cron` (crashes every 25 s) | yellow (restarts) |
| PM2 `report-builder` (stopped) | red |

Things to try: `docker stop mockvps-redis-1`. Both the container and the Redis ping turn red
within one poll (15 s), and the alert is logged (it also goes to Discord when a webhook is set).
`docker start` it again and you get a recovery message.

```bash
dev/down.sh --wipe
```

That stops the mocks and PM2 and deletes the dev database.

## Deploy on the VPS

GitHub Actions builds the image (linux/amd64 + arm64) and pushes it to GHCR. The VPS only runs
`docker compose` with that image, a read-only Docker socket proxy and cloudflared. **[docs/DEPLOY.md](docs/DEPLOY.md)**
has the full guide: requirements, one-time GitHub/VPS/Cloudflare setup, releases, rollbacks, optional
SSH auto-deploy, and the launch checklist.

In short, on the VPS in `/opt/monitor`:

```bash
cp .env.example .env && cp monitor.example.yaml monitor.yaml   # then fill both in
docker run --rm -it ghcr.io/<owner>/<repo>:latest hash-password  # -> MONITOR_ADMIN_HASH
./deploy/deploy.sh latest                                        # pull, start, wait for healthy
```

## Layout

```
cmd/monitor/        entry point: serve, hash-password, version
internal/collect/   host, docker, http, pm2, postgres/redis/mongo, nginx, livekit, tls
internal/status/    rules: metrics → green/yellow/red (thresholds at the top of status.go)
internal/engine/    15 s poll loop, incidents, alerts
internal/store/     SQLite: samples (7 d), daily uptime (90 d), incidents, logins
internal/auth/      argon2id, sessions, rate limit, Turnstile, Access JWT
internal/web/       handlers, JSON API, security headers
web/                index.html, login.html, style.css, app.js, logo.svg (embedded into the binary)
web/src/            dashboard source (app.js) + generated icon sprite
web/build/          esbuild script that bundles web/src → web/app.js
deploy/             deploy.sh (pull + health-gated rollback), host-snapshot.sh (cron: PM2 + versions)
.github/workflows/  ci.yml (checks), image.yml (GHCR image + optional deploy)
dev/                mock stack for local testing
```

### Front-end build

The dashboard uses [UI SDK](https://ui-sdk.dev) web components (switch, popover, select, tooltip,
segmented control, ⌘K command palette, toasts), the glass set from [Rune Icons](https://www.runeicons.com)
and product logos from [Simple Icons](https://simpleicons.org) (CC0; the marks belong to their owners).
The built `web/app.js`, `web/logo.svg` and `web/src/icons.svg` are committed, so `go build` and the
Docker image need no Node. Only rebuild after editing `web/src/app.js` or the icon list in `web/build/build.mjs`:

```bash
cd web/build && npm ci && npm run build
```

The page keeps its strict CSP (`style-src 'self'`): UI SDK picks up `<meta property="csp-nonce">` and uses
constructed stylesheets, and the build rewrites the icons' inline `style` attributes into SVG attributes.

## Notes and differences from the plan

- Docker is read over its HTTP API directly instead of through the `docker/docker` client library. It is the same API through the same socket proxy, with far fewer dependencies.
- Redis and Mongo checks were added. Redis is a raw PING/INFO over TCP. Mongo runs `ping` and `serverStatus`.
- The status bars cover 90 days (45 on phones), from per-day uptime counts kept for 90 days. Raw metrics keep 7 days and back the 1h / 24h / 7d detail charts.
- Click any component, certificate or the host's **History** button for detail: every metric it reports (latency, DNS/connect/TLS/TTFB timings, requests per second, CPU, memory, restarts, connections…), with min / avg / p50 / p95 / max and availability for the chosen range.
- **Certificates** shows issuer, key, chain length, TLS version, cipher and the negotiated key exchange. A `PQ` badge means a hybrid post-quantum group (X25519MLKEM768) was negotiated. Set `tls.require_post_quantum: true` to flag domains that are not.
- **Software versions** lists node, python, go, pm2, nginx, bun, java, php, Docker, the OS and database servers, with the latest release in each line and its end-of-life date from endoflife.date. Runtimes are found on the machine Monitor runs on, so the distroless container only sees Docker, the OS and databases. Run the binary on the host to see the rest.
- **Activity** (bell icon) records downs, recoveries, restarts, redeploys (container ID or image changed), new or removed targets, sign-ins and lockouts. It can raise in-page toasts and desktop notifications. `alerts.notify_on` picks which kinds also go to Discord.
- The LiveKit metric names in the example are a best guess. Check them against your server's `/metrics`. Names that aren't found are listed on the card.
- Sessions live in memory, so restarting Monitor signs you out.
