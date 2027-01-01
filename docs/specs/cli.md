# Spec: Interface de Linha de Comando (`cli`)

## 1. Objetivo
Definir comandos, flags, códigos de saída (resolvendo o conflito v1 vs v2 com prova no código do Atlas), rejeição antecipada de comandos de nuvem e portabilidade entre Linux, macOS e Windows.

## 2. Escopo e Não-Escopo
- **Escopo**: estrutura `stratum <grupo> <comando>`, exit codes, flags globais, formatação `--format`, comportamento multiplataforma.
- **Não-Escopo**: comandos proprietários Atlas Cloud (`login`, `logout`, `whoami`, `schema push`, `migrate push`, `registry`).

## 3. Requisitos Normativos

- **REQ-CLI-001 (Códigos de Saída — Conflito Resolvido com Evidência)**:
  - **Evidência verificada** em `ariga/atlas@ac90f89c` (`cmd/atlas/main.go:65`) e documentação oficial: o Atlas CLI retorna **exclusivamente `0` ou `1`** (inclusive `schema diff` retorna `0` mesmo quando há diferenças; `migrate lint` e `migrate drift` retornam `1` quando há erros/drift).
  - **Modo padrão (paridade estrita com Atlas)**:
    - `0`: sucesso (incluindo `schema diff` com ou sem mudanças).
    - `1`: qualquer erro de execução, falha de validação, erro de lint ou drift detectado em `migrate drift`.
  - **Extensão própria opt-in (`--detailed-exit-codes` ou `STRATUM_DETAILED_EXIT_CODES=1`)**:
    - `0`: sucesso / sincronizado.
    - `1`: erro operacional, conexão, sintaxe ou I/O.
    - `2`: erro de lint ou violação de política.
    - `3`: diferenças encontradas (`schema diff`) ou drift detectado (`migrate drift`).
    - `4`: bloqueio de segurança (DevDB Guard, objeto não suportado, `PlanHash` divergente, `BEGIN`/`COMMIT` bloqueado).
- **REQ-CLI-002 (Hierarquia de Comandos)**:
  - Cada comando e flag individual é rastreado linha a linha em [`docs/compat/cli_config_lint.yaml`](../compat/cli_config_lint.yaml) (grupos `schema`, `migrate`, `restore`, `version`).
- **REQ-CLI-003 (Erros Claros para Nuvem já no G1)**:
  - Desde o **G1**, os comandos `login`, `logout`, `whoami`, `schema push`, `migrate push`, `registry`, o bloco `data "remote_dir"`, `atlas { cloud { ... } }` e qualquer URL com esquema `atlas://` retornam erro claro e acionável (exit `1`) explicando que o Stratum é 100% local e indicando o equivalente local quando existir.
- **REQ-CLI-004 (Portabilidade Windows, macOS e Linux)**:
  - **Locks de arquivo**: `flock`/`fcntl` OFD em Linux/macOS; `LockFileEx` em Windows.
  - **Identidade de arquivo**: `stat.Dev`/`stat.Ino` em Unix; `GetFileInformationByHandle` (`VolumeSerialNumber`, `FileIndexHigh/Low`) em Windows.
  - **Permissões**: `0600` em arquivos de backup e estado em Unix; ACL restrita ao usuário atual em Windows.
  - **Espaço em disco**: `syscall.Statfs` em Unix; `GetDiskFreeSpaceExW` em Windows.

## 4. Modos de Falha e Mitigações
- **FM-CLI-01**: Script de CI esperando exit code `0`/`1` do Atlas quebrar por exit code `3` inesperado -> eliminado mantendo `0`/`1` por padrão e `--detailed-exit-codes` apenas sob flag explícita (`REQ-CLI-001`).

## 5. Testes Obrigatórios
- `TestCLI_DefaultExitCodesStrictAtlasParity` (G1)
- `TestCLI_DetailedExitCodesOptInFlag` (G1)
- `TestCLI_CloudCommandsAndSchemesClearError_G1` (G1)
- `TestCLI_CrossPlatformFileIdentityAndDiskSpace` (G1)
