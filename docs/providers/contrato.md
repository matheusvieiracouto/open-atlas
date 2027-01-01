# Contrato de Provedores (`docs/providers/contrato.md`)

## 1. Separação em 4 Eixos (Família SQLite e Todos os Provedores)

Para evitar acoplamento entre sintaxe SQL e capacidades operacionais (ex.: SQLite local vs. Cloudflare D1 vs. libSQL vs. Turso Database vs. MySQL/MariaDB vs. SQL Server vs. ClickHouse), todo provedor é composto por **4 eixos ortogonais**:

1. **`Dialect`**: gramática SQL, tipos de dados, normalização, regras de diff (`DiffHooks`) e renderização de DDL (`PlanRenderer`) (ex.: `sqlite`, `postgres`, futuros `mysql`, `sqlserver`, `clickhouse`).
2. **`Engine`**: motor concreto e versão (`sqlite 3.54.1`, `libsql/sqld`, `turso-db`, `cloudflare-d1`, `postgres 15..19`), com `Capabilities` explícitas (nunca assumindo DDL transacional, schemas, FKs, índices padrão ou conexão persistente).
3. **`Transport`**: camada de comunicação (`local-file`, `tcp`, `unix-socket`, `hrana-http-ws`, `d1-http-rest`, `turso-http-ffi`).
4. **`Strategy`**: políticas executáveis de transação (`interactive-tx` | `batch-atomic` | `auto-commit-ddl` | `non-tx`), lock (`begin-immediate` | `pg-advisory` | `remote-lease` | `none`), backup (`vacuum-into-online-api` | `time-travel-bookmark` | `pitr` | `external`), rebuild (`sqlite-12-step` | `blocked-if-fk-cascade` | `native-alter`) e recuperação (`online-backup-restore` | `pg-reconcile-and-drop-invalid` | `db-only-resume` | `pitr-manual`).

## 2. Grafo de Pacotes Acíclico e Dono Único de `GeneratePlan`

O grafo de imports é estritamente acíclico e validado por compilação desde o PR-0:

`pkg/schema` -> `pkg/plan` -> `pkg/provider` -> `pkg/diff` -> `pkg/executor`

- **Dono único de `GeneratePlan`**: **`pkg/diff.GeneratePlan`** é o único ponto de criação e selagem (`PlanHash`) de `*plan.ExecutionPlan`. Provedores implementam `DiffHooks` (normalização) e `PlanRenderer` (tradução de `[]plan.Change` para `[]plan.PlanGroup`), nunca `Dialect.Diff` ou `Dialect.GeneratePlan`.
- **Extensibilidade de `pkg/schema` para bancos futuros** (ver [`docs/providers/futuros.md`](futuros.md)): `schema.Realm`, `schema.Schema`, `schema.Table`, `schema.Column` e `schema.Index` possuem `Extensions map[string]any` (com registro via `schema.RegisterExtensionCodec`) e `CustomObjects []schema.CustomObject`, permitindo MySQL, MariaDB, SQL Server e ClickHouse sem alterar o núcleo.
- **Fonte canônica de código**: os arquivos compiláveis em `pkg/schema/schema.go`, `pkg/plan/plan.go`, `pkg/provider/provider.go` e `pkg/diff/diff.go` são a definição autoritativa de todas as structs, interfaces e erros sentinela.

## 3. Resumo das Interfaces Normativas (`pkg/provider`) — REQ-PRV-001

- `Provider`: `Name() string`, `Dialect() string`, `DiffHooks() DiffHooks`, `PlanRenderer() PlanRenderer`, `Open(ctx, dsn, opts) (Session, error)`.
- `Session`: `Identity(ctx)`, `Inspector()`, `Executor()`, `Locker()`, `BackupProvider()`, `RevisionStore()`, `LockOwnerConnID() string`, `Close(ctx) error`.
- `Inspector`: `InspectRealm(ctx, opts)`, `InspectSchema(ctx, name, opts)`, `IsEmptyForDev(ctx) (bool, error)`.
- `Locker`: `Acquire(ctx, name, timeout) (UnlockFunc, error)`, `ProbeActiveLock(ctx, key) (bool, UnlockFunc, error)`.
- `TxHandle`: `Exec(ctx, sql, args...)`, `QueryRow(ctx, sql, args...) RowScanner`, `Commit(ctx)`, `Rollback(ctx)`.
- `Executor`: `BeginAtomic(ctx)`, `ExecNonTx(ctx, sql, args...)`, `ExecuteTypedOp(ctx, tx, op, state)`, `DiscardMigrationConn() error`.
- `BackupProvider`: `PreflightDiskSpace(ctx, multiplier)`, `CreateBackup(ctx, destPath, planHash)`, `Restore(ctx, manifestPath)`.
- `RevisionStore`: `EnsureTable(ctx, tx)`, `ListRevisions(ctx)`, `RecordApplied(ctx, tx, rev)`, `RecordInProgress(ctx, rev)`, `RecordStepApplied(ctx, version, applied, stmtHash, elapsedNS)`, `RecordFailure(ctx, rev)`.
- `DiffHooks`: `NormalizeType(raw)`, `NormalizeDefault(expr)`, `NeedsTableRebuild(from, to, caps)`.
- `PlanRenderer`: `RenderGroups(ctx, req) ([]plan.PlanGroup, error)`.

## 4. Prova de Design com Dois Provedores Fake no G1 — REQ-PRV-002

Para provar que a arquitetura em 4 eixos não assume implicitamente SQLite local nem DDL transacional, o Gate 1 implementa dois provedores fake em `pkg/provider/fake`:

1. **`RestrictedBatchProvider` (estilo Cloudflare D1)**:
   - `TransactionalDDL=false`, `InteractiveTx=false`, `AtomicBatch=true`, `LocalFile=false`, `SupportsVacuumInto=false`, `SupportsLockFile=false`, `SupportsForeignKeyOff=false`, `PersistentConnection=false`.
   - `BeginAtomic` acumula statements e envia atomicamente em `Commit`; `BackupProvider()` é `nil`; bloqueia rebuild quando há FK `ON DELETE CASCADE` (`ErrRebuildBlockedByCascade`).
2. **`AutoCommitDDLProvider` (estilo MySQL / MariaDB)**:
   - `TransactionalDDL=false`, `AutoCommitDDL=true`, `InteractiveTx=true`, `LocalFile=false`, `SupportsSchemas=true`, `SupportsForeignKeys=true`, `SupportsStandardIndexes=true`, `PersistentConnection=true`.
   - Cada DDL faz commit implícito imediato (mesmo dentro de transação). Prova falha no meio de uma migration multi-statement e retomada determinística **100% DB-Only** (usando apenas `atlas_schema_revisions` gravada antes/depois de cada statement, sem arquivo local).

## 5. Schema de `.stratum/approvals.json` (Anti-Clone — REQ-PLN-006)

```json
{
  "schema_version": "1",
  "approvals": [
    {
      "plan_hash": "sha256:...",
      "database_id": "...",
      "machine_id": "...",
      "approved_by": "os_user",
      "approved_at": "2026-12-29T13:00:00Z",
      "expires_at": "2026-12-30T13:00:00Z",
      "note": "optional human note",
      "signature": "hmac-sha256:..."
    }
  ]
}
```

- `.stratum/` e `.stratum/approvals.json` ficam no `.gitignore`.
- `signature` é calculada com chave local externa (`os.UserConfigDir()/stratum/local_approval.key`, `0600`), garantindo que clonar o repositório **nunca** traz uma aprovação válida; arquivos rastreados no Git são recusados (`ErrApprovalGitTracked`).

## 6. Requisitos Normativos
- **REQ-PRV-001**: Implementar todas as interfaces de `pkg/provider` (compiláveis desde o PR-0), com provas de contrato em SQLite real e PostgreSQL 15/19 reais no G1.
- **REQ-PRV-002**: Implementar `RestrictedBatchProvider` e `AutoCommitDDLProvider` em `pkg/provider/fake` no G1, provando os 4 eixos e retomada DB-Only após falha no meio de DDL com auto-commit.
