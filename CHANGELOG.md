# Changelog

## [Unreleased] - 2026-12-31 (100% da Matriz no Escopo — 155/155)

### Added
- **Cobertura 100% (155/155) nos Gates G1–G11**: todos os 5 provedores locais e remotos ativos e testados — **SQLite** (25/25), **PostgreSQL 15–19** (32/32), **libSQL / sqld** (9/9), **Cloudflare D1** (9/9), **Turso Embedded Replicas** (6/6) e **CLI / Config / Lint** (74/74), mantendo `CGO_ENABLED=0`, 0 dependências de `ariga.io/atlas` no `go.mod` raiz e 0 erros em `make check`.
- **Provedor libSQL (`libsql://`, `http://`, `https://`, `ws://`, `wss://`)**: protocolo Hrana v2/v3 sobre HTTP e WebSocket, `baton` transacional, `ExecBatchAtomic` com `BatchCond` + `ROLLBACK` condicional, tabela de revisões e lock distribuído via `atlas_schema_lock`.
- **Provedor Cloudflare D1 (`d1://`)**: cliente HTTP da API D1 (incluindo D1 local via Miniflare/Wrangler), execução em lote com validação do limite combinado de 100 KB (`RenderGroups`), checkpoint de revisões em `partial_hashes`, lock distribuído e exportação `--export-wrangler --wrangler-dir`.
- **Provedor Turso Embedded Replicas (`turso://`)**: modo embedded replica sobre SQLite local + sincronização pull/push explícita com protocolo remoto, validação de esquemas `sync_url` e `ErrAmbiguousStep` quando o `Push` falha após mutação local.
- **Revisões Profundas 1 e 2 (Hardening & Documentação)**:
  - `ReadOnly: true` reforçado em todas as operações de escrita, lock e revisões em `libsql`, `d1` e `turso`; `ensureOpen()` em `d1.ExecuteTypedOp`; `beginOp`/`endOp` e `DiscardMigrationConn()` fechando WebSocket em `libsql`.
  - Classificação rigorosa de falhas de rede/5xx/baton/push não idempotentes como `provider.ErrAmbiguousStep` e HTTP 429 exaurido no D1 como `provider.ErrDefiniteDBReject`.
  - `secret.Resolve` (`source: "file"`) endurecido com `O_NOFOLLOW|O_NONBLOCK`, verificação `IsRegular()`, permissão `0600` e limite de 8 KiB; bloqueio de credenciais em userinfo/query em URLs `libsql`/`turso`/`d1`.
  - `lint`: detecção de `TRUNCATE` (`DS102`) e suporte a dollar-quoting (`$$...$$`/`$tag$...$tag$`) e strings `E'...'` do PostgreSQL.
  - `cli`/`executor`: `plan.VerifyExpectedHash` aceitando hex puro em `schema apply`, `tx.Rollback` explícito antes de `restoreFK()` em erro definitivo de commit, e atualização completa de `README.md`, `pkg/clispec/spec.go`, `llms.txt`, `skills/stratum/SKILL.md` e `docs/compat/REPORT.md`.

## [Unreleased] - 2026-12-30

### Added
- **Gate G2.2 Core (`schema fmt`, `migrate status`, `migrate apply`)**: formatação canônica in-place de arquivos HCL (`stratum schema fmt [path ...]`), inspeção estritamente read-only de revisões (`stratum migrate status`) e execução segura de migrations versionadas (`stratum migrate apply [count]`) em SQLite e PostgreSQL 15–19 com `--dry-run`, `--allow-dirty`, `--baseline`, `--tx-mode`, `--exec-order` (`linear`/`linear-skip`/`non-linear`), `--revisions-schema`, `--lock-timeout`, lock exclusivo e checkpoints atômicos/não-transacionais (`PG-06`).
- **Matriz de Compatibilidade (`docs/compat/`)**: `cli_config_lint.yaml`, `sqlite.yaml`, `postgres.yaml` e `docs/compat/REPORT.md` atualizados com `test_ref` estritamente verificáveis (48/155 itens no escopo comprovados por testes reais, 0 erros de rastreabilidade).
- **Bloco 1 (SQLite Migration Directory)**: replay de diretórios `--dir file://migrations`, `stratum migrate diff [name]`, `stratum migrate hash` e `stratum migrate validate` com paridade bit-a-bit de `atlas.sum` contra Atlas CE, diagnóstico CRLF→LF, detecção de conflitos Git, regra `MIG-15`, escrita atômica e `-- atlas:txmode none` automático em rebuilds 12-step.
- **Bloco 2 (SQLite `VIEW` & `TRIGGER`)**: inspeção, renderização DDL e blocos HCL top-level `view` e `trigger`, ordenação topológica Kahn (excluindo CTEs e rejeitando ciclos), recriação de triggers em rebuilds 12-step e suporte em `--exclude`/`--include`.
- **Bloco 3 (PostgreSQL 15–19 na CLI & Registry Multi-DB)**: `pkg/provider/registry` (`sqlite://`, `sqlite3://`, `postgres://`, `postgresql://` + slots reservados `libsql://`, `turso://`, `d1://`), PG DevDB Guard (`PG-02`, `PG-03`, `PG-04`), expansão de DDL/HCL PG (`FK`, `CHECK`, `INDEX`, `ALTER COLUMN`, `CONCURRENTLY` + `statement_timeout` `PG-05`, `indisvalid=false` `PG-06`) e testes contra PostgreSQL 19.0 real + oráculo Atlas CE.

### Fixed
- **Segurança & CI**: bloqueio de `COMMIT`/`END` (`sqlcheck.CheckNoTxControl` + `TxStatus`) em `EvalSQLStatementsDev`, redação de credenciais/tokens em erros de `ValidatePGDevURL` e `registry.DialectForURI`, timeout em `DiscardMigrationConn`, `crypto/rand` para `probeKey`, preservação de `application_name` em `CheckSessionPinning`, e conformidade total com `check_public.py` e `check_skip_allowlist.py`.
- **Lógica & Paridade**: round-trip HCL de índices PG não-BTREE (`GIN`/`GIST`/`HASH`/`BRIN`/`SPGIST`), schema default consistente em `view`/`trigger`, normalização de `CHECK`/`TRIGGER` fora de `if ci`, aliases canônicos de tipos PG (`int`/`int4`/`int8`/`bool`/`varchar`/`timestamptz`), `sqlite://file:...` em `parseSQLiteDSN`, comentário final `--` em `buildCreateViewSQL`, `PRAGMA table_list` case-insensitive, `NeedsTableRebuild` normalizado, diretivas `/* atlas:txmode none */` e dollar-quotes em `migdir`, `DetectMergeConflict` >64 KiB, `stratum migrate --help`, `--version`/`-v`, e `//go:generate` unificado em `pkg/clispec` + `cmd/gen-docs`.

## [G2.1-fixes] - 2026-12-29

### Corrigido (Auditoria G2.1 — SQLite)
- **Item 1 (Somente leitura)**: sandbox no motor SQLite (`Authorizer` + `SQLITE_LIMIT_ATTACHED=0` + `ROLLBACK`) bloqueando `ATTACH`, `DETACH`, `VACUUM INTO`, `load_extension` e `writable_schema`; abertura estritamente read-only falhando se arquivo não existe; `--dev-url` em arquivo reutilizável sem deixar objetos.
- **Item 2 (Nada some em silêncio)**: falha explícita com objeto/motivo e stdout vazio em tabelas não suportadas; avisos individuais no stderr para views, triggers e tabelas virtuais; suporte a FK `DEFERRABLE`, `DEFAULT 0x10`, `DEFAULT "texto"`, default multilinhas e FK sem `ref_columns`.
- **Item 3 (Proteções de config)**: aplicação de `diff.skip.*`, recusa de `concurrent_index` em SQLite, paridade `--exclude`/`--include` com `sql/schema/exclude.go` e erro em `--schema`/`schemas` inexistentes.
- **Item 4 (Oráculo Atlas CE)**: módulo separado `test/atlasoracle` com `ariga.io/atlas@ac90f89c` provando HCL bidirecional em 45 schemas (42/45 bidirecionais + 3 bugs reais do Atlas documentados em `DIVERGENCIAS.md`, 45/45 no Stratum) e convergência em 200 pares de mudança.
- **Item 5 (Uso comum do Atlas)**: `--dev-url "sqlite://dev?mode=memory"`, `env://url`/`env://src`/`env://dev`, `for_each = toset([...])`, blocos `diff {}` e `lint {}` no nível raiz.
- **Item 6 (Case-only e timeout)**: renomeação case-only em SQLite gera 0 mudanças; timeout de `external_schema` encerra o grupo de processos inteiro.
- **Aceite e Roadmap**: `scripts/aceite.py` executa todas as suítes (incluindo `test/atlasoracle`) e falha em `SKIP` inesperado; itens de segurança de rebuild SQLite registrados no roadmap do G3.


## [Unreleased] - Gate G1.2 (2026-12-29)

Estado: **G1.2 em revisão (G1 não aprovado, contratos não congelados, G2 não autorizado)**.

### Corrigido / Adicionado
- **A1**: `fileIdentity` do SQLite separado em `_unix.go` e `_windows.go` sem fallback silencioso.
- **A2**: diff detecta objetos de schema faltantes e falha fechado com `ErrUnhandledDifference`.
- **A3–A6**: inspeção SQLite (`PRAGMA table_list`, `sqlite_schema`, `foreign_key_list`, `table_xinfo`) e PostgreSQL (todos os schemas, `attgenerated`, `attidentity`, `IsEmptyForDev` incluindo `DOMAIN` e tipos compostos `relkind='c'`), mais `pkg/sqlcheck` contra injeção em DDL.
- **A7**: OS `flock`/`LockFileEx` no SQLite por realpath, timeout em `Acquire` no PG e recusa de `Acquire` em sessões `ReadOnly`.
- **A8–A9**: `pkg/executor` com retomada baseada só no banco, `ErrAmbiguousStep` para DML, hashes `h1:`, `RevisionTypeExecute=2`, erros em `RowsAffected()==0`.
- **A11–A12**: recusa de `unverified-cluster` em `ApprovalStore`, varredura de segredos em todos os argumentos da CLI e remoção de DSN bruto em `registry.Open`.
- **A14**: `scripts/check_public.py` endurecido (e-mails, senhas em URL, `/Users/*`, `/home/*`, `sk-`, `.env`, `*.db`, `--history`).
- **A15**: suíte de conformidade endurecida (exclusão mútua entre 2 sessões, rejeição de `ExecuteTypedOp` noop e `IsEmptyForDev` inconsistente, limpeza da revisão sintética).
- **A16**: POC 6 reexecutada com 1.000.000 de linhas (~1,15 GB) e suíte de detecção de corrupção em `TEXT`, `BLOB`, `REAL`, `NULL` vs `""`.
- Evidências reais sem `SKIP` em **PostgreSQL 15.20** e **PostgreSQL 19.0**.
- **B1–B6**: rastreabilidade validando existência de `test_ref`, códigos `SKIP-*` unificados, `ci.yml` atualizado, `docgen` marcando flags planejadas e `docs/gates/status.yaml` com `scripts/check_status.py`.

## [Unreleased] - Gate 0.5 (2026-12-29)

### Adicionado
- Repositório Git local estruturado com governança Apache 2.0 (`LICENSE`, `NOTICE`, `SECURITY.md`, `CONTRIBUTING.md`, `AGENTS.md`, `UPSTREAM.md`, `.gitattributes`).
- Documentação de visão, princípios, arquitetura e roadmap reordenado (`G1`–`G11`) em `docs/00-visao.md` a `docs/03-roadmap.md`.
- 12 especificações normativas completas em `docs/specs/` consolidando todas as 14 correções obrigatórias do Gate 0.5 em fonte única.
- 6 especificações de provedores em `docs/providers/` separando `Dialect`, `Engine`, `Transport` e `Strategy`, incluindo prova de design via provedor fake sem transação interativa ou arquivo local.
- Matrizes de compatibilidade em YAML (`docs/compat/`) com 1 linha por comando/flag/função/regra/diretiva para CLI/Config/Lint, SQLite, PostgreSQL, libSQL, Turso Database e Cloudflare D1, além de gerador automático (`scripts/generate_compat_report.py`).
- Catálogo de modos de falha em YAML (`docs/failure-modes/failure-modes.yaml`) ligado a requisitos e testes.
- 8 ADRs em `docs/adr/` e critérios de saída de Gates em `docs/gates/gates.md`.
- Plano de tarefas PR-sized para `G1`–`G4a` e épicos para `G4b`–`G11` em `tasks/`.
- Script de rastreabilidade (`scripts/validate_traceability.py`).
- 10 POCs executadas com resultados brutos em `poc/` (Go 1.26.12, Go 1.27.5, SQLite 3.54.1, PostgreSQL 15.20, PgBouncer 1.18.0, PostgreSQL 19.0, Atlas CE compilado e `wasilibs/go-pgquery`).
