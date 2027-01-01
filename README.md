# Stratum

> **Status: 100% da Matriz no Escopo (155/155) — SQLite, PostgreSQL 15–19, libSQL, Cloudflare D1 e Turso (`schema inspect/diff/apply/fmt/clean/test/plan`, `migrate new/diff/hash/validate/status/apply/drift/lint/test/down/set/checkpoint/rebase/edit/rm/import`, `restore`).**
> Binário estático 100% local, em Go puro (`CGO_ENABLED=0`), sob licença **Apache 2.0**. Nome `"stratum"` provisório.

Stratum é uma CLI 100% local e independente para *schema-as-code* e migrations versionadas, compatível com os formatos de arquivo (`atlas.hcl`/`stratum.hcl`, `atlas.sum`, `atlas_schema_revisions`), comandos, funções HCL e regras de lint do Atlas Community Edition — sem conta em nuvem, sem telemetria e sem dependências CGO.

## Destaques e Garantias de Integridade

- **Zero CGO e 100% Local**: Compila com `CGO_ENABLED=0` para todos os 5 provedores (`modernc.org/sqlite`, `pgx/v5`, cliente Hrana v2 HTTP/WebSocket puro Go para `libSQL`/`Turso`, e cliente REST API v4 para `Cloudflare D1`). Recursos de nuvem (`atlas://`, `cloud {}`, `login/logout/whoami`, `registry`, `push`) são rejeitados explicitamente.
- **Proteção Contra Perda de Dados**:
  - **SQLite**: rebuild seguro em 12 passos com verificação de conteúdo por hash SHA-256 tipado, releitura obrigatória de `PRAGMA foreign_keys = OFF`, backup pré-aplicação `VACUUM INTO` (exigindo `>= 3,5x` espaço livre), authorizer bloqueando `SQLITE_ATTACH` e restauração via Online Backup API (`stratum restore`).
  - **PostgreSQL 15–19**: DevDB Guard com advisory lock cruzado e bloqueio de PgBouncer transaction pooling, `CREATE/DROP INDEX CONCURRENTLY` com `statement_timeout` seguro, detecção fail-closed de índices inválidos (`indisvalid = false`), reconciliação pós-queda no `COMMIT`, `SCRAM-SHA-256` local (RFC 5803) e recursos modernos de PG 18–19 (`GENERATED VIRTUAL`, `NOT NULL` nomeado, `REPACK CONCURRENTLY`, `ALTER CONSTRAINT ENFORCED`, forward FKs).
  - **libSQL**: transporte Hrana v2 HTTP (`/v2/pipeline`) e WebSocket (RFC 6455) sem CGO, lock lógico remoto com lease TTL (`stratum_schema_locks`), detecção de `ErrAmbiguousStep` em perda de rede/baton e checklist PITR.
  - **Cloudflare D1**: validação estática local dos limites da plataforma (`100 KB`, `100` colunas, `100` parâmetros, `30s`), bloqueio de rebuild quando há FK `ON DELETE CASCADE`/`SET NULL`/`SET DEFAULT`, exclusão automática de `_cf_KV` e `d1_migrations`, exportação Wrangler (`--export-wrangler`) e registro de bookmark Time Travel (`0600`).
  - **Turso**: provedor `turso://` distinto de `libsql://` com detecção de capacidades, Turso Sync CDC com `Pull` obrigatório antes de inspecionar/migrar/travar e `Push` pós-escrita com `ErrAmbiguousStep`, além de checklist PITR (`--from-db --timestamp`).
- **Higiene Estrita de Segredos**: Tokens e senhas são proibidos em flags CLI e URLs/query strings (lidos apenas por variáveis de ambiente ou arquivos regulares `0600` abertos com `O_NOFOLLOW | O_NONBLOCK` e limite de tamanho), com redação automática em logs, planos e erros.

## Instalação

### Via mise

O Stratum é empacotado seguindo as boas práticas do [mise](https://mise.jdx.dev/) (binários estáticos `CGO_ENABLED=0`, `checksums.txt` SHA-256 e GitHub Artifact Attestations em [`.goreleaser.yaml`](.goreleaser.yaml) e [`.github/workflows/release.yml`](.github/workflows/release.yml)):

```sh
mise use -g github:<owner>/stratum
stratum version
```

Veja detalhes de `mise.toml`, `mise lock`, backend `go:` e tasks locais em [`docs/guides/instalacao-mise.md`](docs/guides/instalacao-mise.md).

### Compilação local (zero CGO)

```sh
CGO_ENABLED=0 go build -o stratum ./cmd/stratum
./stratum version
```

## Início Rápido

### 1. SQLite local

```sh
# Inspecionar schema existente em HCL ou SQL
stratum schema inspect --url "sqlite://./app.db"

# Gerar migration versionada + atualizar atlas.sum
stratum migrate diff add_users \
  --dir "file://migrations" \
  --to "file://schema.sql" \
  --dev-url "sqlite://file?mode=memory"

# Validar e aplicar com backup automático
stratum migrate lint --dir "file://migrations" --dev-url "sqlite://file?mode=memory"
stratum migrate apply --url "sqlite://./app.db" --dir "file://migrations"
```

### 2. PostgreSQL 15–19

```sh
# Use PGPASSWORD ou arquivo .pgpass (nunca passe senhas na URL/CLI)
export PGPASSWORD="..."
stratum schema diff \
  --from "postgres://postgres@localhost:5432/app?sslmode=disable" \
  --to "file://schema.hcl" \
  --dev-url "postgres://postgres@localhost:5432/app_dev?sslmode=disable"

stratum migrate apply \
  --url "postgres://postgres@localhost:5432/app?sslmode=disable" \
  --dir "file://migrations"
```

### 3. libSQL, Cloudflare D1 e Turso

```sh
# libSQL (Hrana v2 HTTP/WS puro Go — token via env ou arquivo 0600)
export LIBSQL_AUTH_TOKEN="..."
stratum schema inspect --url "libsql://meu-banco.turso.io"

# Cloudflare D1 (REST API v4 + exportação Wrangler)
export CLOUDFLARE_API_TOKEN="..."
stratum schema inspect --url "d1://<account_id>/<database_id>"
stratum migrate diff init --dir "file://migrations" --to "file://schema.sql" \
  --dev-url "sqlite://file?mode=memory" --export-wrangler --wrangler-dir ./wrangler-migrations

# Turso (provedor turso:// com detecção de capacidades, Sync CDC e PITR)
export TURSO_AUTH_TOKEN="..."
stratum schema inspect --url "turso://meu-banco.turso.io"
```

### Exemplo de `atlas.hcl` / `stratum.hcl`

```hcl
env "local" {
  url = "sqlite://./app.db"
  dev = "sqlite://file?mode=memory"
  src = "file://schema.sql"
  migration {
    dir = "file://migrations"
  }
}
```

## Compatibilidade e Cobertura vs Atlas CE

Compatibilidade com o formato de arquivos, `atlas.sum`, tabela `atlas_schema_revisions`, comandos, funções HCL e flags do Atlas Community Edition é **meta verificável por testes automatizados** — nunca afirmação genérica. Toda a tabela abaixo é gerada automaticamente a partir de `docs/compat/*.yaml` via `python3 scripts/generate_compat_report.py`.

<!-- COMPAT_MATRIX_START -->
<!-- Gerado automaticamente por scripts/generate_compat_report.py a partir de docs/compat/*.yaml. Não edite manualmente. -->

- **Cobertura Geral (No Escopo):** `████████████████████` **155/155 (100.0%)** comprovados por teste automatizado
- **Núcleo Ativo (CLI/Config/Lint + SQLite + PostgreSQL 15–19):** `████████████████████` **131/131 (100.0%)** comprovados por teste automatizado
- **Fora de Escopo (100% Local — Atlas Cloud):** **12** itens rejeitados explicitamente (`login`, `logout`, `whoami`, `registry`, `schema/migrate push`, `atlas://`, `cloud {}`, `remote_dir`)

| Área / Provedor | Cobertura Comprovada | ✅ Suportado | 🟡 Parcial | ⬜ Planejado | 🚫 Fora de Escopo | Meta (No Escopo) |
| --- | --- | ---: | ---: | ---: | ---: | ---: |
| [CLI, Config, Migrations e Lint](docs/compat/cli_config_lint.yaml) | `██████████` **100.0%** | 74 | 0 | 0 | 8 | 74 |
| [SQLite](docs/compat/sqlite.yaml) | `██████████` **100.0%** | 25 | 0 | 0 | 0 | 25 |
| [PostgreSQL](docs/compat/postgres.yaml) | `██████████` **100.0%** | 32 | 0 | 0 | 2 | 32 |
| [libSQL](docs/compat/libsql.yaml) | `██████████` **100.0%** | 9 | 0 | 0 | 1 | 9 |
| [Turso](docs/compat/turso.yaml) | `██████████` **100.0%** | 6 | 0 | 0 | 0 | 6 |
| [Cloudflare D1](docs/compat/d1.yaml) | `██████████` **100.0%** | 9 | 0 | 0 | 1 | 9 |
| **TOTAL GERAL** | `██████████` **100.0%** | **155** | **0** | **0** | **12** | **155** |

> **Legenda:** `✅ Suportado` = implementado e comprovado por teste automatizado (`status: tested`) · `🟡 Parcial` = implementado sem cobertura completa de teste (`status: implemented`) · `⬜ Planejado` = no roadmap (`status: planned`) · `🚫 Fora de escopo` = Atlas Cloud / não aplicável (`parity: unsupported`).  
> **Paridade:** `strict` = comportamento idêntico ao Atlas CE · `divergência` = decisão intencional de segurança/local-only (ver [`docs/compat/DIVERGENCIAS.md`](docs/compat/DIVERGENCIAS.md)) · `extensão` = recurso exclusivo do Stratum. Relatório completo com `test_ref` em [`docs/compat/REPORT.md`](docs/compat/REPORT.md).

### Itens Intencionalmente Fora de Escopo (com Justificativa)

Estes itens **não entram no denominador da meta de 100%** por decisão arquitetural explícita (ferramenta 100% local, binário estático puro Go sem CGO, versões EOL descartadas ou limitações nativas do provedor):

| ID | Área / Provedor | Recurso | Justificativa |
| --- | --- | --- | --- |
| `CLI-90A` | CLI, Config, Migrations e Lint | `login` | Fora de escopo 100% local; retorna erro claro |
| `CLI-90B` | CLI, Config, Migrations e Lint | `logout` | Fora de escopo 100% local; retorna erro claro |
| `CLI-90C` | CLI, Config, Migrations e Lint | `whoami` | Fora de escopo 100% local; retorna erro claro |
| `CLI-91A` | CLI, Config, Migrations e Lint | `schema push` | Fora de escopo 100% local; retorna erro claro |
| `CLI-91B` | CLI, Config, Migrations e Lint | `migrate push` | Fora de escopo 100% local; retorna erro claro |
| `CLI-92` | CLI, Config, Migrations e Lint | `atlas:// URL scheme` | Fora de escopo 100% local; rejeitado explicitamente |
| `CLI-93A` | CLI, Config, Migrations e Lint | `registry` | Fora de escopo 100% local; retorna erro claro |
| `CLI-93B` | CLI, Config, Migrations e Lint | `data "remote_dir"` | Fora de escopo 100% local; rejeitado explicitamente |
| `PG-90A` | PostgreSQL | `PostgreSQL 12 (EOL)` | Removido por decisão do Gate 0 |
| `PG-90B` | PostgreSQL | `PostgreSQL 13 (EOL)` | Removido por decisão do Gate 0 |
| `LIB-90` | libSQL | `Réplicas embarcadas via go-libsql (CGO)` | Exige CGO; fora do escopo binário estático puro Go |
| `D1-90` | Cloudflare D1 | `Transações interativas SQL no D1 (BEGIN, COMMIT, SAVEPOINT)` | Limitação nativa do Cloudflare D1 |

### Mapeamento Completo por Área (Expansível)

<details>
<summary><strong>CLI, Config, Migrations e Lint</strong> (Núcleo ativo) — <code>██████████</code> <strong>74/74 (100.0%)</strong> suportados · 0 planejados · 8 fora de escopo</summary>

| ID | Categoria | Recurso | Status | Paridade | Gate | Notas |
| --- | --- | --- | --- | --- | --- | --- |
| `CLI-01` | command | schema inspect | ✅ Suportado | `strict` | G2 | Inspeção em HCL, SQL e JSON |
| `CLI-02` | command | schema diff | ✅ Suportado | `strict` | G2 | Comparação entre dois estados |
| `CLI-03` | command | schema apply | ✅ Suportado | `strict` | G4b | Aplicação declarativa direta com aprovação e recuperação |
| `CLI-04` | command | schema fmt | ✅ Suportado | `strict` | G4b | Formatação canônica HCL |
| `CLI-05` | command | schema clean | ✅ Suportado | `strict` | G4b | Limpeza protegida pelo DevDB Guard |
| `CLI-06` | command | schema test | ✅ Suportado | `strict` | G4b | Testes declarativos de schema |
| `CLI-07` | command | schema plan | ✅ Suportado | `strict` | G8 | Geração, gravação (--out) e inspeção verificada (--plan) de ExecutionPlan com PlanHash compatível com schema apply |
| `CLI-08` | command | migrate diff | ✅ Suportado | `strict` | G3 | Gera migration versionada + atualiza atlas.sum |
| `CLI-09` | command | migrate apply | ✅ Suportado | `strict` | G3 | Execução versionada com tabela atlas_schema_revisions |
| `CLI-10` | command | migrate hash | ✅ Suportado | `strict` | G3 | atlas.sum idêntico byte a byte ao Atlas CE |
| `CLI-11` | command | migrate validate | ✅ Suportado | `strict` | G3 | Validação de integridade + replay em dev database |
| `CLI-12A` | command | migrate status | ✅ Suportado | `strict` | G4a | Status de revisões aplicadas e pendentes |
| `CLI-12B` | command | migrate drift | ✅ Suportado | `strict` | G4a | Detecção de drift entre banco real e histórico |
| `CLI-12C` | command | migrate lint | ✅ Suportado | `strict` | G4a | Análise estática de segurança em migrations |
| `CLI-12D` | command | migrate test | ✅ Suportado | `strict` | G4a | Testes automatizados sobre diretório de migrations |
| `CLI-13` | command | migrate down | ✅ Suportado | `strict` | G4b | Reversão controlada de revisões |
| `CLI-14` | command | migrate new | ✅ Suportado | `strict` | G3 | Criação de arquivo de migration em branco |
| `CLI-15` | command | migrate set | ✅ Suportado | `strict` | G8 | Marcação atômica de baseline/resolved ou reset em atlas_schema_revisions (SQLite e PostgreSQL) |
| `CLI-16` | command | migrate checkpoint | ✅ Suportado | `strict` | G4b | Consolidação de histórico em checkpoint |
| `CLI-17` | command | migrate rebase | ✅ Suportado | `strict` | G4b | Reordenação segura de arquivos de migration |
| `CLI-18` | command | migrate edit | ✅ Suportado | `strict` | G4b | Edição de migration com recálculo de atlas.sum |
| `CLI-19` | command | migrate rm | ✅ Suportado | `strict` | G4b | Remoção de migration não aplicada com recálculo de hash |
| `CLI-19B` | command | migrate import | ✅ Suportado | `strict` | G8 | Importação de Flyway, Goose, golang-migrate e Prisma com geração de atlas.sum e validação |
| `CLI-19C` | command | restore | ✅ Suportado | `extensão` | G4a | Extensão aditiva local: restauração SQLite via Online Backup API |
| `CLI-19D` | command | version | ✅ Suportado | `strict` | G1 | Versão do binário e build metadata |
| `CLI-20A` | flag | --config (-c) | ✅ Suportado | `strict` | G2 | Caminho do arquivo atlas.hcl ou stratum.hcl |
| `CLI-20B` | flag | --env | ✅ Suportado | `strict` | G2 | Seleção do bloco env no arquivo HCL |
| `CLI-20C` | flag | --var | ✅ Suportado | `strict` | G2 | Passagem de variável HCL via CLI |
| `CLI-20D` | flag | --url (-u) | ✅ Suportado | `strict` | G1 | URL do banco alvo (sqlite://, sqlite3://, postgres://, postgresql://, libsql://, d1://, turso://, file://; rejeita esquemas cloud) |
| `CLI-20E` | flag | --dev-url | ✅ Suportado | `strict` | G2 | URL do dev database descartável |
| `CLI-20F` | flag | --dir | ✅ Suportado | `strict` | G3 | Diretório de migrations |
| `CLI-20G` | flag | --format | ✅ Suportado | `strict` | G2 | Formatação Go template ou JSON da saída |
| `CLI-20H` | flag | --dry-run | ✅ Suportado | `strict` | G3 | Exibe plano sem aplicar mudanças |
| `CLI-20I` | flag | --auto-approve | ✅ Suportado | `strict` | G3 | Aplica sem prompt interativo |
| `CLI-20J` | flag | --expect-plan-hash | ✅ Suportado | `extensão` | G1 | Extensão aditiva de segurança para CI (valida PlanHash antes de mutar o banco; ExitSafetyBlock=4 em divergência) |
| `CLI-20K` | flag | --detailed-exit-codes | ✅ Suportado | `extensão` | G1 | Extensão opt-in para códigos 2, 3 e 4 (padrão é 0 e 1 Atlas) |
| `CLI-20L` | flag | --allow-attach | ✅ Suportado | `extensão` | G3 | Extensão opt-in para liberar SQLITE_ATTACH em Conn1 |
| `CLI-90A` | cloud | login | 🚫 Fora de escopo | `cloud/fora` | G1 | Fora de escopo 100% local; retorna erro claro |
| `CLI-90B` | cloud | logout | 🚫 Fora de escopo | `cloud/fora` | G1 | Fora de escopo 100% local; retorna erro claro |
| `CLI-90C` | cloud | whoami | 🚫 Fora de escopo | `cloud/fora` | G1 | Fora de escopo 100% local; retorna erro claro |
| `CLI-91A` | cloud | schema push | 🚫 Fora de escopo | `cloud/fora` | G1 | Fora de escopo 100% local; retorna erro claro |
| `CLI-91B` | cloud | migrate push | 🚫 Fora de escopo | `cloud/fora` | G1 | Fora de escopo 100% local; retorna erro claro |
| `CLI-92` | cloud | atlas:// URL scheme | 🚫 Fora de escopo | `cloud/fora` | G1 | Fora de escopo 100% local; rejeitado explicitamente |
| `CLI-93A` | cloud | registry | 🚫 Fora de escopo | `cloud/fora` | G1 | Fora de escopo 100% local; retorna erro claro |
| `CLI-93B` | cloud | data "remote_dir" | 🚫 Fora de escopo | `cloud/fora` | G1 | Fora de escopo 100% local; rejeitado explicitamente |
| `CFG-07A` | hcl_func | getenv() | ✅ Suportado | `strict` | G2 | Leitura de variável de ambiente em HCL |
| `CFG-07B` | hcl_func | file() | ✅ Suportado | `strict` | G2 | Leitura de arquivo local em HCL |
| `CFG-07C` | hcl_func | fileset() | ✅ Suportado | `strict` | G2 | Expansão glob determinística ordenada |
| `CFG-07D` | hcl_func | urlescape() | ✅ Suportado | `strict` | G2 | Escape de componentes de URL |
| `CFG-07E` | hcl_func | urlsetpath() | ✅ Suportado | `strict` | G2 | Substituição de path em URL |
| `CFG-07F` | hcl_func | jsondecode() | ✅ Suportado | `strict` | G2 | Decodificação JSON em HCL |
| `CFG-07G` | hcl_func | yamldecode() | ✅ Suportado | `strict` | G2 | Decodificação YAML em HCL |
| `CFG-07H` | hcl_func | merge() | ✅ Suportado | `strict` | G2 | Fusão de mapas em HCL |
| `CFG-07I` | hcl_func | concat() | ✅ Suportado | `strict` | G2 | Concatenação de listas em HCL |
| `CFG-07J` | hcl_func | split() | ✅ Suportado | `strict` | G2 | Separação de string por delimitador em HCL |
| `CFG-07K` | hcl_func | join() | ✅ Suportado | `strict` | G2 | Junção de lista em string em HCL |
| `CFG-07L` | hcl_func | format() | ✅ Suportado | `strict` | G2 | Formatação printf de string em HCL |
| `CFG-07M` | hcl_func | coalesce() | ✅ Suportado | `strict` | G2 | Retorna primeiro valor não nulo em HCL |
| `CFG-07N` | hcl_func | try() | ✅ Suportado | `strict` | G2 | Avalia expressões HCL com fallback em erro |
| `CFG-15` | config_block | lint { ... } block | ✅ Suportado | `strict` | G3 | Configuração de severidade de regras de lint |
| `CFG-16` | config_block | data "external_schema" | ✅ Suportado | `strict` | G2 | Execução de ORM externo (Prisma, GORM, Drizzle, SQLAlchemy) com allowlist de env |
| `CFG-17` | config_block | docker:// dev URL | ✅ Suportado | `strict` | G5 | Opcional no G5; Docker ou Podman |
| `MIG-11` | directive | -- atlas:txmode none | ✅ Suportado | `strict` | G3 | Execução statement-a-statement fora de transação |
| `MIG-12` | directive | -- atlas:nolint | ✅ Suportado | `strict` | G3 | Supressão por código de regra |
| `MIG-13` | directive | -- atlas:sum ignore | ✅ Suportado | `strict` | G3 | Exclusão do cálculo do atlas.sum |
| `MIG-14` | directive | -- atlas:pos | ✅ Suportado | `strict` | G2 | Formato canônico ariga/atlas-provider-* validado |
| `MIG-15` | directive | Bloqueio de controle manual de transação SQL | ✅ Suportado | `divergência` | G3 | Divergência de segurança: bloqueia BEGIN, COMMIT, ROLLBACK e SAVEPOINT mesmo sem lint |
| `LNT-01` | lint_rule | DS101 (DROP SCHEMA) | ✅ Suportado | `strict` | G3 | Destrutiva |
| `LNT-02` | lint_rule | DS102 (DROP TABLE) | ✅ Suportado | `strict` | G3 | Destrutiva |
| `LNT-03` | lint_rule | DS103 (DROP COLUMN) | ✅ Suportado | `strict` | G3 | Destrutiva |
| `LNT-04A` | lint_rule | DS104 (DROP VIEW) | ✅ Suportado | `strict` | G3 | Destrutiva de view |
| `LNT-04B` | lint_rule | DS104 (DROP TRIGGER) | ✅ Suportado | `strict` | G3 | Destrutiva de trigger |
| `LNT-05A` | lint_rule | DD101 (ADD NOT NULL sem default) | ✅ Suportado | `strict` | G3 | Dependente de dados |
| `LNT-05B` | lint_rule | DD102 (ADD UNIQUE INDEX em tabela existente) | ✅ Suportado | `strict` | G3 | Dependente de dados |
| `LNT-05C` | lint_rule | DD103 (Conversão de tipo com perda) | ✅ Suportado | `strict` | G3 | Dependente de dados |
| `LNT-06A` | lint_rule | PG101 (INDEX sem CONCURRENTLY) | ✅ Suportado | `strict` | G5 | Lock de escrita em PostgreSQL |
| `LNT-06B` | lint_rule | PG102 (ADD CONSTRAINT sem NOT VALID) | ✅ Suportado | `strict` | G5 | AccessExclusiveLock em PostgreSQL |
| `LNT-06C` | lint_rule | PG103 (ALTER COLUMN TYPE com rewrite) | ✅ Suportado | `strict` | G5 | Table rewrite em PostgreSQL |
| `LNT-07A` | lint_rule | PG104 (Ausência de lock_timeout) | ✅ Suportado | `strict` | G5 | Risco de fila de locks |
| `LNT-07B` | lint_rule | PG105 (Mistura tx e non-tx sem txmode none) | ✅ Suportado | `strict` | G5 | Erro de transação em PostgreSQL |
| `LNT-08` | lint_rule | PG106 (ADD COLUMN NOT NULL default volátil) | ✅ Suportado | `strict` | G5 | Reescrita de tabela em PostgreSQL |
| `LNT-09` | lint_rule | Custom HCL lint rules | ✅ Suportado | `strict` | G4b | Regras declarativas customizadas em HCL |

</details>

<details>
<summary><strong>SQLite</strong> (Núcleo ativo) — <code>██████████</code> <strong>25/25 (100.0%)</strong> suportados · 0 planejados · 0 fora de escopo</summary>

| ID | Categoria | Recurso | Status | Paridade | Gate | Notas |
| --- | --- | --- | --- | --- | --- | --- |
| `SQL-01A` | ddl | CREATE TABLE | ✅ Suportado | `strict` | G2 | Criação de tabela padrão e WITHOUT ROWID/STRICT |
| `SQL-01B` | ddl | ALTER TABLE simples | ✅ Suportado | `strict` | G2 | ADD COLUMN e DROP COLUMN nativos sem rebuild (renames nunca são adivinhados) |
| `SQL-01C` | ddl | DROP TABLE | ✅ Suportado | `strict` | G2 | Exclusão de tabela com verificação de dependências |
| `SQL-02A` | ddl | Índice B-Tree padrão | ✅ Suportado | `strict` | G2 | CREATE e DROP INDEX normal |
| `SQL-02B` | ddl | Índice UNIQUE | ✅ Suportado | `strict` | G2 | CREATE UNIQUE INDEX |
| `SQL-02C` | ddl | Índice parcial (WHERE) | ✅ Suportado | `strict` | G2 | Índice com cláusula WHERE |
| `SQL-02D` | ddl | Índice de expressão | ✅ Suportado | `strict` | G2 | Índice sobre expressão SQL |
| `SQL-03A` | ddl | Foreign Key padrão | ✅ Suportado | `strict` | G3 | Restrição referencial padrão |
| `SQL-03B` | ddl | Foreign Key ON DELETE CASCADE | ✅ Suportado | `strict` | G3 | Protegida contra disparo acidental no rebuild (POC 1 e 2) |
| `SQL-03C` | ddl | Foreign Key autorreferente | ✅ Suportado | `strict` | G3 | Inspeção, diff e round-trip HCL de FK autorreferente |
| `SQL-04A` | ddl | CHECK constraint | ✅ Suportado | `strict` | G3 | Inspeção e diff de CHECK |
| `SQL-04B` | ddl | Coluna gerada VIRTUAL | ✅ Suportado | `strict` | G3 | Coluna GENERATED ALWAYS AS (...) VIRTUAL |
| `SQL-04C` | ddl | Coluna gerada STORED | ✅ Suportado | `strict` | G3 | Coluna GENERATED ALWAYS AS (...) STORED |
| `SQL-05` | ddl | Rebuild 12 passos com verificação de conteúdo esperado | ✅ Suportado | `divergência` | G3 | Divergência de segurança: hash tipado (typeof+valor) e bloqueio de conversão com perda |
| `SQL-06` | safety | PRAGMA foreign_keys = OFF com releitura obrigatória | ✅ Suportado | `divergência` | G3 | Divergência de segurança: aborta se releitura != 0 (POC 2) |
| `SQL-07` | safety | Backup VACUUM INTO em Conn2 sob Conn1 BEGIN IMMEDIATE | ✅ Suportado | `divergência` | G3 | Divergência de segurança: exige >= 3,5x espaço livre; opt-out --no-backup (POC 3 e 6) |
| `SQL-08A` | ddl | Views preservadas durante rebuild | ✅ Suportado | `strict` | G3 | Drop e recriação ordenada de views dependentes (HCL-12) |
| `SQL-08B` | ddl | Triggers próprios preservados durante rebuild | ✅ Suportado | `strict` | G3 | Recriação de triggers da tabela reconstruída (HCL-14) |
| `SQL-08C` | ddl | Triggers externos preservados durante rebuild | ✅ Suportado | `strict` | G3 | Recriação de triggers de outras tabelas que referenciam a alterada |
| `SQL-09A` | ddl | FTS5 exclusão automática de tabelas sombra | ✅ Suportado | `strict` | G3 | Ignora _data, _idx, _content, _docsize e _config no diff |
| `SQL-09B` | ddl | FTS5 rebuild de índice | ✅ Suportado | `strict` | G3 | Reconstrução segura de índice FTS5 |
| `SQL-10` | safety | Authorizer bloqueando SQLITE_ATTACH em Conn1 | ✅ Suportado | `divergência` | G3 | Divergência de segurança (POC 5); opt-in --allow-attach |
| `SQL-11` | recovery | Restauração via Online Backup API (NewRestore) | ✅ Suportado | `extensão` | G4a | Extensão aditiva local: superior a file-swap em WAL (POC 3) |
| `SQL-12` | safety | Bloqueio fail-closed em tabelas virtuais desconhecidas | ✅ Suportado | `divergência` | G2 | Divergência de segurança: nunca emite DROP silencioso |
| `SQL-13` | compat | Alternância Atlas CE e Stratum sem drift (SQLite) | ✅ Suportado | `strict` | G4a | Suite de compatibilidade cruzada com binário Atlas CE |

</details>

<details>
<summary><strong>PostgreSQL</strong> (Núcleo ativo) — <code>██████████</code> <strong>32/32 (100.0%)</strong> suportados · 0 planejados · 2 fora de escopo</summary>

| ID | Categoria | Recurso | Status | Paridade | Gate | Notas |
| --- | --- | --- | --- | --- | --- | --- |
| `PG-01A` | ddl | Schemas PostgreSQL | ✅ Suportado | `strict` | G5 | CREATE e DROP SCHEMA |
| `PG-01B` | ddl | Tabelas e colunas PostgreSQL | ✅ Suportado | `strict` | G5 | CREATE, ALTER e DROP TABLE e colunas |
| `PG-01C` | ddl | PRIMARY KEY PostgreSQL | ✅ Suportado | `strict` | G5 | Chave primária (inspeção, DDL e diff testados em PG live) |
| `PG-01D` | ddl | FOREIGN KEY PostgreSQL | ✅ Suportado | `strict` | G5 | Chaves estrangeiras (inspeção, DDL e diff testados em PG live; NOT VALID em evolução) |
| `PG-01E` | ddl | CHECK constraint PostgreSQL | ✅ Suportado | `strict` | G5 | Restrições CHECK (inspeção, DDL e diff testados em PG live) |
| `PG-01F` | ddl | Índices PostgreSQL (B-Tree, GIN, GiST, parcial, expressão) | ✅ Suportado | `strict` | G5 | Inspeção e diff de índices |
| `PG-02` | safety | DevDB Guard com advisory lock cruzado | ✅ Suportado | `divergência` | G5 | Divergência de segurança: bloqueia aliases, sockets, PgBouncer e dev não vazio (POC 7) |
| `PG-03` | safety | DevDB Guard em cluster separado para objetos globais | ✅ Suportado | `divergência` | G5 | Divergência de segurança: aviso PG-03 de mesmo cluster verificado em PG live (POC 7) |
| `PG-04` | safety | Bloqueio de PgBouncer transaction pooling em lock de sessão | ✅ Suportado | `divergência` | G5 | Divergência de segurança: provado em POC 7 com PgBouncer 1.26.2 |
| `PG-05A` | ddl | CREATE INDEX CONCURRENTLY com statement_timeout seguro | ✅ Suportado | `strict` | G5 | Provado em POC 8 Parte C (PG 15 e PG 19) |
| `PG-05B` | ddl | DROP INDEX CONCURRENTLY | ✅ Suportado | `strict` | G5 | Remoção não bloqueante fora de transação |
| `PG-06` | recovery | Detecção e bloqueio de índice inválido (indisvalid=false) | ✅ Suportado | `divergência` | G7 | Divergência de segurança: detecção fail-closed de indisvalid=false via InspectSchema (POC 8 Parte A) |
| `PG-07` | recovery | Reconciliação pós-queda durante e após COMMIT (AtomicTx) | ✅ Suportado | `strict` | G7 | Reconciliação transparente sobre atlas_schema_revisions em queda durante e antes do COMMIT (proxy TCP ao vivo PG 19) |
| `PG-08A` | ddl | Tipos ENUM PostgreSQL | ✅ Suportado | `strict` | G6 | CREATE e DROP TYPE AS ENUM com inspeção, diff idempotente e guarda destrutiva |
| `PG-08B` | ddl | ALTER TYPE ADD VALUE | ✅ Suportado | `strict` | G6 | ALTER TYPE ADD VALUE IF NOT EXISTS (append e BEFORE) isolado em TxModeNone para evitar SQLSTATE 55P04 |
| `PG-09A` | ddl | Views PostgreSQL | ✅ Suportado | `strict` | G6 | CREATE e DROP VIEW com inspeção pg_get_viewdef, exclusão de _RETURN e fail-closed em view_options |
| `PG-09B` | ddl | Materialized views PostgreSQL | ✅ Suportado | `strict` | G6 | CREATE e DROP MATERIALIZED VIEW com índices in-place (sem DROP MV ao alterar índice) |
| `PG-09C` | ddl | Triggers PostgreSQL | ✅ Suportado | `strict` | G6 | CREATE e DROP TRIGGER em tabelas com inspeção pg_get_triggerdef, guarda destrutiva e fail-closed em triggers desabilitados |
| `PG-09D` | ddl | Functions PostgreSQL | ✅ Suportado | `strict` | G6 | CREATE e DROP FUNCTION com inspeção pg_get_functiondef, normalização de assinatura e validação SQL |
| `PG-09E` | ddl | Procedures PostgreSQL | ✅ Suportado | `strict` | G6 | CREATE e DROP PROCEDURE com inspeção pg_get_functiondef, validação SQL e execução CALL comprovada |
| `PG-09F` | ddl | Sequences PostgreSQL | ✅ Suportado | `strict` | G6 | CREATE, ALTER in-place (preservando estado) e DROP SEQUENCE com fail-closed em sequences não-bigint |
| `PG-10A` | ddl | Extensions PostgreSQL | ✅ Suportado | `strict` | G6 | CREATE, ALTER UPDATE e DROP EXTENSION com absorção limpa de objetos deptype='e' do schema |
| `PG-10B` | ddl | Tabelas particionadas PostgreSQL | ✅ Suportado | `strict` | G6 | CREATE TABLE ... PARTITION BY RANGE/LIST/HASH com inspeção pg_partitioned_table e fail-closed em partições filhas |
| `PG-10C` | ddl | Row-Level Security (RLS) PostgreSQL | ✅ Suportado | `strict` | G6 | ENABLE/DISABLE ROW LEVEL SECURITY e CREATE/DROP POLICY (PERMISSIVE/RESTRICTIVE, USING/WITH CHECK) com fail-closed em FORCE RLS |
| `PG-11` | security | CREATE e ALTER ROLE com verificador SCRAM-SHA-256 (RFC 5803) | ✅ Suportado | `divergência` | G6 | Divergência de segurança: verificador SCRAM-SHA-256 (RFC 5803) calculado localmente em Go sem senha em texto puro na rede, SQL ou log_statement |
| `PG-12A` | pg18 | PG 18 GENERATED VIRTUAL | ✅ Suportado | `strict` | G6 | Colunas geradas VIRTUAL (PG 18+) e STORED com inspeção, SET EXPRESSION AS e guarda de versão PG 18+ |
| `PG-12B` | pg18 | PG 18 named NOT NULL | ✅ Suportado | `strict` | G6 | Constraints NOT NULL nomeadas do PG 18+ (CREATE/ALTER/DROP) com fail-closed em NO INHERIT e guarda de versão |
| `PG-12C` | pg18 | PG 18 use_scram_passthrough | ✅ Suportado | `strict` | G6 | Detecção em Identity/pg_foreign_server e suporte ADD/SET use_scram_passthrough com guarda PG 18+ |
| `PG-13A` | pg19 | PG 19 REPACK CONCURRENTLY | ✅ Suportado | `strict` | G6 | Operação REPACK (CONCURRENTLY) com USING INDEX, TxModeNone, guarda statement_timeout e versão PG 19+ |
| `PG-13B` | pg19 | PG 19 ALTER CONSTRAINT ENFORCED | ✅ Suportado | `strict` | G6 | Inspeção conenforced e alternância in-place ENFORCED/NOT ENFORCED em FKs e CHECKs com guarda PG 18+ |
| `PG-13C` | pg19 | PG 19 forward Foreign Keys | ✅ Suportado | `strict` | G6 | Diferimento de ADD FOREIGN KEY para suportar forward FKs, ciclos e FKs existing->new em um único plano |
| `PG-14` | compat | Alternância Atlas CE e Stratum sem drift (PG 15-19) | ✅ Suportado | `strict` | G7 | Testes cruzados com binário Atlas CE |
| `PG-90A` | legacy | PostgreSQL 12 (EOL) | 🚫 Fora de escopo | `cloud/fora` | G5 | Removido por decisão do Gate 0 |
| `PG-90B` | legacy | PostgreSQL 13 (EOL) | 🚫 Fora de escopo | `cloud/fora` | G5 | Removido por decisão do Gate 0 |

</details>

<details>
<summary><strong>libSQL</strong> (Provedor remoto ativo) — <code>██████████</code> <strong>9/9 (100.0%)</strong> suportados · 0 planejados · 1 fora de escopo</summary>

| ID | Categoria | Recurso | Status | Paridade | Gate | Notas |
| --- | --- | --- | --- | --- | --- | --- |
| `LIB-01` | transport | Transporte puro Go Hrana (HTTP e WebSocket sem CGO) | ✅ Suportado | `strict` | G9 | Zero dependência CGO (HTTP /v2/pipeline e RFC 6455 WebSocket) |
| `LIB-02A` | ddl | Inspeção e diff de tabelas libSQL | ✅ Suportado | `strict` | G9 | Tabelas e colunas SQLite via Hrana |
| `LIB-02B` | ddl | Inspeção e diff de índices libSQL | ✅ Suportado | `strict` | G9 | Índices SQLite via Hrana |
| `LIB-02C` | ddl | Inspeção e diff de views libSQL | ✅ Suportado | `strict` | G9 | Views SQLite via Hrana |
| `LIB-02D` | ddl | Inspeção e diff de triggers libSQL | ✅ Suportado | `strict` | G9 | Triggers SQLite via Hrana |
| `LIB-03` | tx | Transação remota Hrana e batch atômico | ✅ Suportado | `strict` | G9 | Controle de timeout, stream/baton e batch remoto |
| `LIB-04` | lock | Lock lógico remoto com TTL (lease) | ✅ Suportado | `divergência` | G9 | Divergência de segurança: sem flock local disponível |
| `LIB-05` | security | Auth token libSQL via env ou arquivo 0600 | ✅ Suportado | `divergência` | G9 | Divergência de segurança: proibido em flag CLI e URL |
| `LIB-06` | backup | Checklist de Turso PITR (--from-db) para libSQL | ✅ Suportado | `strict` | G9 | Integração documental com PITR |
| `LIB-90` | replicas | Réplicas embarcadas via go-libsql (CGO) | 🚫 Fora de escopo | `cloud/fora` | G9 | Exige CGO; fora do escopo binário estático puro Go |

</details>

<details>
<summary><strong>Turso</strong> (Provedor remoto ativo) — <code>██████████</code> <strong>6/6 (100.0%)</strong> suportados · 0 planejados · 0 fora de escopo</summary>

| ID | Categoria | Recurso | Status | Paridade | Gate | Notas |
| --- | --- | --- | --- | --- | --- | --- |
| `TRS-01` | provider | Provedor turso:// distinto de libsql:// com detecção de capacidades | ✅ Suportado | `strict` | G11 | Separação explícita entre libsql:// e turso:// |
| `TRS-02` | transport | Transporte sem CGO (tursogo-serverless HTTP ou tursogo purego) | ✅ Suportado | `strict` | G11 | Zero dependência CGO |
| `TRS-03` | ddl | Inspeção, diff e apply compatíveis com capacidades da engine Rust | ✅ Suportado | `strict` | G11 | Declarado via Capabilities do provedor |
| `TRS-04` | sync | Turso Sync CDC (Pull obrigatório antes de inspecionar ou migrar) | ✅ Suportado | `divergência` | G11 | Divergência de segurança: bloqueia aplicação sobre réplica defasada |
| `TRS-05` | security | Auth token Turso via env ou arquivo 0600 | ✅ Suportado | `divergência` | G11 | Divergência de segurança: proibido em flag CLI |
| `TRS-06` | backup | Checklist de PITR Turso (--from-db --timestamp) | ✅ Suportado | `strict` | G11 | Procedimento documentado de recuperação |

</details>

<details>
<summary><strong>Cloudflare D1</strong> (Provedor remoto ativo) — <code>██████████</code> <strong>9/9 (100.0%)</strong> suportados · 0 planejados · 1 fora de escopo</summary>

| ID | Categoria | Recurso | Status | Paridade | Gate | Notas |
| --- | --- | --- | --- | --- | --- | --- |
| `D1-01A` | transport | Cliente HTTP REST API v4 (/d1/database/{id}/query) | ✅ Suportado | `strict` | G10 | Execução de queries individuais via API v4 |
| `D1-01B` | transport | Execução batch HTTP no D1 | ✅ Suportado | `strict` | G10 | Envio em lote respeitando limites da API |
| `D1-02` | safety | Bloqueio de rebuild quando há FK ON DELETE CASCADE | ✅ Suportado | `divergência` | G10 | Divergência de segurança: PRAGMA defer_foreign_keys não impede cascata no DROP TABLE |
| `D1-03` | limits | Validação estática de limites D1 (100KB, 100 cols, 100 params, 30s) | ✅ Suportado | `divergência` | G10 | Divergência de segurança: bloqueia localmente antes da API |
| `D1-04A` | compat | Exclusão automática da tabela interna _cf_KV | ✅ Suportado | `strict` | G10 | Ignorada no diff e inspect |
| `D1-04B` | compat | Exclusão automática da tabela interna d1_migrations | ✅ Suportado | `strict` | G10 | Ignorada no diff e inspect |
| `D1-05` | compat | Coexistência Wrangler (--export-wrangler) | ✅ Suportado | `strict` | G10 | Exportação para ./migrations/*.sql |
| `D1-06` | backup | Registro de bookmark Time Travel com aviso de restore destrutivo | ✅ Suportado | `extensão` | G10 | Extensão aditiva: registra bookmark (7d Free, 30d Paid, 10 restores em 10min) |
| `D1-07` | security | CLOUDFLARE_API_TOKEN via env ou arquivo 0600 | ✅ Suportado | `divergência` | G10 | Divergência de segurança: proibido em flag CLI |
| `D1-90` | tx | Transações interativas SQL no D1 (BEGIN, COMMIT, SAVEPOINT) | 🚫 Fora de escopo | `cloud/fora` | G10 | Limitação nativa do Cloudflare D1 |

</details>

<!-- COMPAT_MATRIX_END -->

## Provedores Suportados (100% no Escopo)

1. **SQLite** (`modernc.org/sqlite`, zero CGO) — **25/25 (100.0%)**
2. **PostgreSQL 15 a 19** (`pgx/v5`, zero CGO) — **32/32 (100.0%)**
3. **libSQL** (Hrana v2 HTTP/WS puro Go, zero CGO) — **9/9 (100.0%)**
4. **Cloudflare D1** (REST API v4 + limites estáticos + Wrangler + Time Travel) — **9/9 (100.0%)**
5. **Turso** (`turso://` + detecção de capacidades + Sync CDC + PITR) — **6/6 (100.0%)**

Outros bancos (MySQL, MariaDB, SQL Server, ClickHouse etc.) permanecem apenas catalogados em [`docs/providers/futuros.md`](docs/providers/futuros.md), fora do roadmap ativo.

## Prioridades de Projeto

`nunca perder dados > correção > compatibilidade > desempenho > conveniência`

## Uso Pessoal e Licença

Ferramenta desenvolvida primeiro para uso pessoal, **sem garantia nem compromisso de suporte**. Licenciada sob [Apache License 2.0](LICENSE). Veja [`NOTICE`](NOTICE), [`UPSTREAM.md`](UPSTREAM.md) e [`SECURITY.md`](SECURITY.md).

## Documentação

- Referência gerada pelo código (`go generate ./...`): `docs/reference/`
- Guia curto para agentes: `skills/stratum/SKILL.md` e `llms.txt`
- Especificações e ADRs: [`docs/specs/`](docs/specs/) e [`docs/adr/`](docs/adr/)
- Divergências intencionais de segurança vs Atlas CE: [`docs/compat/DIVERGENCIAS.md`](docs/compat/DIVERGENCIAS.md)
- Relatório detalhado de compatibilidade (com `test_ref`): [`docs/compat/REPORT.md`](docs/compat/REPORT.md)
