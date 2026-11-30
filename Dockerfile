# syntax=docker/dockerfile:1
#
# Single image: the Next.js UI is exported to static files and embedded in the
# Go binary. Runtime image is distroless; talosctl is bundled for Kubernetes
# upgrades (`talosctl upgrade-k8s`), which makes up most of the image size.
#
# Build on the Pi:            docker compose build
# Cross-build from a laptop:  docker buildx build --platform linux/arm64 -t talos-controller --load .

# ---------- UI ----------
FROM --platform=$BUILDPLATFORM node:22-alpine AS ui
WORKDIR /ui
COPY frontend/package.json frontend/package-lock.json* ./
RUN --mount=type=cache,target=/root/.npm \
    if [ -f package-lock.json ]; then npm ci --no-audit --no-fund; else npm install --no-audit --no-fund; fi
COPY frontend/ ./
ENV NEXT_TELEMETRY_DISABLED=1
RUN npm run build

# ---------- Go ----------
FROM --platform=$BUILDPLATFORM golang:1.26-alpine AS build
ARG TARGETOS
ARG TARGETARCH
ENV GOTOOLCHAIN=auto CGO_ENABLED=0
WORKDIR /src
COPY backend/ ./
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    go mod download
COPY --from=ui /ui/out ./web/dist
# Declared late so a new version doesn't invalidate the module cache layers.
ARG VERSION=dev
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags="-s -w -X main.version=${VERSION}" -o /out/talos-controller . \
    && mkdir -p /out/data

# ---------- talosctl ----------
# Should be at least the Talos version running in the cluster, since
# upgrade-k8s only knows the Kubernetes versions supported up to its release.
FROM --platform=$BUILDPLATFORM alpine:3.22 AS talosctl
ARG TARGETARCH
ARG TALOSCTL_VERSION=v1.14.5
WORKDIR /dl
RUN base=https://github.com/siderolabs/talos/releases/download/${TALOSCTL_VERSION} \
    && wget -q "$base/sha256sum.txt" \
    && wget -q "$base/talosctl-linux-${TARGETARCH}" \
    && grep " talosctl-linux-${TARGETARCH}\$" sha256sum.txt | sha256sum -c - \
    && install -D -m 0755 "talosctl-linux-${TARGETARCH}" /out/talosctl

# ---------- runtime ----------
FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/talos-controller /talos-controller
COPY --from=talosctl /out/talosctl /usr/local/bin/talosctl
COPY --from=build --chown=65532:65532 /out/data /data
ENV LISTEN_ADDR=:8080 \
    TALOSCONFIG=/config/talosconfig \
    KUBECONFIG=/config/kubeconfig \
    TALOSCTL=/usr/local/bin/talosctl \
    DATA_DIR=/data
EXPOSE 8080
VOLUME ["/data"]
HEALTHCHECK --interval=30s --timeout=5s --start-period=10s CMD ["/talos-controller", "healthcheck"]
ENTRYPOINT ["/talos-controller"]
