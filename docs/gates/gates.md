# Critérios de Saída dos Gates (`docs/gates/gates.md`)

Nenhum Gate pode ser declarado concluído sem evidência objetiva de **todos** os critérios abaixo.

## Gate 0.5 — Fundação, Specs e POCs (Concluído)
- Repositório Git local criado com layout completo da Seção E e commits organizados (sem remote, sem código de produção).
- Todas as 14 correções obrigatórias da Seção A consolidadas em fonte única normativa (`docs/specs/` e `docs/providers/`).
- Matrizes YAML separadas para CLI/Config/Lint, SQLite, PostgreSQL, libSQL, Turso Database e D1 com relatório gerado automaticamente (`docs/compat/REPORT.md`).
- Todas as 10 POCs executadas com saídas brutas registradas em `poc/outputs/`.
- `python3 scripts/validate_traceability.py` encerrando com código `0`.
- Crítica de Revisor Independente (lendo apenas o repositório) registrada e lacunas sanadas.
- **Parada obrigatória**: aguardar aprovação explícita do usuário antes de iniciar o Gate 1.

## Gate 1 — Contratos Provados em Bancos Reais
- `pkg/schema`, `pkg/plan` (`PlanHash` cobrindo todos os campos via teste de mutação + ops tipadas), `pkg/provider` (7 interfaces + `RevisionStore` + 4 eixos), `pkg/secret`, `pkg/cli` (exit codes `0`/`1` + `--detailed-exit-codes`).
- Comandos e esquemas de nuvem (`atlas://`, `login`, `push`) retornando erro claro.
- Provas de contrato passando em **SQLite real**, **PostgreSQL 15 e 19 reais** e **`pkg/provider/fake`**.
- CI verde em Go 1.26 e Go 1.27 com verificador da allowlist de `t.Skip`.

## Gate G1.2 — Segurança de Dados e Relatório Verdadeiro (Atual — aguardando revisão)
- Itens `A1–A16` e `B1–B6` rastreados em `docs/gates/status.yaml` e verificados por `scripts/check_status.py`.
- Evidências reais sem `SKIP` em SQLite (`modernc.org/sqlite`), PostgreSQL 15.20 e PostgreSQL 19.0.
- POC 6 reexecutada em 1.000.000 de linhas (~1 KB/linha) com detecção de corrupção.
- **Parada obrigatória**: G1 não aprovado; contratos não congelados; G2 não autorizado.

## Gate 2 — Leitura, HCL, Diff e DevDB Guard
- `atlas.hcl` (`env`, `var`, `external_schema` com env vars extras), `schema inspect`, `schema diff`, `atlas:pos`.
- DevDB Guard fail-closed provado em SQLite e PostgreSQL (aliases, sockets, role restrita, mesmo cluster com objetos globais, banco não vazio).
- Objetos desconhecidos bloqueando planejamento (nunca gerando `DROP`).

## Gate 3 — Migração Segura SQLite + Lint Crítico
- `migrate diff`, `migrate hash`, `migrate validate`, `migrate apply` em SQLite.
- `atlas.sum` byte-a-byte idêntico ao Atlas CE (LF/CRLF) + diagnóstico CRLF + `.gitattributes`.
- `HCL-12` (views) + `HCL-14` (triggers) + rebuild 12 passos com verificação de conteúdo esperado + backup `VACUUM INTO ?` sob lock + `AuthAttach` em `Conn1` + `AtomicTx`.
- Lint destrutivo/data-depend (`DS*`/`DD*`), `CFG-15`, `MIG-12` (`atlas:nolint`) e bloqueio de `BEGIN`/`COMMIT`/`ROLLBACK`/`SAVEPOINT` mesmo sem lint.

## Gate 4a — SQLite Usável em Produção
- `migrate lint`, pre-checks, `migrate status`, `migrate drift`, `migrate test` (`txtar` + `assert`), `restore` via SQLite Online Backup API (`NewRestore`).
- Teste automatizado de alternância **Atlas CE ↔ Stratum** sem drift no mesmo projeto SQLite.

## Gate 4b — SQLite Completo
- `migrate down` (primeiro!), `checkpoint`, `rebase`, `edit`, `rm`, regras customizadas, `schema apply/fmt/clean/test`.

## Gate 5–G7 — PostgreSQL 15–19 (Básico, Avançado, Usável)
- G5: provedor PG (`pgx/v5` + `wasilibs/go-pgquery` lazy), `LNT-06..08`, `statement_timeout` seguro em `CONCURRENTLY`, aviso/retomada `ADD VALUE`, `docker://` opcional.
- G6: views/matviews/triggers/functions/enums/sequences/extensions/partitions/RLS, SCRAM-SHA-256, recursos PG 18 e PG 19.
- G7: `migrate lint/drift/test/down`, recuperação de índice inválido e queda no `COMMIT`, alternância Atlas CE ↔ Stratum em PG 15–19.

## Gate 8–G11 — Paridade Completa & Provedores SQLite de Borda
- G8: paridade restante CLI/HCL atingindo 100% da matriz núcleo.
- G9: `libSQL` / Turso Cloud (`libsql://`).
- G10: Cloudflare D1 (`d1://`).
- G11: `Turso Database` Rust (`turso://`).
