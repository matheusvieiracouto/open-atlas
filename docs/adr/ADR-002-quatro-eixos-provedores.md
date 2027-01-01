# ADR-002: Separação de Provedores em 4 Eixos (`Dialect`, `Engine`, `Transport`, `Strategy`)

- **Status**: Aceito (Gate 0.5)
- **Contexto**: SQLite local, libSQL/Turso Cloud, Turso Database (Rust) e Cloudflare D1 compartilham o dialeto SQLite, mas possuem capacidades radicalmente diferentes de transação, lock, backup e `PRAGMA foreign_keys = OFF`.
- **Decisão**: Separar `Dialect`, `Engine`, `Transport` e `Strategy` em `pkg/provider` e provar o contrato já no G1 com `pkg/provider/fake` (sem transação interativa, sem arquivo local, sem `VACUUM INTO`, sem lockfile, sem `PRAGMA foreign_keys = OFF`).
- **Consequências**: Reaproveitamento integral de `pkg/diff` + `DiffHooks` para toda a família SQLite sem vazamento de premissas locais para provedores remotos/HTTP.
