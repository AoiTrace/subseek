# Build stage for frontend
# 前端产物与目标架构无关，固定在构建机原生架构上运行，避免 arm64 下走 QEMU 模拟
FROM --platform=$BUILDPLATFORM node:22-slim AS frontend-builder

WORKDIR /app

COPY frontend/package*.json ./frontend/
WORKDIR /app/frontend
RUN npm ci

COPY frontend/ ./
RUN npm run build

# Build stage for backend
# 纯 Go SQLite (modernc.org/sqlite)，无需 CGO，直接交叉编译静态二进制
FROM --platform=$BUILDPLATFORM golang:1.27-bookworm AS backend-builder

ARG TARGETOS
ARG TARGETARCH

WORKDIR /app

RUN apt-get update && apt-get install -y --no-install-recommends \
    git \
    ca-certificates \
    && rm -rf /var/lib/apt/lists/*

COPY go.mod go.sum ./
RUN go mod download

COPY . .
COPY --from=frontend-builder /app/internal/web/dist ./internal/web/dist

RUN CGO_ENABLED=0 GOOS=${TARGETOS:-linux} GOARCH=${TARGETARCH:-amd64} go build \
    -trimpath \
    -ldflags="-s -w" \
    -o /app/server \
    ./cmd/server

# Lightweight production runtime stage
FROM debian:bookworm-slim

WORKDIR /app

RUN apt-get update && apt-get install -y --no-install-recommends \
    ca-certificates \
    tzdata \
    gosu \
    wget \
    && rm -rf /var/lib/apt/lists/*

RUN groupadd -g 1000 appuser && \
    useradd -u 1000 -g appuser -m appuser

COPY --from=backend-builder /app/server /app/server
COPY --from=backend-builder /app/rule_templates /app/rule_templates
COPY docker-entrypoint.sh /entrypoint.sh
RUN chmod +x /entrypoint.sh && \
    chown -R appuser:appuser /app/server /app/rule_templates

VOLUME ["/app/data", "/app/subscribes"]
EXPOSE 8080

HEALTHCHECK --interval=30s --timeout=5s --start-period=10s --retries=3 \
    CMD wget --no-verbose --tries=1 --spider http://127.0.0.1:8080/ || exit 1

ENTRYPOINT ["/entrypoint.sh"]
CMD ["/app/server"]
