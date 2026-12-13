<div align="center">

<img src="web/logo.svg" alt="Monitor logo" width="64" height="64">

# Monitor

**A fast, single-binary health & update dashboard for your VPS.**

Host metrics, Docker containers, web apps, PM2, Postgres, Redis, MongoDB, Nginx, LiveKit, TLS & post-quantum certificates, Ubuntu APT/security updates, and Docker image digests — all on one screen.

[![CI](https://github.com/Subham12R/monitor/actions/workflows/ci.yml/badge.svg)](https://github.com/Subham12R/monitor/actions/workflows/ci.yml)
[![Image](https://github.com/Subham12R/monitor/actions/workflows/image.yml/badge.svg)](https://github.com/Subham12R/monitor/actions/workflows/image.yml)
[![Go Version](https://img.shields.io/badge/Go-1.27+-00ADD8?logo=go&logoColor=white)](go.mod)
[![License: MIT](https://img.shields.io/badge/License-MIT-34b27b.svg)](LICENSE)

[Features](#features) · [Screenshots](#screenshots) · [Self-Hosting](#self-hosting) · [Local Development](#local-development) · [Contributing](CONTRIBUTING.md) · [Security](SECURITY.md)

</div>

---

<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/screenshots/dashboard-dark.png">
    <source media="(prefers-color-scheme: light)" srcset="docs/screenshots/dashboard-light.png">
    <img src="docs/screenshots/dashboard-dark.png" alt="Monitor dashboard showing server gauges, service uptime bars, and live status" width="100%">
  </picture>
</p>

## Features

<table>
  <tr>
    <td width="50%" valign="top">
      <h3>Host &amp; Services</h3>
      <ul>
        <li><strong>Server health</strong> — CPU, RAM, disk, load averages, network throughput, kernel, and uptime gauges.</li>
        <li><strong>Docker containers</strong> — state, healthchecks, restart bursts, and live per-container CPU, memory, I/O, and PIDs.</li>
        <li><strong>Web apps &amp; PM2</strong> — HTTP status/latency with DNS, TCP, TLS, and TTFB waterfalls, plus PM2 process states.</li>
        <li><strong>Databases &amp; edge</strong> — PostgreSQL, Redis, MongoDB, Nginx <code>stub_status</code>, and LiveKit metrics.</li>
        <li><strong>90-day uptime &amp; 7-day charts</strong> — pure-Go SQLite history with min, avg, p50, p95, max, and availability.</li>
      </ul>
    </td>
    <td width="50%" valign="top">
      <h3>Software, Updates &amp; TLS</h3>
      <ul>
        <li><strong>APT &amp; security discovery</strong> — scans all installed Ubuntu packages and highlights trusted <code>-security</code> patches and held packages.</li>
        <li><strong>Docker image digests</strong> — checks remote registry manifests and platform digests without pulling or auto-restarting containers.</li>
        <li><strong>Runtimes &amp; EOL</strong> — Node, Python, Go, Bun, Java, PHP, PM2, Nginx, Docker Engine, OS, and DB versions against <code>endoflife.date</code>.</li>
        <li><strong>Reboot &amp; history</strong> — detects <code>/var/run/reboot-required</code>, keeps a 500-entry change log, and supports <strong>Check now</strong> refresh.</li>
        <li><strong>TLS &amp; Post-Quantum</strong> — expiry alerts, cipher/key details, and <code>X25519MLKEM768</code> hybrid PQ badge.</li>
      </ul>
    </td>
  </tr>
  <tr>
    <td width="50%" valign="top">
      <h3>Alerts &amp; Activity</h3>
      <ul>
        <li><strong>Discord webhooks</strong> — configurable per-event alerts (<code>down</code>, <code>recovery</code>, <code>degraded</code>, <code>restart</code>, <code>deploy</code>, <code>update</code>, <code>reboot</code>, <code>login</code>, <code>lockout</code>) with cooldowns.</li>
        <li><strong>Live activity &amp; toasts</strong> — unread bell feed, in-page toast stack, and optional browser desktop notifications.</li>
        <li><strong>⌘K Command Palette</strong> — instant search across services, certificates, and quick actions from anywhere with <code>⌘K</code> / <code>Ctrl+K</code> or <code>/</code>.</li>
      </ul>
    </td>
    <td width="50%" valign="top">
      <h3>Hardened by Design</h3>
      <ul>
        <li><strong>Distroless &amp; read-only</strong> — single zero-CGO Go binary running as non-root <code>65532:65532</code> with <code>cap_drop: [ALL]</code> and <code>read_only: true</code>.</li>
        <li><strong>Least-privilege Docker</strong> — reads containers through <code>docker-socket-proxy</code> with <code>POST: 0</code>.</li>
        <li><strong>Strong auth</strong> — argon2id password hashing, 15-minute brute-force lockout, CSRF checks, strict CSP (<code>style-src 'self'</code>), plus optional Cloudflare Access &amp; Turnstile.</li>
      </ul>
    </td>
  </tr>
</table>

## Screenshots

<table>
  <tr>
    <td width="50%" align="center">
      <img src="docs/screenshots/software-updates.png" alt="Software & updates panel showing Ubuntu APT security and package updates"><br>
      <sub><b>Software &amp; Updates</b> — APT security patches, search, and Check now</sub>
    </td>
    <td width="50%" align="center">
      <img src="docs/screenshots/docker-images.png" alt="Docker images tab showing running digest comparison against registries"><br>
      <sub><b>Docker Image Digests</b> — multi-arch platform digest checks</sub>
    </td>
  </tr>
  <tr>
    <td width="50%" align="center">
      <img src="docs/screenshots/command-palette.png" alt="Command palette open over dashboard"><br>
      <sub><b>⌘K Command Palette</b> — jump to any service, cert, or action</sub>
    </td>
    <td width="50%" align="center">
      <img src="docs/screenshots/login.png" alt="Monitor admin sign-in screen"><br>
      <sub><b>Sign-In</b> — argon2id admin password with rate limiting &amp; Turnstile</sub>
    </td>
  </tr>
</table>

## Self-Hosting

The quickest way to run Monitor on a VPS is the prebuilt multi-arch container image (`linux/amd64` + `linux/arm64`) with Docker Compose:

```bash
# 1. Copy docker-compose.yml, monitor.example.yaml, .env.example, and deploy/ into /opt/monitor
cd /opt/monitor
cp .env.example .env && cp monitor.example.yaml monitor.yaml && chmod 600 .env

# 2. Generate an argon2id password hash and add it to .env
docker run --rm -it ghcr.io/subham12r/monitor:latest hash-password

# 3. Start Monitor (creates .monitor-requests/check and waits for /healthz)
./deploy/deploy.sh latest
```

Add the read-only host snapshot cron so Monitor can see PM2 processes, host runtimes, APT packages, Docker image updates, and reboot status:

```cron
* * * * * /opt/monitor/deploy/host-snapshot.sh
```

Read **[docs/SELF_HOSTING.md](docs/SELF_HOSTING.md)** for the full walkthrough (architecture diagram, bare-metal `systemd` setup, Nginx / Caddy / Cloudflare Tunnel configs, Discord webhooks, backups, and troubleshooting) and **[docs/DEPLOY.md](docs/DEPLOY.md)** for automated GitHub Actions deploys.

## Local Development

Spin up the mock VPS stack (containers, Postgres, Redis, MongoDB, Nginx, and PM2 apps) locally:

```bash
dev/up.sh       # start mock containers & PM2 apps, generate dev/.env.dev
dev/run.sh      # build and run Monitor on http://127.0.0.1:8080
```

Sign in with `MONITOR_DEV_PASSWORD` in `dev/.env.dev`. Clean up everything with:

```bash
dev/down.sh --wipe
```

### Front-End Build

Built assets (`web/app.js`, `web/logo.svg`, `web/src/icons.svg`) are committed and embedded into the Go binary so `go build` and the Docker build never need Node. Rebuild after editing `web/src/` or `web/build/build.mjs`:

```bash
cd web/build && npm ci && npm run build
```

## Layout

```text
cmd/monitor/        CLI entry point: serve, hash-password, healthcheck, version
internal/collect/   host, docker, http, pm2, postgres, redis, mongo, nginx, livekit, tls, versions
internal/updates/   host updates.json reader, sorting, and /run/monitor-check signal trigger
internal/status/    health rules: metrics → green / yellow / red
internal/engine/    15 s poll loop, incidents, activity feed, update/reboot diffs
internal/store/     pure-Go SQLite: samples (7 d), daily uptime (90 d), incidents, events, logins
internal/auth/      argon2id, in-memory sessions, IP rate limiter, Turnstile, Cloudflare Access JWT
internal/web/       HTTP server, content-hashed static assets, JSON API, security headers
web/                embedded UI assets (index.html, login.html, style.css, app.js, logo.svg)
web/src/ & build/   dashboard JS source, dithered globe, and esbuild + icon sprite generator
deploy/             deploy.sh (health-gated rollback), host-snapshot.sh, updates.py + tests
docs/               SELF_HOSTING.md, DEPLOY.md, WORKFLOW.md, and screenshots
dev/                mock VPS stack for local testing
```

## Open Source

Contributions, bug reports, and security disclosures are welcome:

- **Contributing:** see [CONTRIBUTING.md](CONTRIBUTING.md) for dev setup, coding conventions, CSP rules, and pre-PR checks.
- **Security:** please report vulnerabilities privately via [SECURITY.md](SECURITY.md).
- **License:** [MIT](LICENSE) — © 2026 Subham Karmakar.

<details>
<summary>Credits &amp; Dependencies</summary>

- Dashboard components powered by [UI SDK](https://ui-sdk.dev)
- Glass icons from [Rune Icons](https://www.runeicons.com) and product marks from [Simple Icons](https://simpleicons.org) (CC0)
- Release &amp; end-of-life data from [endoflife.date](https://endoflife.date)

</details>
