# Provas de Conceito (POCs) — Stratum (Go 1.27.5 & Go 1.26.12)

Todas as 10 POCs foram re-executadas em **Go `1.27.5`** com PostgreSQL `15.20`, PostgreSQL `19.0`, PgBouncer `1.26.2`, SQLite `3.54.1` (`modernc.org/sqlite v1.64.0`), `atlas-ce@ac90f89c` e `wasilibs/go-pgquery` + `wazero v1.12.0`.

## Resumo dos Resultados (Go 1.27.5)

| POC | Tema | Resultado | Evidência |
| --- | --- | --- | --- |
| POC 1 | SQLite rebuild 12 passos, FK `ON DELETE CASCADE`, FK autorreferente, `legacy_alter_table=OFF`, perda de conversão | **PASS** | [`outputs/poc01_06_sqlite_go127.txt`](outputs/poc01_06_sqlite_go127.txt) |
| POC 2 | `PRAGMA foreign_keys = OFF` dentro vs fora de TX + releitura obrigatória `== 0` | **PASS** | [`outputs/poc01_06_sqlite_go127.txt`](outputs/poc01_06_sqlite_go127.txt) |
| POC 3 | `Conn1 BEGIN IMMEDIATE` + `Conn2 VACUUM INTO ?` + Online Backup API `NewRestore` (WAL e DELETE + `SIGKILL`) vs file-swap | **PASS** | [`outputs/poc01_06_sqlite_go127.txt`](outputs/poc01_06_sqlite_go127.txt) |
| POC 4 | `Cleanup` resiliente com `context.WithoutCancel` + descarte de conexão em falha | **PASS** | [`outputs/poc01_06_sqlite_go127.txt`](outputs/poc01_06_sqlite_go127.txt) |
| POC 5 | Authorizer bloqueando `SQLITE_ATTACH` apenas em `Conn1` (preserva `VACUUM INTO` em `Conn2`) | **PASS** | [`outputs/poc01_06_sqlite_go127.txt`](outputs/poc01_06_sqlite_go127.txt) |
| POC 6 | Rebuild realista: **1.000.000 linhas × ~1 KB** (TEXT+BLOB+NULL+REAL + 2 índices, `1.155,21 MB`) + hash tipado streaming (`typeof()`+valor): lock total **`35,09 s`**, pico disco **`3.462,13 MB` (`3,00x`)** | **PASS** | [`outputs/poc01_06_sqlite_go127.txt`](outputs/poc01_06_sqlite_go127.txt) |
| POC 7 | PG `15.20` + **PgBouncer `1.26.2`** + PG `19.0`: advisory lock cruzado, `system_identifier` e **`pg_control_system()` revogado (`SQLSTATE 42501`)** | **PASS** | [`outputs/poc07_08_postgres.txt`](outputs/poc07_08_postgres.txt) |
| POC 8 | PG `15.20` & `19.0`: índice concorrente inválido (`indisvalid=false`), EOF durante `COMMIT` (`AtomicTx`) e **`statement_timeout='1ms'` (`57014`) vs `'0'` em `CREATE INDEX CONCURRENTLY`** | **PASS** | [`outputs/poc07_08_postgres.txt`](outputs/poc07_08_postgres.txt) |
| POC 9 & 9B | `atlas.sum` byte-a-byte idêntico (LF/CRLF) + **`atlas-ce migrate status` lendo `atlas_schema_revisions` gravado pelo Stratum em falha parcial (`1/2 applied`, `error`, `error_stmt`) sem arquivo local** | **PASS** | [`outputs/poc09_atlas_sum.txt`](outputs/poc09_atlas_sum.txt) |
| POC 10 | `wasilibs/go-pgquery` + `wazero` cache em disco em processos isolados: sem cache `1,54s` / `VmRSS=269,77 MB`; cache quente **`246,46 ms` / `VmRSS=38,82 MB`**; parse `7,96 ms`/100 stmts | **PASS** | [`outputs/poc10_pgquery_wasm.txt`](outputs/poc10_pgquery_wasm.txt) |
