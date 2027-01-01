# ADR-008: Armazenamento de `stratum_revision_steps` Sem Drift na Alternância Atlas ↔ Stratum

- **Status**: Aceito (Gate 0.5)
- **Contexto**: Criar uma tabela `stratum_revision_steps` dentro do mesmo schema de aplicação que o Atlas inspeciona causaria detecção de drift falso quando o usuário alternar entre Atlas e Stratum no mesmo projeto.
- **Decisão**:
  1. Manter `atlas_schema_revisions` exatamente com as 12 colunas oficiais do Atlas (usando `partial_hashes` nativo para progresso por statement).
  2. Em **SQLite**, gravar o diário detalhado de etapas de recuperação em arquivo sidecar local `.stratum/state/<fingerprint>.steps.json` (fora do arquivo `.db`).
  3. Em **PostgreSQL**, no modo padrão compatível com Atlas, usar `partial_hashes` + diário local; quando habilitado `--revision-steps=schema`, criar a tabela em schema isolado `stratum_internal` (excluído por padrão da inspeção do Stratum e documentado para `exclude` no `atlas.hcl`).
- **Consequências**: Alternância Atlas CE ↔ Stratum no mesmo banco apresenta **zero drift**, provada por teste automatizado no G4a (SQLite) e G7 (PostgreSQL).
