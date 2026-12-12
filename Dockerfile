# syntax=docker/dockerfile:1
# Static Go binary on distroless, non-root. Built for linux/amd64 and linux/arm64 by
# .github/workflows/image.yml and pushed to GHCR. The dashboard's JS/CSS are committed
# (web/app.js etc.) and embedded, so this build needs no Node.
FROM --platform=$BUILDPLATFORM golang:1.27 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY . .
ARG TARGETOS TARGETARCH
ARG VERSION=dev
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath \
      -ldflags "-s -w -X main.version=${VERSION} -X main.buildTime=$(date -u +%Y-%m-%dT%H:%M:%SZ)" \
      -o /out/monitor ./cmd/monitor \
 && mkdir -p /out/data

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/monitor /monitor
# The only writable path; owned by the distroless nonroot user (65532).
COPY --from=build --chown=65532:65532 /out/data /data
USER 65532:65532
EXPOSE 8080
# Distroless has no curl: the binary checks itself. Set MONITOR_HEALTH_URL if `listen` changes.
HEALTHCHECK --interval=30s --timeout=5s --start-period=20s --retries=3 CMD ["/monitor", "healthcheck"]
ENTRYPOINT ["/monitor"]
CMD ["serve", "-config", "/etc/monitor/monitor.yaml"]
