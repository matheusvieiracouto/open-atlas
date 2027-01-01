# 02 — Arquitetura do Sistema

## Grafo de Dependências de Pacotes (Sem Ciclos de Import)

A árvore de pacotes foi desenhada em camadas estritamente acíclicas (DAG) para eliminar a duplicação entre `pkg/diff` e `Dialect.Diff` e fixar a posição canônica de `ExecutionPlan`:

```
cmd/stratum
  └── pkg/cli          (flags, saída, exit codes, formatação)
        ├── pkg/config (avaliação atlas.hcl, env, var, external_schema)
        ├── pkg/migrate(diretório, atlas.sum, status, drift, apply, down, test)
        ├── pkg/lint   (regras estáticas, destrutivas, lock/concurrent, custom)
        └── pkg/executor (orquestração de sessão, lock, backup, AtomicTx, recovery)
              ├── pkg/devguard (proteção fail-closed de DevDB)
              ├── pkg/secret   (resolução em memória, SCRAM-SHA-256, redação)
              └── pkg/provider (contratos: Provider, Dialect, Engine, Transport, Strategy,
                                Inspector, Executor, Locker, BackupProvider, TxHandle,
                                DiffHooks, TargetIdentity, RevisionStore)
                    ├── pkg/provider/sqlite
                    ├── pkg/provider/postgres
                    ├── pkg/provider/libsql   (G9)
                    ├── pkg/provider/d1       (G10)
                    ├── pkg/provider/turso    (G11)
                    └── pkg/provider/fake     (prova de contrato em testes)
              └── pkg/diff     (motor genérico de diff; recebe DiffHooks do provider)
                    └── pkg/plan   (ExecutionPlan, Operation tipada, PlanHash, approvals)
                          └── pkg/schema (AST neutro de Realm, Schema, Table, View, Trigger, Index, Func, Role...)
```

### Decisões-Chave de Eliminação de Acoplamento

1. **`pkg/schema` é a base pura**: não importa nenhum driver, parser ou provedor.
2. **`pkg/plan` depende apenas de `pkg/schema` e stdlib**: define `TargetIdentity`, `Capabilities`, `StrategyProfile`, `ExecutionPlan`, `PlanGroup`, `Operation`, `TypedOperation`, `PlanRequest`, `SecretRef`, `BackupSpec`, `LintReport`, `approvals.json` e `PlanHash`. **Mover `TargetIdentity` para `pkg/plan` garante zero ciclo de import entre `pkg/plan` e `pkg/provider`.**
3. **Module path provisório**: `module stratum` (Go >= 1.26); substituível por `github.com/<org>/stratum` na publicação.
3. **`pkg/diff` é o único motor de diff**: provedores **não** implementam um `Dialect.Diff` duplicado; eles fornecem `DiffHooks` (normalização de tipos, default expressions, capacidades de `ALTER TABLE`, detecção de rebuild obrigatório, geração de SQL por mudança).
4. **Separação em 4 eixos na família SQLite (e demais provedores)** — ver detalhes e prova com provedor fake em [`docs/providers/contrato.md`](providers/contrato.md):
   - **`Dialect`**: gramática SQL, tipos, regras de diff e planejamento de DDL (ex.: `sqlite`, `postgres`).
   - **`Engine`**: motor concreto e versão (ex.: `sqlite 3.54.1`, `libsql/sqld`, `turso-db`, `cloudflare-d1`, `postgres 15..19`).
   - **`Transport`**: mecanismo de acesso (`local-file`, `tcp/unix-conn`, `hrana-http-ws`, `d1-http-rest`, `turso-http-ffi`).
   - **`Strategy`**: capacidades operacionais concretas (`TxStrategy`, `LockStrategy`, `BackupStrategy`, `RebuildStrategy`, `RecoveryStrategy`).

## Fluxo Ponta-a-Ponta de uma Operação (`migrate apply` / `schema apply`)

1. **Configuração (`pkg/config`)**: carrega `atlas.hcl` / flags, valida variáveis e resolve URLs; rejeita esquemas de nuvem (`atlas://`) imediatamente.
2. **Descoberta de Provedor (`pkg/provider`)**: abre `Session` tipada com conexões explícitas (`MigrationConn` com authorizer quando aplicável, `AuxConn` para backup/lock/inspeção, `TargetIdentity`).
3. **DevDB Guard (`pkg/devguard`)**: quando `--dev-url` é usado, executa prova ativa (advisory lock cruzado + `system_identifier` no PG + verificação de banco vazio/descartável).
4. **Inspeção + Diff + Lint (`pkg/diff`, `pkg/lint`)**: lê estado atual (`Inspector`), calcula mudanças (`pkg/diff` + `DiffHooks`), bloqueia em objetos não suportados e roda verificações de segurança/lint.
5. **Planejamento Imutável (`pkg/plan`)**: gera `ExecutionPlan` completo com todo SQL resolvido, operações tipadas, referências de segredos (sem plaintext) e `PlanHash` (SHA-256 canônico).
6. **Aprovação / Validação (`--expect-plan-hash` / `approvals.json`)**: compara hash esperado antes de tocar no banco alvo.
7. **Execução Segura (`pkg/executor`)**:
   - Adquire lock exclusivo (`Locker`) na conexão dona do lock.
   - Executa backup (`BackupProvider`) sob proteção de escrita (em SQLite: `Conn1 BEGIN IMMEDIATE` + `Conn2 VACUUM INTO ?`).
   - Executa `AtomicTx` (DDL + registro na `RevisionStore` no mesmo `COMMIT`) ou grupos explícitos para operações não-transacionais (`CONCURRENTLY`, `ADD VALUE` em PG 15–16).
   - Em falha, executa `Cleanup` com `context.WithoutCancel` (descartando a conexão se o cleanup falhar) e orienta/executa recuperação determinística (ex.: `Online Backup API NewRestore` no SQLite ou `DROP INDEX CONCURRENTLY` no PG).
