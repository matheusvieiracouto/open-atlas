---
title: Playbook de Produção
nav_order: 3
---

# Playbook de Produção e Recuperação

Este guia reúne as práticas recomendadas para operar o **Stratum** em produção com máxima segurança de dados.

## 1. Fluxo Determinístico de CI/CD (`plan` → `--expect-plan-hash` → `apply`)

Evite surpresas entre a revisão do Pull Request e o momento do deploy usando o hash SHA-256 do plano:

```sh
# Etapa de PR (read-only)
stratum schema plan \
  --from "postgres://app@prod-db:5432/app?sslmode=require" \
  --to "file://schema.sql" \
  --dev-url "postgres://app@shadow-db:5432/shadow?sslmode=require" \
  --format json > plan.json

PLAN_HASH="$(jq -r '.plan_hash' plan.json)"

# Etapa de Deploy (aborta com exit code 4 se o schema mudou no meio tempo)
stratum schema apply \
  --url "postgres://app@prod-db:5432/app?sslmode=require" \
  --to "file://schema.sql" \
  --dev-url "postgres://app@shadow-db:5432/shadow?sslmode=require" \
  --expect-plan-hash "$PLAN_HASH" \
  --auto-approve
```

## 2. Operações Não-Transacionais (`-- atlas:txmode none`) e Retomada Segura

Operações como `CREATE INDEX CONCURRENTLY` no PostgreSQL ou scripts multi-etapa no `libSQL`/`Turso` exigem `-- atlas:txmode none` no topo da migração:

```sql
-- atlas:txmode none
CREATE TABLE events (id BIGINT PRIMARY KEY, payload JSONB NOT NULL);
CREATE INDEX CONCURRENTLY idx_events_payload ON events USING gin (payload);
```

Se um statement falhar no meio do arquivo:
1. O Stratum grava exatamente os statements já concluídos em `atlas_schema_revisions` (`applied`, `total`, `partial_hashes`, `error`).
2. Corrija o arquivo SQL (mesmo que você reduza o número de statements), rode `stratum migrate hash --dir file://migrations` e execute `stratum migrate apply` novamente.
3. Os statements já aplicados são pulados de forma determinística pelo hash, o `total` e o `hash` são atualizados e o status volta a `"OK"`.

## 3. Checkpoints para Históricos Longos

Quando o diretório de migrações cresce demais, gere um checkpoint consolidado:

```sh
stratum migrate checkpoint --dir "file://migrations" --dev-url "sqlite://file?mode=memory" --tag v2_base
stratum migrate hash --dir "file://migrations"
```

- **Bancos novos** aplicam apenas a partir do checkpoint.
- **Bancos já migrados** ignoram o arquivo de checkpoint automaticamente.
- **`migrate status`** reconhece as migrações anteriores ao checkpoint como cobertas (`"status": "OK"`, `"pending": []`), e novas migrações posteriores aplicam normalmente em ordem linear.

## 4. Concorrência e Locks

| Provedor | Mecanismo | Comportamento em Concorrência |
|---|---|---|
| **PostgreSQL** | Advisory Lock exclusivo (`pg_locks`) | Serializa deploys simultâneos e libera automaticamente ao fim da sessão. |
| **libSQL / Turso** | Lease Lock em `stratum_schema_locks` + **Heartbeat automático** (`leaseTTL / 3`) | Mantém o lock ativo durante migrações longas; se o processo cair, o lease expira e permite takeover seguro sem que o dono antigo consiga apagar o lock do novo dono (`owner_id` verificado). |
| **SQLite** | Arquivo `.stratum.lock` (`0600`) | Impede dois processos locais de migrarem o mesmo arquivo simultaneamente. |

## 5. Backup, Restauração e Recuperação de Desastres

- **SQLite**: antes de cada `migrate apply` ou `schema apply` destrutivo, o Stratum cria um snapshot consistente via `VACUUM INTO` em `.stratum-backups/` (diretório `0700`, arquivo `0600`, verificando `>= 3,5x` espaço livre). Para restaurar:
  ```sh
  stratum restore --url "sqlite://./app.db" --from ".stratum-backups/<arquivo>.db"
  ```
- **Turso / libSQL**: utilize PITR nativo do Turso antes de mudanças críticas:
  ```sh
  turso db create <db>-recovery --from-db <db> --timestamp <YYYY-MM-DDTHH:MM:SSZ>
  ```
- **Cloudflare D1**: o Stratum registra automaticamente o bookmark Time Travel (`0600`) antes da aplicação.

## 6. Segurança e Transporte

- **Segredos**: nunca passe `?authToken=` ou `user:pass@` em `--url`. Use `PGPASSWORD`, `TURSO_AUTH_TOKEN`, `LIBSQL_AUTH_TOKEN`, `TURSO_AUTH_TOKEN_FILE` (`0600`) ou `LIBSQL_AUTH_TOKEN_FILE` (`0600`).
- **TLS obrigatório**: conexões `libsql://` e `turso://` exigem TLS para qualquer host não-loopback. Para redes privadas internas (ex.: VPC/Docker bridge sem TLS), habilite explicitamente `STRATUM_ALLOW_INSECURE_HTTP=1`.
- **Detecção de Drift**: agende `stratum migrate drift --detailed-exit-codes` no CI; código de saída `3` indica alteração fora de banda no banco.
