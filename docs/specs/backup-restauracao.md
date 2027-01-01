# Spec: Backup e Restauração (`backup-restauracao`)

## 1. Objetivo
Definir o contrato de backup antes de operações destrutivas ou de rebuild e a estratégia segura de restauração, fundamentados nas evidências das POCs 3 e 6.

## 2. Escopo e Não-Escopo
- **Escopo**: backup automático SQLite sob lock de escrita, pré-verificação de espaço em disco, restauração via **SQLite Online Backup API (`NewRestore`)**, e políticas de snapshot/PITR para provedores remotos (PG, libSQL, Turso, D1).
- **Não-Escopo**: backup corporativo contínuo (`pgBackRest`, WAL archiving contínuo) — em PostgreSQL, o Stratum verifica/registra snapshot externo ou orienta dump antes de operações não-reversíveis.

## 3. Requisitos Normativos

- **REQ-BAK-001 (SQLite Backup sob Lock sem Interpolação SQL)**:
  - Antes de iniciar o backup, `MigrationConn` (`Conn1`) adquire `BEGIN IMMEDIATE`, impedindo novas escritas concorrentes (provado em POC 3: escritor concorrente recebe `SQLITE_BUSY` tanto em WAL quanto em DELETE).
  - Uma segunda conexão dedicada (`AuxConn` / `Conn2`, **sem** o authorizer de bloqueio de `ATTACH`) executa `VACUUM INTO ?` usando **parâmetro bind** (nunca interpolação de texto SQL — regra antiga removida).
  - Após `VACUUM INTO ?`, o executor valida `PRAGMA integrity_check` = `"ok"` no arquivo de backup e grava um manifesto JSON com SHA-256, timestamp e `PlanHash`.
  - O lock em `Conn1` permanece retido continuamente até o `COMMIT` (ou `ROLLBACK`) da migração.
- **REQ-BAK-002 (Pré-verificação de Espaço em Disco)**:
  - A POC 6 realista (1.000.000 linhas × ~1 KB com TEXT, BLOB, NULL, REAL + 2 índices secundários; banco original **`1.155,21 MB`**) mediu pico de disco de **`3.462,13 MB`** (`DB 1.155,21 MB + WAL 1.155,44 MB + Backup 1.151,48 MB` = **`3,00x`** o tamanho original) e retenção total de lock de **`34,67 s`** (evidência Go 1.26 em `docs/gates/evidencias/G1.2/poc06_1m_go126.txt`).
  - Antes de iniciar backup + rebuild, verificar espaço livre no filesystem de destino e no diretório do banco (`statvfs` em Unix, `GetDiskFreeSpaceExW` em Windows) exigindo no mínimo **`3,5x`** o tamanho atual do banco (margem de segurança acima do `3,00x` medido) — ou **`2,2x`** quando apenas backup sem rebuild. Se insuficiente, abortar antes de adquirir lock.
- **REQ-BAK-003 (Restauração SQLite via Online Backup API — `NewRestore`)**:
  - **Motivo normativo (POC 3)**: não há como provar "zero conexões externas" no SQLite, e substituir o arquivo `.db` diretamente quando existe um `-wal` residual causa perda silenciosa da restauração (na POC 3, após file-swap em WAL, o banco releu apenas `5` linhas do `-wal` antigo em vez das `500` restauradas!).
  - Portanto, o método padrão de restauração (`stratum restore`) usa a **SQLite Online Backup API** (`NewRestore` -> `Step` em lotes -> `Finish`, nativa em `modernc.org/sqlite`), que restaura **para dentro do banco aberto** respeitando o protocolo de locks e o WAL do SQLite, funcionando com leitores ativos e sobrevivendo a `SIGKILL` no meio da restauração sem corromper o banco (provado em POC 3 em WAL e DELETE).
  - Permissões do arquivo de backup criado: `0600` em Unix (equivalente restrito ao usuário em Windows).

## 4. Modos de Falha e Mitigações
- **FM-BAK-01**: File-swap em modo WAL deixando `-wal` antigo corrompendo ou anulando restauração -> eliminado pelo uso da Online Backup API (`REQ-BAK-003`, POC 3).
- **FM-BAK-02**: Disco cheio no meio do rebuild com lock retido -> mitigado por pré-checagem `>= 3,5x` (`REQ-BAK-002`, POC 6).
- **FM-BAK-03**: `SIGKILL` durante backup ou restauração -> provado íntegro (`integrity_check = ok`) na POC 3.

## 5. Testes Obrigatórios
- `TestBackup_SQLiteUnderLockWALAndDelete` (G3; provado em POC 3)
- `TestBackup_DiskSpacePreflightBlocksWhenLow` (G3)
- `TestRestore_SQLiteOnlineBackupAPIWithActiveReader` (G4a; provado em POC 3)
- `TestRestore_SQLiteSurvivesSIGKILL` (G4a; provado em POC 3)
