# Spec: Estratégia de Testes, CI e Política de `t.Skip` (`testes`)

## 1. Objetivo
Estabelecer a pirâmide de testes obrigatória, a matriz de CI (Go 1.26/1.27, PG 15–19, SQLite real), o vínculo entre modos de falha e testes, e a lista estrita de motivos permitidos para `t.Skip`.

## 2. Escopo e Não-Escopo
- **Escopo**: testes unitários, testes de contrato em bancos reais, testes de alternância Atlas CE ↔ Stratum, testes de modos de falha (`FM-*`), verificação automática de `t.Skip` e rastreabilidade.
- **Não-Escopo**: testes contra contas de produção ou serviços pagos sem autorização explícita.

## 3. Requisitos Normativos

- **REQ-TST-001 (Provas em Bancos Reais desde G1)**:
  - Testes de contrato de provedor rodam contra **SQLite real** (`modernc.org/sqlite`) e **PostgreSQL 15 e 19 reais** desde o **G1** (e matriz completa 15–19 no CI a partir de G5; 14 em job opcional).
  - Testes de contrato do fake provider (`pkg/provider/fake`) provam a independência entre `Dialect`, `Engine`, `Transport` e `Strategy` desde o **G1**.
- **REQ-TST-002 (Matriz de CI Go 1.26 e 1.27)**:
  - Todo PR roda em **Go 1.26.x** e **Go 1.27.x** em Linux, macOS e Windows (com `-race` em Linux/macOS).
- **REQ-TST-003 (Política Estrita de `t.Skip` — Lista Aprovada por Plataforma)**:
  - É proibido usar `t.Skip` livremente para mascarar falhas ou dependências ausentes em CI.
  - Um linter/verificador de CI valida que todo `t.Skip` referencia um código da tabela abaixo:

| Código `SKIP-*` | Plataforma | Motivo Aprovado |
| --- | --- | --- |
| `SKIP-WIN-UNIXSOCK` | `windows` | Testes específicos de Unix domain sockets PostgreSQL. |
| `SKIP-WIN-SYMLINK-PRIV` | `windows` | Criação de symlink sem privilégio de desenvolvedor/admin no runner Windows. |
| `SKIP-WIN-POSIX-MODE` | `windows` | Verificação de bits POSIX `0600` (substituído por teste de ACL Windows). |
| `SKIP-UNIX-WINACL` | `linux`, `darwin` | Testes específicos de ACL/API `GetFileInformationByHandle` do Windows. |
| `SKIP-NO-DOCKER` | `darwin`, `windows` | Testes opcionais `docker://` (G5+) quando daemon Docker/Podman não está disponível no runner local (obrigatório em CI Linux). |
| `SKIP-PG-UNAVAILABLE` | local | Ausência de PostgreSQL local (no CI é **falha**, proibido pular). |
| `SKIP-ATLAS-CE-MISSING` | todas | Ausência do binário local `atlas-ce` (compilado opcionalmente em `poc/atlas_sum/bin/`). |
| `SKIP-REMOTE-CREDS` | todas | Testes E2E contra endpoints remotos reais Turso/D1 (G9–G11) quando credenciais de sandbox não estão configuradas no runner PR (substituídos por servidor mock/local no PR). |

- **REQ-TST-004 (Cobertura de 100% dos Modos de Falha)**:
  - Todo item `FM-*` em [`docs/failure-modes/failure-modes.yaml`](../failure-modes/failure-modes.yaml) deve apontar para pelo menos um teste automatizado e/ou POC reproduzível.
- **REQ-TST-005 (Rastreabilidade Automatizada)**:
  - `python3 scripts/validate_traceability.py` deve passar com zero erros em todo PR.

## 4. Modos de Falha e Mitigações
- **FM-TST-01**: Suite verde enganosa por `t.Skip` silencioso quando PostgreSQL não subiu -> bloqueado por `REQ-TST-003` (em CI, falta de PG é `t.Fatal`, nunca `t.Skip`).

## 5. Testes Obrigatórios
- `TestCI_SkipAllowlistEnforced` (G1)
- `TestContract_SQLiteAndPostgresReal_G1` (G1)
- `TestContract_FakeProvider4Axes_G1` (G1)
