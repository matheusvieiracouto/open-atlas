# Relatório de Auditoria — Subagente T (Testes e Compatibilidade) — Commit `66f905d`

- **Commit auditado**: `66f905d` (worktree isolado)
- **Ambiente**: Go `1.26.12 linux/amd64`, PG `15.20`, SQLite `3.54.1`, `atlas-ce@ac90f89c`.
- **Cobertura total**: `61.8%` com PG ativo (`0.0%` em `postgres` sem `STRATUM_TEST_PG_URL`).

## Achados Confirmados

| ID | Gravidade | Arquivo:Linha | Evidência resumida | Correção proposta |
| --- | --- | --- | --- | --- |
| **T-01 (item 2)** | perda de dados | `pkg/provider/sqlite/sqlite.go:314,388` | `sqliteXdados` invisível (`NOT LIKE 'sqlite_%'`). `IsEmptyForDev=true`. | Usar `NOT LIKE 'sqlite\_%' ESCAPE '\'`. |
| **T-02 (item 5)** | perda de dados | `pkg/provider/sqlite/sqlite.go:395,414` | `BeginAtomic` após `Acquire`: `cannot start a transaction within a transaction`. | Separar lock de transação SQL. |
| **T-03 (item 8)** | perda de dados | `pkg/provider/fake/fake.go:531-540` | Queda após DDL e antes de `RecordStepApplied` reexecuta `CREATE TABLE c1` duas vezes. | Verificar catálogo/idempotência em `stratum:in_progress` e mover lógica para produção. |
| **T-04 (item 9)** | perda de dados | `pkg/provider/sqlite/sqlite.go:346,182-191` | `bad"name` quebra `InspectRealm`; injection em `CREATE TABLE`. | Helper `quoteIdent` em todos os providers. |
| **T-05 (item 2)** | erro | `pkg/provider/sqlite/sqlite.go:346-380` | PK `(b,a)` lida `[a b]`; cols geradas somem (`table_info`); `WITHOUT ROWID`, `STRICT`, FKs, views, triggers, índices e FTS5 ignorados. | Usar `table_xinfo`, ordenar PK por `pk ASC`, inspecionar demais objetos e preencher `UnsupportedObjects`. |
| **T-06 (item 2)** | erro | `pkg/provider/postgres/postgres.go:227-304` | Só lê 1 schema; `varchar(20)`/`numeric(10,2)`/`int[]`/enum viram tipos truncados ou `ARRAY`/`USER-DEFINED`; PK some. | Iterar todos os schemas e consultar `pg_catalog` com `format_type`. |
| **T-07 (item 1)** | erro | `pkg/diff/engine.go:101-126` | `Compare` retorna `0` mudanças para mudança de tipo/null/default ou adição de index/FK/check/trigger/view. | Comparar atributos/coleções ou falhar fechado com erro. |
| **T-08 (item 14)** | erro | `pkg/plan/hash.go:23` | `FuzzPlanHashUTF8` encontrou colisão imediata para `"a\xfe"` vs `"a\xff"`. | Validar UTF-8 antes de serializar. |
| **T-09 (item 15)** | erro | `pkg/plan/approval.go:166` | `FuzzApprovalVerify`: `SIGSEGV` quando `ApprovalStore.Now == nil`. | Helper `now()` com fallback `time.Now`. |
| **T-10 (item 10)** | incompatível | `pkg/provider/provider.go:77`, `pkg/provider/fake/fake.go:521` | Atlas CE usa `1=baseline, 2=execute`; Stratum inverteu. | Corrigir constantes e usos para `TypeBaseline=1, TypeExecute=2`. |
| **T-11 (itens 11, 12)** | incompatível | `pkg/provider/fake/fake.go:547-550`, `sqlite.go:560`, `postgres.go:473` | Atlas CE usa `h1:<base64>` acumulado em `partial_hashes` e aborta com `history changed` ao retomar revisão Stratum. | Adotar formato `h1:` acumulado idêntico ao Atlas CE. |
| **T-12 (item 13)** | incompatível | `pkg/provider/postgres/postgres.go:385,412` | URL de banco no Atlas CE usa `atlas_schema_revisions.atlas_schema_revisions`; Stratum usava `search_path`. | Qualificar explicitamente o schema de revisões e suportar `--revisions-schema`. |
| **T-13 (item 42)** | incompatível | `docs/compat/cli_config_lint.yaml` | 19–21 flags reais do `atlas-ce --help` ausentes na matriz. | Adicionar todas e checar por script contra `atlas-ce`/fonte. |
| **T-14 (Bloco F)** | erro | `pkg/provider/conformance/conformance.go:16-100` | `RunSuite` aprovou 2 providers propositalmente defeituosos (tudo no-op e `Locker()==nil`/`Executor()==nil`). | Endurecer conformidade + testes negativos obrigatórios. |
| **T-15 (itens 24, 25)** | melhoria | `tasks/G1.yaml`, `docs/compat/cli_config_lint.yaml` | 12/18 nomes de testes prometidos em `tasks/G1.yaml` não existem; `CLI-20D`/`CLI-20J` marcados `tested` sem uso na CLI. | Validar existência de testes/refs no CI e rebaixar itens não exercidos na CLI. |
| **T-16 (item 26)** | erro | `docs/specs/testes.md`, `scripts/check_skip_allowlist.py` | Zero interseção nos códigos `SKIP-*` entre spec e script. | Fonte única de verdade para `SKIP-*`. |
| **T-17** | erro | `pkg/provider/sqlite/sqlite.go:273-276` | Mutante `M13` (`WithoutCancel` removido) sobreviveu. | Testar `Close` com contexto cancelado + `RWMutex`. |
| **T-18** | erro | `pkg/plan/hash.go:57`, `pkg/provider/sqlite/sqlite.go:392,395` | Mutantes `M3` (embedded hash), `M7` (`IsEmptyForDev`), `M8b` (`Acquire` no-op) sobreviveram. | Adicionar testes diretos que matam todos os 4 mutantes. |

## O que não verificou e por quê
- PG 19.0 e Go 1.27.5 não rodados neste worktree (apenas PG 15.20 e Go 1.26.12).
- Dois PIDs OS separados para SQLite (testadas duas sessões independentes).
- Mutação em `pkg/provider/fake` e `pkg/schema`.
