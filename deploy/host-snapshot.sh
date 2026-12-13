#!/bin/sh
# Writes what the Monitor container can't see for itself, for it to read from
# /var/lib/monitor (mounted at /run/host):
#   pm2.json       `pm2 jlist`      (pm2.file: /run/host/pm2.json)
#   versions.json  runtime versions (versions.file: /run/host/versions.json)
# Run it every minute from the crontab of the user that owns your PM2 processes:
#   * * * * * /opt/monitor/deploy/host-snapshot.sh
# Writing somewhere else (MONITOR_HOST_DIR in .env)? Pass the same folder:
#   * * * * * MONITOR_SNAPSHOT_DIR=/opt/apps/monitor/host /opt/apps/monitor/deploy/host-snapshot.sh
set -eu

out="${MONITOR_SNAPSHOT_DIR:-/var/lib/monitor}"
# cron starts with a bare PATH: pick up the usual per-user installs.
export PATH="$HOME/.bun/bin:$HOME/.local/bin:$HOME/go/bin:/usr/local/go/bin:/usr/local/bin:$PATH"
if [ -s "$HOME/.nvm/nvm.sh" ]; then . "$HOME/.nvm/nvm.sh" >/dev/null 2>&1 || true; fi

# Atomic write, world-readable (the container runs as uid 65532).
put() { tmp="$out/.$1.$$"; cat >"$tmp" && chmod 644 "$tmp" && mv -f "$tmp" "$out/$1"; }

if command -v pm2 >/dev/null 2>&1; then
  pm2 jlist 2>/dev/null | put pm2.json || true
fi

# Names must match versions.commands in monitor.yaml (the defaults are below).
json="{"
sep=""
for entry in "node:node --version" "python:python3 --version" "go:go version" "pm2:pm2 --version" \
             "nginx:nginx -v" "bun:bun --version" "java:java -version" "php:php --version"; do
  name="${entry%%:*}"
  cmd="${entry#*:}"
  command -v "${cmd%% *}" >/dev/null 2>&1 || continue
  # First line with a dotted version; escape for JSON.
  line="$(sh -c "$cmd" 2>&1 | grep -m1 -E '[0-9]+\.[0-9]+' | tr -d '\r' | sed 's/\\/\\\\/g; s/"/\\"/g')" || true
  [ -n "$line" ] || continue
  json="$json$sep\"$name\":\"$line\""
  sep=","
done
printf '%s}\n' "$json" | put versions.json
