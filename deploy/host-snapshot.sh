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
export PATH="$HOME/.bun/bin:$HOME/.local/bin:$HOME/go/bin:/usr/local/go/bin:/usr/local/bin:$PATH:/usr/sbin"
if [ -s "$HOME/.nvm/nvm.sh" ]; then . "$HOME/.nvm/nvm.sh" >/dev/null 2>&1 || true; fi

# Atomic write, world-readable (the container runs as uid 65532).
put() { tmp="$out/.$1.$$"; cat >"$tmp" && chmod 644 "$tmp" && mv -f "$tmp" "$out/$1"; }

if command -v pm2 >/dev/null 2>&1; then
  pm2 jlist 2>/dev/null | put pm2.json || true
fi

# Names must match versions.commands in monitor.yaml (the defaults are below).
json="{"
sep=""
# Ubuntu backports fixes without changing the upstream version. Only compare
# packages owning the resolved binary against the local APT candidate.
ubuntu=""
if grep -qs '^ID=ubuntu$' /etc/os-release; then
  ubuntu=$(sed -n 's/^VERSION="\([0-9.]*\) .*/\1/p' /etc/os-release)
  if [ -n "$ubuntu" ]; then
    json="$json\"ubuntu_release\":\"$ubuntu\""
    sep=","
  fi
fi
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
  case "$name" in nginx|python) ;; *) continue ;; esac
  [ -n "$ubuntu" ] || continue
  binary=$(readlink -f "$(command -v "${cmd%% *}")") || continue
  pkg=$(dpkg-query -S "$binary" 2>/dev/null | sed -n '1s/: .*//p')
  [ -n "$pkg" ] || continue
  installed=$(dpkg-query -W -f='${Version}' "$pkg" 2>/dev/null) || continue
  case "$installed" in *ubuntu*) ;; *) continue ;; esac
  candidate=$(LC_ALL=C apt-cache policy "$pkg" 2>/dev/null | awk '/Candidate:/{print $2; exit}')
  [ -n "$candidate" ] && [ "$candidate" != "(none)" ] || continue
  json="$json,\"${name}_deb\":\"$installed\",\"${name}_candidate\":\"$candidate\""
done
printf '%s}\n' "$json" | put versions.json

# Run the host inventory independently of the application's 15 second polling.
script="$(dirname "$0")/updates.py"
if [ -r "$script" ] && [ -x /usr/bin/python3 ]; then
  /usr/bin/python3 "$script" "$out"
fi
