#!/usr/bin/env bash
# Start the mock VPS (containers + PM2 apps) and print how to run Monitor against it.
set -euo pipefail
cd "$(dirname "$0")/.."

export PM2_HOME="$PWD/dev/.pm2"   # keep the mock PM2 separate from any real one

echo "==> mock containers"
docker compose -f dev/docker-compose.mock.yml up -d

echo "==> local pm2"
if [ ! -x dev/pm2/node_modules/.bin/pm2 ]; then
  npm install --prefix dev/pm2 --no-audit --no-fund --silent pm2@latest
fi
PM2=dev/pm2/node_modules/.bin/pm2
(cd dev/pm2 && "../../$PM2" startOrReload ecosystem.config.cjs >/dev/null)
"$PM2" stop report-builder >/dev/null   # one stopped process, to show red
"$PM2" ls

echo "==> dev credentials"
if [ ! -f dev/.env.dev ]; then
  go build -o bin/monitor ./cmd/monitor
  pw="dev-$(openssl rand -hex 8)"
  hash=$(printf '%s\n' "$pw" | ./bin/monitor hash-password 2>/dev/null)
  cat > dev/.env.dev <<EOF
# Local test bench only. Never use these anywhere else.
MONITOR_DEV_PASSWORD='$pw'
MONITOR_ADMIN_HASH='$hash'
MONITOR_DEV_PG_DSN='postgres://postgres:devpass@127.0.0.1:5433/postgres?sslmode=disable'
MONITOR_DEV_MONGO_DSN='mongodb://127.0.0.1:27018/?directConnection=true'
EOF
  chmod 600 dev/.env.dev
fi
echo "Password for the login page is in dev/.env.dev (MONITOR_DEV_PASSWORD)."
echo
echo "Run Monitor:  dev/run.sh    then open http://localhost:8080"
