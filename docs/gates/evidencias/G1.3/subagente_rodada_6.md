Não encontrei nenhum caso concreto em que a ferramenta aceite uma entrada e **silenciosamente perca informação** ou **repita um comando** após leitura integral dos arquivos Go de produção do repositório `/working_dir/c_5a8c98ff84de093d/stratum`.

Nenhum arquivo dentro do repositório foi modificado ou criado.

### Subsistemas e caminhos verificados

- **`pkg/diff/`** (`diff.go`, `engine.go`):
  - `Compare` (linhas 33–399): recusa `ToState == nil` (`ErrDestructiveBlocked`) e qualquer `UnsupportedObject` (`checkUnsupported`), normaliza `from`/`to`, emite `plan.Change`, e ao final sempre aplica as mudanças a uma cópia de `normFrom` (`applyChangesToCopy`), renormaliza e exige `equalNoPos(normSim, normTo)` — qualquer diferença residual falha fechado com `ErrUnhandledDifference`.
  - `normalizeRealm` / `cloneRealm` (linhas 401–463): usa `json.Marshal` + `dec.UseNumber()` e `plan.HashState` (que valida UTF-8). Ordenação canônica de colunas/índices/FKs/checks/triggers evita falso mismatch de ordem sem omitir elementos.
  - `indexIndexes` / `indexFKs` / `indexTriggers` (linhas 924–970): indexa itens sem nome ou com nome duplicado por `def:` + JSON canônico; divergências de contagem/definição são capturadas pela rede de segurança `equalNoPos`.
  - `firstDiffPath` (linhas 723–798): ignora apenas `Pos` e trata slice/map vazio igual a `nil`.

- **`pkg/provider/sqlite/`** (`sqlite.go`, `roundtrip.go`, `flock_unix.go`, `fileid_unix.go`):
  - `InspectRealm` / `InspectSchema` / `inspectTableLocked` (`sqlite.go:502–737`): marca `view`, `trigger`, `index` explícito, `virtual_table`, `foreign_key` e `generated_column` como `UnsupportedObject`.
  - `verifyTableRoundTrip` (`roundtrip.go:280–325`): exige equivalência de tokens entre o `CREATE TABLE` original e o SQL gerado (`tokenizeSQLite` + `canonicalizeCreateTableTokens`) e equivalência de catálogo em `:memory:` (`table_list`, `table_xinfo`, `index_list`, `index_xinfo`, `foreign_key_list`).
  - `buildCreateTableSQL` / `formatColDef` (`sqlite.go:252–338`): falha fechado (`ErrUnsupportedObject`) se qualquer atributo não suportado (FKs, CHECKs, índices, triggers, comentários, extensões, partições, RLS, collation, identity) estiver populado.
  - `RecordApplied`, `RecordInProgress`, `RecordStepApplied`, `RecordFailure` (`sqlite.go:971–1096`): `ON CONFLICT` em `RecordInProgress` preserva `applied` e `partial_hashes`; `RecordStepApplied` limpa `partial_hashes`/`error`/`error_stmt` apenas quando `applied >= total`.
  - `Acquire` / `acquireOSLock` (`sqlite.go:758–807`, `flock_unix.go:23–69`): usa `(dev, ino)` em `fileLockKey` e nunca faz unlink do lockfile.

- **`pkg/provider/postgres/`** (`postgres.go`, `json.go`):
  - `NormalizeType` (`postgres.go:90–111`): preserva case dentro de aspas duplas e só faz lowercase fora de aspas.
  - `buildCreateTableSQL` / `formatColDef` (`postgres.go:191–263`): falha fechado em qualquer atributo não suportado.
  - `InspectSchema` (`postgres.go:415–802`): usa allowlist explícita sobre `pg_class`, `pg_attribute`, `pg_constraint` (todos os `contype`, aceitando apenas `p` e o `n` padrão validado/herdável), `pg_index`, `pg_inherits`, `pg_rewrite`, `pg_policy`, `pg_trigger`, `pg_description`, `pg_proc` e `pg_type`.
  - `RecordApplied`, `RecordInProgress`, `RecordStepApplied`, `RecordFailure` (`postgres.go:1043–1151`): `marshalJSONStrings(nil)` retorna `"[]"` (`json.go:9–12`), evitando o caso em que `COALESCE('null'::jsonb, '[]'::jsonb)` no PostgreSQL produziria `[null, "..."]`.

- **`pkg/executor/executor.go`**:
  - `ApplyAtomicWithCheckpoint` (linhas 254–326): checa `r.Applied == len(stmts) && r.Error == ""` com validação de `Total` e `Hash` antes de retornar `nil` (idempotência sem repetição); em estado não limpo, falha fechado com `ErrAmbiguousStep`.
  - `ApplyNonTxWithResumeHash` (linhas 345–462): verifica prefixo cumulativo `partial_hashes` (`h1:` SHA-256 contínuo) para `0..applied-1`. Ao encontrar `StateInProgress`, **nunca** re-executa cegamente: só avança `startIdx++` se `CanProveStatement` permitir e `prove` confirmar no catálogo; caso contrário retorna `ErrAmbiguousStep`. Só limpa `StateInProgress` via `RecordFailure` quando `isDefiniteDBReject(err)` é `true`, e propaga erros de `RecordFailure` via `errors.Join`.

- **`pkg/sqlcheck/sqlcheck.go`**:
  - `ValidateTypeForDialect`, `ValidateDefault`, `ValidateExpr`: apenas validam e retornam erro (`ErrUnsafeSQLFragment`) ou a expressão original com `strings.TrimSpace` — não truncam nem descartam trechos SQL.

- **`pkg/plan/`** (`plan.go`, `hash.go`, `approval.go`):
  - `ComputeHash` / `HashState` (`hash.go:70–132`): validam UTF-8 recursivamente (`validateUTF8Deep`) antes de `json.Marshal`, evitando perda/substituição silenciosa de bytes inválidos.
  - `Approve` / `Verify` (`approval.go:216–316`): fazem append preservando registros existentes e gravam atomicamente via temp file + `Sync` + `Rename`; assinam todos os campos com HMAC-SHA256.

- **`pkg/cli/cli.go`**, **`pkg/secret/secret.go`**, **`pkg/provider/registry.go`**, **`pkg/schema/schema.go`**:
  - CLI rejeita flags desconhecidas, flags duplicadas (normalizando aliases `-c`/`-u`/`-h`), tokens em CLI/DSNs e comandos/URLs cloud (`atlas://`, `login`, `logout`, `whoami`, `registry`, `schema push`, `migrate push`).

### Notas de escopo (não reportadas como bugs)
- `pkg/provider/sqlite/sqlite.go:502` (`InspectRealm`) inspeciona apenas o schema `"main"` e ignora `opts.Schemas`/`opts.Exclude`.
- `pkg/provider/postgres/postgres.go:365` (`InspectRealm`) ignora `opts.Exclude`.
- `pkg/executor/executor.go:206` (`CanProveStatement`): caso a recuperação de `stratum:in_progress` ocorra em `RecordStepApplied` após um `ExecNonTx` bem-sucedido no passo `i`, o estado permanece `stratum:in_progress` no passo `i` — comportamento fail-closed (para com `ErrAmbiguousStep` ou avança se `prove` confirmar), sem repetição cega.

UNVERIFIED / GAPS: Análise feita por inspeção estática completa do código Go de produção (sem execução de PostgreSQL real ou `go test` com serviço externo; os testes de regressão não foram executados). Não foram lidos `pkg/provider/fake/fake.go`, `pkg/provider/conformance/conformance.go` nem arquivos `*_windows.go` e `*_test.go`.
