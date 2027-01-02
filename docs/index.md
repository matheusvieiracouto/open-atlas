---
title: Início
nav_order: 1
---

# Documentação do Stratum

**Stratum** é uma CLI 100% local, em Go puro (`CGO_ENABLED=0`) e sob licença **Apache 2.0**, para *schema-as-code* e migrações versionadas compatível com `atlas.hcl`, `atlas.sum` e `atlas_schema_revisions` — suportando **SQLite**, **PostgreSQL 15–19**, **libSQL/sqld**, **Turso** e **Cloudflare D1**.

> **Status Atual**: **155/155** itens no escopo da matriz de compatibilidade implementados e comprovados por **427 testes com `-race`** + bateria real contra `sqld 0.24.32`, `PostgreSQL 15.20` e SQLite.

## Navegação Rápida

| Seção | O que você encontra |
|---|---|
| **[Início Rápido](guides/quickstart.md)** | Instalação, primeiros comandos nos 5 provedores e configuração `atlas.hcl` multi-ambiente |
| **[Playbook de Produção](guides/producao.md)** | Planos com `--expect-plan-hash`, `--tx-mode none`, checkpoints, locks, backup/restore e CI/CD |
| **[Benchmarks Reais](guides/benchmarks.md)** | Latências medidas em `sqld 0.24.32` (HTTP vs WS, 1 MB frames) e `PostgreSQL 15.20` |
| **[Migrando do Atlas CE](guides/vindo-do-atlas.md)** | Compatibilidade de arquivos, flags, códigos de saída e diferenças intencionais |
| **[Referência da CLI](reference/cli.md)** | Todos os subcomandos `schema *`, `migrate *` e `restore` com flags e exemplos |
| **[Publicar no GitHub Pages](guides/publicar-github-pages.md)** | Como ativar este portal estático em 3 cliques direto no repositório GitHub |

## Provedores

- [Contrato Comum de Provedores (4 Eixos)](providers/contrato.md)
- [SQLite](providers/sqlite.md) — rebuild em 12 passos, `VACUUM INTO`, `restore` e authorizer
- [PostgreSQL 15–19](providers/postgres.md) — multi-schema, advisory locks, `CONCURRENTLY`, PG 18–19
- [libSQL / sqld](providers/libsql.md) — Hrana v2 HTTP/WebSocket RFC 6455, lease lock com heartbeat
- [Turso](providers/turso.md) — Turso Sync CDC (`Pull`/`Push`), fallback de tokens, checklist PITR
- [Cloudflare D1](providers/d1.md) — validação estática de limites, `--export-wrangler`, Time Travel

## Compatibilidade e Confiabilidade

- [Relatório da Matriz de Compatibilidade (155/155)](compat/REPORT.md)
- [Matriz Detalhada](compat/compat-matrix.md)
- [Divergências Intencionais vs Atlas CE](compat/DIVERGENCIAS.md)
- [Catálogo de Modos de Falha (`FM-*`)](failure-modes/README.md)

## Arquitetura, Especificações e ADRs

- **Fundação**: [Visão](00-visao.md) · [Princípios](01-principios.md) · [Arquitetura](02-arquitetura.md) · [Roadmap](03-roadmap.md) · [Gates](gates/gates.md)
- **Especificações**: [CLI](specs/cli.md) · [Diff](specs/diff.md) · [Plan](specs/plan.md) · [Migrations](specs/migrations.md) · [Executor & Recuperação](specs/executor-recuperacao.md) · [Lint](specs/lint-e-checagens.md) · [Schema HCL](specs/schema-hcl.md) · [Config HCL](specs/config-hcl.md) · [Backup & Restore](specs/backup-restauracao.md) · [DevDB Guard](specs/devdb-guard.md) · [Segredos](specs/segredos.md) · [Testes](specs/testes.md)
- **ADRs**: [ADR-002](adr/ADR-002-quatro-eixos-provedores.md) · [ADR-003](adr/ADR-003-sqlite-online-backup-restore.md) · [ADR-004](adr/ADR-004-sqlite-authorizer-conn1.md) · [ADR-005](adr/ADR-005-atlas-sum-raw-bytes-crlf.md) · [ADR-006](adr/ADR-006-exit-codes-paridade.md) · [ADR-007](adr/ADR-007-pgquery-wasm-lazy.md) · [ADR-008](adr/ADR-008-revision-steps-coexistencia.md)
