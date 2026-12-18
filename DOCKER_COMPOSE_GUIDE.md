# Docker Compose Guide

Прод разворачивается в Arcane из `compose.yml`; порядок — в [docs/infrastructure/DEPLOYMENT.md](docs/infrastructure/DEPLOYMENT.md).

## Что есть в compose

`compose.yml` — единственный файл для прода:

- `etl` — webhook-server (HTTP API, очередь, планировщик) и CLI `frontol-loader`; при старте применяет миграции.
- `ftp-server` — FTP для касс, тот же образ.

PostgreSQL внешний, сервиса `postgres` нет. Вспомогательных контейнеров (`migrate`, `ftp-structure-init`, `loader`) нет: миграции выполняет `etl`, корень FTP создаёт `ftp-server`, папки касс — `etl` при подключении.

`compose.dev.yml` — только для разработки, поверх `compose.yml`: debug-логи, короткое ожидание, сервис `tools` с утилитами. Arcane и `docker compose` без `-f` его не подхватывают. `.env` для dev — тот же шаблон: `WEBHOOK_AUTH_DISABLED=true` задать явно (в шаблоне `false`) или указать токен, `BIND_ADDRESS`/`PUBLICHOST` — `127.0.0.1`.

## Базовый запуск

```bash
cp .env.example .env    # заполнить переменные с (!), в т.ч. BIND_ADDRESS/PUBLICHOST — IP хоста в подсети касс
docker compose up -d --build
docker compose ps -a
docker compose logs -f etl
```

## Ручные операции

```bash
# синхронная загрузка даты в работающем контейнере
docker compose exec etl ./frontol-loader 2024-12-18

# версия схемы
docker compose exec etl ./migrate version

# утилиты (сервис tools из compose.dev.yml)
docker compose -f compose.yml -f compose.dev.yml run --rm tools ./ftp-check
docker compose -f compose.yml -f compose.dev.yml run --rm tools ./parser-test /app/data/response.txt
docker compose -f compose.yml -f compose.dev.yml run --rm tools ./send-request
docker compose -f compose.yml -f compose.dev.yml run --rm tools ./clear-requests
```

## Остановка

```bash
docker compose down          # контейнеры
docker compose down --volumes  # и том FTP
```
