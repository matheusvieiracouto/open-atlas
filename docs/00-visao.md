# 00 — Visão e Prioridade de Produto

## Propósito

Construir o **Stratum** *(nome provisório)*, uma CLI **100% local, open source (Apache 2.0)**, compilada em Go (>= 1.26, zero CGO obrigatório), que serve como alternativa completa ao Atlas (`atlasgo.io`) para gerenciamento de banco de dados como código (*schema as code*).

## Prioridade de Produto

O escopo final cobre **100% da matriz de compatibilidade** definida em [`docs/compat/REPORT.md`](compat/REPORT.md), mas a ordem de construção e o investimento em testes seguem duas prioridades centrais:

1. **MIGRAÇÃO SEGURA** (`migrate diff`, `migrate apply`, `migrate status`, `migrate validate`, `migrate hash`, `migrate down`, backup/restauração, recuperação pós-falha, reconstrução segura de tabelas SQLite e execução atômica).
2. **CHECAGEM ANTECIPADA** (`migrate lint`, `migrate drift`, `migrate test`, `schema diff`, `schema inspect`, pre-checks, detecção de perda de dados, detecção de locks destrutivos e validação de transações).

Recursos complementares (`checkpoint`, `rebase`, `edit`, `rm`, regras customizadas, `docker://`, provedores de borda `libSQL`, `D1` e `Turso Database`) permanecem no escopo planejado e recebem gates dedicados após o núcleo de migração e checagem estar provado em bancos reais.

## Não-Objetivos Explícitos

- **Sem serviços em nuvem próprios**: comandos e esquemas de nuvem proprietária (`atlas://`, `login`, `logout`, `whoami`, `schema push`, `migrate push`, `registry`) retornam erro claro desde o **G1** (ver [`docs/specs/cli.md`](specs/cli.md)).
- **Sem telemetria ou notificadores de atualização externos** (nenhuma chamada de rede oculta em tempo de execução).
- **Sem suporte a PostgreSQL 12 e 13** (EOL): suporte oficial focado em **PostgreSQL 15 a 19** (14 opcional).
- **Sem uso ou engenharia reversa de binários proprietários**: implementação independente sob Apache 2.0 ([`UPSTREAM.md`](../UPSTREAM.md)).
