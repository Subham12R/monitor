#!/usr/bin/env bash
# Build and run Monitor against the mock stack started by dev/up.sh.
set -euo pipefail
cd "$(dirname "$0")/.."
set -a
. dev/.env.dev
set +a
export PM2_HOME="$PWD/dev/.pm2"
export MONITOR_DOCKER_ENDPOINT="${MONITOR_DOCKER_ENDPOINT:-$(docker context inspect --format '{{.Endpoints.docker.Host}}')}"
go build -ldflags "-X main.version=dev-$(date +%H%M)" -o bin/monitor ./cmd/monitor
exec ./bin/monitor serve -config dev/monitor.dev.yaml
