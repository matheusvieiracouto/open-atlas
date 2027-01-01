# Spec: Migrações, `atlas.sum`, Revisões e Recuperação DB-Only (`migrations`)

## 1. Objetivo
Definir o formato do diretório de migrações, o algoritmo byte-a-byte de `atlas.sum`, o protocolo exato de gravação em `atlas_schema_revisions` antes e depois de cada statement fora de transação, a recuperação baseada **exclusivamente em dados do banco de destino** (inclusive em outra máquina sem arquivos locais), a diretiva `atlas:nolint` e o bloqueio de controle manual de transação.

## 2. Escopo e Não-Escopo
- **Escopo**: `migrate diff`, `migrate apply`, `migrate hash`, `migrate validate`, `migrate status`, `migrate drift`, `migrate down`, `migrate new`, `migrate set`, `migrate checkpoint`, `migrate rebase`, `migrate edit`, `migrate rm`, `migrate import`.
- **Não-Escopo**: envio para Atlas Cloud Registry (`migrate push` retorna erro claro desde G1).

## 3. Requisitos Normativos

- **REQ-MIG-001**: Ler e escrever diretórios de migrações no formato padrão do Atlas (`<versao>_<descricao>.sql`, ordenação lexicográfica estrita, diretivas `-- atlas:txmode none`, `-- atlas:nolint <codigos>` (`MIG-12`) e `-- atlas:sum ignore`).
- **REQ-MIG-002**: **`atlas.sum` em bytes brutos (paridade estrita com `NewHashFile` do Atlas)**:
  - Calcular SHA-256 cumulativo exatamente sobre `nome_arquivo` + **bytes brutos** do arquivo (sem normalizar CRLF para LF), seguido do hash total `h1:<base64>`, provado byte-a-byte idêntico ao Atlas CE na POC 9 (`poc/outputs/poc09_atlas_sum.txt`).
  - Se a validação de `atlas.sum` falhar **e** passar ao converter `\r\n` -> `\n`, a mensagem de erro deve explicar explicitamente que a divergência foi causada por finais de linha CRLF e orientar a configurar `.gitattributes` com `eol=lf` (ou rodar `git add --renormalize`).
  - O comando de inicialização/geração deve criar `.gitattributes` com `*.sql text eol=lf` e `atlas.sum text eol=lf`.
- **REQ-MIG-003**: **Bloqueio de controle manual de transação dentro de arquivos de migração (já no G3, mesmo sem lint)**:
  - Detectar via parser SQL qualquer comando explícito de transação (`BEGIN`, `START TRANSACTION`, `COMMIT`, `END`, `ROLLBACK`, `SAVEPOINT`, `RELEASE SAVEPOINT`) dentro de arquivos de migração que não declarem `-- atlas:txmode none`.
  - Bloquear a execução com erro claro (mesmo que `--lint` não tenha sido acionado), pois transações manuais quebram a atomicidade de `AtomicTx` e podem causar `COMMIT` prematuro antes do registro na tabela de revisões.
- **REQ-MIG-004**: **Protocolo de gravação em `atlas_schema_revisions`, compatibilidade com Atlas CE e Recuperação DB-Only**:
  - Manter o schema nativo de `atlas_schema_revisions` 100% compatível com o Atlas CE (12 colunas: `version`, `description`, `type`, `applied`, `total`, `executed_at`, `execution_time`, `error`, `error_stmt`, `hash`, `partial_hashes`, `operator_version`).
  - **Regra de decisão DB-Only**: a decisão de **parar**, **retomar** ou **considerar aplicada** uma migração depende **EXCLUSIVAMENTE** de dados gravados no banco de destino (`atlas_schema_revisions` + catálogos do banco). O arquivo auxiliar local (`.stratum/state/...`) serve apenas para diagnóstico/telemetria e pode ser apagado (ou o comando executado em outra máquina) sem afetar a segurança nem a retomada.
  - **O que é gravado ANTES e DEPOIS de cada comando fora de transação** (`TxModeNone`, `AutoCommitDDL=true` ou provedores sem transação interativa):
    1. **Antes do statement `k` (1-indexado, de `total` statements)**:
       - Na entrada da versão (antes de `k = 1`): `INSERT` (ou `UPSERT` idempotente) em `atlas_schema_revisions` com `applied = 0`, `total = N`, `hash = <file_hash>`, `partial_hashes = []`, `error = "stratum:in_progress"`, `error_stmt = <stmt_1>`, `operator_version = "stratum-<ver>"`.
       - Antes de cada statement `k > 1`: `UPDATE atlas_schema_revisions SET error = 'stratum:in_progress', error_stmt = <stmt_k> WHERE version = <v>`.
       - *Motivo*: se o processo morrer (`SIGKILL`/queda de rede) durante o statement `k`, o banco de destino já registra exatamente qual statement estava em execução (`error_stmt`), com `applied = k - 1 < total`, impedindo outra máquina de achar que o banco está limpo.
    2. **Depois do statement `k` com sucesso**:
       - `UPDATE atlas_schema_revisions SET applied = k, partial_hashes = <append(partial_hashes, sha256(stmt_k))>, execution_time = <elapsed_ns> WHERE version = <v>`.
       - Quando `k == total`: limpa `error = NULL, error_stmt = NULL` no mesmo `UPDATE` final.
    3. **Depois do statement `k` com erro**:
       - `UPDATE atlas_schema_revisions SET error = <err_msg>, error_stmt = <stmt_k>, execution_time = <elapsed_ns> WHERE version = <v>`.
  - **Retomada em outra máquina sem arquivo local**:
    - Ao executar `migrate apply` (ou `migrate status`) em qualquer máquina: lê `atlas_schema_revisions` do banco alvo.
    - Se a última revisão tiver `applied < total` ou `error != NULL`:
      - Compara `partial_hashes` gravados no banco com os hashes dos primeiros `applied` statements do arquivo local. Se divergirem, **bloqueia** (arquivo foi editado após aplicação parcial).
      - Se `error == "stratum:in_progress"` (queda abrupta no statement `k = applied + 1`), verifica idempotência no catálogo do banco (ex.: `pg_index` `indisvalid=false` no PG, ou inspeção de existência do objeto criado por `stmt_k`): se `stmt_k` já produziu o efeito esperado sem estado inválido, avança `applied = k`; se deixou artefato inválido (ex.: índice `indisvalid=false`), bloqueia e orienta limpeza; caso contrário, retoma exatamente a partir de `stmt_k`.
  - **Prova com Atlas CE (POC 9B)**: provado em `poc/outputs/poc09_atlas_sum.txt` que `atlas-ce migrate status` lê sem erro (exit `0`) a tabela `atlas_schema_revisions` gravada pelo Stratum em estado de falha parcial (`1/2 statements applied`, `error`, `error_stmt`, `partial_hashes`), sem nenhum arquivo local.
  - **Schema `stratum_internal`**: **NÃO** é criado por padrão (zero drift com Atlas CE). Só é criado se o usuário passar explicitamente a flag `--revision-steps=schema` (ver [`docs/adr/ADR-008-revision-steps-coexistencia.md`](../adr/ADR-008-revision-steps-coexistencia.md)).
  - **Retomada em `schema apply` (sem `atlas_schema_revisions`)**: ver `REQ-EXE-007` em [`docs/specs/executor-recuperacao.md`](executor-recuperacao.md) — `schema apply` é declarativo e não cria `atlas_schema_revisions`; sua retomada após queda em outra máquina é 100% DB-Only via re-inspeção do estado vivo do banco + detecção de artefatos órfãos (`__stratum_new_*`, índices `indisvalid=false`) + novo diff para o estado desejado.
- **REQ-MIG-005**: Suportar `-- atlas:nolint` (`MIG-12`) no G3, exigindo códigos de regra explícitos (`-- atlas:nolint DS102`) ou aviso quando usado sem filtro, com rastreabilidade no relatório de lint.

## 4. Modos de Falha e Mitigações
- **FM-MIG-01**: Quebra silenciosa de `atlas.sum` em Windows por `core.autocrlf=true` -> mitigado por diagnóstico CRLF explícito e `.gitattributes` (`REQ-MIG-002`, POC 9).
- **FM-MIG-02**: `BEGIN`/`COMMIT` dentro de arquivo `.sql` quebrando `AtomicTx` -> bloqueado já no G3 (`REQ-MIG-003`).
- **FM-MIG-03**: Drift falso ao alternar Atlas e Stratum no mesmo banco -> mitigado por `REQ-MIG-004` e provado com `atlas-ce` (POC 9B).

## 5. Testes Obrigatórios
- `TestMigrate_AtlasSumByteIdentical_LF_CRLF` (G3; provado em POC 9)
- `TestMigrate_CRLFErrorMessageExplainsLineEndings` (G3)
- `TestMigrate_BlocksManualTxStatementsWithoutLint` (G3)
- `TestMigrate_AtlasNolintDirective` (G3)
- `TestMigrate_NonTxStatementCheckpointAndRemoteResume` (G1 fake `AutoCommitDDLProvider`, G5 PG)
- `TestMigrate_AlternatingAtlasCEAndStratum_NoDrift` (G4a SQLite, G7 PG; provado em POC 9B)
