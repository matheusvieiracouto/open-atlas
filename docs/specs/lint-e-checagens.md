# Spec: Lint, Checagens Antecipadas e Testes de Migração (`lint-e-checagens`)

## 1. Objetivo
Definir o sistema de análise estática e semântica (`migrate lint`, pre-checks, `migrate drift`, `migrate test`, `txtar`, `assert`), priorizando detecção de perda de dados e locks destrutivos desde os primeiros gates.

## 2. Escopo e Não-Escopo
- **Escopo**: regras destrutivas (`DS*`), dependência de dados (`DD*`), compatibilidade retroativa (`BC*`), especificidades PostgreSQL (`PG*`, `LNT-06..08`), especificidades SQLite (`LT*`), regras customizadas (G4b), testes `txtar`/`assert` (G4a).
- **Não-Escopo**: upload de relatórios para Atlas Cloud.

## 3. Requisitos Normativos

- **REQ-LNT-001 (G3)**: Implementar analisadores destrutivos (`DS101` drop schema, `DS102` drop table, `DS103` drop column, `DS104` drop view/trigger) e de dependência de dados (`DD101` coluna NOT NULL sem default, `DD102` índice UNIQUE em tabela existente, `DD103` conversão de tipo potencialmente com perda) com configuração via `atlas.hcl` (`CFG-15`) e supressão granular via `-- atlas:nolint` (`MIG-12`).
- **REQ-LNT-002 (G4a)**: Implementar `migrate lint` completo (suportando `--latest N`, `--git-base`, `--dev-url`, `--format`), pre-checks antes de `migrate apply`, `migrate drift` (exit `1` quando há drift, paridade Atlas) e `migrate test` com suporte a arquivos `txtar` e asserções `assert`.
- **REQ-LNT-003 (G5 — PostgreSQL)**: Implementar individualmente todas as regras de lock, concorrência e transação (`LNT-06`, `LNT-07`, `LNT-08` desdobradas em linhas individuais em [`docs/compat/cli_config_lint.yaml`](../compat/cli_config_lint.yaml)):
  - `PG101`: `CREATE INDEX` / `DROP INDEX` sem `CONCURRENTLY` em tabela existente.
  - `PG102`: `ADD CONSTRAINT` (`CHECK` / `FOREIGN KEY`) sem `NOT VALID` (bloqueia `ACCESS EXCLUSIVE` durante scan).
  - `PG103`: `ALTER COLUMN TYPE` que exige rewrite de tabela sob `ACCESS EXCLUSIVE`.
  - `PG104`: Ausência de `lock_timeout` configurado antes de DDL potencialmente bloqueante.
  - `PG105`: Mistura de comandos transacionais e não-transacionais (`CONCURRENTLY` ou `ADD VALUE` em PG 15–16) no mesmo arquivo sem `-- atlas:txmode none`.
  - `PG106`: `ADD COLUMN ... NOT NULL` com default volátil (força table rewrite).
- **REQ-LNT-004 (G4b)**: Suportar regras customizadas declaradas em `atlas.hcl` (`rule "..."`) avaliadas sobre o AST do schema e do plano.
- **REQ-LNT-005**: Integrar `atlas:pos` (`REQ-HCL-003`) nos diagnósticos de lint para apontar arquivo e linha originais do ORM/schema.

## 4. Modos de Falha e Mitigações
- **FM-LNT-01**: Falso negativo em `CREATE INDEX` sem `CONCURRENTLY` por regex frágil -> mitigado usando AST real via `wasilibs/go-pgquery` (provado em POC 10).

## 5. Testes Obrigatórios
- `TestLint_DestructiveAndDataDependent_G3` (G3)
- `TestLint_MigrateTestTxtarAndAssert_G4a` (G4a)
- `TestLint_MigrateDriftExitCodes_G4a` (G4a)
- `TestLint_PostgresLockConcurrentTxRules_G5` (G5)
- `TestLint_CustomRules_G4b` (G4b)
