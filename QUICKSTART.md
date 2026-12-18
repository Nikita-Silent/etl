# Quick Start

Минимальная проверка текущего ETL-стека.

## Перед стартом

- PostgreSQL в этом репозитории внешний, его нет в `compose.yml`.
- Нужны заполненные переменные с `(!)` из `.env.example`; без них `etl` выходит с перечнем недостающих. `BIND_ADDRESS` и `PUBLICHOST` — IP хоста в подсети касс (локально — `127.0.0.1`): порты публикуются только на нём.

## За 5 минут

```bash
cp .env.example .env
# отредактируйте .env

docker compose up -d --build   # миграции применяет etl при старте
docker compose ps -a

curl http://<BIND_ADDRESS>:<SERVER_PORT>/api/health

curl -X POST http://<BIND_ADDRESS>:<SERVER_PORT>/api/load \
  -H "Authorization: Bearer $WEBHOOK_BEARER_TOKEN" \
  -H 'Content-Type: application/json' \
  -d '{"date": "2024-12-18"}'

docker compose logs -f etl
```

Ожидаемый health-ответ:

```json
{
  "status": "healthy",
  "timestamp": "2026-04-14T12:00:00Z",
  "service": "frontol-etl-webhook",
  "checks": {
    "database": {"status": "healthy", "latency_ms": 12},
    "ftp": {"status": "healthy", "latency_ms": 8},
    "queues": {
      "load_queue_size": 0,
      "download_queue_size": 0,
      "total_queue_size": 0,
      "active_operations": 0,
      "is_shutting_down": false
    }
  },
  "response_time_ms": 20
}
```

Если одна из зависимостей недоступна, `status` будет `degraded`, а HTTP-код `503`.

## Полезные команды

```bash
# версия схемы (миграции применяет etl при каждом старте)
docker compose exec etl ./migrate version

# синхронный ETL через CLI в том же контейнере (запрос, ожидание ответа и загрузка)
docker compose exec etl ./frontol-loader 2024-12-18

# тест парсера
docker compose -f compose.yml -f compose.dev.yml run --rm tools ./parser-test /app/data/response.txt
```

## Куда смотреть дальше

- [DOCKER_COMPOSE_GUIDE.md](DOCKER_COMPOSE_GUIDE.md)
- [docs/infrastructure/DEPLOYMENT.md](docs/infrastructure/DEPLOYMENT.md) — Arcane, внешняя БД, первый запуск
- [docs/infrastructure/API.md](docs/infrastructure/API.md)
- [docs/CONFIGURATION.md](docs/CONFIGURATION.md)
- [MAKEFILE_REFERENCE.md](MAKEFILE_REFERENCE.md)
