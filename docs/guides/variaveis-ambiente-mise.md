# Variáveis de Ambiente, Perfis `.env` e Integração com `mise`

O Stratum carrega variáveis de ambiente automaticamente para que você **nunca precise colar URLs de banco, senhas ou tokens no terminal** (evitando vazamentos no histórico do shell, logs de CI ou prints).

O suporte funciona de forma 100% retrocompatível com `--url`, `--dev-url`, `--dir`, `--to` e `atlas.hcl`, integrando-se nativamente com **`.env` por perfil** (`.env.preview`, `.env.production`, `.env.beta`, etc.) e com **`mise` (`mise.toml`, `mise.local.toml`, `MISE_ENV`)**.

---

## 1. Boas Práticas de Organização

1. **Nunca commite segredos**: `.env`, `.env.*` (exceto `.env.example`), `mise.local.toml` e `mise.*.local.toml` já estão bloqueados no `.gitignore`.
2. **Separe configuração compartilhada de segredos locais**:
   - **`mise.toml`** (versionado no Git): versões de ferramentas (`go`, `stratum`) e variáveis não sensíveis (`STRATUM_DIR`, `STRATUM_SRC`).
   - **`mise.local.toml`** ou **`mise.<env>.local.toml`** (ignorado pelo Git): segredos locais ou `_.file = { path = ".env.local", redact = true }`.
   - **`.env` + `.env.<perfil>`** (ex.: `.env.preview`, `.env.production`, `.env.beta`): URLs e credenciais organizadas por ambiente.
3. **Redação automática de segredos**: todos os valores carregados de `.env*` ou de variáveis conhecidas do processo (senhas em URLs, query params `authToken`/`token`/`password`, `PGPASSWORD`, `TURSO_AUTH_TOKEN`, `LIBSQL_AUTH_TOKEN`, `CLOUDFLARE_API_TOKEN`, DSNs `password=...`) são registrados automaticamente no `secret.Redactor` do Stratum antes de qualquer execução.

---

## 2. Hierarquia de Precedência (Maior → Menor)

| Prioridade | Origem | Exemplo |
| --- | --- | --- |
| **1 (maior)** | Flags explícitas na CLI | `--url`, `--dev-url`, `--dir`, `--to`, `--config` |
| **2** | Bloco `env "<perfil>"` em `atlas.hcl` | `url = getenv("DATABASE_URL")` |
| **3** | Ambiente do processo (`mise.local.toml`, `mise.<env>.local.toml`, shell, CI) | `mise -E preview exec -- stratum ...` |
| **4** | `--env-file <caminho>` (repetível) ou `STRATUM_ENV_FILE` | `--env-file ./secrets/prod.env` |
| **5** | `.env.<perfil>.local` | `.env.preview.local` |
| **6** | `.env.<perfil>` | `.env.preview`, `.env.production`, `.env.beta` |
| **7** | `.env.local` | Sobrescritas locais da máquina |
| **8 (menor)** | `.env` | Padrões base do projeto |

> **Regra de ouro**: uma variável já definida no ambiente do processo (por exemplo pelo `mise.local.toml` ou pelo GitHub Actions) **nunca** é sobrescrita por um arquivo `.env`, inclusive durante a expansão de `${VAR}` dentro dos arquivos `.env`.

### Como o perfil ativo é descoberto

A ordem de detecção do perfil é:

1. Flag `--env <perfil>` na CLI (ex.: `stratum migrate apply --env preview`)
2. Variável `STRATUM_ENV` (ex.: `STRATUM_ENV=beta`)
3. Variável `MISE_ENV` (ex.: `mise -E production exec -- stratum migrate status`, com suporte a listas separadas por vírgula como `MISE_ENV=ci,preview`)

---

## 3. Flags e Variáveis Suportadas

### Flags globais de ambiente

- `--env <perfil>`: seleciona o perfil ativo (carrega `.env.<perfil>` e `.env.<perfil>.local`, além do bloco correspondente em `atlas.hcl` se existir).
- `--env-file <caminho>`: carrega explicitamente um ou mais arquivos `.env` (pode ser repetida; falha se o arquivo não existir).
- `--no-dotenv`: desabilita a autodescoberta de `.env*` (também ativável por `STRATUM_NO_DOTENV=1`).

### Variáveis de fallback por parâmetro

| Parâmetro CLI | Ordem de fallback por variável de ambiente |
| --- | --- |
| `--url` / `-u` | `STRATUM_URL` → `DATABASE_URL` → `TURSO_DATABASE_URL` → `LIBSQL_URL` → `d1://<CLOUDFLARE_ACCOUNT_ID>/<CLOUDFLARE_D1_DATABASE_ID>` |
| `--dev-url` | `STRATUM_DEV_URL` |
| `--dir` | `STRATUM_DIR` (caminhos sem esquema são convertidos para `file://`) |
| `--to` / schema desejado | `STRATUM_SRC` (caminhos sem esquema são convertidos para `file://`) |
| `--config` / `-c` | `STRATUM_CONFIG` |
| `--env` | `STRATUM_ENV` → `MISE_ENV` |
| `--env-file` | `STRATUM_ENV_FILE` (lista separada por vírgula) |
| `--no-dotenv` | `STRATUM_NO_DOTENV=1` |

---

## 4. Integração Oficial com `mise` (`mise.toml` e `mise.local.toml`)

Na documentação oficial do `mise` ([Environments](https://mise.jdx.dev/environments/)), a precedência nativa em um diretório é:

```text
mise.<env>.local.toml  >  mise.local.toml  >  mise.<env>.toml  >  mise.toml
```

### Exemplo 1: `mise.toml` compartilhado + `mise.local.toml` secreto

**`mise.toml`** (versionado no Git):
```toml
[tools]
go = "1.26"

[env]
STRATUM_DIR = "migrations"
STRATUM_SRC = "schema.hcl"
STRATUM_DEV_URL = "sqlite://file?mode=memory"
```

**`mise.local.toml`** (ignorado pelo Git — dev local):
```toml
[env]
STRATUM_URL = "sqlite://dev.db"
# Ou carregue um arquivo .env com redação ativa do mise:
_.file = { path = ".env.local", redact = true }
```

**`mise.preview.local.toml`** (ignorado pelo Git — ambiente de preview):
```toml
[env]
TURSO_DATABASE_URL = "libsql://meu-app-preview.turso.io"
TURSO_AUTH_TOKEN = { value = "seu_token_preview", redact = true }
```

Para gravar segredos no `mise.local.toml` **sem expor no histórico do terminal**:
```sh
mise set -E preview --prompt TURSO_AUTH_TOKEN
```

E para executar o Stratum sem nenhuma flag sensível:
```sh
# Usa mise.local.toml / .env local
stratum migrate status

# Alterna para preview (MISE_ENV=preview é propagado automaticamente ao Stratum)
mise -E preview exec -- stratum migrate apply

# Ou diretamente via perfil .env.preview / .env.production
stratum migrate apply --env preview
stratum schema inspect --env production
```

---

## 5. Exemplos Prontos por Provider

### SQLite local (`.env`)
```dotenv
STRATUM_DIR=migrations
STRATUM_SRC=schema.hcl
STRATUM_DEV_URL=sqlite://file?mode=memory
STRATUM_URL=sqlite://app.db
```

### PostgreSQL (`.env.preview`)
Prefira separar a senha em `PGPASSWORD` (suportado nativamente pelo driver `pgx` e redigido pelo Stratum):
```dotenv
STRATUM_URL=postgres://app_user@db.example.com:5432/app?sslmode=require
PGPASSWORD=sua_senha_segura
STRATUM_DEV_URL=postgres://app_user@localhost:5432/stratum_dev_empty?sslmode=disable
STRATUM_DIR=migrations
```

### libSQL / `sqld` (`.env.local`)
```dotenv
STRATUM_URL=libsql://127.0.0.1:8080?tls=0
LIBSQL_AUTH_TOKEN=seu_jwt_local
STRATUM_DEV_URL=sqlite://file?mode=memory
```

### Turso (`.env.production`)
```dotenv
TURSO_DATABASE_URL=libsql://meu-app-prod.turso.io
TURSO_AUTH_TOKEN=seu_token_turso
STRATUM_DEV_URL=sqlite://file?mode=memory
```

### Cloudflare D1 (`.env.preview`)
Quando `CLOUDFLARE_ACCOUNT_ID` e `CLOUDFLARE_D1_DATABASE_ID` estão presentes (e `STRATUM_URL`/`DATABASE_URL` não estão definidos), o Stratum monta `d1://<account>/<database>` automaticamente:
```dotenv
CLOUDFLARE_ACCOUNT_ID=seu_account_id
CLOUDFLARE_D1_DATABASE_ID=seu_d1_database_id
CLOUDFLARE_API_TOKEN=seu_api_token
STRATUM_DEV_URL=sqlite://file?mode=memory
```

### Uso com arquivo explícito (`--env-file`) e modo estrito (`--no-dotenv`)
```sh
# Ignora .env do diretório e lê exclusivamente um arquivo específico
stratum migrate apply --no-dotenv --env-file /caminho/seguro/beta.env
```
