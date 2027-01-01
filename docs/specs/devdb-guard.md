# Spec: Proteção do Banco de Desenvolvimento (`devdb-guard`)

## 1. Objetivo
Impedir de forma **fail-closed** que qualquer operação que limpa ou recria schemas no banco `dev` (`--dev-url`) encoste em um banco de produção, homologação ou banco não descartável — mesmo diante de aliases de host, sockets Unix, PgBouncer, `search_path` distinto ou roles com privilégios restritos.

## 2. Escopo e Não-Escopo
- **Escopo**: validação de identidade de `dev` vs. `target` em SQLite (arquivo local) e PostgreSQL 15–19 (TCP, Unix socket, PgBouncer, cluster).
- **Não-Escopo**: bancos remotos gerenciados sem suporte a `--dev-url` direto (D1/Turso usam SQLite local como `dev`).

## 3. Requisitos Normativos

- **REQ-DEV-001 (Fail-Closed & Banco Vazio/Descartável)**:
  - Fingerprint igual entre `target` e `dev` **bloqueia imediatamente**.
  - Fingerprint diferente **NÃO prova** sozinho que são bancos distintos (devido a aliases `localhost`/`127.0.0.1`, sockets Unix, proxies/PgBouncer, roles restritas ou `search_path` diferente).
  - O banco `dev` **deve** estar completamente vazio (zero tabelas/views/funções/tipos de usuário) **OU** ser um banco efêmero criado na sessão atual pelo próprio Stratum (ex.: `:memory:`, arquivo temporário em `os.TempDir()`, ou container `docker://` efêmero no G5). **Nunca** limpar um banco que contenha objetos não criados pela ferramenta; na dúvida, bloquear.
  - Marcador persistente legado em tabela do banco **não é utilizado** como prova suficiente (regra antiga removida em fonte única).
- **REQ-DEV-002 (Prova Ativa em SQLite)**:
  - Comparar identidade de arquivo no sistema operacional (`dev` + `ino` em Linux/macOS; `GetFileInformationByHandle` volume serial + file index em Windows) após `filepath.EvalSymlinks`.
  - Executar **prova ativa de lock cruzado**: adquirir lock exclusivo em `target` (ou lock de teste em offset dedicado/advisory) e verificar se `dev` observa contenção; se `dev` apontar para o mesmo arquivo físico, bloquear.
- **REQ-DEV-003 (Prova Ativa em PostgreSQL — Banco, Cluster e Role sem `pg_control_system`)**:
  - Adquirir `SELECT pg_try_advisory_lock(<chave_aleatoria_sessao>)` em `target` e tentar o mesmo lock em `dev`: se `dev` retornar `false`, **são o mesmo banco** (mesmo via `localhost` vs `127.0.0.1`, Unix socket, role restrita ou `search_path` diferente — provado na POC 7 em PG 15.20 e PG 19.0).
  - **Proteção de objetos globais de cluster (`ROLE`, `TABLESPACE`, `DATABASE`)**: o advisory lock prova apenas "mesmo banco", **não** "mesmo cluster" (provado na POC 7: `dev_db` no mesmo cluster retorna `true` no advisory lock, mas compartilha o mesmo `system_identifier`). Portanto:
    - Ler `system_identifier` via `pg_control_system()`.
    - **Quando a role não tem permissão para `pg_control_system()`** (provado na POC 7 com `REVOKE EXECUTE ON FUNCTION pg_catalog.pg_control_system() FROM PUBLIC` -> `SQLSTATE 42501`):
      - Para planos **sem** objetos globais de cluster: o advisory lock cruzado segue provando separação de banco (`false` no mesmo banco, `true` em banco distinto vazio), com aviso diagnóstico de que a identidade do cluster não pôde ser lida.
      - Para planos **com** objetos globais de cluster (`ROLE`, `TABLESPACE`, `DATABASE`): **BLOQUEIA fail-closed** com erro claro explicando que a role não consegue ler `system_identifier` para provar cluster separado.
    - Quando `system_identifier` é legível e o plano contém objetos globais, exigir `target.system_identifier != dev.system_identifier`.
- **REQ-DEV-004 (Detecção de PgBouncer / Transaction Pooling)**:
  - Detectar poolers em modo `transaction` (onde advisory locks de sessão vazam entre clientes e `SET` de sessão não é confiável — provado na POC 7 com **PgBouncer 1.26.2**). Se detectado transaction pooling em `dev` ou `target` durante operações que exigem lock de sessão, bloquear com erro explicativo orientando usar conexão direta ou session pooling.

## 4. Modos de Falha e Mitigações
- **FM-DEV-01**: `--dev-url` apontando para produção via alias `localhost`/socket/role restrita -> bloqueado por prova ativa de advisory lock cruzado (`REQ-DEV-003`, POC 7).
- **FM-DEV-02**: `CREATE/DROP ROLE` no `dev` alterando roles de produção no mesmo cluster (inclusive com `pg_control_system()` revogado) -> bloqueado fail-closed (`REQ-DEV-003`, POC 7).
- **FM-DEV-03**: Limpeza de banco que contém tabelas do usuário -> bloqueado por exigência de banco vazio ou efêmero (`REQ-DEV-001`).

## 5. Testes Obrigatórios
- `TestDevGuard_SQLiteSymlinkAndSameFileBlocked` (G2)
- `TestDevGuard_PGHostAliasSocketAndRestrictedRoleBlocked` (G2; provado em POC 7)
- `TestDevGuard_PGSameClusterGlobalObjectsBlocked` (G2/G5; provado em POC 7)
- `TestDevGuard_PGRevokedControlSystemBlocksGlobalObjects` (G5; provado em POC 7)
- `TestDevGuard_PGNonEmptyForeignObjectsBlocked` (G2)
- `TestDevGuard_PGBouncerTransactionPoolingBlocked` (G5; provado em POC 7)
