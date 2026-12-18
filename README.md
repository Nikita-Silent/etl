# Frontol 6 ETL Loader

[![CI](https://github.com/Nikita-Silent/etl/workflows/CI/badge.svg)](https://github.com/Nikita-Silent/etl/actions/workflows/ci.yml)
[![Go Report Card](https://goreportcard.com/badge/github.com/user/go-frontol-loader)](https://goreportcard.com/report/github.com/Nikita-Silent/etl)
[![License: MIT](https://img.shields.io/badge/License-MIT-yellow.svg)](https://opensource.org/licenses/MIT)
[![Go Version](https://img.shields.io/badge/Go-1.27-blue)](https://go.dev/)

ETL pipeline for processing Frontol 6 export files and loading them into PostgreSQL.

## ✨ Features

- **FTP Integration**: Downloads files from FTP server and processes them
- **Modular Architecture**: Clean separation via `cmd/` and `pkg/`
- **Idempotent Loads**: `INSERT ... ON CONFLICT DO UPDATE`
- **Webhook Trigger**: Asynchronous ETL via HTTP
- **Database Migrations**: Managed by `cmd/migrate`
- **Structured Logging**: `slog` logging with context
- **Docker-first**: one `compose.yml` for Arcane, built from source on the host

## 📚 Documentation

- **Docs index:** `docs/README.md`
- **Frontol 6 spec (source of truth):** `docs/Frontol_6_Integration.pdf`
- **Frontol 6 summary:** `docs/frontol_6_integration.md`
- **OpenAPI spec:** `api/openapi.yaml`
- **Testing guide:** `docs/test/TESTING.md`
- **Coding rules:** `docs/coding/CODING_RULES.md`

## 🚀 Quick Start (Docker / Arcane)

Production runs in Arcane: Projects → Create Project → From Git Repo (this repository,
`compose.yml`, Sync Files for the whole repository: the image is built from it), Environment
from `.env.example`, Build & Deploy. PostgreSQL is external
(`DB_HOST`/`DB_PORT`). Details: `docs/infrastructure/DEPLOYMENT.md`.

Without Arcane, from the repository root:

```bash
# 1. Code from main
git pull

# 2. Setup env (first run only): fill the (!) variables — DB_HOST, DB_USER,
#    DB_PASSWORD, FTP_PASSWORD, KASSA_STRUCTURE, WEBHOOK_BEARER_TOKEN,
#    BIND_ADDRESS and PUBLICHOST (host LAN IP in the kassa subnet; ports are published there only)
cp .env.example .env

# 3. Build and start (etl applies migrations on start; missing variables are listed and it exits)
docker compose up -d --build

# Health check
curl http://<BIND_ADDRESS>:<SERVER_PORT>/api/health

# Trigger ETL manually (any past date; the scheduler loads yesterday itself)
curl -X POST http://<BIND_ADDRESS>:<SERVER_PORT>/api/load \
  -H "Authorization: Bearer <WEBHOOK_BEARER_TOKEN>" \
  -H 'Content-Type: application/json' \
  -d '{"date": "2024-12-18"}'
```

## 🧱 Project Structure

```
cmd/                 # CLI apps and services
pkg/                 # Core pipeline logic
tests/               # Integration tests
docs/                # Project documentation
scripts/             # Utility scripts
```

## 🔧 Build (Local)

```bash
make build-local
```

## 🧪 Tests

```bash
make test-go
make test-integration
```

## 🔍 See Also

- `docs/infrastructure/BUSINESS_LOGIC.md` - ETL pipeline details
- `docs/database/DDL_SPEC.md` - DB schema source of truth
