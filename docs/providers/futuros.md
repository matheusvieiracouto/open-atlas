# Bancos de Dados Futuros e Validação do Contrato (`docs/providers/futuros.md`)

Este documento lista **todos os bancos de dados suportados pelo Atlas**, define como o núcleo do Stratum (`pkg/schema`, `pkg/plan`, `pkg/provider`) os acomoda sem alterar o core, e valida o contrato no papel contra três arquiteturas radicalmente diferentes (**MySQL**, **SQL Server** e **ClickHouse**).

## 1. Princípio de Extensibilidade sem Alterar o Core

1. **Capacidades declaradas (zero premissas ocultas)**: o core nunca assume transação em DDL, suporte a múltiplos schemas, foreign keys, índices B-tree convencionais ou conexão persistente. Tudo é declarado em `plan.Capabilities` (`TransactionalDDL`, `AutoCommitDDL`, `SupportsSchemas`, `SupportsForeignKeys`, `SupportsStandardIndexes`, `PersistentConnection`, `InteractiveTx`, `AtomicBatch`, `ClusterGlobalObjects`, etc.).
2. **Extensões registradas em `pkg/schema`**: `Realm`, `Schema`, `Table`, `Column`, `Index`, `View` e `Trigger` possuem `Extensions map[string]any`, e `Schema`/`Realm` possuem `CustomObjects []CustomObject` (com `Kind`, `Name`, `Definition`, `Attrs`). Qualquer objeto ou atributo exclusivo de um banco (ex.: `ENGINE=InnoDB` no MySQL, `ENGINE=MergeTree() ORDER BY` no ClickHouse, `FILEGROUP`/`CLUSTERED` no SQL Server) é registrado via `schema.RegisterExtensionCodec(...)` **sem modificar `pkg/schema`**.

## 2. Catálogo Completo de Bancos Suportados pelo Atlas

| Banco | Gate / Prioridade | DDL Transacional | Locks | Backup / Recuperação | Objetos Exclusivos | Teste Local | Driver Go e Licença | Esforço | Principais Riscos |
| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |
| **SQLite** | G1–G4b (Atual) | Sim | `BEGIN IMMEDIATE` | `VACUUM INTO ?` + Online Backup API | `WITHOUT ROWID`, `STRICT`, FTS5, `PRAGMA` | Nativo em processo | `modernc.org/sqlite` (BSD-3) | Base | Rebuild 12 passos, `-wal`, `ATTACH` |
| **PostgreSQL 15–19** | G5–G7 (Atual) | Sim (exceto `CONCURRENTLY` / `ADD VALUE` PG 15–16) | `pg_advisory_lock` | Externo / snapshot + reconciliação | `ENUM`, `RLS`, `EXTENSION`, `PARTITION`, `REPACK`, `ROLE` | Binário local / container | `github.com/jackc/pgx/v5` (MIT) | Base | Cluster-global vs DB, PgBouncer tx-pool |
| **libSQL / Turso Cloud** | G9 | Sim (stream Hrana) | Lease lógico remoto | Turso PITR (`--from-db`) | `RANDOM ROWID`, vetores | `sqld` local / mock | Cliente Hrana puro Go (Apache-2.0) | M (2–3 sem) | `libsql-client-go` depreciado; timeout de stream |
| **Cloudflare D1** | G10 | Não (apenas `batch`) | Lease lógico remoto | Time Travel (in-place destrutivo) | `_cf_KV`, `d1_migrations` | `workerd`/miniflare ou mock | HTTP REST puro Go (Apache-2.0) | M (2–3 sem) | `DROP TABLE` dispara `CASCADE` (`workers-sdk#5438`), limite 100 KB |
| **Turso Database (Rust)** | G11 | Sim (MVCC) | Lease lógico remoto | PITR + Turso Sync CDC | MVCC, CDC `Push`/`Pull` | Binário local / `tursogo` | `tursogo-serverless` / `tursogo` (`purego`, MIT) | M (2–3 sem) | Maturidade da engine Rust / paridade DDL |
| **MySQL 8.0 / 8.4** | **G12** | **Não** (implicit commit por DDL!) | `GET_LOCK()` (sessão) | `mysqldump`/snapshot externo + `partial_hashes` | `ENGINE`, `CHARSET`/`COLLATE`, `AUTO_INCREMENT`, `GENERATED`, `EVENT` | Container / binário local | `github.com/go-sql-driver/mysql` (MPL-2.0) | L (4–5 sem) | Implicit commit em cada DDL impede rollback automático |
| **MariaDB 10.11 / 11.x** | **G13** | **Não** (implicit commit por DDL) | `GET_LOCK()` | `mariadb-dump`/snapshot externo | `SEQUENCE`, `SYSTEM VERSIONING`, `INET6`, `UUID` nativo | Container / binário local | `github.com/go-sql-driver/mysql` (MPL-2.0) | M (2–3 sem) | Divergências de catálogo e sintaxe em relação ao MySQL 8 |
| **SQL Server (MSSQL)** | Conforme uso | Sim (quase todo DDL; exceto `CREATE DATABASE`, `FULLTEXT`) | `sp_getapplock` | `BACKUP DATABASE` / snapshot externo | `CLUSTERED` index, `IDENTITY`, `NVARCHAR`, `FILEGROUP`, `SYNONYM`, `SEQUENCE`, `DEFAULT` nomeado | Container `mssql-server` | `github.com/microsoft/go-mssqldb` (MIT) | XL (5–6 sem) | `GO` batch separator, constraints `DEFAULT` nomeadas, schemas `dbo` |
| **ClickHouse** | Conforme uso | **Não** (eventual/assíncrono em clusters) | Lease em tabela / Keeper | `BACKUP TABLE` nativo / S3 | `MergeTree`, `ORDER BY`, `PARTITION BY`, `TTL`, `MaterializedView`, `Dictionary`, `ON CLUSTER` | Container `clickhouse-server` | `github.com/ClickHouse/clickhouse-go/v2` (Apache-2.0) | XL (5–6 sem) | Sem FKs, sem índices B-tree comuns, mutações assíncronas |
| **Oracle Database** | Conforme uso | **Não** (implicit commit por DDL) | `DBMS_LOCK` | RMAN / Flashback | `TABLESPACE`, `PACKAGE`, `SYNONYM`, `MATERIALIZED VIEW LOG`, `NUMBER` | Container `oracle-free` | `github.com/sijms/go-ora/v2` (MIT, puro Go) | XL (6+ sem) | Implicit commit, limites de identificador, licenciamento de teste |
| **CockroachDB** | Conforme uso | Sim (com schema-change assíncrono) | Lock em tabela de lease | `BACKUP` nativo / PITR | `INTERLEAVE`, `LOCALITY`, `FAMILY`, `REGION`, `STORING` | Binário único local | `github.com/jackc/pgx/v5` (MIT) | L (4 sem) | `pg_advisory_lock` limitado, schema changes online em background |
| **Amazon Redshift** | Conforme uso | Sim (exceto `VACUUM`, `ALTER TABLE APPEND`) | Lock em tabela | Snapshots automatizados | `DISTKEY`, `SORTKEY`, `ENCODE`, `SUPER`, `EXTERNAL SCHEMA` | Sem emulador oficial (mock + PG parcial) | `github.com/jackc/pgx/v5` (MIT) | L (4 sem) | Impossibilidade de teste local fiel sem conta AWS |
| **Snowflake** | Conforme uso | **Não** (implicit commit em DDL) | Lease lógico | Time Travel + `CLONE` instantâneo | `STAGE`, `PIPE`, `STREAM`, `TASK`, `CLUSTER BY`, `TRANSIENT TABLE` | Sem emulador oficial (mock) | `github.com/snowflakedb/gosnowflake` (Apache-2.0) | L (4 sem) | Sem teste local fiel; auth key-pair/OAuth |
| **Google BigQuery** | Conforme uso | **Não** (DDL autocommit) | Lease lógico | Time Travel (7d) + Snapshots | `PARTITION BY`, `CLUSTER BY`, `STRUCT`, `ARRAY`, `OPTIONS(...)`, datasets | Emulador comunitário limitado | `cloud.google.com/go/bigquery` (Apache-2.0) | L (4 sem) | Modelo sem índices/FKs tradicionais, API HTTP assíncrona |
| **Google Cloud Spanner** | Conforme uso | **Não** (DDL assíncrono via LRO) | Lock lógico | Backup/PITR nativo | `INTERLEAVE IN PARENT`, `PROTO BUNDLE`, `CHANGE STREAM`, `ROW DELETION POLICY` | Emulador oficial local | `cloud.google.com/go/spanner` (Apache-2.0) | L (4–5 sem) | DDL via Long-Running Operations (LRO), sem `ALTER` síncrono |

## 3. Validação do Contrato no Papel (`pkg/schema` + `pkg/plan` + `pkg/provider`)

### Caso A: MySQL 8.4 (Implicit Commit DDL)
- **`Capabilities`**: `TransactionalDDL = false`, `AutoCommitDDL = true`, `InteractiveTx = true` (para DML/revisões), `SupportsSchemas = true` (sinônimo de `DATABASE`), `SupportsForeignKeys = true`, `SupportsStandardIndexes = true`, `PersistentConnection = true`.
- **`Locker`**: usa `SELECT GET_LOCK(?, ?)` na `AuxConn` dedicada.
- **`Executor` + Recuperação**: como cada DDL faz implicit commit, o executor roda em modo `TxModeNone` gravando `partial_hashes` e `applied` em `atlas_schema_revisions` **antes e depois** de cada statement (`REQ-MIG-004`). Se o statement 3/5 falhar, os statements 1–2 já estão commitados e `applied=2` permite retomada determinística a partir do statement 3 em outra máquina sem arquivo local.
- **`pkg/schema` Extensions**: `table.Extensions["mysql.engine"] = "InnoDB"`, `table.Extensions["mysql.charset"] = "utf8mb4"`, `table.Extensions["mysql.collate"] = "utf8mb4_0900_ai_ci"`. **Zero alteração no core.**

### Caso B: SQL Server (MSSQL)
- **`Capabilities`**: `TransactionalDDL = true`, `AutoCommitDDL = false`, `InteractiveTx = true`, `SupportsSchemas = true` (`dbo`, etc.), `SupportsForeignKeys = true`, `SupportsStandardIndexes = true`, `PersistentConnection = true`.
- **`Locker`**: `EXEC sp_getapplock @Resource=..., @LockMode='Exclusive', @LockOwner='Session'` na `AuxConn`.
- **`pkg/schema` Extensions**: `index.Extensions["mssql.clustered"] = true`, `column.Extensions["mssql.identity"] = {seed: 1, inc: 1}`, `table.Extensions["mssql.filegroup"] = "PRIMARY"`, `schema.CustomObjects` para `SYNONYM` e `DEFAULT` nomeados. **Zero alteração no core.**

### Caso C: ClickHouse (Sem Transação em DDL, Sem FKs, Sem Índices B-tree Comuns)
- **`Capabilities`**: `TransactionalDDL = false`, `AutoCommitDDL = true`, `InteractiveTx = false`, `AtomicBatch = false`, `SupportsSchemas = true` (`DATABASE`), `SupportsForeignKeys = false`, `SupportsStandardIndexes = false`, `PersistentConnection = false` (HTTP) ou `true` (Native TCP).
- **`Locker`**: `Strategy.Lock = "remote-lease"` (tabela de lease ou ZooKeeper/ClickHouse Keeper).
- **`pkg/schema` Extensions**: `table.Extensions["clickhouse.engine"] = "MergeTree"`, `table.Extensions["clickhouse.order_by"] = ["tenant_id", "ts"]`, `table.Extensions["clickhouse.partition_by"] = "toYYYYMM(ts)"`, `table.Extensions["clickhouse.ttl"] = "ts + INTERVAL 90 DAY"`, `schema.CustomObjects` para `DICTIONARY` e `PROJECTION`.
- **Validação**: o motor `pkg/diff` não tenta gerar `FOREIGN KEY` nem `CREATE INDEX` B-tree quando `SupportsForeignKeys == false` e `SupportsStandardIndexes == false`, delegando o rendering específico a `DiffHooks`. **Zero alteração no core.**
