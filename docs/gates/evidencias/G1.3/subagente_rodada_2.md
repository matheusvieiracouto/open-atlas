Caso concreto encontrado: **perda silenciosa do tempo acumulado de execução (`execution_time`) em migrações não transacionais com múltiplos passos** (afeta SQLite e PostgreSQL).

- **Arquivos e linhas exatos:**
  - `pkg/executor/executor.go:422-436` — `ApplyNonTxWithResumeHash` chama `rs.RecordInProgress` no início de cada iteração `i` sem definir `ExecutionTimeNS` (valor zero: `0`), e depois chama `rs.RecordStepApplied(ctx, version, i+1, stepHash, time.Since(t0).Nanoseconds())` na linha `457`.
  - `pkg/provider/sqlite/sqlite.go:1008-1023` (linha `1017`) — `ON CONFLICT(version) DO UPDATE SET ... execution_time=excluded.execution_time, ...` sobrescreve o `execution_time` acumulado com `0`. Contrastando com `RecordStepApplied` (linhas `1053` e `1069`), que faz `execution_time = execution_time + ?`.
  - `pkg/provider/postgres/postgres.go:1063-1078` (linha `1072`) — mesmo `ON CONFLICT (version) DO UPDATE SET ... execution_time=excluded.execution_time, ...` sobrescrevendo o `execution_time` acumulado com `0`. Contrastando com `RecordStepApplied` (linha `1093`), que faz `execution_time = execution_time + $3`.

- **Entrada/cenário mínimo que dispara:**
  - Qualquer chamada a `ApplyNonTxWithResume` / `ApplyNonTxWithResumeHash` (ou sequência `RecordInProgress` → `ExecNonTx` → `RecordStepApplied`) com `len(stmts) >= 2`, ex.:
    1. `CREATE TABLE t1 (id INTEGER PRIMARY KEY);` (100 ms)
    2. `CREATE TABLE t2 (id INTEGER PRIMARY KEY);` (100 ms)
    3. `CREATE TABLE t3 (id INTEGER PRIMARY KEY);` (100 ms)

- **O que a ferramenta faz hoje (reproduzido em `/tmp/stratum_repro` com `sqlite.New().Open(ctx, ":memory:", ...)` e `/home/spark/.local/go/bin/go run .`):**
  ```text
  After step 1: applied=1 total=3 execution_time_ns=100000000 (expected 100000000)
  After step 2: applied=2 total=3 execution_time_ns=100000000 (expected 200000000)
  After step 3: applied=3 total=3 execution_time_ns=100000000 (expected 300000000)
  ```
  Ao contrário de `applied` e `partial_hashes` (que são omitidos da cláusula `DO UPDATE SET` de `RecordInProgress`), `execution_time` é zerado a cada novo passo `i >= 1`.

- **Informação perdida:**
  - A coluna `atlas_schema_revisions.execution_time` aceita a migração e conclui sem erro (`error = NULL`), mas **perde o tempo de execução de todos os passos anteriores ao último** (ou de todos os passos anteriores antes de uma falha/retomada). O valor final armazenado corresponde apenas à duração do último passo executado.

- **Subsistemas verificados nesta análise (sem alteração no repositório; `git status -s` vazio):**
  - `pkg/schema/schema.go`
  - `pkg/diff/diff.go`, `pkg/diff/engine.go` (incluindo `Compare`, `normalizeRealm`, `applyChangesToCopy`, `GeneratePlan`, `indexIndexes`/`indexFKs`/`indexTriggers`)
  - `pkg/executor/executor.go` (`ApplyAtomicWithCheckpoint`, `ApplyNonTxWithResumeHash`, `CanProveStatement`, `scanStatementShape`, `isDefiniteDBReject`)
  - `pkg/provider/sqlite/sqlite.go`, `pkg/provider/sqlite/roundtrip.go`, `pkg/provider/sqlite/fileid_unix.go`, `pkg/provider/sqlite/flock_unix.go`
  - `pkg/provider/postgres/postgres.go`, `pkg/provider/postgres/json.go`
  - `pkg/sqlcheck/sqlcheck.go`
  - `pkg/plan/plan.go`, `pkg/plan/hash.go`, `pkg/plan/approval.go`
  - `pkg/secret/secret.go`
  - `pkg/cli/cli.go`
  - `pkg/provider/provider.go`, `pkg/provider/registry.go`

- **Observação:** Não foi encontrado caso de comando repetido nos caminhos inspecionados (no `executor`, a retomada de `stratum:in_progress` exige `CanProveStatement` + prova de catálogo positiva para avançar sem reexecutar, e caso contrário aborta com `ErrAmbiguousStep`).

UNVERIFIED / GAPS: O mesmo bug de `RecordInProgress` foi confirmado por leitura de código em `pkg/provider/postgres/postgres.go:1072`, mas não foi executado contra uma instância real de PostgreSQL (reproduzido apenas contra SQLite `:memory:`).
