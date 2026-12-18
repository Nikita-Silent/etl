# Спека: укрепление ETL (Frontol 6 → PostgreSQL)

Статус: черновик на ревью. Код пишем только после трёх кругов ревью и согласия владельца.

Основа: аудит `etl-audit.md` (по локальному `main` владельца, коммит `8300ece`) и решения владельца:

- работаем поверх `8300ece` (15 локальных коммитов поверх `origin/main`) и незакоммиченного планировщика;
- репозиторий публичный, историю git не переписываем;
- Loki убираем полностью, логи пишем только в stdout (`docker logs`);
- главный критерий — минимум кода.

Ссылки `file:line` даны по `8300ece`. Для файлов планировщика, которых ещё нет в git, ссылки даны по рабочей копии владельца.

---

## 0. Порядок PR

| PR | Что | Зависит от |
|---|---|---|
| A | Эта спека, не мержить. Только этот файл, от `origin/main` | — |
| 1 | Коммиты владельца + планировщик + починка CI (§1) | A |
| 2 | Удаляем реальные данные и Loki (§2) | 1 |
| 3 | Сверка даты ответа (§3) и нестабильный ответ (§4) | 2 |
| 4 | Повторы в планировщике (§6) и алерт (§5) | 3 |
| 5 | Мёртвый код и анализаторы в CI (§7) | 4 (можно сразу после 2) |

Каждый PR открываем в `main` отдельно и вливаем только после зелёного CI. `docker.yml` публикует образ в GHCR при пуше в `main`, поэтому вливает владелец, по одному PR за раз.

---

## 1. Перенос 15 коммитов владельца и доделка планировщика

**Проблема.** Прод собран из `b721801`. Локальный `main` владельца (`8300ece`) на 15 коммитов впереди `origin/main`: опрос ответа кассы, advisory-локи, состояние файлов в PG, typed rows, CI с govulncheck и интеграционными тестами. Эти коммиты не запушены. Планировщик `SCHEDULE_TIME` не закоммичен: это `cmd/webhook-server/scheduler.go`, его тест и правки в 15 файлах.

**Что нашли при проверке `8300ece`.**
- Юнит-тесты, `go vet` и govulncheck чистые. Планировщик поверх `8300ece` собирается, и его тесты проходят.
- **Интеграционные тесты на `8300ece` красные**, а в CI они обязательны (`make test-integration-db`). Поэтому CI любого PR от `8300ece`, включая эту спеку, будет красным до PR 1. Что падает:
  - `tests/integration/framework/postgres.go:109`: путь к миграциям `../../../pkg/migrate/migrations` на уровень выше, чем нужно;
  - `pkg/migrate/migrate.go:12`: не подключён драйвер `source/file`, поэтому `NewMigratorFromPath` не работает вообще. Это ломает и `cmd/migrate -path`;
  - `tests/integration/framework/ftp.go:17`: контейнер `fauria/vsftpd` не даёт создать `/request` (`550 Create directory operation failed`).
  Из-за этого падают `TestDatabaseSchemaMatchesMigrations` и 6 тестов `TestFramework_*`.
- `.golangci.yml` не проходит проверку `golangci-lint config verify` в v2: ключи `disable-all`, `linters-settings` и `output.*` взяты из v1. Поэтому секция настроек (`gosec.excludes`, `govet.enable-all` и т.д.) фактически игнорируется. Чиним в §7.

**Что недоделано в планировщике** (`scheduler.go` в рабочей копии):
- догоняет только «вчера» и только при старте процесса (`catchUpScheduledLoad`, `scheduler.go:85-107`). Если касса была офлайн, дата со статусом `partial` или `failed` больше не повторяется. Закрываем в §6;
- пишет `log_kind=loki_operational`. Убираем в §2;
- в compose `TZ` по умолчанию `UTC` (`docker-compose.yml`, блок webhook-server). Для прода нужно явно задать местный пояс, иначе «вчера» считается по UTC. Это настройка, кода здесь нет;
- нет записи в `env.example`.

**Коммиты владельца поверх `origin/main` (`2986fa5`), на которых строится реализация:**

- `0b8edc0` upgrade Go to 1.27.1 and fix Dependabot pipeline
- `889c0cc` apply go fix modernizations for Go 1.27
- `76b99dd` remove bearer token material from auth logs (etl-bf8)
- `29bea23` limit /api/load request body to 64 KiB (etl-51n)
- `16be78d` enforce monotonic operation status transitions (etl-bhv)
- `39e272c` reject ambiguous numeric input instead of truncating (etl-4lx)
- `1730c24` lock kassa folders across processes with pg advisory locks (etl-d6l)
- `c54685b` remove unused ftp.RetryOperation (etl-yq9)
- `1410ed3` run full checks, govulncheck and integration tests in CI (etl-5r0, etl-0tl, etl-emq)
- `2c4477c` harden production defaults (etl-vso)
- `906c277` keep file lifecycle state in PostgreSQL only (etl-v21)
- `8fd8487` clear ETL file load state together with tx tables (etl-x1o)
- `f8561ba` poll for kassa responses instead of a fixed wait (etl-oqa)
- `58db488` replace map[string]any transaction container with typed rows (etl-o52)
- `8300ece` add integration tests for FTP-finalize recovery and corrected reupload (etl-e8q)

**Решение (PR 1).**
1. Владелец пушит свой `main` (`8300ece`) в отдельную ветку, мы её не перезаписываем. Либо мы создаём ветку от `8300ece`: объект есть в общем хранилище git. История не переписывается.
2. Одним коммитом добавляем незакоммиченные правки владельца как есть (`git diff` без `.beads*` и `scheduler.go`/`scheduler_test.go`). Лог-поле `loki_operational` поправим в PR 2.
3. Чиним CI:
   - `tests/integration/framework/postgres.go`: `migrate.NewMigrator(cfg)` (встроенные миграции) вместо пути на диске;
   - `pkg/migrate/migrate.go`: `_ ".../source/file"`, чтобы `cmd/migrate -path` работал;
   - FTP-часть тестового фреймворка (`framework/ftp.go` и `TestFramework_*`, которые проверяют сам фреймворк, около 400 строк) **удаляем**, `SetupTestEnvironment` поднимает только Postgres. Сценарии с FTP уже закрыты моками и тестами `pkg/pipeline/*_integration_test.go`. Остаётся только Postgres-часть, нужная `schema_test.go`.
4. В `env.example` добавляем `SCHEDULE_TIME=` и `TZ=`.

**Файлы.** `cmd/webhook-server/{scheduler.go,scheduler_test.go,main.go,queue.go,report.go,server_run.go}`, `pkg/{config,models,operations}`, `docker-compose.yml`, `env.example`, `tests/integration/framework/*`, `pkg/migrate/migrate.go`, документация владельца.
**Миграции.** Нет.
**Как проверить.** `make ci` и `make test-integration-db` на Postgres из `docker-compose.test.yml`; CI зелёный. Вручную: `SCHEDULE_TIME` на минуту вперёд, в логах есть `scheduler_load_enqueued`.
**Риск.** Низкий: это код, который владелец уже проверял у себя. Новое только в тестовой обвязке.

---

## 2. Удаление реальных данных и Loki

**Проблема.**
- В `data/response.txt` лежит реальная выгрузка кассы: 1346 строк, номера карт лояльности, телефон покупателя (`$+7…` в типе 55), e-mail для чеков, фискальные номера. Репозиторий публичный.
- `env.example:56` содержит реальный адрес внутреннего Loki.
- Код Loki: `pkg/logger/loki_writer.go` и его тест (326 строк), параметры `LOKI_*`/`LOG_SINK` в `pkg/logger/logger.go:45-53, 68, 76-85` и в конце файла (`applyLokiEnv`, `buildSinkWriter`, `parseLabelsEnv`), `closer` и `Logger.Close()`. Ещё 27 строк `LOKI_*` в `docker-compose.yml` (3 сервиса), 9 строк в `env.example`, разделы в `docs/CONFIGURATION.md` и `docs/IMPROVEMENTS.md`. Значения `log_kind="loki_*"` встречаются в 36 местах.

**Решение.**
- Удаляем `data/response.txt` и кладём на его место обезличенный пример из 23 строк, по одной на каждый встречающийся тип транзакции. Номера карт, телефон, e-mail, id, суммы и фискальные номера выдуманы, дата `01.12.2024` совпадает с датой, которую используют тесты. Без файла не обойтись: на него завязаны e2e-тест парсера, `pipeline_reliability_test.go`, интеграционные тесты и `make parser-test`. Ожидаемые количества в тестах меняем (1346 → 23 и т.д.).
- Loki вырезаем целиком: удаляем `loki_writer*.go`, `Config.Sink/Loki*`, `applyLokiEnv`, `buildSinkWriter`, `parseLabelsEnv`, `closer`, `Logger.Close()` и его 7 вызовов. Логгер пишет JSON в `cfg.Output` (stdout).
- `cmd/webhook-server/loki_logging.go` по сути содержит HTTP-аудит (`api_request_*`, `client_ip`), Loki он не использует. Переименовываем его в `audit_logging.go`, логику не трогаем.
- `log_kind`: `loki_operational` → `operational`, `loki_audit` → `audit`, `loki_security_audit` → `security_audit`.
- `LOG_SINK`/`LOKI_*` убираем из compose, `env.example` и документации.
- `.beads/issues.jsonl` (история задач) не правим. Упоминания Loki там — это история, а не настройка.

**Что ещё нашли поиском по рабочему дереву** (телефоны, e-mail, IP, URL, токены):
- `frontol123` — пароль FTP по умолчанию в `pkg/config/config.go`, `docker-compose.yml` (6 раз), `env.example` и документации. Если на проде FTP-пароль не переопределён, то он уже публичный и его нужно **сменить на кассах и в `.env`**. Удалять дефолт из кода предлагаем в рамках §7 или отдельно: это ломает запуск без `.env`, поэтому нужно согласие владельца.
- `KASSA_STRUCTURE` в `env.example` — реальные коды магазинов (`P13`, `N22_Inter`…). Это не персональные данные. Оставляем, если владелец не против. Иначе заменяем на `001:001;002:002`.
- Других телефонов, карт, внутренних адресов и токенов в рабочем дереве нет: IP только из документационных диапазонов, URL — заглушки.
- В истории git реальные данные остаются, это решение владельца. Если нужно, Loki-адрес и выгрузку можно считать скомпрометированными. Паролей среди них нет.

**Файлы.** `data/response.txt`, `pkg/logger/{logger.go,loki_writer*.go}`, `cmd/*/main.go`, `cmd/webhook-server/{queue.go,loki_logging*.go → audit_logging*.go}`, все места с `log_kind`, `docker-compose.yml`, `env.example`, `docs/CONFIGURATION.md`, `docs/IMPROVEMENTS.md`, `docs/test/TEST_PLAN.md`, тесты с количествами.
**Миграции.** Нет.
**Как проверить.** `grep -rniI loki --exclude-dir=.git --exclude-dir=.beads .` ничего не находит; `make ci`; e2e и интеграционные тесты на новом примере зелёные. Черновик уже собран: минус около 460 строк, юнит-тесты и интеграционные тесты пайплайна проходят.
**Риск.** Низкий. Если где-то настроены дашборды или алерты по `log_kind=loki_*`, они перестанут совпадать, но Loki владелец всё равно убирает.

---

## 3. Пункт 1 аудита: сверка даты ответа кассы

**Проблема (R1).** Содержимое ответа не сверяется с запрошенной датой. Сценарий: при догрузке нескольких дат касса опаздывает с ответом за дату A и пишет его уже после того, как запуск B очистил папку (`pkg/pipeline/pipeline.go:472-488`). Тогда запуск B загружает строки A с ключом `путь|B` (`pipeline.go:615`) и записывает их в манифест (`:742`). Следующая перезаливка B удалит эти строки по манифесту без условия на дату (`pkg/repository/loader.go:333`). Данные A теряются.

**Решение.**
- `models.TxRow` получает метод `TxDate() time.Time`: по одной строке на тип в `pkg/models/tx_rows.go`, рядом с `TxID()`. Это 22 строки.
- В `processFile` сразу после `parser.ParseFile` (`pipeline.go:672`) проверяем, что все строки имеют `TxDate() == requestedDate`. Если нет, возвращаем `newStagedFileError("response_date_mismatch", …)` с первой чужой датой и числом таких строк. Файл не грузим и не финализируем на FTP (остаётся для разбора). В карантин парсинга не кладём: файл корректный, просто не тот.
- `deleteStaleRows` (`loader.go:321-338`) получает дату и добавляет `AND transaction_date = $3`; дата берётся из `fileState.RequestedDate`. Это защищает и манифесты, которые уже испорчены на проде.

**Файлы.** `pkg/models/{parsed.go,tx_rows.go}`, `pkg/pipeline/pipeline.go`, `pkg/repository/loader.go`, тесты.
**Миграции.** Нет. `transaction_date` уже есть во всех `tx_*` (тип `DATE`).
**Как проверить.**
- Юнит-тест: ответ с датой, отличной от запрошенной, даёт `response_date_mismatch` и ни одного вызова загрузки или финализации.
- Интеграционный тест (`file_lifecycle_integration_test.go`): строка другой даты с тем же `transaction_id_unique` в манифесте не удаляется при перезаливке.
- До выката: на реальном ответе кассы `awk -F';' 'NR>3{print $2}' файл | sort -u` даёт одну дату. Команда `$$$TRANSACTIONSBYDATERANGE` фильтрует по дате, так что других дат быть не должно.
**Риск.** Низкий. Если Frontol всё же кладёт в ответ строки соседней даты (например, при закрытии смены после полуночи), касса будет получать `response_date_mismatch` каждый день. Это увидим в первом же отчёте (`error_breakdown`) и тогда ослабим проверку до «не грузить строки чужой даты».

---

## 4. Пункт 2 аудита: нестабильный ответ

**Проблема (R2).** Функция `waitForResponseFiles` (`pipeline.go:782-811`) по истечении `WAIT_DELAY_MINUTES` возвращает последний снимок, даже если набор файлов ещё меняется (`:798-800`). Файл, который касса ещё дописывает, загружается частично и помечается обработанным. По умолчанию `WAIT_DELAY_MINUTES=1`: `pkg/config/config.go:52`, `docker-compose.yml:107,162`, `docker-compose.prod.yml:14,35`, `env.example:47`.

**Решение.**
- `waitForResponseFiles` дополнительно возвращает `stable bool`. По дедлайну функция отдаёт `stable=false`.
- В `processFolderLoad` (`pipeline.go:505-521`): если файлы есть, но `!stable`, записываем ошибку `response_not_stable` и выходим без обработки. Файлы остаются на FTP, и следующий запуск (повтор из §6) очистит папку и запросит ответ заново.
- `WAIT_DELAY_MINUTES` по умолчанию 5 во всех четырёх местах. Опрос выходит раньше, как только ответ стабилен, так что обычный запуск не замедляется. Учтём, что тот же параметр задаёт ожидание advisory-лока (`pipeline.go:462`): 5 минут для него тоже подходят.

**Гипотеза про 3-ю строку заголовка не подтвердилась.** В реальной выгрузке третья строка — `24335`, а записей 1346. Парсер называет это поле `ReportNum` (`pkg/parser/parser.go:~82`). Число записей туда пишет только наш собственный экспорт `/api/files` (`cmd/webhook-server/download.go:152`), и это наше соглашение, а не формат Frontol. Сверку по заголовку **не делаем**.

**Файлы.** `pkg/pipeline/pipeline.go`, `pkg/config/config.go`, `docker-compose*.yml`, `env.example`, `docs/CONFIGURATION.md`, тесты.
**Миграции.** Нет.
**Как проверить.** Юнит-тест: мок FTP, у которого размер файла растёт на каждом `List`, при `maxWait`, равном двум интервалам опроса, даёт `response_not_stable`, загрузок нет. Существующий тест «стабилен со второго опроса» остаётся зелёным.
**Риск.** Низкий. Если касса медленная и пишет дольше 5 минут, получим `partial` вместо тихо обрезанного файла, и повтор из §6 догрузит позже.

---

## 5. Пункт 3 аудита: алерт «загрузки не было» без Loki

**Проблема (O1, O2).** Если сервер лежит, планировщик не сработал или загрузка зависла, об этом никто не узнаёт. Отчёт на `WEBHOOK_REPORT_URL` уходит только после состоявшегося запуска (`cmd/webhook-server/report.go:175-200`), зато уходит при любом статусе, включая `partial` и `failed`.

Ограничение: если упал сам процесс, изнутри процесса сигнал не отправить. Нужен кто-то снаружи, кто ждёт сигнала. Новых контейнеров не добавляем, поэтому оба варианта опираются на то, что у владельца уже есть.

**Вариант A — healthcheck (рекомендую).**
- `/api/health` добавляет в ответ `last_completed_load` (`max(finished_at)` из `etl_operation_runs`, где `operation_type='load'` и `status='completed'`, одним запросом через существующий `operations.Store`). Если с последней успешной загрузки (или со старта процесса, если загрузок ещё не было) прошло больше `ALERT_NO_LOAD_HOURS` (по умолчанию 26, `0` выключает), ответ `503 {"status":"stale"}`.
- Docker помечает контейнер `unhealthy`: это видно в `docker ps` и в любом мониторинге, который уже опрашивает `/api/health` или статус Docker. Если упал сам сервер, на `/api/health` никто не ответит, и это тоже алерт для внешнего монитора.
- `partial`/`failed`: отчёт уже уходит на `WEBHOOK_REPORT_URL` со `status` и `error_breakdown`, кода не нужно. Получатель фильтрует по `status != "completed"`.
- Объём: около 25 строк, одна переменная окружения, тест на 200/503.

**Вариант B — проверка на стороне получателя отчётов.**
- В ETL ничего не меняем. Получатель `WEBHOOK_REPORT_URL` (если это n8n или похожий инструмент) сам поднимает тревогу, если за 26 ч не пришёл отчёт с `status="completed"`, и отдельно на каждый `partial`/`failed`.
- Плюс: ноль кода. Минус: зависит от возможностей получателя, которые нам неизвестны.

**Рекомендация: A.** Вариант работает при любом получателе и ловит падение сервера, если `/api/health` уже кто-то опрашивает. Если окажется, что получатель отчётов умеет делать проверку по таймеру, вариант B можно включить вдобавок без нашего кода.

**Вопрос владельцу:** кто сейчас опрашивает `/api/health` (Uptime Kuma, Zabbix, никто?) и что стоит за `WEBHOOK_REPORT_URL`? Если `/api/health` не опрашивает никто, вариант A сводится к отметке в `docker ps`, и тогда нужен B или внешний пинг.

**Файлы (A).** `cmd/webhook-server/status_handlers.go`, `pkg/operations/store.go` (`LastCompletedLoad`), `pkg/config`, `pkg/models`, `env.example`, `docs/CONFIGURATION.md`.
**Миграции.** Нет. Есть индекс `idx_etl_operation_runs_status_updated_at`, а таблица маленькая.
**Как проверить.** Юнит-тест хендлера с фейковым временем последней загрузки: 25 ч дают 200, 27 ч дают 503. Вручную: `ALERT_NO_LOAD_HOURS=1` на стенде без загрузок, через час контейнер становится `unhealthy`.
**Риск.** Низкий. Docker не перезапускает контейнер в состоянии `unhealthy`, и сервисов с `depends_on: service_healthy` на webhook-server нет, так что цикла перезапусков не будет. Тяжёлый healthcheck (P1 из аудита) не трогаем, это отдельная задача.

---

## 6. Пункт 4 аудита: автоповтор `partial`/`failed` и догон N дней

**Проблема (R3).** Дата со статусом `partial` (касса офлайн) или `failed` больше не повторяется. Планировщик догоняет только «вчера» и только при старте (`scheduler.go:85-107`).

**Решение.** Заменяем `catchUpScheduledLoad` и `HasCompletedLoad` одной функцией `sweep`:
- `sweep` выбирает даты из окна `[сегодня − SCHEDULE_BACKFILL_DAYS, вчера]` (по умолчанию 7), для которых нет загрузки со статусом `completed`, и ставит каждую в очередь;
- «вчера» попадает в окно только после сегодняшнего `SCHEDULE_TIME`, поэтому поведение в момент `SCHEDULE_TIME` не меняется;
- дату пропускаем, если по ней есть операция в статусе `queued`/`processing` или запуск, начатый меньше `SCHEDULE_RETRY_HOURS` назад (по умолчанию 3). Так набирается максимум около 8 попыток на дату в сутки, и закрытая касса не забьёт очередь;
- `sweep` запускается при старте процесса и по таймеру: в ближайший из моментов «следующий `SCHEDULE_TIME`» и «сейчас + `SCHEDULE_RETRY_HOURS`». Это та же петля, что сейчас, только с другой длительностью таймера;
- в `operations.Store` вместо `HasCompletedLoad` появляется `DatesNeedingLoad(ctx, from, to, retryAfter)`: один SQL через `generate_series` и `NOT EXISTS` по `etl_operation_runs` (даты там хранятся строкой `YYYY-MM-DD`, сравнение по `date = d::text`).

Повторный запуск безопасен: загрузка идемпотентна, по каждой папке есть advisory-лок, а уже загруженные файлы распознаются по `content_hash`. Повтор `failed` тоже безопасен: если ошибка постоянная (например, `response_date_mismatch`), получим не больше 8 запусков в сутки и тот же алерт.

**Файлы.** `cmd/webhook-server/scheduler.go` (+тест), `pkg/operations/store.go` (+тест, интеграционный тест), `pkg/config`, `pkg/models`, `env.example`, `docs/CONFIGURATION.md`.
**Миграции.** Нет. Если `etl_operation_runs` вырастет, понадобится индекс `(operation_type, date)`, но сейчас уже есть `idx_etl_operation_runs_date`.
**Как проверить.**
- Юнит-тест `sweep` с фейковым `DatesNeedingLoad`: ставит в очередь именно возвращённые даты; до `SCHEDULE_TIME` «вчера» не берёт.
- Интеграционный тест `DatesNeedingLoad`: `completed` исключает дату, `partial` двухчасовой давности тоже исключает, `partial` четырёхчасовой давности оставляет, `processing` исключает.
- Тест таймера: следующий запуск наступает через `min(SCHEDULE_TIME, now+3h)`.
**Риск.** Средний. Это самая большая правка (около 80 строк). Основной риск — лишние запуски, но они безвредны. Если касса стабильно не отвечает, раз в 3 часа будет запускаться загрузка, которая займёт до `WAIT_DELAY_MINUTES` на папку.

---

## 7. Мёртвый код и анализаторы в CI

**Проблема (M1, M3).** Что нашли на `8300ece`:

- `deadcode ./...` (точки входа — все `cmd/*`) нашёл 76 недостижимых функций. Сверх аудита:
  - пакеты, которые используются только из тестов или не используются вовсе: `pkg/server` (`DefaultConfig`, `New`, `Run`, `Shutdown`, `DBHealthChecker`), часть `pkg/validation` (`ValidationError`, `NewValidationError`, `IsValidationError`);
  - `pkg/parser/dispatcher.go`: `ParseTransactionLine`, `GetSupportedTransactionTypes`, `ValidateTransactionType`, `GetTransactionTypeDescription`; `pkg/parser/parser.go`: `parseBaseTransactionData`;
  - `pkg/ftp/batch.go`: `GetProcessedFileNames`, `IsFileInProcessedSet`; `pkg/config/config.go`: `getEnvAsInt`; `pkg/logger`: `Default`; `pkg/migrate`: `Migrator.Version`; `pkg/models`: `ProcessingStats.AvgTimePerFile`; `pkg/operations`: `statusRank`, `CanTransition`; `pkg/pipeline`: `issueCollector.Record`; `pkg/repository`: `newLoaderWithDB`;
  - в моках (`pkg/ftp/mocks.go`, `pkg/db/mocks.go`) 23 функции не нужны ни одному тесту.
- Из аудита: `pkg/workers` и `pkg/errors` целиком; `WORKER_POOL_SIZE` (`config.go:72, 152, 213-217`, `models.go:39`, лог в `pipeline.go:111`); `stats.TransactionsLoaded += 0` (`pipeline.go:368`); `docker-entrypoint.sh` (нигде не подключён). `pkg/queue` в `8300ece` уже нет.
- `cmd/check-missing` и `cmd/restore-raw-data` не собираются ни в `Dockerfile`, ни в `Makefile`. Упоминаются только в дереве каталогов `docs/infrastructure/ARCHITECTURE.md:110-111`. **Удаляем** вместе с этими строками.
- `golangci-lint` с `unparam`: 2 замечания (`checkDatabase`/`checkFTP` не используют `ctx`, `status_handlers.go:70,80`). `unused`, `ineffassign`, `staticcheck` чистые.
- `govulncheck` чистый; в CI он уже есть (`make vulncheck`).
- `.golangci.yml` не валиден для v2 (см. §1), поэтому часть настроек молча не применяется. В нём есть исключение `unused` для `processFile` и других имён: оно скрывает мёртвый код.

**Решение.**
- Удаляем всё перечисленное. Для `pkg/server` и `pkg/validation`: если после удаления недостижимого в пакете остаётся одна-две функции, переносим их к единственному вызывающему в `cmd/webhook-server`.
- `checkDatabase`/`checkFTP`: используем `ctx` (передаём его в ping) или убираем параметр.
- `.golangci.yml` переписываем под v2, минимально: `linters.default: standard` (`errcheck`, `govet`, `ineffassign`, `staticcheck`, `unused`) плюс `unparam`, `gosec`, `misspell`, `bodyclose`, `nilerr`. Без исключений ради прохождения: исключения по `text:` для `unused` и по `exported` удаляем. В CI добавляем `golangci-lint config verify`.
- `deadcode`: цель `make deadcode` запускает `go run golang.org/x/tools/cmd/deadcode@<версия> -test ./...` и падает, если вывод непустой (флаг `-test` учитывает тесты как пользователей). Она входит в `make lint`, а `make lint` входит в `make ci`, который запускает CI. Версию закрепляем, как уже сделано для govulncheck.

**Файлы.** `pkg/{workers,errors}` (удалить), `pkg/{server,validation,parser,ftp,config,logger,migrate,models,operations,pipeline,repository}`, `cmd/{check-missing,restore-raw-data}` (удалить), `docker-entrypoint.sh` (удалить), `.golangci.yml`, `Makefile`, `docs/infrastructure/ARCHITECTURE.md`, `docs/CONFIGURATION.md` (`WORKER_POOL_SIZE`).
**Миграции.** Нет.
**Как проверить.** `make ci` зелёный; `deadcode -test ./...` даёт пустой вывод; контрольная проверка: добавить неиспользуемую экспортируемую функцию — `make lint` падает. В отчёте PR укажем, сколько строк ушло: ожидаем около 3 тыс.
**Риск.** Низкий: компилятор и тесты покажут, если удалили нужное. Единственный внешний эффект — `WORKER_POOL_SIZE` в чужих `.env` перестанет что-либо значить, но он и сейчас ни на что не влияет.

---

## 8. Что сознательно не делаем

- **COPY-загрузку** (P2): объёмы маленькие, текущей скорости хватает.
- **Персистентную очередь** (R6): после рестарта потерянные задания догоняет `sweep` из §6.
- **Мягкий парсер** (R5), **FTPS/TLS** (S2), **конфиг на библиотеке** (M2), **логгер только на slog** (аудит, пункт 12): отдельные решения, в эту серию не входят.
- **Отдельный токен отчёта и повторы отправки** (S1, R9), **облегчённый healthcheck** (P1), **переподключение FTP-пула** (R4): полезно, но вне пунктов 1–4. Останутся задачами в `bd`.
- **Переписывание истории git**: решение владельца.
- **Сверку числа записей по заголовку**: гипотеза не подтвердилась (§4).
- Плагины, event bus, Kubernetes и прочее из `docs/IMPROVEMENTS.md`.

## 9. Открытые вопросы владельцу

1. Кто опрашивает `/api/health` и кто получает `WEBHOOK_REPORT_URL`? От ответа зависит выбор в §5.
2. Сменён ли на проде FTP-пароль `frontol123`? Удаляем ли дефолт из кода (§2)?
3. Оставляем ли реальные коды магазинов в `KASSA_STRUCTURE` в `env.example` (§2)?
4. Какой `TZ` ставить для планировщика на проде (§1)?
5. Значения по умолчанию: `SCHEDULE_BACKFILL_DAYS=7`, `SCHEDULE_RETRY_HOURS=3`, `ALERT_NO_LOAD_HOURS=26`, `WAIT_DELAY_MINUTES=5` — подходят?
