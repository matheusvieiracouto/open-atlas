# Spec: Executor, AtomicTx, Cleanup e Recuperação (`executor-recuperacao`)

## 1. Objetivo
Definir a orquestração de execução (`pkg/executor`), garantia de atomicidade (`AtomicTx`), gerenciamento de timeouts, limpeza resiliente a cancelamento (`Cleanup`) e recuperação DB-Only dos modos de falha críticos — cobrindo `migrate apply`, provedores `AutoCommitDDL`, retomada em outra máquina sem arquivo local e `schema apply` (sem tabela de revisões).

## 2. Escopo e Não-Escopo
- **Escopo**: ciclo de vida de `Session`, aquisição e posse de locks, execução transacional e multi-grupo, tratamento de cancelamento de contexto e reconciliação pós-falha.
- **Não-Escopo**: detalhes de sintaxe DDL específicos de cada dialeto (definidos em `docs/providers/`).

## 3. Requisitos Normativos

- **REQ-EXE-001 (`AtomicTx`)**: Em provedores com DDL transacional (`Capabilities.TransactionalDDL == true` e `AutoCommitDDL == false`, como SQLite e PostgreSQL), o DDL da migração e a gravação do registro em `atlas_schema_revisions` ocorrem no **mesmo `COMMIT`** atômico. Isso elimina o estado de *split-brain* onde o DDL é aplicado mas a revisão não é gravada (provado em POC 8 Parte B).
- **REQ-EXE-002 (Modos de falha no `COMMIT`)**: Tratar explicitamente os dois modos de falha críticos no encerramento da transação:
  - **Queda após o `COMMIT` (`FM-EXE-01`)**: o processo morre após o banco concluir o `COMMIT`, mas antes da CLI encerrar. Na próxima execução (mesmo em outra máquina), `atlas_schema_revisions` já contém a revisão confirmada e o executor apenas reporta o estado atualizado sem reaplicar.
  - **Conexão perdida durante o `COMMIT` (`FM-EXE-02`)**: o cliente recebe erro de rede/EOF (como `unexpected EOF` provado na POC 8 Parte B), sem saber se o servidor confirmou ou reverteu. O executor **não** retenta cegamente: reconecta, consulta `atlas_schema_revisions` (e, no PG, `pg_stat_activity` para confirmar que o backend anterior terminou) e reconcilia de forma idempotente antes de reportar sucesso ou falha real.
- **REQ-EXE-003 (Conexões, donos de lock e ordem)**: Cada `Session` separa explicitamente:
  - `MigrationConn`: conexão fixada (`*sql.Conn` / `*pgx.Conn`) que detém a transação `AtomicTx` (e, no SQLite, o lock `BEGIN IMMEDIATE` e o authorizer bloqueando `SQLITE_ATTACH`).
  - `AuxConn`: conexão separada sem authorizer para backup (`VACUUM INTO ?` no SQLite), verificação de estado e lock de coordenação (no PostgreSQL, **`AuxConn`** (`"aux-conn"`) detém o `pg_advisory_lock` de sessão; nunca por pooler em modo `transaction`).
  - A ordem obrigatória no SQLite é: (1) ajustar `PRAGMA foreign_keys = OFF` **fora** da transação em `MigrationConn` + reler confirmando `0`; (2) `BEGIN IMMEDIATE` em `MigrationConn` (bloqueia escritores); (3) `VACUUM INTO ?` em `AuxConn`; (4) `fk_before` **dentro** da transação; (5) DDL/rebuild + verificação de conteúdo esperado via hash tipado (`typeof()` + valor) + `fk_after`; (6) atualizar `atlas_schema_revisions` + `COMMIT`; (7) restaurar `PRAGMA foreign_keys` via operação tipada `OpRestoreSetting`.
- **REQ-EXE-004 (`Cleanup` resiliente a cancelamento)**: Todo cleanup de sessão (`ROLLBACK`, `OpRestoreSetting`, liberação de advisory lock) executa com `context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)` (provado em POC 4). Se o cleanup falhar ou expirar, o executor **marca a conexão como contaminada e a fecha/descarta** — nunca a devolve ao pool.
- **REQ-EXE-005 (`statement_timeout` em índices concorrentes PG)**: Por padrão, operações `CREATE INDEX CONCURRENTLY`, `DROP INDEX CONCURRENTLY` e `REPACK (CONCURRENTLY)` **não** herdam `statement_timeout` curto; o executor zera ou aplica timeout dedicado (`concurrent_index_timeout`, default `0`/ilimitado) apenas durante a operação e restaura o valor original via `OpRestoreSetting` (provado em POC 8 Parte C: `1ms` aborta com `SQLSTATE 57014`, `0` conclui `indisvalid=true`).
- **REQ-EXE-006 (Separação de `ADD VALUE` em PG 15–16 e `AutoCommitDDL` / Non-Tx)**:
  - Quando `ALTER TYPE ... ADD VALUE` precisa rodar em grupo separado (PG 15–16) ou quando o provedor declara `Capabilities.AutoCommitDDL == true` (ex.: MySQL/MariaDB ou `TxModeNone`), cada statement fora de transação segue o protocolo de checkpoint DB-Only em `atlas_schema_revisions` (`REQ-MIG-004`): grava `error="stratum:in_progress"` e `error_stmt` **antes** do statement e atualiza `applied` + `partial_hashes` **imediatamente depois**.
  - A retomada funciona em qualquer máquina sem depender de arquivos locais (testado no G1 com o fake provider `AutoCommitDDLProvider`).
- **REQ-EXE-007 (Recuperação de índice concorrente inválido PG e retomada de `schema apply` sem revisões)**:
  - Se `CREATE [UNIQUE] INDEX CONCURRENTLY` falhar (ex.: chave duplicada, POC 8 Parte A), o executor inspeciona `pg_index` (`indisvalid = false`), bloqueia novas migrações até limpeza e oferece/executa limpeza segura via `DROP INDEX CONCURRENTLY IF EXISTS`.
  - **Retomada de `schema apply` (que não usa `atlas_schema_revisions`)**: como `schema apply` é declarativo e não cria tabela de revisões, uma queda no meio de um plano multi-grupo (ou em banco `AutoCommitDDL`) é recuperada de forma 100% DB-Only em qualquer máquina:
    1. Re-inspeciona o banco alvo vivo (`Inspect`);
    2. Detecta artefatos intermediários inválidos no próprio banco (tabelas `__stratum_new_*` órfãs no SQLite, índices `indisvalid = false` no PostgreSQL): se existirem, **bloqueia** e exige/executa limpeza explícita antes de continuar;
    3. Com o banco em estado estrutural íntegro, recalcula o diff entre o estado atual inspecionado (que já contém os statements aplicados antes da queda) e o estado desejado, gerando um novo plano mínimo apenas com o restante pendente.

## 4. Modos de Falha e Mitigações
- **FM-EXE-01**: Queda do processo após `COMMIT` -> mitigado por `AtomicTx` (`REQ-EXE-001`, `REQ-EXE-002`).
- **FM-EXE-02**: Conexão perdida durante `COMMIT` -> mitigado por reconciliação via `atlas_schema_revisions` (POC 8 Parte B).
- **FM-EXE-03**: Cleanup abortado por `ctx.Canceled` devolvendo conexão suja ao pool -> mitigado por `context.WithoutCancel` + descarte de conexão (POC 4).
- **FM-EXE-04**: `CREATE INDEX CONCURRENTLY` interrompido deixando índice inválido -> mitigado por `REQ-EXE-005` e `REQ-EXE-007` (POC 8 Parte A e C).

## 5. Testes Obrigatórios
- `TestExecutor_AtomicTxCommitAndRollback` (G3 SQLite, G5 PG)
- `TestExecutor_AutoCommitDDLMidFailureAndDBOnlyResume` (G1 fake `AutoCommitDDLProvider`)
- `TestExecutor_SchemaApplyResumeWithoutRevisions` (G4b)
- `TestExecutor_CrashDuringCommitReconciliation` (G7; provado em POC 8)
- `TestExecutor_CleanupWithCanceledContextDiscardsOnFail` (G1; provado em POC 4)
- `TestExecutor_PGConcurrentIndexTimeoutAndInvalidRecovery` (G5/G7; provado em POC 8)
- `TestExecutor_PGAddValueSplitWarningAndResume` (G6)

## G1.3 (Regras Gerais de Execução e Compatibilidade Atlas CE)
- **Contrato de `Locker.Acquire(ctx, name, timeout)`**: `timeout < 0` retorna erro; `timeout == 0` executa tentativa imediata não bloqueante (nunca trava indefinidamente); `timeout > 0` aguarda até o prazo ou cancelamento de `ctx`.
- **Padrão atômico**: DDL transacional executa DDL + `RecordApplied` na mesma transação via `executor.ApplyAtomicWithCheckpoint`.
- **Falha de resultado desconhecido (`ApplyNonTxWithResume`)**: `stratum:in_progress` só é limpo via `RecordFailure` quando o banco rejeitou explicitamente o comando (`*pgconn.PgError`, erro SQL SQLite ou `ErrDefiniteDBReject`). Em quedas de rede (`io.ErrUnexpectedEOF`), timeout, cancelamento ou erro desconhecido, `stratum:in_progress` é preservado e o erro retornado é `ErrAmbiguousStep`. Erros de `RecordFailure` são sempre propagados com `errors.Join`.
- **Allowlist de prova de catálogo (`CanProveStatement`)**: na retomada de `stratum:in_progress`, somente comandos únicos simples (`CREATE TABLE` sem `AS SELECT`, `CREATE [UNIQUE] INDEX`, `CREATE VIEW` sem CTE mutável) podem consultar `prove`; todos os demais (`WITH`, múltiplos comandos `;`, `CREATE TABLE AS`, `CALL`, `setval`, `TRUNCATE`, `COPY`, `DO`, DML) param com `ErrAmbiguousStep`.
- **Compatibilidade bidirecional com Atlas CE**: `partial_hashes` usa um único `sha256.New()` acumulativo sobre os textos dos comandos (`"h1:" + base64(sum)`), e `Revision.Hash` armazena o hash base64 do arquivo de `atlas.sum`.

## Interoperabilidade com Atlas CE e risco de `stratum:in_progress` (Parte A5)

- **Tipos de revisão compatíveis com Atlas CE (`sql/migrate`)**:
  - `1` (`RevisionTypeBaseline`): baseline — satisfaz a própria versão e todas as versões anteriores.
  - `2` (`RevisionTypeExecute`): execução normal.
  - `4` (`RevisionTypeResolved`): marcada manualmente via `atlas migrate set` — tratada como concluída.
  - `6` (`RevisionTypeExecute | RevisionTypeResolved`): execução parcial/falha resolvida manualmente via `atlas migrate set` — tratada como concluída.
- **Schema da tabela de revisões no PostgreSQL**:
  - Por padrão, quando a URL não fixa `search_path`, a tabela vive em `atlas_schema_revisions.atlas_schema_revisions` (mesmo padrão do Atlas CE).
  - Quando a URL fixa `search_path=<schema>`, a tabela vive em `<schema>.atlas_schema_revisions`.
  - Pode ser sobrescrito via `OpenOptions.RevisionsSchema`.
- **Risco ao continuar no Atlas CE após queda do Stratum em `stratum:in_progress`**:
  - Durante um comando verdadeiramente não transacional (`CONCURRENTLY`, `VACUUM`, `CALL`, `DO`, `PRAGMA`), o Stratum grava `error = 'stratum:in_progress'` antes de executar.
  - Se o Stratum cair no meio desse comando e o operador rodar `atlas migrate apply` diretamente no mesmo banco **sem inspecionar primeiro**, o Atlas CE enxergará apenas uma revisão parcialmente aplicada com erro (`applied < total`, `error != NULL`) e **tentará reexecutar o statement que estava em andamento**, o que pode duplicar efeitos de comandos não idempotentes (`CALL`, `DO`) ou colidir com índices `INVALID` deixados por `CREATE INDEX CONCURRENTLY`.
  - **Regra operacional**: antes de alternar para o Atlas CE após uma queda em `stratum:in_progress`, verifique o catálogo/efeito do statement registrado em `error_stmt` e, se já tiver surtido efeito (ou após limpar índice `INVALID`), resolva explicitamente com `atlas migrate set` ou finalize a recuperação pelo próprio Stratum.
