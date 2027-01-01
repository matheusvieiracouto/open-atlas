# Relatório Completo (Sem Edição) — Subagente Adversarial Rodada 1

Prompt enviado:
> Repositório: /working_dir/c_5a8c98ff84de093d/stratum (somente leitura — NÃO modifique nenhum arquivo).
> ache um caso em que esta ferramenta aceita algo e perde informação, ou repete um comando

## Resposta Integral do Subagente (Rodada 1)

Encontrei **duas perdas concretas de informação** onde a ferramenta aceita a entrada sem erro e descarta dados silenciosamente. Não encontrei um caso claro de repetição indevida de comando nos arquivos inspecionados (no fluxo não transacional, `stratum:in_progress` impede reexecução cega e exige prova de catálogo via `CanProveStatement`).

---

### 1. `GeneratePlan` aceita `req.ToState` e sempre descarta `ToStateHash`
- **Arquivo / linhas:**
  - Definição do campo: `pkg/plan/plan.go:152-153` (`FromStateHash` e `ToStateHash`).
  - Construção do plano: `pkg/diff/engine.go:836-858`.
- **O que acontece:**
  `GeneratePlan` exige `req.ToState != nil` (`engine.go:805`), valida e compara `req.ToState`, calcula apenas:
  ```go
  fromHash, err := plan.HashState(req.FromState) // linha 836
  ```
  e monta o `ExecutionPlan` nas linhas `841-851` **sem** calcular `plan.HashState(req.ToState)` e **sem** atribuir `ToStateHash`. O campo `to_state_hash` sai sempre como `""` (string vazia) e o `PlanHash` (`engine.go:853`) é calculado sobre esse `ToStateHash` vazio.
- **Cenário reproduzível:**
  Chamar `diff.NewEngine().GeneratePlan(ctx, req, hooks, renderer)` com `req.FromState` e `req.ToState` válidos (não nulos). O método retorna `ep, nil`, mas `ep.ToStateHash == ""` (uma busca por `ToStateHash` em `pkg/`, `cmd/` e `internal/` só encontra a declaração em `pkg/plan/plan.go:153` e um literal em `pkg/plan/plan_test.go:50`).
- **O que se perde:** o digest SHA-256 do estado-alvo (`ToStateHash`) no `ExecutionPlan` serializado e no `PlanHash`.

---

### 2. `RecordApplied` no PostgreSQL descarta metadados atualizados em caso de conflito de `version`
- **Arquivo / linhas:** `pkg/provider/postgres/postgres.go:1015-1029` (em contraste com `pkg/provider/sqlite/sqlite.go:981-983`, que usa `INSERT OR REPLACE` e atualiza todas as 12 colunas).
- **O que acontece:**
  Em `postgres.go:1024-1027`:
  ```sql
  INSERT INTO atlas_schema_revisions
      (version, description, type, applied, total, executed_at, execution_time, error, error_stmt, hash, partial_hashes, operator_version)
      VALUES ($1, $2, $3, $4, $5, $6, $7, NULL, NULL, $8, $9::jsonb, $10)
      ON CONFLICT (version) DO UPDATE SET applied=excluded.applied, error=NULL, error_stmt=NULL, partial_hashes=excluded.partial_hashes
  ```
  A função aceita a struct `provider.Revision` inteira e retorna `nil`, mas no `ON CONFLICT (version)` só atualiza `applied`, `error`, `error_stmt` e `partial_hashes`.
- **Cenário reproduzível:**
  Inserir uma linha em `atlas_schema_revisions` com `version = '001'` (por exemplo, via tentativa anterior com `RecordInProgress` ou `RecordApplied`) e chamar `RecordApplied` novamente para `'001'` com novos valores de `description`, `type`, `total`, `executed_at`, `execution_time`, `hash` ou `operator_version`.
- **O que se perde:** os novos valores de `description`, `type`, `total`, `executed_at`, `execution_time`, `hash` e `operator_version` são silenciosamente ignorados, mantendo os valores antigos na tabela.

*(Nota: comportamento semelhante ocorre no `ON CONFLICT` de `RecordInProgress` em `pkg/provider/sqlite/sqlite.go:1012` e `pkg/provider/postgres/postgres.go:1056`, que atualiza apenas `error` e `error_stmt` — ali preservando `applied` e `partial_hashes`, mas também sem atualizar `description`, `total`, `executed_at`, `hash` ou `operator_version`.)*

---

UNVERIFIED / GAPS: Inspeção estática somente leitura (nenhum arquivo modificado e testes `go test` / banco PostgreSQL real não foram executados neste ambiente).
