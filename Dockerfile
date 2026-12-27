# syntax=docker/dockerfile:1

FROM --platform=$BUILDPLATFORM node:20-bookworm-slim AS web-builder
WORKDIR /src/web
COPY web/package.json web/package-lock.json ./
RUN npm ci --no-audit --no-fund
COPY web/ ./
RUN npm run typecheck && npm run build

FROM --platform=$BUILDPLATFORM golang:1.22-bookworm AS go-builder
# TARGETOS / TARGETARCH 由 BuildKit 按目标平台自动注入，禁止写默认值以免覆盖真实目标架构。
ARG TARGETOS
ARG TARGETARCH
ARG VERSION=2.5.6
ARG COMMIT=docker
ARG BUILD_TIME=unknown
ARG TG_FNOS_GOOGLE_CLIENT_ID=""
ARG TG_FNOS_ONEDRIVE_CLIENT_ID=""
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd/server/ ./cmd/server/
COPY cmd/volume/ ./cmd/volume/
COPY internal/ ./internal/
COPY --from=web-builder /src/internal/server/webdist/ ./internal/server/webdist/
RUN set -eu; \
    goos="${TARGETOS:-linux}"; \
    arch="${TARGETARCH:-amd64}"; \
    case "${arch}" in amd64|arm64) ;; *) echo "Unsupported TARGETARCH: ${arch}" >&2; exit 1 ;; esac; \
    DRIVE_PKG="github.com/tg-fnos-dl/tg-fnos-dl/internal/drive"; \
    LDFLAGS="-s -w -X main.version=${VERSION} -X main.commit=${COMMIT} -X main.buildTime=${BUILD_TIME}"; \
    if [ -n "${TG_FNOS_GOOGLE_CLIENT_ID}" ]; then LDFLAGS="${LDFLAGS} -X ${DRIVE_PKG}.builtinGoogleClientID=${TG_FNOS_GOOGLE_CLIENT_ID}"; fi; \
    if [ -n "${TG_FNOS_ONEDRIVE_CLIENT_ID}" ]; then LDFLAGS="${LDFLAGS} -X ${DRIVE_PKG}.builtinOneDriveClientID=${TG_FNOS_ONEDRIVE_CLIENT_ID}"; fi; \
    CGO_ENABLED=0 GOOS="${goos}" GOARCH="${arch}" \
    go build -trimpath -ldflags "${LDFLAGS}" -o /out/tg-fnos-dl ./cmd/server

RUN CGO_ENABLED=0 GOOS=linux GOARCH="${TARGETARCH}" go build -trimpath -o /out/telepull-volume ./cmd/volume

FROM --platform=$BUILDPLATFORM python:3.12-slim-bookworm AS assets-fetcher
# 本阶段仅拉取并校验 tdl，供 runtime-base 与 lite 使用；完整版额外组件在下一独立阶段按需拉取。
ARG TARGETARCH
RUN set -eu; \
    arch="${TARGETARCH:-amd64}"; \
    case "${arch}" in amd64|arm64) ;; *) echo "Unsupported TARGETARCH: ${arch}" >&2; exit 1 ;; esac; \
    apt-get update \
    && apt-get install -y --no-install-recommends ca-certificates curl \
    && rm -rf /var/lib/apt/lists/*
WORKDIR /work
COPY scripts/binary_assets.py scripts/third_party_assets.json ./scripts/
RUN set -eu; \
    arch="${TARGETARCH:-amd64}"; \
    python3 -c "import sys; from pathlib import Path; sys.path.insert(0, 'scripts'); import binary_assets; arch = sys.argv[1]; cache = Path('/tmp/assets-cache'); out = Path('/out'); out.mkdir(parents=True, exist_ok=True); binary_assets.install_component('tdl', arch, out / 'tdl', cache_dir=cache)" "${arch}"

FROM assets-fetcher AS singbox-fetcher
# 独立 sing-box 拉取阶段：仅 full 阶段引用它，--target lite 时 BuildKit 会直接裁剪该阶段。
ARG TARGETARCH
RUN set -eu; \
    arch="${TARGETARCH:-amd64}"; \
    python3 -c "import sys; from pathlib import Path; sys.path.insert(0, 'scripts'); import binary_assets; arch = sys.argv[1]; cache = Path('/tmp/assets-cache'); out = Path('/out'); out.mkdir(parents=True, exist_ok=True); binary_assets.install_component('sing-box', arch, out / 'sing-box', cache_dir=cache)" "${arch}"

FROM debian:bookworm-slim AS runtime-base
RUN apt-get update \
    && apt-get install -y --no-install-recommends \
        ca-certificates \
        tzdata \
        tini \
        gosu \
        ffmpeg \
    && rm -rf /var/lib/apt/lists/* \
    && gosu nobody true \
    && mkdir -p /data /downloads /usr/share/licenses/tg-fnos-dl \
    && chmod 0700 /data \
    && chmod 0755 /downloads

COPY LICENSE /usr/share/licenses/tg-fnos-dl/tg-fnos-dl-LICENSE
COPY fpk/THIRD_PARTY_LICENSES/ /usr/share/licenses/tg-fnos-dl/
COPY --from=go-builder /out/telepull-volume /usr/local/bin/telepull-volume
COPY --from=go-builder /out/tg-fnos-dl /usr/local/bin/tg-fnos-dl
COPY --from=assets-fetcher /out/tdl /usr/local/bin/tdl
COPY docker/entrypoint.sh /usr/local/bin/docker-entrypoint.sh
RUN chmod 0755 /usr/local/bin/docker-entrypoint.sh /usr/local/bin/tg-fnos-dl /usr/local/bin/tdl

ENV APP_ENV=production \
    APP_PLATFORM=docker \
    TRIM_PKGVAR=/data \
    TRIM_DATA_SHARE_PATHS=/downloads \
    TRIM_SERVICE_PORT=18880 \
    TDL_BIN=/usr/local/bin/tdl \
    PUID=1000 \
    PGID=1000 \
    UMASK=022 \
    TZ=Asia/Shanghai

VOLUME ["/data", "/downloads"]
EXPOSE 18880

HEALTHCHECK --interval=30s --timeout=5s --start-period=15s --retries=3 \
    CMD ["/usr/local/bin/tg-fnos-dl", "healthcheck"]

ENTRYPOINT ["/usr/bin/tini", "--", "/usr/local/bin/docker-entrypoint.sh"]
CMD ["serve"]

FROM runtime-base AS lite
LABEL org.opencontainers.image.title="TelePull (tg-fnos-dl) Lite" \
      org.opencontainers.image.variant="lite"

FROM runtime-base AS full
COPY --from=singbox-fetcher /out/sing-box /usr/local/bin/sing-box
RUN chmod 0755 /usr/local/bin/sing-box
ENV SING_BOX_BIN=/usr/local/bin/sing-box
LABEL org.opencontainers.image.title="TelePull (tg-fnos-dl)" \
      org.opencontainers.image.variant="full"
