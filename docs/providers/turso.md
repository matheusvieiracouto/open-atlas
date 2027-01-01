# Provedor: Turso Database — Nova Engine em Rust (`docs/providers/turso.md`)

## 1. Perfil nos 4 Eixos (Gate G11)
- **Dialect**: `sqlite` (com detecção de capacidades específicas do Turso Database)
- **Engine**: `turso-db` (reescrita em Rust, ex-Limbo, com MVCC nativo) — **provedor explicitamente separado de `libSQL`** (`docs/providers/libsql.md`)
- **Transport**: `turso-http-ffi` (`turso://...`) usando `turso.tech/database/tursogo-serverless` (HTTP puro Go) e/ou `turso.tech/database/tursogo` (`purego` FFI, sem CGO)
- **Strategy**: `Tx=interactive-tx` (MVCC), `Lock=remote-lease`, `Backup=pitr`, `Rebuild=sqlite-12-step` (validado contra capacidades da versão do engine), `Recovery=pitr-manual`

## 2. Requisitos Normativos
- **REQ-TRS-001**: Registrar `turso://` como provedor distinto de `libsql://`, expondo `Engine = "turso-db"` em `TargetIdentity` e verificando dinamicamente capacidades suportadas pela versão da engine (views, triggers, FKs, FTS, MVCC).
- **REQ-TRS-002**: Utilizar transporte sem CGO (`tursogo-serverless` para modo remoto HTTP e `tursogo` via `purego` para modo local/Turso Sync CDC com `Push()`/`Pull()`).
- **REQ-TRS-003**: Autenticação via token **exclusivamente** por variável de ambiente (`STRATUM_TURSO_AUTH_TOKEN` / `TURSO_AUTH_TOKEN`) ou arquivo `0600` (`REQ-SEC-005`).
- **REQ-TRS-004**: Em modo Turso Sync (réplica local sincronizada via CDC), exigir `Pull()` antes da inspeção/migração e bloquear aplicação local sem conectividade ao primário (evitando divergência de schema em réplica desconectada).
- **REQ-TRS-005**: Integrar com PITR (`--from-db --timestamp`) na documentação do plano e exigir confirmação explícita antes de operações destrutivas.
