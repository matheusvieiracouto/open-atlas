Encontrei **2 casos concretos** em que a ferramenta aceita a entrada (sem erro e sem marcar como `UnsupportedObject`) e perde informação silenciosamente. Não encontrei nenhum caso concreto de repetição de comando nos caminhos inspecionados.

---

### Caso 1 — Perda do nome de constraint `NOT NULL` no PostgreSQL 18+

- **Arquivo e linhas:**
  - `pkg/provider/postgres/postgres.go:723` (exclusão explícita em `uRows` na função `InspectSchema`)
  - `pkg/provider/postgres/postgres.go:423-462` (query de colunas em `InspectSchema` não lê `pg_constraint` para `contype = 'n'`)
  - `pkg/schema/schema.go:97-108` (`schema.Column` não possui campo para o nome da constraint `NOT NULL`)
  - `pkg/provider/postgres/postgres.go:252-254` (`formatColDef` renderiza apenas `" NOT NULL"`)
- **Entrada / cenário mínimo:**
  Tabela no PostgreSQL 18+ com constraint `NOT NULL` nomeada e opções padrão:
  ```sql
  CREATE TABLE users (
      id integer PRIMARY KEY,
      email text CONSTRAINT email_nn NOT NULL
  );
  ```
- **O que a ferramenta faz hoje:**
  No PostgreSQL 18+, constraints `NOT NULL` existem em `pg_catalog.pg_constraint` com `contype = 'n'`, `convalidated = true`, `connoinherit = false`, `condeferrable = false`, `condeferred = false` e `conname = 'email_nn'`. Na linha 723:
  ```sql
  AND NOT (con.contype = 'n' AND con.convalidated AND NOT con.connoinherit AND NOT con.condeferrable AND NOT con.condeferred)
  ```
  Essa condição exclui a constraint da lista de `UnsupportedObjects`, portanto a tabela é **aceita** normalmente. Contudo, a consulta de colunas (linhas 423–462) lê apenas `NOT a.attnotnull`, sem consultar `con.conname`, e `formatColDef` (linhas 252–254) emite apenas `NOT NULL`.
- **Informação perdida:**
  O nome da constraint `NOT NULL` (`conname`, no exemplo `email_nn`).

---

### Caso 2 — Perda/colisão de bytes UTF-8 inválidos em `DefaultEngine.Compare`

- **Arquivo e linhas:**
  - `pkg/diff/engine.go:401-416` (`cloneRealm`)
  - `pkg/diff/engine.go:49-56` (`Compare` chama `normalizeRealm`, que chama `cloneRealm` sem validar UTF-8)
  - Contraste: `pkg/diff/engine.go:839-846` (`GeneratePlan` chama `plan.HashState`, que executa `validateUTF8Deep` em `pkg/plan/hash.go:120-125`)
- **Entrada / cenário mínimo:**
  Chamada direta a `diff.NewEngine().Compare(ctx, from, to, hooks, caps)` onde `from` e `to` diferem apenas por bytes UTF-8 inválidos em um campo string (por exemplo, `Comment` ou `Default`: `"\xff"` em `from` vs. `"\xfe"` em `to`).
- **O que a ferramenta faz hoje:**
  `cloneRealm` executa `json.Marshal(r)` seguido de `json.Unmarshal` em `out` sem nenhuma validação prévia de UTF-8. O `encoding/json` da stdlib substitui silenciosamente qualquer sequência de bytes UTF-8 inválida pelo caractere de substituição U+FFFD (`\uFFFD`). Como `from` e `to` passam por `cloneRealm` antes da comparação e da rede de segurança (linhas 385–396), ambas as strings se tornam `"\uFFFD"`, `Compare` aceita as entradas e retorna `changes = nil, err = nil`.
- **Informação perdida:**
  Os bytes originais não-UTF-8 (ambas as sequências distintas colidem em U+FFFD).
- **Escopo:** Afeta apenas chamadas diretas a `Compare`; quando o fluxo passa por `GeneratePlan`, `plan.HashState` rejeita UTF-8 inválido com `plan.ErrInvalidUTF8`.

---

### Subsistemas verificados (sem outros casos confirmados / sem repetição de comandos)

- **`pkg/diff/engine.go`:** `Compare`, `GeneratePlan`, `normalizeRealm`, `applyChangesToCopy`, `columnModified`, `equalNoPos`, `firstDiffPath`, `index*` (incluindo chaves `def:` para índices/FKs/triggers sem nome ou com nome duplicado) e rede de segurança final (`ErrUnhandledDifference`).
- **`pkg/executor/executor.go`:** `StatementHasher`, `HashStatements`, `isDefiniteDBReject`, `scanStatementShape`, `CanProveStatement`, `ApplyAtomicWithCheckpoint` e `ApplyNonTxWithResumeHash` (não reexecuta comandos em caso de `stratum:in_progress`; só avança com prova de catálogo para a allowlist ou falha fechado com `ErrAmbiguousStep`).
- **`pkg/provider/sqlite/sqlite.go` e `roundtrip.go`:** `Open`, `parseSQLiteDSN`, `NeedsTableRebuild`, `RenderGroups`, `buildCreateTableSQL`, `formatColDef`, `InspectSchema`, `inspectTableLocked`, `tokenizeSQLite`, `canonicalizeCreateTableTokens`, `verifyTableRoundTrip`, `captureTableCatalogSigQ`, `RecordApplied`, `RecordInProgress`, `RecordStepApplied` e `RecordFailure`.
- **`pkg/provider/postgres/postgres.go` e `json.go`:** `Open`, `NormalizeType`, `RenderGroups`, `buildCreateTableSQL`, `formatColDef`, `Identity`, `InspectRealm`, `InspectSchema` (exceto o Caso 1 acima; observação: `pg_index.indcollation`/`indclass` também não são verificados na query de PK em `uRows`), `IsEmptyForDev`, `Acquire`, `RecordApplied`, `RecordInProgress`, `RecordStepApplied` e `RecordFailure`.
- **`pkg/sqlcheck/sqlcheck.go`:** `ValidateTypeForDialect`, `ValidateDefault`, `ValidateExpr`, `scanBasicSafety`, `checkForbiddenKeywords`.
- **`pkg/plan/plan.go`, `hash.go`, `approval.go`:** `ComputeHash`, `VerifyExpectedHash`, `HashState`, `validateUTF8Deep`, `Approve`, `Verify`.
- **`pkg/cli/cli.go`, `pkg/secret/secret.go`, `pkg/provider/registry.go`, `pkg/provider/fake/fake.go`.**

**UNVERIFIED / GAPS:** O binário `go` não está instalado neste ambiente (`go: command not found`), portanto os achados foram verificados por análise estática exata do código-fonte e não foram executados testes dinâmicos com `go test`. Nenhum arquivo em `/working_dir/c_5a8c98ff84de093d/stratum` foi modificado ou criado.
