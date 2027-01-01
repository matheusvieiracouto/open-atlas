# ADR-007: Parser SQL PostgreSQL em WASM (`wasilibs/go-pgquery`) com Carregamento Lazy e Cache de Compilação em Disco

- **Status**: Aceito e Atualizado (PR-0 — provado na POC 10 em Go 1.27.5)
- **Contexto**: Precisamos do parser oficial `libpg_query` (PostgreSQL) sem exigir CGO no binário. Na avaliação inicial, o cold start sem cache de compilação atingiu `1.54s` e `VmRSS = 269.77 MB` (`VmHWM = 269.77 MB`), ultrapassando o orçamento desejado de CLI local (`< 500 ms` e `< 100 MB` em execuções recorrentes).

## Medições Reais (POC 10 — `poc/outputs/poc10_pgquery_wasm.txt`, Go 1.27.5)

| Modo (processo OS isolado) | Tempo de inicialização | OS `VmRSS` | OS `VmHWM` (pico) | Observação |
| --- | ---: | ---: | ---: | --- |
| `wasilibs/go-pgquery` padrão (sem cache em disco) | `1.54 s` | `269.77 MB` | `269.77 MB` | Compila WASM do zero a cada invocação CLI |
| `wazero.NewCompilationCacheWithDir` — 1ª execução (cache frio) | `1.43 s` | `266.45 MB` | `291.30 MB` | Popula cache em `os.UserCacheDir()/stratum/wasm-cache` |
| `wazero.NewCompilationCacheWithDir` — 2ª+ execução (cache quente) | **`246.5 ms`** | **`38.82 MB`** | **`38.82 MB`** | **6.2x mais rápido** e **7x menos RAM** |
| Parse de 100 statements DDL (em regime) | `7.96 ms/arquivo` (`79.6 µs/stmt`) | — | — | 100% compatível com gramática real do PostgreSQL |

## Comparação de Alternativas

| Alternativa | Prós | Contras | Decisão |
| --- | --- | --- | --- |
| **1. `wazero` + `libpg_query.wasm` com cache em disco + lazy init** | Zero CGO; binário único Linux/macOS/Windows; fidelidade 100% ao parser oficial PG; **246 ms / 38.8 MB** com cache quente; **0 ms / 0 MB** em comandos SQLite. | 1ª execução por máquina/versão paga `1.43s / ~291 MB`; exige wrapper próprio sobre `wazero` (pois `wasilibs/go-pgquery` padrão não ativa `WithCompilationCache`). | **ESCOLHIDA (G5)** |
| **2. `pganalyze/pg_query_go/v6` (CGO)** | Cold start `< 5 ms`, `< 20 MB` RAM. | Exige toolchain C (`gcc`/`clang`) em Linux, macOS e Windows; quebra cross-compilation simples e binário estático CGO-free. | Rejeitada como padrão (pode existir como build tag opcional `cgo_pgquery` no futuro) |
| **3. Parser SQL PostgreSQL escrito em Go puro** | Zero CGO, baixo cold start. | Alto custo de manutenção; cobertura incompleta da gramática PG 15–19 (`REPACK`, `NOT ENFORCED`, `MERGE`, `GENERATED VIRTUAL`), risco de falsos negativos no lint. | Rejeitada |

## Decisão Normativa
1. O parser PostgreSQL **nunca** é carregado no `init()` nem em comandos SQLite, `version`, `help` ou `migrate hash/validate` de SQLite (`REQ-PG-001`).
2. No G5, o wrapper de parser PG instancia `wazero` com `sync.Once` **e** `wazero.NewCompilationCacheWithDir(filepath.Join(os.UserCacheDir(), "stratum", "wasm-cache"))` (com fallback transparente para memória se o diretório de cache não for gravável).
