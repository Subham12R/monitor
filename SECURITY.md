# Security Policy

## Reporting a Vulnerability

Please **do not** report security vulnerabilities through public GitHub issues.

Instead, report them privately using GitHub Security Advisories:

- **Report privately:** <https://github.com/Subham12R/monitor/security/advisories/new>

Include a clear description of the issue, steps to reproduce or proof-of-concept, affected versions or files, and any suggested mitigation. You will receive an acknowledgement as soon as possible, and we will coordinate a fix before public disclosure.

## Built-In Security Model

Monitor is designed to observe a production VPS without becoming a high-privilege attack surface:

- **Minimal container runtime**: `gcr.io/distroless/static-debian12:nonroot` (`uid 65532`), `read_only: true`, `cap_drop: [ALL]`, and `no-new-privileges:true`.
- **Read-only Docker access**: Talks to `tecnativa/docker-socket-proxy` with `POST: 0` (containers, info, and version only).
- **No auto-installs or remote execution**: `deploy/updates.py` is read-only inventory. The **Check now** action only updates the `mtime` of an empty signal file (`/run/monitor-check`); the host never parses data from the container as commands.
- **Authentication & brute-force defense**: Admin password hashed with **argon2id** (`64 MB`, concurrency-bounded to 2 verifications), per-IP rate limiting (15-minute lockout after 5 failures), constant-time CSRF checks on state-changing requests, `HttpOnly; Secure; SameSite=Strict` session cookies, and optional Cloudflare Access JWT verification + Turnstile.
- **Browser hardening**: Strict Content Security Policy (`default-src 'none'`, `style-src 'self'`), `X-Frame-Options: DENY`, `Referrer-Policy: no-referrer`, and DOM creation without `innerHTML`.

## Self-Hosting Hardening Checklist

- Keep `listen: 127.0.0.1:8080` bound to loopback behind Cloudflare Tunnel, Nginx, or Caddy with TLS.
- Keep `POST: 0` on `docker-socket-proxy` — never grant write access to `/var/run/docker.sock`.
- Store secrets only in `.env` (`chmod 600 .env`), never in `monitor.yaml`.
- Use dedicated **read-only** database users for Postgres and Mongo monitoring DSNs.
- Protect the public hostname with Cloudflare Access or your reverse proxy's IP/TLS/auth controls, and enable Turnstile (`auth.turnstile_site_key` + `MONITOR_TURNSTILE_SECRET`) in production.
