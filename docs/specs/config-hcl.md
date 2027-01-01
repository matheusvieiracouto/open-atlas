# Spec: Configuração HCL (`atlas.hcl`)

## 1. Objetivo
Definir a leitura, avaliação e validação de arquivos `atlas.hcl` compatíveis com o Atlas, cobrindo blocos `env`, `variable`, `locals`, `data "external_schema"`, `lint`, `diff`, `format` e funções integradas.

## 2. Escopo e Não-Escopo
- **Escopo**: avaliação determinística em memória via `hcl/v2` e `go-cty`, suporte a `--env`, `--var`, `--config`, `env(...)` (com variáveis extras declaradas para `external_schema`), `docker://` opcional no G5.
- **Não-Escopo**: blocos de nuvem (`atlas { cloud { ... } }`) e `data "remote_dir"` — retornam erro explícito desde o G1 (`REQ-CLI-003`).

## 3. Requisitos Normativos

- **REQ-CFG-001**: Carregar `atlas.hcl` (ou caminho de `--config`) com suporte a blocos `env "<nome>"`, `variable "<nome>"` (com `type`, `default`, `sensitive`) e `locals`.
- **REQ-CFG-002**: Suportar seleção de ambiente via `--env <nome>` e injeção de variáveis via `--var chave=valor`, com precedência: flag CLI > `atlas.hcl` `env` > `default` da variável.
- **REQ-CFG-003**: Implementar `data "external_schema"` executando comando configurado com suporte explícito a **variáveis de ambiente extras declaradas** (`env = { ... }` / allowlist de `os.Environ()`) para que ORMs (Prisma, GORM, Ent, Drizzle, TypeORM, SQLAlchemy) funcionem sem vazar credenciais não declaradas.
- **REQ-CFG-004**: Suportar diretivas de configuração `lint { ... }`, `diff { ... }` e `migration { dir, format, lock_timeout, revisions_schema, exclude }` (incluindo `CFG-15` para regras de lint em G3).
- **REQ-CFG-005**: Suportar funções HCL padrão (cada função rastreada individualmente em [`docs/compat/cli_config_lint.yaml`](../compat/cli_config_lint.yaml)): `getenv`, `file`, `fileset`, `urlescape`, `urlsetpath`, `jsondecode`, `yamldecode`, `merge`, `concat`, `split`, `join`, `format`, `coalesce`, `try`, `lower`, `upper`, `trimspace`.
- **REQ-CFG-006**: Tratar URLs `docker://` como provedor de DevDB opcional a partir do **G5** (usando Docker ou Podman local, sem exigir conta em nuvem); antes do G5, retornar erro informativo sugerindo `--dev-url` local.
- **REQ-CFG-007**: Rejeitar esquemas de nuvem (`atlas://...`) e blocos `cloud` com erro claro indicando que o Stratum é 100% local.

## 4. Modos de Falha e Mitigações
- **FM-CFG-01**: Vazamento de segredos em `external_schema` -> apenas variáveis explicitamente listadas em `env` são repassadas ao subprocesso; saída stderr do subprocesso passa por redação de segredos (`REQ-SEC-003`).

## 5. Testes Obrigatórios
- `TestConfig_LoadEnvAndVars` (G2)
- `TestConfig_ExternalSchemaExtraEnv` (G2)
- `TestConfig_RejectsCloudScheme` (G1)
- `TestConfig_HCLFunctionsIndividual` (G2)
