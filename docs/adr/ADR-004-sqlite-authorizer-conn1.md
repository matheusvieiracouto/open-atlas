# ADR-004: Authorizer `SQLITE_ATTACH` apenas na Conexão de Migração (`Conn1`)

- **Status**: Aceito (Gate 0.5 — provado na POC 5)
- **Contexto**: Queríamos bloquear `ATTACH DATABASE` em scripts `.sql` de migração por segurança, mas precisávamos validar se isso interferia em `VACUUM INTO`.
- **Evidência (POC 5)**: `modernc.org/sqlite` confirmou que um authorizer bloqueando `AuthAttach` bloqueia **também** `VACUUM INTO` na mesma conexão (`authorization denied (23)`). Em uma segunda conexão (`Conn2`) sem authorizer, `VACUUM INTO ?` funciona normalmente.
- **Decisão**: Instalar o authorizer bloqueando `AuthAttach` exclusivamente em `MigrationConn` (`Conn1`), nunca em `AuxConn` (`Conn2`). Registrar na matriz como divergência intencional com opt-in `--allow-attach`.
