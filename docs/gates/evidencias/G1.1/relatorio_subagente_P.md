# Relatório de Auditoria — Subagente P (Desempenho) — Commit `66f905d`

## Ambiente e Versões Medidas
- **OS / Kernel**: `Linux ace 6.12.105+ #1 SMP Sat Sep 19 19:37:41 UTC 2026 x86_64 GNU/Linux`
- **CPU**: `2` vCPUs `Intel(R) Xeon(R) Platinum 8481C` (`1` thread/core, `2` cores/socket)
- **RAM**: `7.8Gi` total (`6.9Gi` disponível, `0B` swap)
- **Disco**: `$WORKDIR` (`20G` total, `16G` livre no início, `15G` livre ao final após limpeza de `tmp_bench/`), `/` e `/tmp` (`4.0G` total, `3.5G` livre)
- **Go**: `go1.26.12 linux/amd64` e `go1.27.5 linux/amd64`
- **`benchstat`**: instalado via `golang.org/x/perf/cmd/benchstat`
- **SQLite embutido**: `3.54.1` via `modernc.org/sqlite v1.64.0` (zero CGO)
- **PostgreSQL**: `15.20 (Debian 15.20-0+deb12u1)` (porta descartável `55442`); `19.0` disponível no ambiente
- **Commit auditado**: `66f905d` (worktree isolado)

## Achados Principais

| ID | Gravidade | Arquivo:linha | Resumo | Correção proposta |
|---|---|---|---|---|
| **P-01 (item 52)** | erro | `poc/sqlite/poc04_05_06_test.go:281-294` | Hash antigo compara só 24 chars do texto e 8 últimos bytes do BLOB sem tamanho, concatenando com `\|`. Corrupção no meio colidiu: `src=c5a5f7782de5a2e3 == dst=c5a5f7782de5a2e3`. | Codificação binária inequívoca célula a célula: `uint32(nCols)` + `[tag(1B) + uint64_LE(len/bits) + raw_bytes]`, usando `math.Float64bits` para `REAL` (`+0.0` vs `-0.0` distintos). |
| **P-02 (POC 6)** | lento | `poc/sqlite/poc04_05_06_test.go:244-324` | Em 1M linhas (`1155.2MB`, `synchronous=FULL`), `COMMIT` levou `9.576s` (`25.6%` do lock de `37.418s`). `pprof`: `Syscall6=50.60%`, `seekAndWriteFd=23.83%`. | `PRAGMA wal_autocheckpoint = 0` durante rebuild + `PRAGMA wal_checkpoint(TRUNCATE)` **após** `COMMIT`. `COMMIT` caiu `9.576s -> 1.819s` (`5.3×`), `TOTAL_LOCK` `37.418s -> 27.989s` (`-25.2%`). |
| **P-03 (POC 6)** | melhoria | `poc/sqlite/poc04_05_06_test.go:258-300` | `stream_hash_copy`: hash `src` em streaming durante a cópia reduziu `verify` `8.221s -> 3.151s` (`-61.7%`), `TOTAL_LOCK` `37.418s -> 33.045s` (`-11.7%`). | Unificar encoder/decoder (`any`) entre cópia e verificação de `dst`. |
| **P-04 (item 47)** | lento | `pkg/provider/sqlite/sqlite.go:101-121` | `NeedsTableRebuild` força rebuild para `DROP COLUMN` e `NOT NULL`. SQLite `3.54.1` suporta nativamente `DROP COLUMN`, `SET/DROP NOT NULL`, `ADD/DROP CHECK`. | Usar `ALTER TABLE` nativo quando seguro (validar explicitamente FKs antes de `DROP COLUMN`). |
| **P-05 (item 48)** | lento | `pkg/provider/postgres/postgres.go:239-304` | N+1: `2.001` queries para `2.000` tabelas (`289.059ms` local; `1m0.319s` simulado `30ms` RTT). | Query única `pg_catalog` com `format_type`: `1` query, `87.007ms` local (`3.3×`), `117ms` RTT (`515×`). |
| **P-06 (item 48)** | lento | `pkg/provider/sqlite/sqlite.go:310-382` | N+1: `2.001` queries para `2.000` tabelas (`64.895ms`). | Query em lote `sqlite_master` + `pragma_table_info`: `1` query, `48.3ms` (`1.3×`). |
| **P-07 (item 49)** | lento | `pkg/provider/sqlite/sqlite.go:545-574`, `pkg/provider/postgres/postgres.go:458-487` | `RecordStepApplied` relê `ListRevisions` inteiro (`O(N)`/passo). `N=10.000`: SQLite `39.721ms`, PG `35.49ms`. | SQLite: lookup por PK (`170µs`, `233.4×`). PG: `UPDATE` atômico `jsonb` (`1.744ms`, `20.4×`). |
| **P-08 (item 50)** | melhoria | `pkg/plan/hash.go:17-29, 64-71` | `Compare`, `HashState`, `ComputeHash` e `json.Marshal` são lineares / `O(N log N)`. `10.000` tabelas: `Compare=10.14ms`, `HashState=17.32ms`, `ComputeHash=6.256ms`. | Manter atual e registrar benchmarks de referência. |

## Rebuild SQLite 1M linhas (~1.15 GB, `synchronous=FULL`)

| Variante | Backup | Copy | Verify | `DROP` | `COMMIT` | `TOTAL_LOCK` | Pico disco | SHA |
|---|---:|---:|---:|---:|---:|---:|---:|---|
| `baseline` | 8.259s | 10.490s | 8.221s | 871ms | 9.576s | **37.418s** | 3462.1 MB (3.00×) | `f3cf24f7e124` |
| `cache_64MB` | 9.261s | 10.403s | 8.494s | 941ms | 10.749s | 39.848s (+6.5%) | 3407.8 MB (2.95×) | `f3cf24f7e124` |
| `wal_autockpt_0` | 9.278s | 9.467s | 6.488s | 936ms | **1.819s** | **27.989s (-25.2%)** | 3462.1 MB (3.00×) | `f3cf24f7e124` |
| `secure_delete_off` | 9.341s | 9.381s | 6.578s | 942ms | 10.272s | 36.514s (-2.4%) | 3462.1 MB (3.00×) | `f3cf24f7e124` |
| `index_before_copy` | 8.626s | **20.290s** | 6.547s | 951ms | **15.409s** | **51.825s (+38.5%)** | 3467.4 MB (3.00×) | `f3cf24f7e124` |
| `stream_hash_copy` | 8.588s | 10.094s | **3.151s** | 917ms | 10.294s | **33.045s (-11.7%)** | 3462.1 MB (3.00×) | `8bad7d8b5402`\* |

\*Divergência de tipo de scan (`sql.Null*` vs `any`) no protótipo; unificar encoder em produção.

## `ALTER TABLE` nativo no SQLite 3.54.1

- `ADD COLUMN` nullable (`263µs`) e `NOT NULL DEFAULT const` (`119µs`): **Sim**
- `RENAME COLUMN` (`308–446µs`) e `RENAME TABLE` (`222–251µs`): **Sim**
- `DROP COLUMN` (100k linhas, `40.5–51.2ms`): **Sim (parcial)** — exige não indexada/PK/view/UNIQUE FK; **cautela**: coluna FK filha retornou OK com `FK=ON` (`305µs`), requer validação explícita.
- `ALTER COLUMN ... SET NOT NULL` (100k linhas sem NULL, `4.756ms`) / `DROP NOT NULL` (`86–109µs`): **Sim**
- `ADD CONSTRAINT ... CHECK(...)` (`3.75–7.74ms`) / `DROP CONSTRAINT` (`111–118µs`): **Sim**
- `ALTER COLUMN ... TYPE`: **Não** (`syntax error`) — exige rebuild 12-step.

## CLI (`version`) e Tamanho

- `cmd/stratum` base: `3.0 MB` (`2.0 MB` stripped), `median=1.63ms`, `p95=1.82ms`. Zero deps de `pgx`/`sqlite`/`wazero`.
- Stub + `postgres`: `4.4 MB` (`3.0 MB` stripped). Stub + `sqlite`: `9.0 MB` (`5.9 MB` stripped). Ambos: `10.0 MB` (`6.6 MB` stripped).

## O que não verificou e por quê
- PG 19.0 não rodado nesta bateria de benchmarks (apenas PG 15.20).
- Combinação simultânea `wal_autocheckpoint=0` + `stream_hash_copy` não medida junta.
- Divergência de `sha` no protótipo `stream_hash_copy`.
- Tamanho do binário com `pgx` não eliminado pelo dead-code linker.
- Estado pós-`DROP COLUMN` em coluna FK filha no SQLite 3.54.1.
- Latência de rede real (30 ms RTT foi simulado).
