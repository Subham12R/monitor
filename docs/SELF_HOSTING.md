# Self-Hosting Guide

This guide covers every way to self-host Monitor on your own server — from the recommended hardened Docker Compose stack to building from source or running a standalone binary under `systemd`.

For automated GitHub Actions builds and SSH deploys, see [docs/DEPLOY.md](DEPLOY.md).

## Architecture

```mermaid
flowchart LR
  User["Browser / Admin"] --> Proxy["Cloudflare Tunnel / Nginx / Caddy (TLS)"]
  Proxy -->|"127.0.0.1:8080"| Mon["Monitor Container (distroless, read-only, uid 65532)"]
  Mon -->|"127.0.0.1:2375 (POST: 0)"| DSP["docker-socket-proxy"]
  DSP --> Sock["/var/run/docker.sock (ro)"]
  Mon <--> DB[("SQLite /data/monitor.db")]
  Cron["Host cron (host-snapshot.sh + updates.py)"] -->|"writes ro files"| HostDir["/run/host (pm2.json, versions.json, updates.json)"]
  HostDir -->|"ro mount"| Mon
  Mon -.->|"touches mtime only"| Check["/run/monitor-check (.monitor-requests/check)"]
  Check -.->|"triggers fresh scan"| Cron
```

Monitor binds strictly to `127.0.0.1:8080` by default. Put TLS termination and public access control in front of it via Cloudflare Tunnel + Access, Nginx, or Caddy.

---

## Option A: Docker Compose with GHCR Image (Recommended)

### 1. Prepare directories and files on the VPS

```bash
sudo mkdir -p /opt/monitor/deploy /var/lib/monitor
sudo chown -R "$USER": /opt/monitor /var/lib/monitor
cd /opt/monitor
```

Copy these files from this repository into `/opt/monitor`:

```text
/opt/monitor/
├── docker-compose.yml
├── monitor.example.yaml
├── .env.example
└── deploy/
    ├── deploy.sh
    ├── host-snapshot.sh
    └── updates.py
```

Make the shell scripts executable:

```bash
chmod +x deploy/deploy.sh deploy/host-snapshot.sh
```

### 2. Configure `.env` and `monitor.yaml`

```bash
cp .env.example .env
cp monitor.example.yaml monitor.yaml
chmod 600 .env
```

Generate an argon2id password hash without installing Go on the server:

```bash
docker run --rm -it ghcr.io/subham12r/monitor:latest hash-password
```

Edit `.env` (use single quotes around `MONITOR_ADMIN_HASH` so `$` characters are not expanded):

```dotenv
MONITOR_IMAGE=ghcr.io/subham12r/monitor
MONITOR_TAG=latest
MONITOR_ADMIN_HASH='$argon2id$v=19$m=65536,t=3,p=2$...'
MONITOR_DISCORD_WEBHOOK='https://discord.com/api/webhooks/...'   # optional
```

Edit `monitor.yaml` to list your HTTP targets, Postgres/Redis/Mongo connections, Nginx stub status, LiveKit metrics, TLS domains, and `groups`. Remove any database entries you do not use (Monitor exits on startup if a configured `dsn_env` points to an empty variable).

### 3. Enable host snapshots (PM2, runtimes, APT & image updates)

Because Monitor runs inside a read-only distroless container without `apt`, `pm2`, or `docker`, a lightweight host cron job writes snapshots to `/var/lib/monitor` (mounted read-only at `/run/host`). On Ubuntu, `python3` and `python3-apt` are installed by default and used by `deploy/updates.py`.

Add to `crontab -e` for the user that owns your Docker/PM2 processes:

```cron
* * * * * /opt/monitor/deploy/host-snapshot.sh
```

If you set `MONITOR_HOST_DIR` in `.env` to a custom folder, pass it to the script:

```cron
* * * * * MONITOR_SNAPSHOT_DIR=/opt/apps/monitor/host /opt/apps/monitor/deploy/host-snapshot.sh
```

Run it once immediately to populate `versions.json` and `updates.json`:

```bash
/opt/monitor/deploy/host-snapshot.sh
```

> [!NOTE]
> `updates.py` caches Docker registry digest lookups for **6 hours** (1 hour if unreachable), so running `host-snapshot.sh` every minute does **not** hammer container registries. Clicking **Check now** in the UI touches `.monitor-requests/check`, telling the next cron tick to bypass the image cache.

### 4. Start the stack

```bash
./deploy/deploy.sh latest
```

`deploy/deploy.sh` prepares `.monitor-requests/check` (`chmod 622`), pulls the image, starts `docker compose up -d`, and waits for `/healthz` to report healthy (rolling back automatically if the new container fails healthchecks).

---

## Option B: Build from Source with Docker

If you prefer building the image locally instead of pulling from GHCR:

```bash
git clone https://github.com/Subham12R/monitor.git /opt/monitor
cd /opt/monitor
cp .env.example .env && cp monitor.example.yaml monitor.yaml && chmod 600 .env
# Edit .env (set MONITOR_IMAGE=monitor-local and MONITOR_ADMIN_HASH) and monitor.yaml
docker compose -f docker-compose.yml -f docker-compose.build.yml up -d --build
```

---

## Option C: Bare-Metal Single Binary (`systemd`)

Monitor compiles to a static binary with zero CGO dependencies (`modernc.org/sqlite` + embedded UI assets). Running directly on the host removes the need for `docker-socket-proxy` or `host-snapshot.sh` for runtimes/PM2:

```bash
CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=$(git describe --tags --always)" \
  -o /usr/local/bin/monitor ./cmd/monitor
```

1. Create a system user and directories:
   ```bash
   sudo useradd --system --home /var/lib/monitor --shell /usr/sbin/nologin monitor
   sudo usermod -aG docker monitor
   sudo mkdir -p /etc/monitor /var/lib/monitor
   sudo chown -R monitor: /var/lib/monitor
   ```
2. In `/etc/monitor/monitor.yaml`:
   - Set `host.disk_path: /`
   - Set `docker.endpoint: unix:///var/run/docker.sock`
   - Leave `versions.file` and `pm2.file` empty so Monitor runs commands directly.
   - Optionally point `updates.file` at `/var/lib/monitor/updates.json` if you still run `deploy/updates.py` via cron for APT/image updates.
3. Put secrets in `/etc/monitor/monitor.env` (`chmod 600`, owned by `root:monitor`), then create `/etc/systemd/system/monitor.service`:

```ini
[Unit]
Description=Monitor VPS health dashboard
After=network-online.target docker.service
Wants=network-online.target

[Service]
User=monitor
Group=monitor
EnvironmentFile=/etc/monitor/monitor.env
ExecStart=/usr/local/bin/monitor serve -config /etc/monitor/monitor.yaml
Restart=on-failure
RestartSec=5s
NoNewPrivileges=yes
PrivateTmp=yes
ProtectSystem=strict
ReadWritePaths=/var/lib/monitor

[Install]
WantedBy=multi-user.target
```

```bash
sudo systemctl daemon-reload
sudo systemctl enable --now monitor
```

---

## Reverse Proxy & Access Control

Monitor serves plain HTTP on `127.0.0.1:8080` and sets `Secure` session cookies (`SameSite=Strict`), so always serve it over HTTPS via a reverse proxy or tunnel.

### Cloudflare Tunnel + Access (Built-in profile)

1. Create a Cloudflare Tunnel routing `monitor.example.com` → `http://localhost:8080`.
2. Put `CLOUDFLARE_TUNNEL_TOKEN=...` and `COMPOSE_PROFILES=tunnel` in `.env`.
3. Create a Cloudflare Access self-hosted app for `monitor.example.com` and copy the team domain & AUD tag into `monitor.yaml`:
   ```yaml
   auth:
     access_team_domain: yourteam.cloudflareaccess.com
     access_aud: <application-aud-tag>
     trust_cf_connecting_ip: true
   ```
4. Optionally add a Turnstile site key (`monitor.yaml`) and secret (`MONITOR_TURNSTILE_SECRET` in `.env`).

### Nginx

If you terminate TLS with Nginx + Certbot on the same host, set `auth.trust_cf_connecting_ip: false` in `monitor.yaml`:

```nginx
server {
    listen 443 ssl http2;
    server_name monitor.example.com;

    ssl_certificate     /etc/letsencrypt/live/monitor.example.com/fullchain.pem;
    ssl_certificate_key /etc/letsencrypt/live/monitor.example.com/privkey.pem;

    location / {
        proxy_pass http://127.0.0.1:8080;
        proxy_set_header Host $host;
        proxy_set_header X-Forwarded-Proto $scheme;
        proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
    }
}
```

### Caddy

```caddyfile
monitor.example.com {
    reverse_proxy 127.0.0.1:8080
}
```

---

## Discord Notifications

Set `MONITOR_DISCORD_WEBHOOK` in `.env` and configure which events trigger alerts in `monitor.yaml`:

```yaml
alerts:
  cooldown: 10m
  notify_on: [down, recovery, login, lockout, update, reboot]
```

Supported `notify_on` kinds: `down`, `recovery`, `degraded`, `restart`, `deploy`, `appeared`, `gone`, `login`, `lockout`, `update`, `reboot`. All activity is always stored in the in-app bell feed even when Discord is disabled.

---

## Upgrades, Rollbacks & Backups

- **Upgrade** to the latest image or a pinned tag:
  ```bash
  /opt/monitor/deploy/deploy.sh latest
  # or a specific tag / commit:
  /opt/monitor/deploy/deploy.sh sha-351534d
  ```
- **Roll back** to any previous commit tag (saved in `MONITOR_TAG` inside `.env`):
  ```bash
  /opt/monitor/deploy/deploy.sh sha-13b7d9c
  ```
- **Back up SQLite data** safely while Monitor is running:
  ```bash
  docker run --rm -v monitor_monitor-data:/data -v "$PWD":/backup alpine \
    cp /data/monitor.db /backup/monitor-backup-$(date +%F).db
  ```
  *(Or with `sqlite3` on bare-metal: `sqlite3 /var/lib/monitor/monitor.db ".backup /tmp/monitor-backup.db"`.)*

---

## Troubleshooting

- **Container fails `/healthz` on startup**: check `docker compose logs monitor`. Most commonly `MONITOR_ADMIN_HASH` is missing single quotes in `.env` (causing `$argon2id...` expansion) or a `dsn_env` in `monitor.yaml` names an empty env var.
- **Software & updates panel shows "Host package inventory is not available yet"**: verify `host-snapshot.sh` is running in cron, `/var/lib/monitor/updates.json` exists and is world-readable (`0644`), and `MONITOR_HOST_DIR` matches the host path mounted at `/run/host`.
- **Docker images show `Unavailable`**: `docker buildx imagetools inspect` could not query the remote registry (private GHCR package without `docker login` on the host, or Docker Hub anonymous rate limits). Log in on the host or wait for the 1-hour retry TTL.
- **Check now reports queued, takes up to a minute**: expected in container mode — the host cron polls `.monitor-requests/check` once per minute.
- **Signed out after restarting Monitor**: sessions are intentionally stored in memory only, so a container restart invalidates active sessions.
