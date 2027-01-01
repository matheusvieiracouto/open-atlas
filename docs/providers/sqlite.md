# Provedor: SQLite Local (`docs/providers/sqlite.md`)

## 1. Perfil nos 4 Eixos
- **Dialect**: `sqlite`
- **Engine**: `sqlite` (`modernc.org/sqlite v1.64.0`, embarca SQLite `3.54.1` — corrige data race WAL de `<= 3.51.2`, zero CGO)
- **Transport**: `local-file` (`sqlite://path/to/file.db` ou `:memory:`)
- **Strategy**: `Tx=interactive-tx`, `Lock=os-flock-and-begin-immediate`, `Backup=vacuum-into-online-api`, `Rebuild=sqlite-12-step`, `Recovery=online-backup-restore`

## 2. Requisitos Normativos

- **REQ-SQL-001 (Conexões, Lock e Authorizer `SQLITE_ATTACH`)**:
  - `Session` fixa duas conexões físicas: `MigrationConn` (`Conn1`, dona do lock `BEGIN IMMEDIATE`) e `AuxConn` (`Conn2`, usada para `VACUUM INTO ?` e inspeção).
  - **Descoberta provada na POC 5**: registrar authorizer bloqueando `SQLITE_ATTACH` bloqueia **também** `VACUUM INTO` na mesma conexão (`authorization denied (23)`). Portanto, o authorizer `AuthAttach -> AuthorizerDeny` é instalado **exclusivamente em `MigrationConn` (`Conn1`)**, nunca em `AuxConn` (`Conn2`).
  - Essa proteção é registrada na matriz ([`docs/compat/sqlite.yaml`](../compat/sqlite.yaml)) como **divergência intencional de segurança**, com liberação explícita via `--allow-attach`.
- **REQ-SQL-002 (`PRAGMA foreign_keys = OFF` + Releitura Obrigatória)**:
  - Antes de iniciar o rebuild, `MigrationConn` captura o valor atual de `PRAGMA foreign_keys` (`OpCaptureSetting`), executa `PRAGMA foreign_keys = OFF` **fora de transação**, e **relê** `PRAGMA foreign_keys`. Se a releitura não for `0`, **aborta imediatamente** (provado na POC 2: dentro de transação é no-op silencioso e o `DROP TABLE` dispararia `ON DELETE CASCADE`).
  - Após o `COMMIT`, restaura o valor original via `OpRestoreSetting` (usando `context.WithoutCancel` no cleanup; se falhar, descarta `MigrationConn`).
- **REQ-SQL-003 (Rebuild 12 Passos, Views, Triggers, `legacy_alter_table=OFF` e FTS5)**:
  - Rebuild **só entra** junto com preservação de views (`HCL-12`) e triggers (`HCL-14`) no G3. Objeto não suportado (ex.: tabela virtual desconhecida) **bloqueia** a operação.
  - **Nunca renomear a tabela antiga primeiro**: cria-se `__stratum_new_<tabela>`, copia-se os dados, verifica-se, executa `DROP TABLE <tabela>` e só então `ALTER TABLE __stratum_new_<tabela> RENAME TO <tabela>`. Com essa ordem, `PRAGMA legacy_alter_table = OFF` (padrão) **preserva** FKs filhas e FKs autorreferentes intactas (provado na POC 1: `orders` mantém `REFERENCES users(id)` e `users` mantém `parent_id REFERENCES users(id)`).
  - **Views e triggers externos**: `DROP TABLE` não remove views nem triggers em *outras* tabelas que referenciam a tabela alterada (fazendo `ALTER TABLE RENAME` falhar se ficarem órfãos). O plano resolve previamente o `DROP` dessas views e triggers externos antes do `DROP TABLE` e sua recriação após o `RENAME`. Para FTS5 external-content, executa `INSERT INTO <fts>(<fts>) VALUES('rebuild')`.
- **REQ-SQL-004 (Verificação do Resultado Esperado por Hash Tipado antes do `DROP TABLE`)**:
  - `COUNT + SUM` **NÃO é aceito** (pode mascarar colisões, trocas de texto/BLOB, coerções `1` vs `'1'`, ou substituição de `NULL`).
  - Antes do `DROP TABLE`, o executor compara a tabela destino (`__stratum_new_T`) com o **resultado esperado da transformação** usando:
    - **Hash criptográfico streaming com tipo por célula (`SHA-256`)** ordenado pela chave primária (ou `rowid`), serializando para cada coluna `(typeof(col), length_bytes, valor_bruto_ou_NULL)`, diferenciando explicitamente `integer`, `real`, `text`, `blob` e `null` — ou comparação linha-a-linha equivalente (`EXCEPT` tipado).
    - Cobre coluna nova (default esperado), removida (projetada fora), convertida (expressão `CAST`), gerada (`VIRTUAL`/`STORED`), `rowid` implícito e `ON CONFLICT IGNORE/REPLACE`.
    - **Conversão com perda bloqueia**: antes de copiar, verifica se há linhas onde `CAST(CAST(col AS <novo_tipo>) AS <tipo_antigo>) != col` (provado na POC 1 com `'abc' -> INTEGER`).
    - **Delta de `foreign_key_check`**: mede `fk_before` **dentro da transação** (antes do rebuild) e `fk_after` (após `RENAME`), bloqueando e revertendo se houver qualquer violação **nova** (separando violações antigas pré-existentes das novas).
    - **Custo medido em tabela realista (POC 6 — Go 1.27.5, SQLite 3.54.1, 1.000.000 linhas × ~1 KB com TEXT, BLOB, NULL, REAL + 2 índices secundários)**:
      - Banco original: **`1.155,21 MB`**
      - Backup `VACUUM INTO ?`: **`8,53 s`** (`1.151,48 MB`)
      - Rebuild (`CREATE` + `INSERT` + 2 índices): **`9,42 s`**
      - Verificação por hash tipado streaming (`typeof()` + valor): **`5,67 s`**
      - `DROP` + `RENAME` + `COMMIT`: **`11,04 s`**
      - **Tempo total de retenção do lock**: **`34,67 s`** (o plano exibe estimativa de tempo de lock antes da aprovação).
      - **Pico de disco**: **`3.462,13 MB`** (`DB 1.155,21 MB + WAL 1.155,44 MB + Backup 1.151,48 MB` = **`3,00x`** o tamanho original; pré-checagem exige **`>= 3,5x`**).
- **REQ-SQL-005 (Backup sob Lock e Restauração via Online Backup API)**:
  - Segue `REQ-BAK-001` (`Conn1 BEGIN IMMEDIATE` + `Conn2 VACUUM INTO ?`), `REQ-BAK-002` (espaço `>= 3,5x`) e `REQ-BAK-003` (`NewRestore` da Online Backup API — provado na POC 3 em WAL e DELETE com `SIGKILL`).

## 3. Referências de Evidência
- POC 6 (Go 1.26.12, `docs/gates/evidencias/G1.2/poc06_1m_go126.txt`) e histórico POC 1–6: [`poc/outputs/poc01_06_sqlite_go127.txt`](../../poc/outputs/poc01_06_sqlite_go127.txt) e histórico Go 1.26 [`poc/outputs/poc01_06_sqlite_go126.txt`](../../poc/outputs/poc01_06_sqlite_go126.txt).

- **Complemento G1.3 a `REQ-SQL-001` (Inspeção por Equivalência de Tokens + Catálogo `:memory:` e Lock por Identidade de Arquivo)**:
  - Toda tabela inspecionada é recriada a partir do modelo pelo renderizador, tokenizada e comparada com o SQL original (`sqlite_schema.sql`), além de verificada em `:memory:` via `PRAGMA table_list`, `table_xinfo`, `index_list`, `index_xinfo` e `foreign_key_list`. Qualquer divergência marca a tabela como `UnsupportedObject` (fail-closed).
  - O lock de processo usa arquivo derivado exclusivamente da identidade `(dev, ino)` (Unix) ou `(volumeSerial, fileIndex)` (Windows) em `os.TempDir()`, garantindo exclusão mútua entre hardlinks e symlinks; `BeginAtomic` executa `BEGIN IMMEDIATE` real (bloqueando escritores externos); `timeout == 0` executa tentativa imediata não bloqueante e `timeout < 0` retorna erro.
