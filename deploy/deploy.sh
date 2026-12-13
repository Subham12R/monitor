#!/bin/sh
# Pull a Monitor image tag from GHCR, restart it, and roll back if it doesn't
# become healthy. Run from anywhere; it works in the directory above deploy/.
#   ./deploy/deploy.sh               redeploy the tag in .env (MONITOR_TAG)
#   ./deploy/deploy.sh sha-1a2b3c4   deploy a specific tag (also: latest, 1.4.0)
set -eu
cd "$(dirname "$0")/.."

[ -f .env ] || { echo "deploy: no .env here (copy .env.example)" >&2; exit 1; }
[ -f monitor.yaml ] || { echo "deploy: no monitor.yaml here (copy monitor.example.yaml)" >&2; exit 1; }

# Only this empty signal file is writable by Monitor. The host reads its mtime.
mkdir -p .monitor-requests
chmod 700 .monitor-requests
if [ ! -f .monitor-requests/check ]; then
  touch .monitor-requests/check
fi
chmod 622 .monitor-requests/check

current="$(sed -n 's/^MONITOR_TAG=//p' .env | tr -d "'\"" | tail -n1)"
new="${1:-${current:-latest}}"

set_tag() {
  if grep -q '^MONITOR_TAG=' .env; then
    sed -i.bak "s/^MONITOR_TAG=.*/MONITOR_TAG=$1/" .env && rm -f .env.bak
  else
    printf '\nMONITOR_TAG=%s\n' "$1" >>.env
  fi
}

wait_healthy() {
  i=0
  while [ $i -lt 30 ]; do
    id="$(docker compose ps -q monitor)"
    status="$(docker inspect -f '{{if .State.Health}}{{.State.Health.Status}}{{else}}{{.State.Status}}{{end}}' "$id" 2>/dev/null || echo missing)"
    [ "$status" = healthy ] && return 0
    [ "$status" = unhealthy ] && return 1
    i=$((i + 1))
    sleep 3
  done
  return 1
}

echo "deploy: ${current:-none} -> $new"
set_tag "$new"
docker compose pull monitor
docker compose up -d --remove-orphans

if wait_healthy; then
  echo "deploy: $new is healthy"
  docker image prune -f >/dev/null
  exit 0
fi

echo "deploy: $new did not become healthy; last logs:" >&2
docker compose logs --tail 40 monitor >&2 || true
if [ -n "$current" ] && [ "$current" != "$new" ]; then
  echo "deploy: rolling back to $current" >&2
  set_tag "$current"
  docker compose up -d monitor
  wait_healthy && echo "deploy: rolled back to $current" >&2
fi
exit 1
