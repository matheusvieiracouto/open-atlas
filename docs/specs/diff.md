# Spec: Motor de Diff e Dono Único de `GeneratePlan` (`diff`)

## 1. Objetivo
Definir o motor único `pkg/diff`, estabelecendo **`pkg/diff.GeneratePlan` como o único dono** da geração de `ExecutionPlan` (eliminando qualquer duplicação em `Dialect` ou `DiffHooks`), sua integração sem ciclos com `provider.DiffHooks`, e a garantia fail-closed de nunca gerar `DROP` para objetos desconhecidos ou não suportados.

## 2. Escopo e Não-Escopo
- **Escopo**: comparação estrutural `from -> to` de `pkg/schema.Realm`, normalização via `provider.DiffHooks`, ordenação topológica de dependências (FKs, views, triggers, enums), detecção de rebuild obrigatório e geração de `*plan.ExecutionPlan` via `pkg/diff.GeneratePlan`.
- **Não-Escopo**: execução SQL (responsabilidade de `pkg/executor`) e emissão de sintaxe SQL específica de dialeto (delegada a `provider.PlanRenderer` chamado por `pkg/diff.GeneratePlan`).

## 3. Requisitos Normativos

- **REQ-DIF-001 (Dono Único e Zero Ciclos de Import)**:
  - `pkg/diff` é o **único** dono da comparação de schemas (`Compare`) e da construção do plano (`GeneratePlan`).
  - Provedores **NÃO** expõem `Dialect.Diff` nem `Dialect.GeneratePlan`. Provedores implementam exclusivamente:
    - `provider.DiffHooks`: normalização de tipos, expressões default, equivalência de índices/constraints e classificação de necessidade de rebuild;
    - `provider.PlanRenderer`: tradução de cada `plan.Change` (com acesso ao contexto completo `from`/`to` e `Capabilities`) para `[]plan.PlanGroup` e `[]plan.Operation` específicos do dialeto.
  - Grafo de imports estritamente acíclico: `pkg/schema` -> `pkg/plan` -> `pkg/provider` -> `pkg/diff` -> `pkg/executor` (e provedores concretos importam `pkg/schema`, `pkg/plan`, `pkg/provider`).
- **REQ-DIF-002 (Assinatura Completa de `pkg/diff.GeneratePlan`)**:
  - `pkg/diff.GeneratePlan(ctx context.Context, req plan.PlanRequest, hooks provider.DiffHooks, renderer provider.PlanRenderer) (*plan.ExecutionPlan, error)` recebe o contexto completo em `plan.PlanRequest`: `FromState` e `ToState` (`*schema.Realm`), `TargetIdentity` (versão do motor, `DatabaseID` e `Capabilities`), `DesiredStateRef`, `Options` (`PlanOptions`), `BackupSpec` e `LintReport` — nunca apenas `changes` isolado.
  - Ao final, `GeneratePlan` calcula e sela `ExecutionPlan.PlanHash` antes de retornar.
- **REQ-DIF-003 (Bloqueio em objeto desconhecido — fail-closed)**:
  - Se `from` ou `to` contiver `schema.UnsupportedObject` (ex.: tabela virtual SQLite desconhecida, objeto de extensão não modelado), `Compare` e `GeneratePlan` **abortam com erro** e **nunca** emitem `DROP` para esse objeto.
- **REQ-DIF-004 (Exclusão de tabelas internas e sombra)**:
  - Excluir automaticamente da inspeção/diff as tabelas internas gerenciadas pela ferramenta (`atlas_schema_revisions`, `stratum_revision_steps` quando aplicável, `_cf_KV` e `d1_migrations` no D1, `sqlite_sequence` e tabelas sombra FTS5 `*_data`, `*_idx`, `*_content`, `*_docsize`, `*_config`).
- **REQ-DIF-005 (Determinismo)**:
  - Produzir lista de `Changes` e `ExecutionPlan` determinísticos (ordenação canônica por nome/dependência) independente da ordem retornada pelo banco, garantindo `PlanHash` idêntico entre execuções equivalentes.

## 4. Modos de Falha e Mitigações
- **FM-DIF-01**: `DROP` acidental de tabela virtual ou tabela interna de extensão -> bloqueado por `REQ-DIF-003` e `REQ-DIF-004`.

## 5. Testes Obrigatórios
- `TestDiff_DeterministicOrdering` (G2)
- `TestDiff_BlocksUnsupportedObjectsNeverDrops` (G2)
- `TestDiff_ExcludesInternalAndShadowTables` (G3)
- `TestDiff_DiffHooksNoCycleContract` (G1)

- **Ordem declarada das colunas (Parte A1):** A normalização canônica do `pkg/diff` é usada **apenas para comparação**; todo `Payload` e SQL gerado para `CREATE TABLE`, reconstrução de tabela (`ChangeRebuildTable`) e múltiplos `ADD COLUMN` preserva estritamente a ordem declarada no estado desejado (`ToState`). Uma tabela já existente que difere apenas na ordem das colunas continua sem gerar mudança.
