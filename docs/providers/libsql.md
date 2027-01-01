# Provedor: libSQL / Turso Cloud (`docs/providers/libsql.md`)

## 1. Perfil nos 4 Eixos (Gate G9)
- **Dialect**: `sqlite` (reaproveitado integralmente, com extensões libSQL como `RANDOM ROWID` / vetores tratados explicitamente)
- **Engine**: `libsql` (`sqld` / Turso Cloud via protocolo Hrana) — **provedor distinto** de `Turso Database` (Rust, ver [`turso.md`](turso.md))
- **Transport**: `hrana-http-ws` (`libsql://<host>`)
- **Strategy**: `Tx=interactive-tx` (stream Hrana com timeout curto) / `batch-atomic`, `Lock=remote-lease` (tabela de lease em `atlas_schema_revisions` / lock lógico), `Backup=pitr` (Turso PITR cria novo banco `--from-db --timestamp`), `Rebuild=sqlite-12-step` (com aviso de timeout de stream remoto), `Recovery=pitr-manual`

## 2. Decisão de Driver Go sem CGO
- `github.com/tursodatabase/libsql-client-go` (puro Go, HTTP/WS Hrana) foi **marcado como DEPRECATED** no README oficial da Turso.
- `github.com/tursodatabase/go-libsql` é o driver ativo com suporte a réplicas embarcadas, mas **exige CGO** (`liblibsql.a`).
- **Decisão normativa (`REQ-LIB-001`)**: para preservar binário único **sem CGO obrigatório** em Linux/macOS/Windows, o provedor `libsql` no G9 implementa um cliente mínimo e auditável do protocolo público **Hrana over HTTP/WebSocket** em Go puro para conexões remotas `libsql://` (sem réplicas embarcadas locais; réplicas embarcadas exigem build tag opcional ou uso do provedor `turso` no G11 via `purego`).

## 3. Requisitos Normativos
- **REQ-LIB-001**: Implementar transporte puro Go Hrana HTTP/WS para `libsql://` no G9, suportando streams de transação interativa e batch atômico, com tratamento de timeout de stream inativo no `sqld`.
- **REQ-LIB-002**: Implementar lock lógico distribuído com TTL (lease) antes de aplicar migrações, uma vez que não existe `flock` local nem advisory lock nativo.
- **REQ-LIB-003**: Autenticação via token **exclusivamente** por variável de ambiente (`STRATUM_LIBSQL_AUTH_TOKEN` / `TURSO_AUTH_TOKEN`) ou arquivo com permissão `0600` (`REQ-SEC-005`), nunca em flag CLI nem persistido em planos/logs.
- **REQ-LIB-004**: Usar SQLite local (ou `:memory:`) como `--dev-url` para `diff`/`lint`, bloqueando uso direto de um endpoint `libsql://` de produção como `dev`.
- **REQ-LIB-005**: Documentar no plano que o backup antes de migração destrutiva depende de **Turso PITR** (janela de 24h/10d/30d/90d conforme plano, criando novo banco via `--from-db --timestamp`) e exigir confirmação explícita caso PITR não esteja verificado.
