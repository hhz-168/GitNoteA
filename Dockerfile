# Stage 1: Build Vue 3 Monorepo Frontend
FROM node:24-alpine AS web-builder
WORKDIR /build/web

ENV COREPACK_ENABLE_DOWNLOAD_PROMPT=0
RUN corepack enable

COPY web/package.json web/pnpm-lock.yaml web/pnpm-workspace.yaml web/tsconfig.base.json web/.npmrc ./
COPY web/packages/shared-types/package.json ./packages/shared-types/package.json
COPY web/packages/ui/package.json ./packages/ui/package.json
COPY web/packages/editor/package.json ./packages/editor/package.json
COPY web/apps/web/package.json ./apps/web/package.json

RUN pnpm install --frozen-lockfile --config.dangerously-allow-all-builds=true

COPY web/ ./
# vite.config.ts 讀取 ../../../src-tauri/tauri.conf.json 注入 __APP_VERSION__／__APP_BUILD__，
# 沒有這行，Web 版會退回預設的 0.0.0。
COPY src-tauri/tauri.conf.json /build/src-tauri/tauri.conf.json
RUN pnpm --filter @webnote/web build

# Stage 2: Build Pure-Go Backend with Embedded Frontend (CGO_ENABLED=0)
FROM golang:1.27-alpine AS go-builder
WORKDIR /build

COPY go.mod go.sum ./
RUN go mod download

COPY cmd/ ./cmd/
COPY internal/ ./internal/
COPY pkg/ ./pkg/
COPY --from=web-builder /build/web/apps/web/dist ./cmd/server/webdist

RUN CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -ldflags="-s -w" -o /out/houzin-webnote ./cmd/server

# Stage 3: Minimal Production Runtime (Synology NAS / Linux Ready)
FROM alpine:3.21
RUN apk add --no-cache ca-certificates tzdata
ENV TZ=Asia/Taipei

WORKDIR /app
COPY --from=go-builder /out/houzin-webnote /app/houzin-webnote

ENV WEBNOTE_SERVER_HOST=0.0.0.0
ENV WEBNOTE_SERVER_PORT=8080
ENV WEBNOTE_VAULT_PATH=/vault
ENV WEBNOTE_INDEX_DB_PATH=/app/data/index.db
ENV WEBNOTE_APP_DB_PATH=/app/data/app.db
ENV WEBNOTE_WORKSPACE_ROOT_DIR=/app/data/users

VOLUME ["/vault", "/app/data"]
EXPOSE 8080

ENTRYPOINT ["/app/houzin-webnote"]
