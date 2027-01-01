# Relatório de Auditoria — Subagente Q (Qualidade, Segurança e Contratos) — Commit `66f905d`

- **Alvo**: Stratum commit `66f905d` (worktree isolado)
- **Ferramentas executadas**: Go `1.26.12`, Go `1.27.5`, `go vet ./...`, `gofmt -l pkg cmd`, `govulncheck@v1.11.0`, `go test -race -count=1 ./...`, `scripts/validate_traceability.py`, `scripts/check_skip_allowlist.py`.

## Achados Confirmados

| ID | Gravidade | Arquivo:Linha | Defeito reproduzido | Correção proposta |
| --- | --- | --- | --- | --- |
| **Q-001** | perda de dados | `pkg/provider/sqlite/sqlite.go:273-300`, `pkg/provider/postgres/postgres.go:205-225` | `DATA RACE` + `SIGSEGV` quando `Close()` é chamado concorrentemente com `Identity()`/`InspectRealm()`. `cleanCtx` em SQLite é descartado (`_ = cleanCtx`). | Proteger acesso a conexões com `sync.RWMutex` + flag `closed` retornando `ErrSessionClosed`. |
| **Q-002 (item 4)** | perda de dados | `pkg/diff/engine.go:64-75, 134-187` | `ToState == nil` gera `DROP TABLE` mesmo com `AllowDestructive == false`. | Recusar `ToState == nil` e bloquear qualquer `Change`/`Operation` com `Destructive: true` quando `!AllowDestructive`. |
| **Q-003 (item 5)** | erro | `pkg/provider/sqlite/sqlite.go:395-425` | `Acquire()` abre `BEGIN IMMEDIATE` na `migConn`; `BeginAtomic()` falha com `cannot start a transaction within a transaction`; `unlock()` faz `ROLLBACK` desfazendo `ExecNonTx`. | Separar lock de transação (`flock`/lock de arquivo no SQLite ou handle explícito sem segundo `BEGIN`). |
| **Q-004 (item 9)** | perda de dados | `pkg/provider/sqlite/sqlite.go:140-196, 346`, `pkg/provider/postgres/postgres.go:80-136` | SQL injection por aspas duplas em nomes de tabela/coluna/schema/PK/tipo/default. | Helper `quoteIdent(s)` escapando `"` como `""` (e rejeitando `\x00`) em todos os renderers e `PRAGMA`. |
| **Q-005 (item 22)** | erro | `pkg/cli/cli.go:24-25`, `pkg/cli/cli_test.go:76-81` | Códigos de saída trocados: código usa `2=drift, 3=lint`; spec define `2=lint, 3=drift`. | Alinhar com a spec (`ExitLintError = 2`, `ExitDrift = 3`). |
| **Q-006 (item 23)** | erro | `pkg/cli/cli.go:98-114, 130-138` | Flags desconhecidas (`--unknown-flag`) e `--config /nonexistent` sem comando retornam exit `0`. | Validar flags contra allowlist explícita e checar `--config` antes do retorno de help. |
| **Q-007 (item 19)** | erro | `pkg/provider/sqlite/sqlite.go:42-73` | `:memory:` abre 2 conexões com bancos separados (`InspectRealm` vê 0 tabelas). | Usar conexão única compartilhada ou DSN `file:<id>?mode=memory&cache=shared`. |
| **Q-008 (item 7)** | erro | `pkg/provider/sqlite/sqlite.go:225-227`, `pkg/provider/postgres/postgres.go:170` | SQLite inclui `size` no `DatabaseID` (muda a cada escrita); PG usa só `pg_oid:<oid>` (colide entre clusters). | SQLite: `dev:ino` (Unix) / `volume:fileIndex` (Windows). PG: vincular aprovação a `ClusterID` + `DatabaseID`. |
| **Q-009 (item 6)** | perda de dados | `pkg/provider/sqlite/sqlite.go:384-393` | `ProbeActiveLock` retorna `true` sem testar nada; `IsEmptyForDev` PG ignora funções/enums/sequences/matviews/schemas. | SQLite: retornar `false, nil, ErrLockUnsupported`. PG: checar `pg_catalog` completo e falhar fechado na dúvida. |
| **Q-010 (item 14)** | erro | `pkg/plan/hash.go:23-28` | UTF-8 inválido colide (`hash("\xfe") == hash("\xff")`). | Validar `utf8.ValidString` em todos os campos string antes de `json.Marshal`. |
| **Q-011 (item 15)** | erro | `pkg/plan/approval.go:61-180` | `approved_by` fora do HMAC; separador `\|` ambíguo; subpasta de repo Git passa; chave `0644` aceita; JSON corrompido sobrescrito; `ttl <= 0` aceito; `git` ausente fail-open; escrita não atômica. | Assinar todos os campos com codificação JSON/length-prefixed; `git rev-parse --show-toplevel` fail-closed; checar `0600`; recusar arquivo corrompido; rejeitar `ttl <= 0`; escrita atômica + `O_CREATE|O_EXCL`. |
| **Q-012 (item 16)** | erro | `pkg/secret/secret.go:125-156` | `authToken` passa em `--dev-url` e `--to`; userinfo com senha passa em `--url`; `Redactor` não é conectado a erros. | Inspecionar todas as flags/argumentos com URL e redigir segredos/senhas em erros. |
| **Q-013 (itens 18, 20)** | erro | `pkg/provider/sqlite/sqlite.go:37, 444-454`, `pkg/provider/postgres/postgres.go:35` | `OpenOptions` ignoradas; `OpRestoreSetting` sem captura assume `foreign_keys=1`. | Retornar erro para `OpenOptions` não suportadas; exigir captura prévia em `OpRestoreSetting` e reler após restaurar. |
| **Q-014 (item 17)** | incompatível | `pkg/provider/provider.go`, `pkg/plan/hash.go`, `pkg/plan/approval.go`, `pkg/secret/secret.go` | Erros sentinela duplicados (`ErrPlanHashMismatch` vs `ErrHashMismatch`, etc.). | Unificar em única definição canônica e re-exportar por alias quando conveniente. |
| **Q-015 (item 31)** | incompatível | `LICENSE:1-167` | `LICENSE` adulterada (`1313` palavras, SHA-256 `77c6bef...`, frase final alterada). | Substituir pelo texto oficial Apache 2.0 (SHA-256 `cfc7749b...`). |
| **Q-016 (item 29)** | melhoria | `pkg/provider/fake/fake.go`, `pkg/provider/postgres/postgres.go`, `pkg/provider/sqlite/sqlite.go` | 3 arquivos fora do `gofmt`. | Rodar `gofmt -w` e checar no CI. |

## O que não verificou e por quê
- `golangci-lint` não estava instalado no ambiente; foram rodados `go vet ./...`, `gofmt -l` e `govulncheck ./...`.
- Parte final do texto detalhado de retornos `_` e Bloco G truncada na leitura de saída do subagente; todos os pontos foram re-verificados diretamente no repositório durante a Etapa 3.
