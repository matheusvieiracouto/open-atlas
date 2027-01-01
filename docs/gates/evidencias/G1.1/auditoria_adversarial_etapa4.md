# Auditoria Adversarial Independente — Etapa 4 (sobre `bbaa45e`)

Escopo: auditoria estática read-only executada por subagente independente sem acesso a relatórios anteriores nem ao prompt do usuário.

## Achados CRÍTICOS / ALTOS (corrigidos no Commit 8)

1. **ALTO — Bypass de `ValidateCLIFlags` com DSN `key=value` (libpq) e URL malformada (`pkg/secret/secret.go:162-183`)**: `checkRemoteURLSecret` agora detecta `password=`, `sslpassword=`, `passfile=` e falha fechado em erro de `url.Parse`.
2. **ALTO — Colisão de `DatabaseID` em PostgreSQL sem `pg_control_system()` (`pkg/provider/postgres/postgres.go:205-214`)**: `DatabaseID` alterado para `pg:unverified-cluster:oid:<oid>` (evita colisão silenciosa com `pg_oid:<oid>`).
3. **ALTO — `parseSQLiteDSN` descartava `?mode=ro` e `sqlite://...?mode=memory` (`pkg/provider/sqlite/sqlite.go:118-134`)**: query params preservados e prefixo `file:` removido do `lockFile`.
4. **ALTO — Leak de `lockMu`/lockfile em `sqlite.Acquire` com `ctx` cancelado (`pkg/provider/sqlite/sqlite.go:551-591`)**: `ctx.Err()` verificado antes de adquirir o lock ou criar o arquivo.
5. **ALTO — `validatePlanUTF8` incompleto (`pkg/plan/hash.go:19-58`)**: substituído por `validateUTF8Deep` via reflexão cobrindo todos os campos exportados, slices e maps em `ComputeHash` e `HashState`.
6. **ALTO — `ApprovalStore.EnsureNotGitTracked` fail-open em subdiretório (`pkg/plan/approval.go:70-107`)**: agora sobe diretórios pais em busca de `.git` em qualquer falha de `git rev-parse` e valida tamanho mínimo da chave (`>= 32`) em `Verify`.
7. **ALTO — `ChangeRebuildTable` sem `Destructive: true` (`pkg/diff/engine.go:106-116`)**: marcado como `Destructive: true` quando colunas são removidas entre origem e destino.

## Outros achados registrados para G2+

- **MÉDIO**: `pkg/diff` omite comparação de PK, índices, FKs, checks, triggers, views, enums, funções, sequences, RLS e roles; `sqlite.Identity` faz fallback em erro de `os.Stat` e usa `:memory:` fixo; `sqlite.ExecuteTypedOp` ignora `tx` ativo; `sqlite.inspectTableLocked` usa `strings.Contains` para `STRICT`/`WITHOUT ROWID` e deixa `Generated.Expr` vazio; `registry.Open` interpola DSN bruto em erro; `cli.Run` inicia `Redactor` vazio.
- **BAIXO**: `sqlite.RecordStepApplied` é read-modify-write não atômico; `cli.flagValue` checa apenas a primeira ocorrência de `--config`; `ValidateConfigText` usa substring literal.
