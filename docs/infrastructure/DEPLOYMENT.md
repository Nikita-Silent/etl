# 🚀 Production Deployment

## 📋 Содержание

1. [Обзор](#обзор)
2. [Запуск и обновление](#-запуск-и-обновление)
3. [Docker Compose (Рекомендуется)](#docker-compose-рекомендуется)
4. [Systemd Service](#systemd-service)
5. [Автоматизация (Cron/Systemd Timer)](#автоматизация)
6. [Monitoring и Health Checks](#monitoring-и-health-checks)
7. [Backup и Recovery](#backup-и-recovery)
8. [Security Best Practices](#security-best-practices)

---

## 🎯 Обзор

Frontol ETL может быть развернут в production несколькими способами:

1. **Docker Compose** ✅ (Рекомендуется) - простое развертывание с автоматическими миграциями
2. **Systemd Service** - нативный запуск в Linux
3. **Kubernetes** - теоретически возможен, но в этом репозитории не документирован и не является текущим целевым сценарием развертывания.

---

## 🏷 Запуск и обновление

Развёртывание — в Arcane, как у остальных сервисов. Образ собирается на машине из исходников репозитория и никуда не публикуется (`pull_policy: never`). Отдельно от проекта работает только PostgreSQL: ETL подключается к ней по `DB_HOST`/`DB_PORT`.

Состав `compose.yml` (единственный compose-файл для прода):

- `etl` — HTTP API, планировщик и CLI `frontol-loader`. При старте применяет миграции (под блокировкой, идемпотентно), при ошибке выходит, и Docker перезапускает контейнер.
- `ftp-server` — FTP для касс, тот же образ. Корень FTP создаёт сам сервер, папки касс — `etl` при подключении.

Вспомогательных контейнеров (`migrate`, `ftp-structure-init`, `loader`) нет.

### Arcane

1. Projects → Create Project → From Git Repo (Git Sync): этот репозиторий, ветка `main`, compose-файл `compose.yml`.
   - **Sync Files — включить для корня репозитория** (синхронизировать всю папку). По умолчанию Git Sync копирует только compose-файл, а образ собирается из `context: .` — без исходников сборка не пройдёт.
   - **Автоматический pull образов для проекта выключить**: образ `frontol-etl:local` локальный, в реестре его нет.
   - Проверка перед сборкой: в папке проекта Arcane рядом с `compose.yml` лежат `Dockerfile`, `go.mod`, `cmd/`, `pkg/` (с SQL в `pkg/migrate/migrations/`). Если экран импорта в установленной версии Arcane другой, условие то же.
2. Environment проекта: переменные из `.env.example`. Обязательные помечены `(!)`: `DB_HOST`, `DB_USER`, `DB_PASSWORD`, `FTP_PASSWORD`, `KASSA_STRUCTURE`, `BIND_ADDRESS`, `PUBLICHOST`, `WEBHOOK_BEARER_TOKEN` (или `WEBHOOK_AUTH_DISABLED=true`). Без них `etl` и `ftp-server` выходят с перечнем недостающих, неверный `TZ` тоже ошибка. Значения пишутся без комментариев в той же строке: комментарий после пустого значения становится значением.
3. **Build & Deploy** (не Deploy: нужен образ из текущего кода). Обновление — синхронизация репозитория (Sync/Pull) и снова Build & Deploy.

Без Arcane, из корня клона — то же самое:

```bash
git pull
cp .env.example .env           # при первом запуске, затем заполнить
docker compose up -d --build
```

`--build` нужен при каждом обновлении, иначе compose запустит старый образ. `.env` не загружается в shell (`source`/`set -a`): bash режет `KASSA_STRUCTURE` по `;`.

### Внешняя БД

- `DB_HOST` — адрес, доступный **из контейнера**: IP или имя сервера БД в сети хоста. `localhost` в контейнере — сам контейнер.
- `etl` подключается сразу к `DB_NAME`. Служебная база `postgres` нужна, только если `DB_NAME` ещё нет: тогда `etl` создаёт её (нужны `CONNECT` к `postgres` и право `CREATEDB`). Без этих прав `etl` выходит с ошибкой «database … does not exist … create database … beforehand … or grant CREATEDB». Одновременный старт нескольких `etl` на пустом кластере безопасен: проигравший гонку видит уже созданную базу.
- Проще всего создать базу заранее с владельцем — учёткой ETL: `CREATE DATABASE kassa_db OWNER etl_user;`.
- Миграции выполняются при каждом старте `etl` под `DB_USER`, отдельной учётки мигратора нет. `ALTER`/`DROP` в миграциях разрешены только владельцу объекта или члену роли-владельца, поэтому `DB_USER` должен владеть таблицами проекта (и `schema_migrations`) либо быть членом роли, которая ими владеет (`GRANT <роль_владелец> TO <DB_USER>;`). Права только на данные (`SELECT/INSERT/UPDATE/DELETE`) хватит для загрузки, но новая миграция с `ALTER` упадёт.
- `DB_SSLMODE=require`, если сервер БД принимает TLS. Пароль может содержать любые символы (`#`, `@`, `/`, `%`): строка подключения экранируется. `DB_CONNECT_TIMEOUT_SECONDS` действует и на подключения мигратора.

**Прерванная миграция (`dirty`).** Если процесс остановили посреди миграции, версия остаётся помеченной `dirty`, и `etl` на каждом старте выходит с `migrations_failed` («Dirty database version N»), Docker перезапускает его по кругу. Автоматически это не чинится: нужно решить, применилась ли миграция `N`.

```bash
docker compose stop etl
docker compose run --rm --no-deps etl ./migrate version    # N и dirty
# сверить схему с pkg/migrate/migrations/<N>_*.up.sql: доделать или откатить изменения вручную в psql
docker compose run --rm --no-deps etl ./migrate force N     # если миграция N применена целиком
docker compose run --rm --no-deps etl ./migrate force N-1   # если её изменения откачены
docker compose up -d                                         # etl доприменит недостающее
```

### Порты

Порты открыты на хосте для локальной подсети касс; наружу в интернет их не пробрасывать.

- `BIND_ADDRESS` (обязателен) — IP хоста в подсети касс, на котором публикуются все порты. Без него `etl` и `ftp-server` не стартуют; `0.0.0.0`, `::` и имена отклоняются. Значение по умолчанию в `compose.yml` (`127.0.0.1`) нужно только для разбора файла без `.env`.
- `PUBLICHOST` (обязателен) — IP, который FTP сообщает кассе в ответе на `PASV`; обычно равен `BIND_ADDRESS`. Без него сервер сообщил бы внутренний IP контейнера, и пассивный режим из подсети касс не работал бы. Внутренний клиент ETL ходит через EPSV, поэтому зелёный healthcheck работу PASV снаружи не подтверждает — проверка ниже.
- `SERVER_PORT` (8080) — HTTP API, `FTP_PORT` (21) — FTP, `PASV_MIN_PORT`–`PASV_MAX_PORT` (30000–30009) — пассивные порты FTP, публикуются один в один. В контейнере HTTP всегда 8080, FTP — 21.
- `BIND_ADDRESS` выбирает интерфейс хоста, но не фильтрует клиентов: ограничение источников — фаерволом, см. [Firewall](#1-firewall). FTP работает без TLS: логин и пароль касс идут открытым текстом, поэтому только доверенная подсеть.

### Первый запуск

```bash
docker compose ps -a                         # etl и ftp-server — running, etl — healthy
docker compose logs etl | grep migrations_applied   # "version":6,"dirty":false
curl http://<BIND_ADDRESS>:<SERVER_PORT>/api/health   # 200 и "status": "healthy"
```

Пассивный FTP — с любой машины в подсети касс, как его видит касса (`--disable-epsv` заставляет использовать PASV):

```bash
F="ftp://<BIND_ADDRESS>:<FTP_PORT>"; U="<FTP_USER>:<FTP_PASSWORD>"
curl -sS --disable-epsv -u "$U" "$F/"                                  # LIST: папки касс
echo probe > probe.txt
curl -sS --disable-epsv -u "$U" -T probe.txt "$F/probe.txt"            # STOR
curl -sS --disable-epsv -u "$U" "$F/probe.txt"                         # RETR: probe
curl -sS --disable-epsv -u "$U" -Q "DELE probe.txt" "$F/" >/dev/null   # убрать за собой
```

Зависание на LIST/RETR — неверный `PUBLICHOST` или закрытые пассивные порты.

Ручная загрузка даты: `POST /api/load` (асинхронно) или синхронно CLI в том же контейнере — `docker compose exec etl ./frontol-loader 2024-12-18`. Отдельного контейнера для CLI нет: тот же образ, то же окружение, конкурентный запуск с сервером разводит блокировка папки в PostgreSQL.

CLI и планировщик на одной дате:

- Плановая задача перед запуском проверяет реестр: дата уже `completed` — пропуск. Пока CLI ещё работает, дата не `completed`, поэтому задача встаёт в очередь и ждёт блокировку папки.
- Под блокировкой каждой папки проверка повторяется: если папку за эту дату загрузил другой запуск (CLI или `/api/load`) после постановки плановой задачи, папка пропускается — в логе `folder_already_loaded`, статус папки `already_loaded`, повторный запрос кассе не уходит.
- Ручные запуски (CLI, `/api/load`) ничего не пропускают: это намеренная перезагрузка. Два ручных запуска одной даты подряд запросят её у касс дважды; следующий запускать после завершения предыдущего.
- CLI работает в контейнере `etl` и делит с сервером лимит `ETL_MEM_LIMIT` (512m). Для перезагрузки многих дат удобнее `/api/load`: очередь выполняет их по одной.

**Переезд со старой схемы** (`docker-compose.yml` + `docker-compose.prod.yml` + `COMPOSE_FILE`):

1. Остановить старый стек: `docker compose down` в старом клоне, пока в нём старые compose-файлы (до `git pull`). Контейнеры `frontol-migrate`, `frontol-ftp-structure-init`, `frontol-webhook`, `frontol-ftp` должны исчезнуть из `docker ps -a`.
2. Перенести значения из старого `.env` в Environment проекта по `.env.example` с учётом таблицы.
3. Том FTP (`ftp_data`) у нового проекта новый и **пустой**. Старый том не подключается. Если в старом FTP-корне остались незабранные ответы касс или корень был нестандартным (`FTP_ROOT_PATH`), до остановки старого стека загрузить эти даты или решить отдельно, переносить ли файлы.

| Старая переменная | Сейчас |
|---|---|
| `COMPOSE_FILE` | не нужна: один `compose.yml` |
| `FTP_HOST` | удалена: `etl` ходит в `ftp-server` по имени сервиса |
| `FTP_PORT` | только порт на хосте; в контейнере FTP всегда 21 |
| `FTP_ROOT_PATH` | удалена: корень FTP — `/home/ftp/<FTP_USER>` в томе `ftp_data` |
| `LOCAL_DIR` | удалена: временные файлы в `/app/tmp/frontol` внутри `etl` |
| `FTP_UID`, `FTP_GID`, `FTP_OWNER_USER`, `FTP_OWNER_GROUP` | удалены вместе с `ftp-structure-init`: FTP работает под 1000:1000, корень создаёт сам |
| `BIND_ADDRESS`, `PUBLICHOST` | новые обязательные: IP хоста в подсети касс |
| `SCHEDULE_TIME` | в шаблоне `06:30` (расписание включено). Если в старом `.env` было пусто (расписание выключено) или другое время — перенести своё значение |

При `SCHEDULE_TIME` сервер сам загружает вчерашний день и повторяет незавершённые даты последних 7 дней (при старте, в `SCHEDULE_TIME` и раз в 3 ч). Уже `completed` дата повторно не запрашивается. День без продаж (полный ответ из одной шапки) закрывается как `completed`: в отчёте `files_empty`, статус папки `empty`, в логе `response_empty_day`. Обрезанный или нестабильный ответ — ошибка, дата повторяется. `/api/health` отвечает 503 `stale`, если 26 ч не было успешной загрузки (загрузка пустого дня тоже считается), и 503 `unknown`, если проверить не удалось: это алерт для Uptime Kuma.

### Необязательно

Эти шаги не нужны для запуска на остановленном проде. Они пригодятся, когда сервис работает и данные критичны.

- **Предстартовая проверка env:** `docker compose config | grep 'KASSA_STRUCTURE:'` показывает все кассы. Обязательные переменные проверяет `etl` при старте.
- **Релиз тегом:** вместо `git pull` можно выкатывать аннотированный тег `vX.Y.Z` на коммите `main` с зелёным CI: `git fetch --tags && git checkout vX.Y.Z`, дальше те же команды.
- **Откат.** Сначала схема, потом код. `N` — число новых миграций, `OLD` — версия до обновления:

  ```bash
  docker compose stop etl
  docker compose run --rm --no-deps etl ./migrate step -N    # текущим образом: старый не знает новых версий
  docker compose run --rm --no-deps etl ./migrate version    # OLD и без "dirty", иначе не продолжать
  git checkout <предыдущий коммит или тег> && docker compose up -d --build
  ```

  Не `migrate down`: эта команда откатывает все миграции, включая таблицы с данными.
- **Перезагрузка истории** (спека в PR #24, §3; рекомендуется один раз после первого запуска). Старый релиз мог закрыть дату как `completed`, удалив строки при перезаливке (с PR #19, `614cf9a`, апрель 2026) или загрузив под ней чужую дату. `sweep` такие даты не повторяет, поэтому период ставится вручную:
  1. Период — от выката PR #19 до остановки прода. Заранее проверить, сколько дней ответы хранят кассы: восстановится только это.
  2. Один раз сбросить состояние файлов за период, иначе быстрый путь по хешу пропустит файл, совпавший со старым: `DELETE FROM etl_file_load_state WHERE requested_date >= '<дата выката PR #19>';`
  3. Реестр `etl_operation_runs` не чистить: ручной `/api/load` запускается всегда, старый `completed` его не блокирует, а история запусков остаётся.
  4. Ставить даты по одной через `/api/load`, от новых к старым, следующую — после завершения предыдущей (`/api/queue/status`).
  5. Проверить: у каждой даты последняя операция в `etl_operation_runs` — `completed`. `partial`/`failed` разобрать по `error_breakdown` в отчёте (`response_date_mismatch`, `response_not_stable`, `file_quarantined`). Дата с `files_empty` — день без продаж, это норма.

### CI

CI (`.github/workflows/ci.yml`, self-hosted раннер `etl`) только проверяет код. Раннер исполняет код из PR на машине владельца, поэтому в настройках репозитория (Settings → Actions → General → Fork pull request workflows) должно стоять **Require approval for all external contributors**. Внешний PR не одобряется: владелец проверяет diff, пушит тот же SHA во внутреннюю ветку и открывает из неё внутренний PR. Postgres-сервис CI публикует на время джобы случайный порт (пароль `test_password`); снаружи его закрывает фаервол хоста. У раннера нет сетевого доступа к прод-БД и FTP.

---

## 🐳 Docker Compose (Рекомендуется)

Запуск и обновление — в разделе [Запуск и обновление](#-запуск-и-обновление). Для локальной разработки — `compose.dev.yml` поверх `compose.yml` (debug-логи, короткое ожидание, сервис `tools` с утилитами `parser-test`, `send-request`, `clear-requests`, `ftp-check`, `clear-db`):

```bash
docker compose -f compose.yml -f compose.dev.yml up -d --build
docker compose -f compose.yml -f compose.dev.yml run --rm tools ./ftp-check
```

Arcane и `docker compose` без `-f` этот файл не подхватывают. `.env` для dev — тот же шаблон: `WEBHOOK_AUTH_DISABLED=true` задать явно (в шаблоне `false`) или указать `WEBHOOK_BEARER_TOKEN`; `BIND_ADDRESS`/`PUBLICHOST` — `127.0.0.1` или IP машины.

---

## ⚙️ Systemd Service

### Установка webhook-server как системный сервис

#### 1. Сборка бинарника

```bash
# Сборка для production
CGO_ENABLED=0 GOOS=linux go build -o webhook-server ./cmd/webhook-server

# Копирование в /opt
sudo mkdir -p /opt/frontol-loader
sudo cp webhook-server /opt/frontol-loader/
sudo cp migrate /opt/frontol-loader/
sudo chmod +x /opt/frontol-loader/*
```

#### 2. Создание .env файла

```bash
sudo nano /opt/frontol-loader/.env
```

**Содержимое:**

```bash
# Database
DB_HOST=postgres.example.com
DB_PORT=5432
DB_USER=frontol_user
DB_PASSWORD=your_secure_password
DB_NAME=kassa_db
DB_SSLMODE=require

# FTP
FTP_HOST=ftp.example.com
FTP_PORT=21
FTP_USER=frontol
FTP_PASSWORD=your_ftp_password

# Application
SERVER_PORT=8080
LOG_LEVEL=info
BATCH_SIZE=5000
WEBHOOK_BEARER_TOKEN=your_secret_token
```

#### 3. Создание systemd service

**Создайте `/etc/systemd/system/frontol-webhook.service`:**

```ini
[Unit]
Description=Frontol ETL Webhook Server
After=network.target postgresql.service
Wants=postgresql.service

[Service]
Type=simple
User=frontol
Group=frontol
WorkingDirectory=/opt/frontol-loader
EnvironmentFile=/opt/frontol-loader/.env
ExecStart=/opt/frontol-loader/webhook-server
Restart=always
RestartSec=10s

# Security
NoNewPrivileges=true
PrivateTmp=true
ProtectSystem=strict
ProtectHome=true
ReadWritePaths=/var/log/frontol

# Logging
StandardOutput=journal
StandardError=journal
SyslogIdentifier=frontol-webhook

[Install]
WantedBy=multi-user.target
```

#### 4. Создание пользователя

```bash
sudo useradd -r -s /bin/false frontol
sudo chown -R frontol:frontol /opt/frontol-loader
sudo mkdir -p /var/log/frontol
sudo chown frontol:frontol /var/log/frontol
```

#### 5. Запуск сервиса

```bash
# Перезагрузить systemd
sudo systemctl daemon-reload

# Включить автозапуск
sudo systemctl enable frontol-webhook

# Запустить сервис
sudo systemctl start frontol-webhook

# Проверить статус
sudo systemctl status frontol-webhook

# Просмотр логов
sudo journalctl -u frontol-webhook -f
```

---

## 🔄 Автоматизация

### Рекомендуется: встроенный планировщик

Задайте в окружении webhook-server:

```bash
SCHEDULE_TIME=06:30
TZ=Europe/Moscow
```

Сервер сам загружает вчерашний день и повторяет незавершённые даты последних 7 дней (при старте, в `SCHEDULE_TIME` и раз в 3 ч). Подробности в [CONFIGURATION.md](../CONFIGURATION.md). Варианты ниже нужны, только если планировщик выключен.

### Вариант 1: Cron (для webhook-based запуска)

Автоматический запуск ETL каждый день в 2:00 AM.

**Создайте `/opt/frontol-loader/daily-etl.sh`:**

```bash
#!/bin/bash

# Дата для загрузки (вчера)
DATE=$(date -d "yesterday" +%Y-%m-%d)

# Webhook URL
WEBHOOK_URL="http://localhost:$SERVER_PORT/api/load"
BEARER_TOKEN="your_secret_token"

# Логи
LOG_FILE="/var/log/frontol/etl-trigger.log"

echo "[$(date)] Starting ETL for date: $DATE" >> $LOG_FILE

# Запуск ETL через webhook
RESPONSE=$(curl -s -X POST $WEBHOOK_URL \
  -H "Content-Type: application/json" \
  -H "Authorization: Bearer $BEARER_TOKEN" \
  -d "{\"date\": \"$DATE\"}")

echo "[$(date)] Response: $RESPONSE" >> $LOG_FILE

if echo "$RESPONSE" | grep -q "queued"; then
    echo "[$(date)] ETL started successfully" >> $LOG_FILE
    exit 0
else
    echo "[$(date)] ETL failed to start" >> $LOG_FILE
    exit 1
fi
```

**Сделайте исполняемым:**

```bash
chmod +x /opt/frontol-loader/daily-etl.sh
chown frontol:frontol /opt/frontol-loader/daily-etl.sh
```

**Добавьте в crontab:**

```bash
sudo crontab -e -u frontol
```

**Добавьте строку:**

```cron
# Запуск ETL каждый день в 2:00 AM
0 2 * * * /opt/frontol-loader/daily-etl.sh
```

**Проверка cron логов:**

```bash
tail -f /var/log/frontol/etl-trigger.log
```

---

### Вариант 2: Systemd Timer

Более современная альтернатива cron.

#### 1. Создайте service unit

**`/etc/systemd/system/frontol-etl-daily.service`:**

```ini
[Unit]
Description=Frontol ETL Daily Job
After=network.target frontol-webhook.service
Requires=frontol-webhook.service

[Service]
Type=oneshot
User=frontol
Group=frontol
ExecStart=/opt/frontol-loader/daily-etl.sh
StandardOutput=journal
StandardError=journal
SyslogIdentifier=frontol-etl-daily
```

#### 2. Создайте timer unit

**`/etc/systemd/system/frontol-etl-daily.timer`:**

```ini
[Unit]
Description=Frontol ETL Daily Timer
Requires=frontol-etl-daily.service

[Timer]
# Запуск каждый день в 2:00 AM
OnCalendar=*-*-* 02:00:00
Persistent=true

# Если пропустили время (сервер был выключен), запустить при следующем старте
OnBootSec=5min

[Install]
WantedBy=timers.target
```

#### 3. Активация timer

```bash
# Перезагрузить systemd
sudo systemctl daemon-reload

# Включить timer
sudo systemctl enable frontol-etl-daily.timer

# Запустить timer
sudo systemctl start frontol-etl-daily.timer

# Проверить статус
sudo systemctl status frontol-etl-daily.timer

# Список всех timers
sudo systemctl list-timers

# Просмотр логов
sudo journalctl -u frontol-etl-daily.service -f
```

**Тестовый запуск:**

```bash
sudo systemctl start frontol-etl-daily.service
```

---

## 📊 Monitoring и Health Checks

### Health Check Endpoint

```bash
curl http://localhost:$SERVER_PORT/api/health
```

**Ожидаемый ответ:**

```json
{
  "status": "healthy",
  "timestamp": "2026-01-03T12:00:00Z",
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

### Prometheus Metrics (Future)

Prometheus-метрики в текущем репозитории не реализованы и отдельной roadmap-документации для них нет.

### Логирование

**Structured logs (JSON формат):**

```bash
# Просмотр логов (systemd)
sudo journalctl -u frontol-webhook -f

# Просмотр логов (Docker)
docker compose logs -f etl

# Фильтрация по уровню
sudo journalctl -u frontol-webhook -p err

# Поиск по request_id
sudo journalctl -u frontol-webhook | grep "request_id=req_123"
```

### Мониторинг скриптом

**Создайте `/opt/frontol-loader/monitor.sh`:**

```bash
#!/bin/bash

WEBHOOK_URL="http://localhost:$SERVER_PORT/api/health"
ALERT_EMAIL="admin@example.com"

RESPONSE=$(curl -s -o /dev/null -w "%{http_code}" $WEBHOOK_URL)

if [ "$RESPONSE" != "200" ]; then
    echo "Frontol ETL webhook is DOWN! HTTP code: $RESPONSE" | \
        mail -s "ALERT: Frontol ETL Down" $ALERT_EMAIL
    exit 1
fi

exit 0
```

**Добавьте в cron (каждые 5 минут):**

```cron
*/5 * * * * /opt/frontol-loader/monitor.sh
```

---

## 💾 Backup и Recovery

### Database Backup

```bash
# Ежедневный backup PostgreSQL
#!/bin/bash
DATE=$(date +%Y%m%d_%H%M%S)
BACKUP_DIR="/var/backups/frontol"
mkdir -p $BACKUP_DIR

pg_dump -h postgres.example.com \
        -U frontol_user \
        -d kassa_db \
        -F c \
        -f $BACKUP_DIR/kassa_db_$DATE.dump

# Удаление старых backup (>7 дней)
find $BACKUP_DIR -name "*.dump" -mtime +7 -delete
```

**Добавьте в cron:**

```cron
0 3 * * * /opt/frontol-loader/backup-db.sh
```

### Восстановление

```bash
pg_restore -h postgres.example.com \
           -U frontol_user \
           -d kassa_db \
           -c \
           /var/backups/frontol/kassa_db_20260103_030000.dump
```

---

## 🔐 Security Best Practices

### 1. Firewall

Docker публикует порты собственными правилами iptables в обход UFW: `ufw allow`/`ufw deny` на опубликованные порты контейнеров не действуют. Источники ограничиваются в цепочке `DOCKER-USER` (или на сетевом фаерволе между подсетями) — для всех трёх публикаций: HTTP, FTP и пассивного диапазона.

```bash
KASSA_NET=192.168.1.0/24        # подсеть касс (и машин, которые опрашивают API)
# опубликованные порты: SERVER_PORT, FTP_PORT, PASV_MIN_PORT:PASV_MAX_PORT
for p in 8080 21 30000:30009; do
  sudo iptables -I DOCKER-USER -p tcp -m conntrack --ctorigdstport "$p" --ctdir ORIGINAL ! -s "$KASSA_NET" -j DROP
done
```

`--ctorigdstport` сверяет порт на хосте до перенаправления в контейнер. Правила iptables не переживают перезагрузку: сохранить их средствами системы (`iptables-persistent`/`netfilter-persistent`). Если API опрашивают из другой сети (Uptime Kuma), после цикла добавить `sudo iptables -I DOCKER-USER -p tcp -m conntrack --ctorigdstport 8080 --ctdir ORIGINAL -s <её адрес> -j RETURN` (`-I` ставит правило выше `DROP`). PostgreSQL внешняя: доступ к ней закрывается на сервере БД (`pg_hba.conf`, фаервол), не здесь.

### 2. SSL/TLS

Используйте reverse proxy (nginx/caddy) для HTTPS:

**Пример nginx:**

```nginx
server {
    listen 443 ssl http2;
    server_name etl.example.com;

    ssl_certificate /etc/ssl/certs/example.com.crt;
    ssl_certificate_key /etc/ssl/private/example.com.key;

    location / {
        proxy_pass http://localhost:$SERVER_PORT;
        proxy_set_header Host $host;
        proxy_set_header X-Real-IP $remote_addr;
        proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
        proxy_set_header X-Forwarded-Proto $scheme;
    }
}
```

### 3. Bearer Token

Обязательно установите `WEBHOOK_BEARER_TOKEN` в production:

```bash
# В .env
WEBHOOK_BEARER_TOKEN=$(openssl rand -hex 32)
```

### 4. Database SSL

```bash
# В .env
DB_SSLMODE=require
```

### 5. Регулярные обновления

Новые версии приложения — по процедуре из раздела [Запуск и обновление](#-запуск-и-обновление). Базовые образы обновляются вместе с ней (`docker compose up -d --build`).

```bash
# Обновление системных пакетов
sudo apt update && sudo apt upgrade -y
```

---

## 📚 См. также

- [QUICKSTART.md](../QUICKSTART.md) - Быстрый старт
- [DOCKER_COMPOSE_GUIDE.md](../DOCKER_COMPOSE_GUIDE.md) - Детальное руководство по Docker Compose
- [API.md](API.md) - API документация
- [../CONFIGURATION.md](../CONFIGURATION.md) - Конфигурация
- [../coding/TROUBLESHOOTING.md](../coding/TROUBLESHOOTING.md) - Решение проблем

---

**Последнее обновление:** 2026-01-03
