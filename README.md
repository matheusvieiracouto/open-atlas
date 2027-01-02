# Stratum

[![License: Apache-2.0](https://img.shields.io/badge/License-Apache_2.0-blue.svg)](LICENSE)
[![Go Pure: CGO_ENABLED=0](https://img.shields.io/badge/Go-CGO__ENABLED%3D0-00ADD8.svg)](go.mod)
[![Compat Matrix: 155/155](https://img.shields.io/badge/Compat_Matrix-155%2F155_(100%25)-2ea44f.svg)](docs/compat/REPORT.md)
[![Local-First: Zero Cloud](https://img.shields.io/badge/Architecture-100%25_Local--First-6f42c1.svg)](docs/01-principios.md)

**CLI 100% local, independente e em Go puro (`CGO_ENABLED=0`) para *schema-as-code* e migrações versionadas** — compatível com `atlas.hcl`/`stratum.hcl`, `atlas.sum`, `atlas_schema_revisions`, comandos, funções HCL e regras de lint do Atlas Community Edition, sem conta em nuvem, sem telemetria e sem dependências CGO.

> **Documentação estática pronta para GitHub Pages**: toda a documentação vive em [`docs/`](docs/index.md) e pode ser publicada no GitHub Pages em 3 cliques ([como publicar](docs/guides/publicar-github-pages.md)).

---

## Por que o Stratum?

- **Nunca perder dados** — prioridade #1 de arquitetura (`nunca perder dados > correção > compatibilidade > desempenho > conveniência`). Bloqueio fail-closed para mudanças destrutivas, planos assinados por SHA-256 (`--expect-plan-hash`), rebuild em 12 passos com verificação de conteúdo, rollback atômico e backup automático `VACUUM INTO` no SQLite.
- **Zero CGO, binário único estático** — compila com `CGO_ENABLED=0` para todos os 5 provedores (`modernc.org/sqlite`, `pgx/v5`, Hrana v2 HTTP/WebSocket RFC 6455 em Go puro para `libSQL`/`Turso`, e cliente REST v4 para `Cloudflare D1`).
- **100% Local-First** — nenhum login, nenhuma chamada externa não solicitada e rejeição explícita de recursos de nuvem (`atlas://`, `cloud {}`, `login`, `push`, `registry`).
- **Higiene estrita de segredos** — senhas e tokens são proibidos em flags CLI e query strings; aceitos apenas via variáveis de ambiente ou arquivos `0600` abertos com `O_NOFOLLOW | O_NONBLOCK`, com redação automática em logs, planos e erros.

---

## Provedores Suportados e Garantias de Produção

| Provedor | Esquema URL | Transporte (Zero CGO) | Lock de Concorrência | Backup / Recuperação | Destaques de Produção |
|---|---|---|---|---|---|
| **SQLite** | `sqlite://` / `sqlite3://` | `modernc.org/sqlite` | Lock file `0600` (`flock`) | Auto-backup `VACUUM INTO` + `stratum restore` | Rebuild em 12 passos com hash SHA-256, authorizer bloqueando `SQLITE_ATTACH`, `WAL`, FTS5/shadow tables filtradas |
| **PostgreSQL 15–19** | `postgres://` / `postgresql://` | `pgx/v5` + `SCRAM-SHA-256` | Advisory Lock de sessão (`pg_locks`) | `pg_dump` / PITR + DevDB Guard | Multi-schema, ENUMs, GIN/parcial/expressão, `CONCURRENTLY`, `SERIAL`, PG 18–19 (`GENERATED VIRTUAL`, `REPACK`, `NOT NULL` nomeado) |
| **libSQL / sqld** | `libsql://` | Hrana v2 HTTP (`/v2/pipeline`) e WebSocket (RFC 6455) | Lease Lock remoto com heartbeat automático (`stratum_schema_locks`) | Checklist PITR + `ErrAmbiguousStep` | TLS obrigatório fora de loopback, Ed25519 JWT, frames WS >1 MB, filtro FTS5, retomada segura de `txmode=none` |
| **Turso** | `turso://` | Hrana v2 HTTP/WS + Turso Sync CDC | Lease Lock remoto com heartbeat automático | Checklist PITR (`--from-db --timestamp`) | `Pull` obrigatório pré-leitura/escrita e `Push` pós-escrita em Sync CDC, fallback simétrico de tokens `TURSO_*`/`LIBSQL_*` |
| **Cloudflare D1** | `d1://` | Cloudflare REST API v4 | Validação estática + batch atômico | Bookmark Time Travel (`0600`) | Validação local de limites D1 (`100 KB`, `100` cols, `100` params, `30s`), `--export-wrangler`, bloqueio de rebuild com FK cascade |

Detalhes técnicos de cada provedor em [`docs/providers/`](docs/providers/contrato.md).

---

## Cobertura do Plano e Features (`155/155` no Escopo)

Todos os **155 requisitos no escopo** (Gates `G1` a `G11`) estão implementados e comprovados por **427 testes automatizados com `-race`** e bateria ao vivo contra servidores reais. Veja a matriz completa de 167 itens em [`docs/compat/REPORT.md`](docs/compat/REPORT.md) e as 18 divergências intencionais de segurança em [`docs/compat/DIVERGENCIAS.md`](docs/compat/DIVERGENCIAS.md).

### Schema-as-Code (`schema *`)
- [x] `schema inspect` — formatos **HCL**, **SQL** e **JSON** (com suporte a multi-schema, ENUMs, views, triggers, índices parciais/expressão/GIN e tabelas `STRICT`/`WITHOUT ROWID`)
- [x] `schema diff` — diff determinístico com zero falsos positivos em round-trip SQL e HCL
- [x] `schema plan` — geração de plano revisável com `plan_hash` SHA-256 determinístico
- [x] `schema apply` — aplicação segura com `--auto-approve`, `--dry-run`, `--allow-destructive` e `--expect-plan-hash`
- [x] `schema fmt` — formatação canônica HCL
- [x] `schema clean` — limpeza controlada com confirmação explícita
- [x] `schema test` — execução local de testes declarativos de schema (`.test.hcl`)

### Migrações Versionadas (`migrate *`)
- [x] `migrate new` & `migrate diff` — criação de migrações SQL versionadas com atualização automática do `atlas.sum`
- [x] `migrate hash` & `migrate validate` — integridade criptográfica compatível byte a byte com `atlas.sum` (CRLF/raw bytes)
- [x] `migrate status` — estado detalhado (`OK`, `PENDING`, `revisions`, `applied`, `pending`) em texto ou `--format json`
- [x] `migrate apply` — suporte a `--tx-mode` (`file`, `all`, `none`), `--exec-order` (`linear`, `linear-skip`, `non-linear`), `--baseline`, `--allow-dirty` e retomada resiliente após falha parcial (`stratum:in_progress`)
- [x] `migrate down` — reversão controlada via `--dev-url` com `--dry-run` e `--auto-approve`
- [x] `migrate drift` — detecção de alterações fora de banda (`--detailed-exit-codes` = `3` quando há drift)
- [x] `migrate lint` — análise estática de riscos (`DS*`, `MF*`, `PG*`, `SQ*`, `D1*`, destrutivos, locks, backfill, índices concorrentes)
- [x] `migrate checkpoint` — consolidação de histórico com status `OK` e `apply` linear pós-checkpoint
- [x] `migrate set`, `migrate rebase`, `migrate edit`, `migrate rm`, `migrate test`
- [x] `migrate import` — importação nativa de **Prisma**, **Flyway**, **Goose** e **golang-migrate**

### Segurança, Confiabilidade e Recuperação
- [x] **DevDB Guard** — impede que `--dev-url` aponte para o banco de produção (advisory lock cruzado no PG, validação de inode/caminho no SQLite)
- [x] **Backup & Restore SQLite** — auto-backup `VACUUM INTO` (`0700`/`0600`) com checagem de espaço livre (`>= 3,5x`) e `stratum restore` via Online Backup API
- [x] **Higiene de Segredos** — bloqueio de credenciais em flags/URLs, verificação `0600` + `O_NOFOLLOW | O_NONBLOCK`, redação automática em logs/erros
- [x] **TLS Guard** — bloqueio de HTTP/WS sem TLS fora de loopback (override explícito via `STRATUM_ALLOW_INSECURE_HTTP=1`)
- [x] **Lease Lock Heartbeat** — renovação automática de lease remoto em `libsql://` e `turso://`

### Fora do Escopo por Design (`12/167` — Recursos Exclusivos de Nuvem)
Por decisão arquitetural ([`docs/01-principios.md`](docs/01-principios.md)), recursos que exigem conta ou plano pago em nuvem são rejeitados com erro explícito: `atlas://`, bloco `cloud {}`, `login`/`logout`/`whoami`, `schema push`, `migrate push`, `registry` e integrações proprietárias da Atlas Cloud.

---

## Benchmarks Reais de Produção

Medidos com binário `CGO_ENABLED=0` contra servidores reais (mediana de 3 execuções; detalhes completos em [`docs/guides/benchmarks.md`](docs/guides/benchmarks.md)):

| Cenário | Servidor Real | Transporte / Config | Latência Mediana | Resultado |
|---|---|---|---|---|
| **50 tabelas / 20 migrações (`migrate apply`)** | `sqld 0.24.32` | `turso://` WebSocket | **94,3 ms** | 1,7–1,8× mais rápido que HTTP (158–172 ms) |
| **50 tabelas / 20 migrações (`schema inspect json`)** | `sqld 0.24.32` | HTTP / WS (`121 KB`) | **16,6 – 17,5 ms** | Saída idêntica byte a byte |
| **Frame WebSocket > 1 MB (`1,06 MB`, 250 linhas UTF-8/CJK)** | `sqld 0.24.32` | `turso://` WebSocket | **57,8 ms** | 250/250 linhas, 0 erros RFC 6455 |
| **100 chamadas sequenciais (`status`/`inspect`)** | `sqld 0.24.32` | 50 WS + 50 HTTP | **3,73 ms** (WS) / **4,22 ms** (HTTP) | 100/100 OK, drift de latência zero |
| **30 tabelas / 15 migrações + `CONCURRENTLY`** | `PostgreSQL 15.20` | `pgx/v5` | **49 ms** (`apply`) / **35 ms** (`inspect`) | Advisory lock serializado, 0 corrupção |
| **Multi-schema (`public`, `billing`, `auth`, ENUMs, GIN, views)** | `PostgreSQL 15.20` | `schema apply` + round-trip SQL | **136,8 ms** | 12 ops aplicadas, 0 falsos positivos no diff |
| **Diff em memória de 200 tabelas (microbenchmark Go)** | Local (`go test -bench`) | `pkg/diff` | **947 KB / 8.002 allocs** (`NoChange`) | -55% alocações, early-exit + backing slices |
| **Serialização HCL de 200 tabelas (`MarshalHCL`)** | Local (`go test -bench`) | `pkg/hclschema` | **~0,23 ms** / **262 KB / 1.007 allocs** | ~180× mais rápido e 148× menos memória (canônico `schema fmt`) |
| **Validação SQL (`ValidateExpr` / `ClassifyNonTx`)** | Local (`go test -bench`) | `pkg/sqlcheck` | **~0,54 µs** / **~1,16 µs** | **0 B/op e 0 allocs/op** (stack token buffer) |

---

## Instalação

### Via `mise` (recomendado)

```sh
mise use -g github:<owner>/stratum
stratum version
```

Mais opções (`mise.toml`, `mise lock`, backend `go:`) em [`docs/guides/instalacao-mise.md`](docs/guides/instalacao-mise.md).

### Compilação local (Go 1.24+, zero CGO)

```sh
CGO_ENABLED=0 go build -o stratum ./cmd/stratum
./stratum version
```

---

## Início Rápido

### SQLite local

```sh
stratum migrate diff add_users \
  --dir "file://migrations" \
  --to "file://schema.sql" \
  --dev-url "sqlite://file?mode=memory"

stratum migrate lint --dir "file://migrations" --dev-url "sqlite://file?mode=memory"
stratum migrate apply --url "sqlite://./app.db" --dir "file://migrations"
```

### PostgreSQL 15–19 (com senha via ambiente, nunca na URL)

```sh
export PGPASSWORD="sua-senha-segura"

stratum schema inspect --url "postgres://app@127.0.0.1:5432/prod?sslmode=require" --format sql
stratum migrate apply  --url "postgres://app@127.0.0.1:5432/prod?sslmode=require" --dir "file://migrations"
stratum migrate drift  --url "postgres://app@127.0.0.1:5432/prod?sslmode=require" \
                       --dev-url "postgres://app@127.0.0.1:5432/dev_shadow?sslmode=require" \
                       --dir "file://migrations" --detailed-exit-codes
```

### Turso & libSQL (HTTP ou WebSocket com token `0600`)

```sh
export TURSO_AUTH_TOKEN_FILE="$HOME/.secrets/turso.token"   # permissão 0600 obrigatória

# WebSocket (recomendado para múltiplas migrações — até 1,8x mais rápido)
stratum migrate apply --url "turso://meu-banco-org.turso.io?transport=ws" --dir "file://migrations"
stratum migrate status --url "turso://meu-banco-org.turso.io" --dir "file://migrations" --format json
```

### Fluxo Seguro de CI/CD (Plan + Hash Verificado)

```sh
# 1. No PR: gera plano revisável e captura plan_hash
stratum schema plan --from "$PROD_PG_URL" \
                    --to "file://schema.sql" \
                    --dev-url "$DEV_PG_URL" \
                    --format json > plan.json

# 2. No Deploy: aplica SOMENTE se o estado atual ainda corresponder exatamente ao plano aprovado
stratum schema apply --url "$PROD_PG_URL" \
                     --to "file://schema.sql" \
                     --dev-url "$DEV_PG_URL" \
                     --expect-plan-hash "$(jq -r .plan_hash plan.json)" \
                     --auto-approve
```

Veja exemplos completos para os 5 provedores e `atlas.hcl` multi-ambiente em [`docs/guides/quickstart.md`](docs/guides/quickstart.md) e [`docs/guides/producao.md`](docs/guides/producao.md).

---

## Documentação Completa

Toda a documentação está organizada em Markdown interno (pronta para leitura no GitHub ou publicação estática via GitHub Pages em [`docs/index.md`](docs/index.md)):

### Guias Práticos
- [Portal da Documentação (GitHub Pages)](docs/index.md)
- [Guia de Início Rápido (5 Provedores + `atlas.hcl`)](docs/guides/quickstart.md)
- [Playbook de Produção, CI/CD e Recuperação](docs/guides/producao.md)
- [Benchmarks e Validação em Servidores Reais](docs/guides/benchmarks.md)
- [Instalação via `mise` e Build Local](docs/guides/instalacao-mise.md)
- [Variáveis de Ambiente, Perfis `.env` e `mise.local.toml`](docs/guides/variaveis-ambiente-mise.md)
- [Migrando do Atlas CE para o Stratum](docs/guides/vindo-do-atlas.md)
- [Como Publicar esta Documentação no GitHub Pages](docs/guides/publicar-github-pages.md)

### Provedores
- [Contrato Comum de Provedores (4 Eixos)](docs/providers/contrato.md)
- [SQLite](docs/providers/sqlite.md) · [PostgreSQL 15–19](docs/providers/postgres.md) · [libSQL / sqld](docs/providers/libsql.md) · [Turso](docs/providers/turso.md) · [Cloudflare D1](docs/providers/d1.md) · [Provedores Futuros](docs/providers/futuros.md)

### Compatibilidade, Referência e Modos de Falha
- [Relatório da Matriz de Compatibilidade (155/155)](docs/compat/REPORT.md)
- [Matriz Detalhada de Compatibilidade](docs/compat/compat-matrix.md)
- [Divergências Intencionais vs Atlas CE](docs/compat/DIVERGENCIAS.md)
- [Referência Completa da CLI](docs/reference/cli.md)
- [Catálogo de Modos de Falha (`FM-*`)](docs/failure-modes/README.md)

### Arquitetura, Especificações e ADRs
- [Visão do Projeto](docs/00-visao.md) · [Princípios](docs/01-principios.md) · [Arquitetura](docs/02-arquitetura.md) · [Roadmap](docs/03-roadmap.md) · [Gates de Entrega](docs/gates/gates.md)
- **Especificações**: [CLI](docs/specs/cli.md) · [Diff](docs/specs/diff.md) · [Plan](docs/specs/plan.md) · [Migrations](docs/specs/migrations.md) · [Executor & Recuperação](docs/specs/executor-recuperacao.md) · [Lint & Checagens](docs/specs/lint-e-checagens.md) · [Schema HCL](docs/specs/schema-hcl.md) · [Config HCL](docs/specs/config-hcl.md) · [Backup & Restauração](docs/specs/backup-restauracao.md) · [DevDB Guard](docs/specs/devdb-guard.md) · [Segredos](docs/specs/segredos.md) · [Testes](docs/specs/testes.md)
- **ADRs**: [ADR-002 Quatro Eixos](docs/adr/ADR-002-quatro-eixos-provedores.md) · [ADR-003 SQLite Online Backup](docs/adr/ADR-003-sqlite-online-backup-restore.md) · [ADR-004 Authorizer Conn 1](docs/adr/ADR-004-sqlite-authorizer-conn1.md) · [ADR-005 `atlas.sum` Raw Bytes](docs/adr/ADR-005-atlas-sum-raw-bytes-crlf.md) · [ADR-006 Exit Codes](docs/adr/ADR-006-exit-codes-paridade.md) · [ADR-007 `pg_query` WASM Lazy](docs/adr/ADR-007-pgquery-wasm-lazy.md) · [ADR-008 Revision Steps](docs/adr/ADR-008-revision-steps-coexistencia.md)

---

## Desenvolvimento, Segurança e Licença

```sh
# Verificação completa: rastreabilidade, status, higiene pública, licenças e testes com -race
make check
go test -race -count=1 ./...
```

- **Contribuindo**: veja [`CONTRIBUTING.md`](CONTRIBUTING.md) e [`CHANGELOG.md`](CHANGELOG.md).
- **Segurança**: reporte vulnerabilidades seguindo [`SECURITY.md`](SECURITY.md).
- **Licença**: **Apache 2.0** ([`LICENSE`](LICENSE) e [`NOTICE`](NOTICE)).
