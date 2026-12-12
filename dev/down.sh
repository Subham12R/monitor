#!/usr/bin/env bash
# Stop the mock stack. Add --wipe to also delete the dev database (data-dev/).
set -euo pipefail
cd "$(dirname "$0")/.."
export PM2_HOME="$PWD/dev/.pm2"
[ -x dev/pm2/node_modules/.bin/pm2 ] && dev/pm2/node_modules/.bin/pm2 kill >/dev/null || true
docker compose -f dev/docker-compose.mock.yml down
if [ "${1:-}" = "--wipe" ]; then rm -rf data-dev; fi
