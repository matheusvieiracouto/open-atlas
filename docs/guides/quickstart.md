---
title: Início Rápido
nav_order: 2
---

# Guia de Início Rápido

Este guia mostra como colocar o **Stratum** rodando em minutos nos 5 provedores suportados, com configuração multi-ambiente em `atlas.hcl`.

## 1. Instalação

```sh
# Via mise
mise use -g github:<owner>/stratum

# Ou compilação local (Go 1.24+, zero CGO)
CGO_ENABLED=0 go build -o stratum ./cmd/stratum
```

## 2. Configuração Multi-Ambiente (`atlas.hcl`)

O Stratum lê tanto `stratum.hcl` quanto `atlas.hcl` com interpolação de variáveis, funções HCL e blocos `lint` e `migration`:

```hcl
variable "db_url" {
  type    = string
  default = "sqlite://./dev.db"
}

env "local" {
  url = var.db_url
  dev = "sqlite://file?mode=memory"
  migration {
    dir = "file://migrations"
  }
  lint {
    destructive {
      error = true
    }
  }
}

env "staging" {
  url = getenv("STAGING_LIBSQL_URL") # ex: libsql://staging-org.turso.io?transport=ws
  dev = "sqlite://file?mode=memory"
  migration {
    dir = "file://migrations"
  }
}

env "prod_turso" {
  url = getenv("PROD_TURSO_URL") # ex: turso://prod-org.turso.io?transport=ws
  dev = "sqlite://file?mode=memory"
  migration {
    dir = "file://migrations"
  }
}

env "prod_pg" {
  url = getenv("PROD_PG_URL")    # ex: postgres://db.example.com:5432/app?sslmode=require
  dev = getenv("DEV_PG_URL")     # banco shadow separado (nunca o mesmo de produção)
  migration {
    dir = "file://migrations_pg"
  }
}
```

## 3. Fluxos por Provedor

### SQLite

```sh
stratum migrate diff init --dir "file://migrations" --to "file://schema.sql" --dev-url "sqlite://file?mode=memory"
stratum migrate lint --dir "file://migrations" --dev-url "sqlite://file?mode=memory"
stratum migrate apply --url "sqlite://./app.db" --dir "file://migrations"
```

### PostgreSQL 15–19

> Nunca passe a senha dentro da flag `--url`. Use `PGPASSWORD` ou `.pgpass` (`0600`).

```sh
export PGPASSWORD="sua-senha-de-ambiente"

stratum schema inspect --url "postgres://app@127.0.0.1:5432/app?sslmode=disable" --format sql
stratum migrate diff add_billing --dir "file://migrations_pg" --to "file://schema_pg.sql" \
  --dev-url "postgres://app@127.0.0.1:5432/app_dev?sslmode=disable"
stratum migrate apply --url "postgres://app@127.0.0.1:5432/app?sslmode=disable" --dir "file://migrations_pg"
```

### Turso & libSQL

> Tokens são lidos de `TURSO_AUTH_TOKEN`, `LIBSQL_AUTH_TOKEN`, `TURSO_AUTH_TOKEN_FILE` ou `LIBSQL_AUTH_TOKEN_FILE` (arquivos devem ter permissão `0600` e não podem ser symlinks).

```sh
chmod 600 ~/.secrets/turso.token
export TURSO_AUTH_TOKEN_FILE="$HOME/.secrets/turso.token"

# Transporte WebSocket (mais rápido para lotes de migrações)
stratum migrate apply --url "turso://meu-db-org.turso.io?transport=ws" --dir "file://migrations"
stratum migrate status --url "turso://meu-db-org.turso.io" --dir "file://migrations" --format json

# Desenvolvimento local com sqld (loopback permite ?tls=0 sem override)
stratum schema inspect --url "libsql://127.0.0.1:8080?tls=0" --format hcl
```

### Cloudflare D1

```sh
export CLOUDFLARE_API_TOKEN="seu-token-api"

stratum migrate lint --dir "file://migrations" --dev-url "sqlite://file?mode=memory"
stratum migrate apply --url "d1://<account_id>/<database_id>" --dir "file://migrations"

# Exportar migrações compatíveis com Wrangler
stratum migrate apply --url "d1://<account_id>/<database_id>" --dir "file://migrations" --export-wrangler ./wrangler-migrations
```

## 4. Importando Migrações Existentes

O Stratum importa diretamente diretórios do **Prisma**, **Flyway**, **Goose** e **golang-migrate**:

```sh
stratum migrate import --from-format prisma --from "file://prisma/migrations" --to "file://migrations"
stratum migrate hash --dir "file://migrations"
stratum migrate validate --dir "file://migrations"
```
