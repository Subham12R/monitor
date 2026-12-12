# Deploying Monitor

Monitor ships as a container image. GitHub Actions builds it and pushes it to GitHub Container Registry
(GHCR), and the VPS pulls it. No source code, Go or Node is needed on the server.

```
git push main ──► CI (fmt, vet, test, govulncheck, assets fresh, image builds)
               └► Image: build linux/amd64 + arm64 ──► ghcr.io/<owner>/<repo>:latest, :sha-1a2b3c4
                                                     └► deploy (optional): ssh VPS → deploy/deploy.sh sha-1a2b3c4
git tag v1.2.0 ──► Image ──► :1.2.0, :1.2, :sha-…  ──► deploy (optional)
```

## Requirements

**GitHub**
- A repository (private is fine) with Actions enabled. GHCR uses the built-in `GITHUB_TOKEN`; no registry secret is needed to push.
- For automatic deploys only: the variables and secrets in [Automatic deploys](#automatic-deploys-optional).

**VPS**
- Linux on x86_64 or arm64 (Ubuntu 22.04+ or Debian 12+ tested), with about 100 MB of RAM and 200 MB of disk for Monitor.
- Docker Engine 24+ with the Compose v2 plugin (`docker compose version`).
- cron, for `deploy/host-snapshot.sh` (PM2 list and runtime versions).
- Outbound HTTPS to Cloudflare (the tunnel), `ghcr.io`, `endoflife.date` and Discord. No inbound ports are needed for Monitor.
- Inbound SSH from GitHub's runners, but only if you want automatic deploys.

**Cloudflare** (free plan is enough)
- The domain on Cloudflare, plus Zero Trust with a Tunnel, an Access application and a Turnstile widget.

**Optional**
- A Discord webhook for alerts.
- Read-only database users for the Postgres and Mongo checks.

## 1. GitHub (once)

1. Push the repository to GitHub on `main`. The first push runs **CI** and **Image**. When Image is green, the
   package `ghcr.io/<owner>/<repo>` appears under your profile → Packages.
2. Choose how the VPS gets the image:
   - **Public package** (simplest): open the package → Package settings → Change visibility → Public.
     The image holds only the compiled binary: no config and no secrets.
   - **Private package**: create a classic personal access token with only `read:packages`, then run
     `docker login ghcr.io` on the VPS once (step 2.3).

## 2. VPS (once)

1. Install Docker and add a deploy user:
   ```bash
   curl -fsSL https://get.docker.com | sh
   sudo adduser --disabled-password deploy && sudo usermod -aG docker deploy
   ```
2. Create the app folder with the compose file, scripts and config templates from this repo:
   ```bash
   sudo mkdir -p /opt/monitor/deploy /var/lib/monitor && sudo chown -R deploy: /opt/monitor /var/lib/monitor
   # from your machine:
   scp docker-compose.yml monitor.example.yaml .env.example deploy@VPS:/opt/monitor/
   scp deploy/deploy.sh deploy/host-snapshot.sh deploy@VPS:/opt/monitor/deploy/
   ```
3. Private package only: log in with the `read:packages` token:
   ```bash
   echo "$TOKEN" | docker login ghcr.io -u <github-user> --password-stdin
   ```
4. Configure:
   ```bash
   cd /opt/monitor
   cp .env.example .env && cp monitor.example.yaml monitor.yaml && chmod 600 .env
   ```
   - Set `MONITOR_IMAGE=ghcr.io/<owner>/<repo>` (lowercase) in `.env`.
   - Admin password hash, without installing Go:
     ```bash
     docker run --rm -it ghcr.io/<owner>/<repo>:latest hash-password
     ```
     Paste the output into `MONITOR_ADMIN_HASH` in single quotes.
   - List your apps in `monitor.yaml` (HTTP checks, databases, TLS domains, groups). Remove any section you don't use:
     a `dsn_env` that names an empty variable stops startup.
5. Host snapshot: the container can't run `pm2` or `node --version`, so the host writes those every minute.
   Add this to the crontab of the user that owns your PM2 processes (`crontab -e`):
   ```
   * * * * * /opt/monitor/deploy/host-snapshot.sh
   ```
   That user needs write access to `/var/lib/monitor`. In `monitor.yaml`, set `pm2.enabled: true` if you use PM2.
   `pm2.file` and `versions.file` already point at `/run/host`.
6. Cloudflare (dashboard):
   - **Tunnel**: Zero Trust → Networks → Tunnels → create `monitor`. Add the public hostname
     `monitor.<your-domain>` → `http://localhost:8080` and put the token in `CLOUDFLARE_TUNNEL_TOKEN`.
   - **Access**: create a self-hosted app for that hostname with your login method and an Allow policy for
     your email only. Copy the team domain and AUD tag into `monitor.yaml` (`auth.access_team_domain`, `auth.access_aud`).
   - **Turnstile**: create a widget for the hostname. The site key goes in `monitor.yaml`
     (`auth.turnstile_site_key`) and the secret in `.env` (`MONITOR_TURNSTILE_SECRET`).
   - **Security**: turn on Bot Fight Mode and Block AI bots, and add a WAF rule that blocks threat score > 10.
     Set SSL to Full (strict) with Always Use HTTPS and HSTS.
7. First start:
   ```bash
   ./deploy/deploy.sh latest
   ```
   The script pulls the tag, starts the stack, and waits for the container healthcheck (`/healthz`). It prints
   `deploy: latest is healthy`, or the last logs and a rollback if the container doesn't come up.

## 3. Every release

**Manual**: on the VPS, after the Image workflow finishes:
```bash
/opt/monitor/deploy/deploy.sh sha-1a2b3c4   # or: latest, 1.2.0
```

**Automatic**: set up the next section. Every push to `main` and every `v*` tag then deploys its `sha-…` image.

**Versioned release**:
```bash
git tag v1.2.0 && git push origin v1.2.0
```

**Roll back**: deploy any earlier tag. Each commit's image stays in GHCR as `sha-<commit>`:
```bash
/opt/monitor/deploy/deploy.sh sha-9f8e7d6
```

`deploy.sh` writes the deployed tag to `MONITOR_TAG` in `.env`, so a reboot or a plain `docker compose up -d`
starts the same version.

## Automatic deploys (optional)

The `deploy` job in `.github/workflows/image.yml` runs only when the `DEPLOY_HOST` variable is set. It copies
`docker-compose.yml` and the `deploy/` scripts to the server, then runs `deploy.sh` with the new `sha-…` tag.

1. Make a key pair just for this:
   ```bash
   ssh-keygen -t ed25519 -f monitor-deploy -N '' -C github-deploy
   ```
   Append `monitor-deploy.pub` to `/home/deploy/.ssh/authorized_keys` on the VPS.
2. In the repo → Settings → Environments, create `production`. Optionally add yourself as a required reviewer,
   so every deploy waits for your approval.
3. Repo → Settings → Secrets and variables → Actions:

   | Kind     | Name                 | Value                                                   |
   |----------|----------------------|---------------------------------------------------------|
   | Secret   | `DEPLOY_SSH_KEY`     | contents of `monitor-deploy` (the private key)          |
   | Secret   | `DEPLOY_KNOWN_HOSTS` | output of `ssh-keyscan -p 22 <vps-host>`                |
   | Variable | `DEPLOY_HOST`        | VPS hostname or IP                                      |
   | Variable | `DEPLOY_USER`        | `deploy` (default)                                      |
   | Variable | `DEPLOY_PATH`        | `/opt/monitor` (default)                                |
   | Variable | `DEPLOY_PORT`        | `22` (default)                                          |

If your SSH port is closed to the internet, keep deploying manually, or reach the server through a
Cloudflare Access SSH app or Tailscale from the job. The workflow's SSH step is the only part to change.

## Building on the server instead

Without GHCR, build the image on the VPS from a checkout of the repo:
```bash
docker compose -f docker-compose.yml -f docker-compose.build.yml up -d --build
```

## Launch checklist

- [ ] `curl -I https://monitor.<your-domain>` lands on the Cloudflare Access login
- [ ] `nmap <vps-ip>` shows no port for Monitor (it binds 127.0.0.1 only)
- [ ] A request to the origin without an Access JWT returns 403
- [ ] `docker compose ps` shows monitor as `healthy`
- [ ] Six wrong passwords in a row trigger the 15-minute lockout
- [ ] Login fails when the Turnstile token is missing
- [ ] The session cookie shows HttpOnly, Secure and SameSite=Strict
- [ ] Stopping a test container turns its row red within 30 s and fires a Discord alert
- [ ] The Runtimes & versions panel lists the host's Node/Python (the host snapshot cron is running)
- [ ] No plaintext password or secret in git history or the image
