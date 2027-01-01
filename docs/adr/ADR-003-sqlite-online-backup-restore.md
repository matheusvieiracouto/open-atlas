# ADR-003: Restauração SQLite via Online Backup API (`NewRestore`) em vez de File-Swap

- **Status**: Aceito (Gate 0.5 — provado na POC 3)
- **Contexto**: Não é possível provar "zero conexões externas" a um arquivo SQLite. Na POC 3 (`poc/outputs/poc01_06_sqlite_go126.txt`), substituir o arquivo `.db` enquanto um `-wal` antigo existia fez o banco reler apenas `5` linhas do `-wal` residual em vez das `500` restauradas.
- **Decisão**: Usar a **SQLite Online Backup API** (`NewRestore` -> `Step` -> `Finish` em `modernc.org/sqlite`) para restaurar *para dentro* do banco aberto.
- **Consequências**: Funciona em WAL e DELETE mesmo com leitores ativos e sobrevive a `SIGKILL` no meio da restauração (`integrity_check = ok`, 500/500 linhas intactas na POC 3).
