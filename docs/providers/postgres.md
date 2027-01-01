# Provedor: PostgreSQL 15–19 (`docs/providers/postgres.md`)

## 1. Perfil nos 4 Eixos
- **Dialect**: `postgres`
- **Engine**: `postgres` versões **15, 16, 17, 18 e 19** (14 opcional; 12 e 13 fora de escopo)
- **Transport**: `tcp` / `unix-socket` via `github.com/jackc/pgx/v5` (puro Go)
- **Parser SQL**: `github.com/wasilibs/go-pgquery` (WASM via `wazero v1.12.0` com cache de compilação em disco, zero CGO — ver [`ADR-007`](../adr/ADR-007-pgquery-wasm-lazy.md))
- **Strategy**: `Tx=interactive-tx` (multi-grupo quando `CONCURRENTLY` ou `ADD VALUE` em PG 15–16), `Lock=pg-advisory`, `Backup=external`, `Rebuild=native-alter`, `Recovery=pg-reconcile-and-drop-invalid`

## 2. Requisitos Normativos

- **REQ-PG-001 (Parser WASM com Carregamento Lazy + Cache em Disco — POC 10)**:
  - O parser WASM só é carregado sob demanda (`sync.Once`), **exclusivamente** quando um comando precisa parsear SQL PostgreSQL (nunca em SQLite, `version`, `help` ou comandos que não exigem AST PG).
  - Utiliza obrigatoriamente `wazero.NewCompilationCacheWithDir(os.UserCacheDir()/stratum/wasm-cache)`.
  - Evidência POC 10 (Go `1.27.5`, processos isolados medindo `/proc/self/status` `VmRSS`/`VmHWM`):
    - Sem cache: startup **`1,54 s`**, `VmRSS=269,77 MB`, `VmHWM=269,77 MB`.
    - Cache em disco (1ª execução fria): compile **`1,43 s`**, `VmRSS=266,45 MB`, `VmHWM=291,30 MB`.
    - Cache em disco (2ª+ execuções quentes): compile **`246,46 ms`** (**6,2x mais rápido**), **`VmRSS=38,82 MB`**, **`VmHWM=38,82 MB`** (**7x menos RAM**).
    - Parse em regime permanente (100 statements DDL): **`7,96 ms/arquivo`** (`79,6 µs/stmt`).
- **REQ-PG-002 (DevDB Guard, Role sem `pg_control_system` e PgBouncer — POC 7)**:
  - Usa prova ativa de `pg_try_advisory_lock` cruzado entre `target` e `dev` (detecta `localhost`/`127.0.0.1`/Unix socket/role restrita/`search_path`).
  - Verifica `system_identifier` via `pg_control_system()`:
    - Quando a role tem permissão revogada (`REVOKE EXECUTE ON FUNCTION pg_catalog.pg_control_system() FROM PUBLIC`, provado em POC 7 com `SQLSTATE 42501`): operações restritas ao banco (`TABLE`, `INDEX`, `VIEW`, `SCHEMA`) continuam protegidas pelo advisory lock cruzado; porém, qualquer plano com objetos globais de cluster (`ROLE`, `TABLESPACE`, `DATABASE`) **bloqueia fail-closed**, pois não é possível provar que `dev` está em cluster separado.
    - Quando legível e o plano toca objetos globais, exige `target.system_identifier != dev.system_identifier`.
  - Bloqueia PgBouncer em modo `transaction` pooling para operações que dependem de advisory lock de sessão (provado em POC 7 com **PgBouncer 1.26.2**).
- **REQ-PG-003 (Índices Concorrentes, `statement_timeout` e Recuperação — POC 8)**:
  - `CREATE/DROP INDEX CONCURRENTLY` e `REPACK (CONCURRENTLY)` (PG 19) rodam em `PlanGroup` não-transacional com `statement_timeout` ajustado para `0` (ou `concurrent_index_timeout`), restaurando o valor anterior via `OpRestoreSetting`.
  - Provado na POC 8 Parte C (PG 15.20 e PG 19.0): `SET statement_timeout = '1ms'` aborta `CREATE INDEX CONCURRENTLY` com `SQLSTATE 57014`, enquanto `SET statement_timeout = '0'` conclui com `indisvalid = true`.
  - Em caso de erro (ex.: `SQLSTATE 23505` em índice único, POC 8 Parte A), o executor consulta `pg_index` (`indisvalid = false`), bloqueia novas migrações até limpeza e oferece/executa `DROP INDEX CONCURRENTLY IF EXISTS`.
- **REQ-PG-004 (Diferenças por Versão 15 a 19)**:
  - **PG 15–16**: `ALTER TYPE ... ADD VALUE` exige grupo separado; plano emite aviso explícito de quebra de atomicidade e checkpoint de retomada (`REQ-EXE-006`).
  - **PG 17+**: suporte a `transaction_timeout`; `ADD VALUE` na mesma transação quando o enum foi criado na mesma transação.
  - **PG 18+**: `GENERATED ALWAYS` default `VIRTUAL`, constraints `NOT NULL` nomeadas + `NOT VALID` + `NOT ENFORCED` em `pg_constraint`, e `postgres_fdw` `use_scram_passthrough`.
  - **PG 19+**: `REPACK (CONCURRENTLY)`, `ALTER CONSTRAINT ... [NOT] ENFORCED` para `CHECK`, referências diretas de FK em `CREATE SCHEMA`.
- **REQ-PG-005 (Roles e SCRAM-SHA-256)**:
  - `CREATE/ALTER ROLE ... PASSWORD` usa gerador local SCRAM-SHA-256 RFC 5803 (`REQ-SEC-004`), evitando senha em texto puro na rede e em `log_statement`.

## 3. Referências de Evidência
- POC 7–8 (Go 1.27.5, PG 15.20 + PgBouncer 1.26.2 + PG 19.0): [`poc/outputs/poc07_08_postgres.txt`](../../poc/outputs/poc07_08_postgres.txt)
- POC 10 (WASM parser + `VmRSS`/`VmHWM` + cache em disco): [`poc/outputs/poc10_pgquery_wasm.txt`](../../poc/outputs/poc10_pgquery_wasm.txt)
