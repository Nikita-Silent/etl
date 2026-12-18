# syntax=docker/dockerfile:1.7

# Версии образов указаны явно (без ARG), чтобы Dependabot мог их обновлять.
# Версия Go должна совпадать с toolchain в go.mod.
FROM golang:1.27.5-alpine3.24 AS builder

RUN apk add --no-cache git ca-certificates
WORKDIR /src

COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod \
    go mod download

COPY . .
RUN --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=linux \
    go build -trimpath -ldflags="-s -w" -o /out/webhook-server ./cmd/webhook-server && \
    CGO_ENABLED=0 GOOS=linux \
    go build -trimpath -ldflags="-s -w" -o /out/frontol-loader ./cmd/loader && \
    CGO_ENABLED=0 GOOS=linux \
    go build -trimpath -ldflags="-s -w" -o /out/migrate ./cmd/migrate && \
    CGO_ENABLED=0 GOOS=linux \
    go build -trimpath -ldflags="-s -w" -o /out/frontol-loader-local ./cmd/loader-local && \
    CGO_ENABLED=0 GOOS=linux \
    go build -trimpath -ldflags="-s -w" -o /out/parser-test ./cmd/parser-test && \
    CGO_ENABLED=0 GOOS=linux \
    go build -trimpath -ldflags="-s -w" -o /out/send-request ./cmd/send-request && \
    CGO_ENABLED=0 GOOS=linux \
    go build -trimpath -ldflags="-s -w" -o /out/clear-requests ./cmd/clear-requests && \
    CGO_ENABLED=0 GOOS=linux \
    go build -trimpath -ldflags="-s -w" -o /out/clear-db ./cmd/clear-db && \
    CGO_ENABLED=0 GOOS=linux \
    go build -trimpath -ldflags="-s -w" -o /out/ftp-server ./cmd/ftp-server && \
    CGO_ENABLED=0 GOOS=linux \
    go build -trimpath -ldflags="-s -w" -o /out/ftp-check ./cmd/ftp-check

# Общая база для runtime- и tools-образов
FROM alpine:3.24 AS base

RUN apk --no-cache add ca-certificates tzdata

RUN addgroup -g 1000 -S ftpgroup && \
    adduser -u 1000 -S -G ftpgroup -s /sbin/nologin ftpuser && \
    addgroup -g 1001 -S appgroup && \
    adduser -u 1001 -S -G appgroup -s /sbin/nologin appuser

WORKDIR /app

COPY --from=builder /out/webhook-server /app/webhook-server
COPY --from=builder /out/frontol-loader /app/frontol-loader
COPY --from=builder /out/migrate /app/migrate
COPY --from=builder /out/ftp-server /app/ftp-server
COPY --from=builder /src/pkg/migrate/migrations /app/migrations

COPY --chown=appuser:appgroup api/openapi.yaml /app/api/openapi.yaml

RUN install -d -o appuser -g appgroup /app/tmp/frontol
# Том FTP монтируется сюда: новый том наследует владельца ftpuser (ftp-server работает под 1000)
RUN install -d -o ftpuser -g ftpgroup /home/ftp

USER appuser
EXPOSE 8080
CMD ["./webhook-server"]

# Служебные и опасные утилиты (clear-db и т.п.) — только для ручного запуска,
# в compose.yml их нет: docker compose -f compose.yml -f compose.dev.yml run --rm tools ./clear-db --confirm
FROM base AS tools

COPY --from=builder /out/frontol-loader-local /app/frontol-loader-local
COPY --from=builder /out/parser-test /app/parser-test
COPY --from=builder /out/send-request /app/send-request
COPY --from=builder /out/clear-requests /app/clear-requests
COPY --from=builder /out/clear-db /app/clear-db
COPY --from=builder /out/ftp-check /app/ftp-check
COPY --chown=appuser:appgroup scripts/clear-database.sql /app/scripts/clear-database.sql

# Рабочий образ по умолчанию (последняя стадия): только webhook-server,
# frontol-loader, migrate и ftp-server
FROM base AS runtime
