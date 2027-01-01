> **Prioridade atualizada (G1.1)**: SQLite (`modernc.org/sqlite`) → PostgreSQL 15–19 (`pgx/v5`) → Turso → Cloudflare D1. MySQL e MariaDB foram removidos do roadmap ativo (mantidos apenas no catálogo histórico).

# 03 — Roadmap Reordenado por Gates (`G0.5`–`G11`)

Este roadmap reflete a prioridade de produto (**MIGRAÇÃO e CHECAGEM primeiro**, mantendo **100% da matriz** no escopo) e recalcula dependências, esforço estimado e caminho crítico.

## Tabela de Gates, Dependências e Esforço

| Gate | Nome | Depende de | Escopo Principal | Esforço Estimado | Caminho Crítico |
| --- | --- | --- | --- | --- | --- |
| **G0.5** | Fundação & POCs | G0 | Repositório, 12 specs normativas, 6 contratos de provedores, matrizes YAML, rastreabilidade e 10 POCs executadas. | Concluído | Sim |
| **G1** | Contratos & Fundações Reais | G0.5 | `pkg/schema`, `pkg/plan` (`PlanHash` total + ops tipadas), `pkg/provider` (7 interfaces + 4 eixos + fake provider), `pkg/secret`, CLI base (exit codes `0`/`1` + `--detailed-exit-codes`), erros claros para comandos/esquemas de nuvem, provas de contrato em SQLite e PG 15/19 reais. | 2–3 semanas | Sim |
| **G2** | Leitura, HCL, Diff & DevDB Guard | G1 | `atlas.hcl` (`env`, `var`, `external_schema` com env vars extras), `schema inspect`, `schema diff` (`pkg/diff` + `DiffHooks`), `atlas:pos`, DevDB Guard fail-closed (SQLite + PG), bloqueio de objetos desconhecidos. | 3–4 semanas | Sim |
| **G3** | Migração Segura SQLite + Lint Crítico | G2 | `migrate diff/hash/validate/apply` SQLite, `atlas.sum` raw-byte + diagnóstico CRLF, `HCL-12` (views) e `HCL-14` (triggers), rebuild 12 passos com verificação de conteúdo esperado, backup `VACUUM INTO ?` sob lock, `AuthAttach` em `Conn1`, `AtomicTx` + `atlas_schema_revisions` + `stratum_revision_steps`, lint destrutivo/data-depend (`DS*`, `DD*`), `CFG-15`, `MIG-12` (`atlas:nolint`), bloqueio de `BEGIN`/`COMMIT`/`ROLLBACK`/`SAVEPOINT` mesmo sem lint. | 4–5 semanas | Sim |
| **G4a** | SQLite Usável em Produção (Checagem & Operação) | G3 | `migrate lint`, pre-checks, `migrate status`, `migrate drift`, `migrate test` + `txtar` + `assert`, restauração via Online Backup API (`NewRestore`), teste de alternância Atlas CE ↔ Stratum no mesmo projeto. | 3–4 semanas | Sim |
| **G4b** | SQLite Completo (`down` & Ferramentas) | G4a | `migrate down` (primeiro!), `migrate checkpoint`, `migrate rebase`, `migrate edit`, `migrate rm`, regras customizadas de lint, `schema apply`, `schema fmt`, `schema clean`, `schema test`. | 3–4 semanas | Não (paralelizável com G5) |
| **G5** | PostgreSQL Básico + Lint de Locks/Tx | G2, G4a | Provedor PG 15–19 (14 opcional) com `pgx/v5` + `wasilibs/go-pgquery` (lazy init), `schema inspect/diff`, `migrate diff/apply/status/validate` PG, lint `LNT-06`..`LNT-08` (lock timeout, `CONCURRENTLY`, transação), `statement_timeout` seguro para `CONCURRENTLY`, aviso + retomada para `ADD VALUE`, `docker://` opcional. | 4–5 semanas | Sim |
| **G6** | PostgreSQL Avançado | G5 | Views, materialized views, triggers, functions/procedures, enums, sequences, extensions, partitions, RLS, roles com verificador SCRAM-SHA-256 (RFC 5803), PG 18 (`VIRTUAL` generated, named `NOT NULL`, `use_scram_passthrough`), PG 19 (`REPACK (CONCURRENTLY)`, `ALTER CONSTRAINT ENFORCED`). | 4–5 semanas | Sim |
| **G7** | PostgreSQL Usável em Produção | G6 | `migrate lint`, `migrate drift`, `migrate test`, `migrate down`, recuperação de índice inválido (`indisvalid=false`), reconciliação pós-queda no `COMMIT`, testes de alternância Atlas CE ↔ Stratum em PG 15–19. | 3 semanas | Sim |
| **G8** | Paridade Restante de CLI & HCL | G4b, G7 | Comandos e flags restantes da matriz (`schema plan`, `migrate import`, `migrate set`, templates `--format` avançados, funções HCL extras), atingindo 100% da matriz núcleo (SQLite + PG). | 2–3 semanas | Sim |
| **G9** | Provedor `libSQL` / Turso Cloud | G4a | Transporte puro Go Hrana HTTP/WS (`libsql://`), tx remota, timeouts, locks, PITR, tokens via env/file, documentação de limites de réplicas embarcadas. | 2–3 semanas | Não |
| **G10** | Provedor Cloudflare D1 | G4a | Transporte HTTP REST (`d1://`), `batch` atômico, bloqueio de rebuild com FK `CASCADE`, limites de payload/colunas/timeout, Time Travel, `_cf_KV` e `d1_migrations`, coexistência com Wrangler e export SQL. | 2–3 semanas | Não |
| **G11** | Provedor `Turso Database` (Rust) | G9 | Provedor separado (`turso://`), `tursogo-serverless` / `tursogo` (`purego` sem CGO), MVCC, Turso Sync CDC, PITR `--from-db`, matriz 100% fechada. | 2–3 semanas | Não |

## Caminho Crítico e Entregas Incrementais

- **Caminho Crítico (SQLite Usável)**: `G0.5 -> G1 -> G2 -> G3 -> G4a` (~12–16 semanas). Ao final do **G4a**, o usuário já tem migração e checagem SQLite em nível de produção.
- **Caminho Crítico (PostgreSQL Usável)**: `G4a -> G5 -> G6 -> G7` (~11–13 semanas adicionais).
- **Paralelismo**: `G4b`, `G9`, `G10` e `G11` dependem apenas de `G4a` (e `G11` de `G9`), podendo avançar em paralelo ao bloco PostgreSQL (`G5`–`G7`).

## Matriz de CI Obrigatória

- **Go**: `1.26.x` e `1.27.x` em Linux, macOS e Windows.
- **Bancos reais**: SQLite (`modernc.org/sqlite`), PostgreSQL `15`, `16`, `17`, `18` e `19` (14 em job opcional).

## Expansão Pós-G11 (Bancos Futuros — ver [`docs/providers/futuros.md`](providers/futuros.md))

| Gate | Nome | Depende de | Escopo Principal | Esforço Estimado |
| --- | --- | --- | --- | --- |
| **G12** | Provedor MySQL 8.0 / 8.4 | G8 | `go-sql-driver/mysql`, `AutoCommitDDL = true`, recuperação statement-a-statement via `partial_hashes`, `GET_LOCK()`, extensões `ENGINE`/`CHARSET`/`COLLATE`. | 4–5 semanas |
| **G13** | Provedor MariaDB 10.11 / 11.x | G12 | Reaproveitamento de `Dialect mysql` + divergências de catálogo MariaDB (`SEQUENCE`, `SYSTEM VERSIONING`, `UUID`). | 2–3 semanas |
| **Futuro** | SQL Server, ClickHouse, CockroachDB, Oracle, BigQuery, Spanner, Snowflake, Redshift | G8+ | Priorizados conforme demanda real de uso, usando `plan.Capabilities` e `schema.Extensions` sem alterar o core. | Conforme uso |

### Requisitos obrigatórios de segurança de rebuild SQLite (G3 — herdados da auditoria G2.1)

- **Executor de rebuild em transação única**: executar o plano de rebuild 12 passos dentro de uma única transação após confirmar `PRAGMA foreign_keys = 0` fora da transação.
- **Falha imediata em `PRAGMA foreign_key_check`**: se `PRAGMA foreign_key_check` retornar qualquer linha, abortar a transação e impedir o commit.
- **Pré-verificação de dados existentes**: antes de aplicar rebuild que adicione `NOT NULL`, `UNIQUE` ou `CHECK`, verificar os dados existentes e bloquear se houver linhas violando as novas restrições.
- **Preservação de `sqlite_sequence` e `rowid`**: preservar contadores de `AUTOINCREMENT` (`sqlite_sequence`) e valores explícitos de `rowid` durante a cópia dos dados no rebuild.
