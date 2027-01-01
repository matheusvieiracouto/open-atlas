Encontrei **3 casos concretos** em que a ferramenta aceita a entrada sem erro e sem marcá-la como `UnsupportedObject`, mas **perde informação silenciosamente**. Não encontrei nenhum caso concreto de **repetição de comando** (o fluxo de retomada em `pkg/executor/executor.go` e os stores de revisão em `sqlite`/`postgres` preservam `applied` e `partial_hashes` e só avançam mediante prova explícita de catálogo quando em `stratum:in_progress`).

*(Nota: nenhum arquivo foi alterado em `/working_dir/c_5a8c98ff84de093d/stratum`. O binário `go` não está disponível neste ambiente, portanto a análise e a verificação foram feitas por inspeção estática exata.)*

---

### Caso 1 — Flags `--config` / `-c` duplicadas descartam silenciosamente todos os arquivos após o primeiro
- **Arquivos e linhas**: `pkg/cli/cli.go:104-120`, `pkg/cli/cli.go:123-131` e `pkg/cli/cli.go:185-201`.
- **Entrada/cenário mínimo**:
  ```go
  cli.Run([]string{"--config", "good.hcl", "--config", "bad.hcl"}, stdout, stderr)
  ```
  onde `good.hcl` é um arquivo válido/vazio e `bad.hcl` contém `data "remote_dir" "x" {}`.
- **O que a ferramenta faz hoje**: O laço de validação (linhas 104–120) aceita ambas as ocorrências de `--config` / `-c` sem erro de flag duplicada. Na linha 123, `flagValue(args, "--config", "-c")` percorre `args` do início e **retorna apenas a primeira ocorrência** (`good.hcl`, linhas 185–201). `ValidateConfigText` analisa somente `good.hcl` e `Run` retorna `0` (`ExitOK`).
- **Informação perdida**: Todos os arquivos de configuração passados em ocorrências subsequentes de `--config` / `-c` são ignorados silenciosamente (inclusive pulando a rejeição de blocos `data "remote_dir"` proibidos).

---

### Caso 2 — `cloneRealm` converte inteiros > 2⁵³ em `float64` via JSON e apaga diferenças no diff
- **Arquivos e linhas**: `pkg/diff/engine.go:400-413` (`cloneRealm`), `pkg/diff/engine.go:48-55` (`normalizeRealm`), `pkg/diff/engine.go:384-395` (rede de segurança) e `pkg/schema/schema.go:54,70,92,106,147,180,190` (`Extensions map[string]any`).
- **Entrada/cenário mínimo**: Comparar dois `schema.Realm` idênticos exceto por um valor `int64` em `Extensions`, por exemplo:
  - `from`: `Extensions: map[string]any{"max_id": int64(9007199254740992)}` (`2^53`)
  - `to`: `Extensions: map[string]any{"max_id": int64(9007199254740993)}` (`2^53 + 1`)
  (aplicável em `Extensions` de `Table`, `Column`, `Index`, `View`, etc.).
- **O que a ferramenta faz hoje**: `normalizeRealm` chama `cloneRealm`, que serializa o `Realm` com `json.Marshal` e desserializa com `json.Unmarshal` para um novo `schema.Realm` (linhas 404–411). Em Go, qualquer número dentro de `map[string]any` vira `float64` no `json.Unmarshal`.
- **Informação perdida**: Os bits de precisão acima de 53 bits são truncados silenciosamente em ambos os lados. `9007199254740992` e `9007199254740993` viram o mesmo `float64(9007199254740992)`, então `Compare` retorna `nil` (nenhuma mudança) e a própria rede de segurança `equalNoPos(normSim, normTo)` (linha 392) passa porque compara os dois clones já truncados.

---

### Caso 3 — `postgres.hooks.NormalizeType` converte tipos customizados/qualificados para minúsculas e perde distinção de case
- **Arquivos e linhas**: `pkg/provider/postgres/postgres.go:90-92`, `pkg/diff/engine.go:429-437` e `pkg/sqlcheck/sqlcheck.go:248-250`.
- **Entrada/cenário mínimo**: `Compare` no provedor PostgreSQL entre uma coluna com `Type: "public.MyType"` e outra com `Type: "public.mytype"` (note que `sqlcheck.ValidateTypeForDialect("postgres", ...)` aceita tipos qualificados `schema.type` pela regex `reQualifiedType` em `pkg/sqlcheck/sqlcheck.go:180,248-250`).
- **O que a ferramenta faz hoje**: `normalizeRealm` aplica `hooks.NormalizeType`, implementado no PostgreSQL como `strings.ToLower(strings.TrimSpace(raw))` (`pkg/provider/postgres/postgres.go:90-92`), sem distinguir palavras-chave de tipos nativos de identificadores de tipos qualificados/customizados.
- **Informação perdida**: O case original de tipos qualificados/customizados é descartado na normalização; `Compare` trata `public.MyType` e `public.mytype` como iguais e não emite alteração (e `equalNoPos(normSim, normTo)` também passa porque ambos já foram normalizados em minúsculas).

---

### Subsistemas e caminhos verificados
- `pkg/schema/schema.go` (AST completo e campos `Extensions map[string]any`).
- `pkg/diff/diff.go`, `pkg/diff/engine.go` (`Compare`, `GeneratePlan`, `normalizeRealm`, `cloneRealm`, `applyChangesToCopy`, `columnModified`, `index*`, `firstDiffPath`, `canonicalJSON`).
- `pkg/provider/sqlite/sqlite.go` e `pkg/provider/sqlite/roundtrip.go` (`Open`, `parseSQLiteDSN`, `InspectSchema`, `inspectTableLocked`, `verifyTableRoundTrip`, `tokenizeSQLite`, `canonicalizeCreateTableTokens`, `captureTableCatalogSigQ`, `buildCreateTableSQL`, `formatColDef`, `Acquire`, `RevisionStore`).
- `pkg/provider/postgres/postgres.go` e `pkg/provider/postgres/json.go` (`Open`, `hooks.NormalizeType`, `buildCreateTableSQL`, `formatColDef`, `InspectRealm`, `InspectSchema`, `IsEmptyForDev`, `Acquire`, `RevisionStore`).
- `pkg/provider/provider.go`, `pkg/provider/registry.go`, `pkg/provider/fake/fake.go`, `pkg/provider/conformance/conformance.go`.
- `pkg/executor/executor.go` (`StatementHasher`, `isDefiniteDBReject`, `scanStatementShape`, `CanProveStatement`, `ApplyAtomicWithCheckpoint`, `ApplyNonTxWithResumeHash`).
- `pkg/sqlcheck/sqlcheck.go` (`ValidateTypeForDialect`, `ValidateDefault`, `ValidateExpr`, `scanBasicSafety`, `checkForbiddenKeywords`).
- `pkg/plan/plan.go`, `pkg/plan/hash.go`, `pkg/plan/approval.go`.
- `pkg/cli/cli.go` (`Run`, `runErr`, `ValidateConfigText`, `flagValue`, `isKnownFlag`, `flagTakesValue`).
- `pkg/secret/secret.go` (`Redactor`, `Resolve`, `ValidateCLIFlagsWithRedactor`, `checkRemoteURLSecret`).
- Testes de regressão existentes: `pkg/diff/r1_regression_test.go`, `pkg/provider/sqlite/r1_regression_test.go`, `pkg/provider/postgres/r1_regression_test.go`.

UNVERIFIED / GAPS: O comando `go` não está instalado neste contêiner, então não foi possível executar `go test` ou rodar um binário de reprodução em Go; todos os casos foram confirmados por rastreamento estático linha a linha.
