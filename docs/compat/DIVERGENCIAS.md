# Auditoria das 25 Divergências (PR-0)

Esta auditoria revisa todas as **25 entradas** originalmente marcadas como `parity: divergence` na matriz do Gate 0.5.

**Critério normativo (PR-0)**: manter `parity: divergence` **exclusivamente** para diferenças comportamentais reais em relação ao Atlas CE justificadas por **segurança / integridade de dados** ou **escopo local**. Recursos puramente aditivos (*opt-in*) que não quebram nenhum fluxo existente do Atlas são reclassificados para `extension` (ou `strict` quando transparentes).

## Resumo da Auditoria

- **Original (Gate 0.5)**: 25 divergências.
- **Mantidas como `divergence` (100% segurança / integridade)**: **18**.
- **Eliminadas de `divergence` (reclassificadas)**: **7** (6 aditivas para `extension`, 1 transparente para `strict`).

## Tabela Completa das 25 Entradas Originais

| # | ID | Item | Motivo | Impacto para quem vem do Atlas | Opção p/ comportamento original? | Decisão PR-0 |
| ---: | --- | --- | --- | --- | --- | --- |
| 1 | `CLI-19C` | Subcomando `restore` | Restauração segura de backup SQLite via Online Backup API. | Nenhum — comando novo, não altera comandos Atlas. | N/A (não altera comportamento Atlas). | **Eliminada -> `extension`** |
| 2 | `CLI-20J` | Flag `--expect-plan-hash` | Impede execução em CI se o plano divergir do aprovado. | Nenhum se omitida. | Padrão já é sem a flag. | **Eliminada -> `extension`** |
| 3 | `CLI-20K` | Flag `--detailed-exit-codes` | Expõe códigos 2/3/4 para scripts que distinguem drift/bloqueio. | Nenhum — padrão continua `0`/`1` idêntico ao Atlas. | Padrão já é `0`/`1` (Atlas). | **Eliminada -> `extension`** |
| 4 | `CLI-20L` | Flag `--allow-attach` | Válvula de escape explícita para habilitar `SQLITE_ATTACH`. | Nenhum — só existe para relaxar `SQL-10`. | A própria flag restaura o comportamento Atlas. | **Eliminada -> `extension`** |
| 5 | `MIG-15` | Bloqueio de controle manual de transação (`BEGIN`, `COMMIT`, `ROLLBACK`, `SAVEPOINT`) | Evita quebra silenciosa de `AtomicTx` e estado parcial não rastreado. | Migrations SQL com `BEGIN`/`COMMIT` explícitos falham já na validação/execução, mesmo sem `lint`. | Parcial: `-- atlas:txmode none` para DDL fora de transação; controle manual arbitrário segue bloqueado por segurança. | **Mantida (`divergence` — segurança)** |
| 6 | `D1-02` | Bloqueio de rebuild com FK `ON DELETE CASCADE` no D1 | No Cloudflare D1, `PRAGMA defer_foreign_keys` não impede cascata no `DROP TABLE`, destruindo linhas filhas. | Rebuild de tabela referenciada por `ON DELETE CASCADE` é bloqueado antes do envio à API. | Não (risco irreversível de perda de dados). | **Mantida (`divergence` — segurança)** |
| 7 | `D1-03` | Validação estática de limites do D1 (100 KB/stmt, 100 colunas, 100 params, 30s) | Evita falha parcial no meio de um batch HTTP sem rollback interativo. | Rejeita localmente antes da chamada de rede statements que o D1 falharia em runtime. | Não (prevenção de estado parcialmente aplicado). | **Mantida (`divergence` — segurança)** |
| 8 | `D1-06` | Registro de bookmark Time Travel antes de aplicar no D1 | Facilita recuperação manual após erro em banco sem transação interativa. | Nenhum — apenas registra metadado e exibe aviso operacional. | N/A (puramente aditivo). | **Eliminada -> `extension`** |
| 9 | `D1-07` | `CLOUDFLARE_API_TOKEN` proibido em flag CLI (apenas env ou arquivo `0600`) | Flags CLI vazam segredos em `ps`, `/proc`, logs de CI e histórico de shell. | Scripts que passavam token via flag precisam usar variável de ambiente ou arquivo `0600`. | Não (política inegociável de segredos). | **Mantida (`divergence` — segurança)** |
| 10 | `LIB-04` | Lock lógico remoto com TTL (*lease*) no libSQL | Não existe `flock` local para banco remoto; sem lock, duas execuções corrompem revisões. | Cria registro de lease temporário no banco alvo durante `apply`. | Não (previne corrupção concorrente). | **Mantida (`divergence` — segurança)** |
| 11 | `LIB-05` | Auth token libSQL proibido em flag CLI (apenas env ou arquivo `0600`) | Impede vazamento de credenciais em argumentos de processo e logs. | Scripts que passavam `?authToken=` em flag CLI devem usar env/arquivo `0600`. | Não (política inegociável de segredos). | **Mantida (`divergence` — segurança)** |
| 12 | `PG-02` | DevDB Guard (advisory lock cruzado + exigência de dev vazio/descartável) | Impede que `dev-url` apontando via alias/socket/PgBouncer para produção apague dados reais. | `dev-url` apontando para banco não vazio ou igual ao alvo é bloqueado imediatamente. | Opt-in restrito: marcador explícito de descartável apenas em bancos dev vazios; nunca libera alvo de produção. | **Mantida (`divergence` — segurança)** |
| 13 | `PG-03` | DevDB Guard exigindo cluster separado para `ROLE`/`TABLESPACE` | `ROLE` e `TABLESPACE` são globais ao cluster PostgreSQL; advisory lock só prova o banco. | Planos com objetos globais bloqueiam se `system_identifier` coincidir com o alvo ou for ilegível. | Não (risco de alterar roles/tablespaces de produção). | **Mantida (`divergence` — segurança)** |
| 14 | `PG-04` | Bloqueio de PgBouncer *transaction pooling* em ops com lock de sessão | Advisory locks e `SET` de sessão vazam ou somem entre transações no PgBouncer. | Conexões via pooler em modo transação são bloqueadas em operações que exigem lock de sessão. | Não (exige conexão direta ou *session pooling*). | **Mantida (`divergence` — segurança)** |
| 15 | `PG-06` | Detecção e bloqueio de índice inválido (`indisvalid = false`) | Índices `CONCURRENTLY` abortados deixam lixo invisível que quebra queries/constraints futuras. | Próxima execução bloqueia e orienta `DROP INDEX CONCURRENTLY` antes de prosseguir. | Não (previne drift silencioso). | **Mantida (`divergence` — segurança)** |
| 16 | `PG-07` | Reconciliação pós-queda durante/após `COMMIT` (`AtomicTx`) | Garante idempotência usando os próprios campos de `atlas_schema_revisions`. | Nenhum — totalmente transparente e compatível com `atlas migrate status` (provado em POC 9B). | N/A (compatível com Atlas CE). | **Eliminada -> `strict`** |
| 17 | `PG-11` | `CREATE/ALTER ROLE` com verificador SCRAM-SHA-256 (RFC 5803) | Evita envio de senha em texto puro pela rede e gravação em `log_statement`. | Senhas não trafegam em claro no SQL gerado; compatível com PG 15–19. | Não (higiene criptográfica mínima). | **Mantida (`divergence` — segurança)** |
| 18 | `SQL-05` | Rebuild 12 passos com verificação de conteúdo esperado e bloqueio de conversão com perda | Impede perda silenciosa de dados por coerção de tipo ou truncamento durante rebuild SQLite. | Conversões com perda (ex.: `TEXT` não numérico -> `INTEGER`) bloqueiam antes do `DROP TABLE`. | Sim: flag explícita `--allow-lossy-cast` (com aviso e confirmação). | **Mantida (`divergence` — segurança)** |
| 19 | `SQL-06` | `PRAGMA foreign_keys = OFF` + releitura obrigatória `== 0` | Se o pragma não ficar `0` (ex.: dentro de tx), `DROP TABLE` dispara `ON DELETE CASCADE`. | Aborta se o driver/conexão não confirmar `foreign_keys = 0` antes da transação de rebuild. | Não (risco direto de exclusão em cascata). | **Mantida (`divergence` — segurança)** |
| 20 | `SQL-07` | Backup `VACUUM INTO ?` em `Conn2` sob `Conn1 BEGIN IMMEDIATE` | Garante cópia consistente antes de operação destrutiva de rebuild no SQLite. | Exige `>= 3,5x` de espaço livre em disco e retém lock durante o backup (POC 6: ~8s para 1,15 GB). | Sim: `--no-backup` (com risco assumido explícito). | **Mantida (`divergence` — segurança)** |
| 21 | `SQL-10` | Authorizer bloqueando `SQLITE_ATTACH` apenas em `Conn1` | Impede que SQL de migration anexe e modifique bancos SQLite externos arbitrariamente. | Migrations que executam `ATTACH DATABASE` falham por padrão. | Sim: `--allow-attach` (`CLI-20L`). | **Mantida (`divergence` — segurança)** |
| 22 | `SQL-11` | Restauração SQLite via Online Backup API (`NewRestore`) | Evita corrupção por troca de arquivo com WAL ativo; recurso exclusivo do subcomando `restore`. | Nenhum — o Atlas CE não possui comando `restore` nativo para SQLite. | N/A (extensão local). | **Eliminada -> `extension`** |
| 23 | `SQL-12` | Bloqueio *fail-closed* em tabelas virtuais desconhecidas | Evita `DROP TABLE` silencioso em módulos virtuais que o inspector não compreende (ex.: SpatiaLite, custom vtables). | Operação bloqueia quando há tabela virtual não suportada, em vez de ignorar ou gerar diff destrutivo. | Não (previne destruição silenciosa de módulo desconhecido). | **Mantida (`divergence` — segurança)** |
| 24 | `TRS-04` | Turso Sync CDC (`Pull` obrigatório antes de inspecionar/migrar) | Impede diff e apply sobre réplica local defasada. | Exige sincronização prévia bem-sucedida antes de gerar plano ou aplicar. | Não (previne drift e conflito de estado). | **Mantida (`divergence` — segurança)** |
| 25 | `TRS-05` | Auth token Turso proibido em flag CLI (apenas env ou arquivo `0600`) | Impede vazamento de credenciais em argumentos de processo e logs. | Scripts que passavam token via flag devem usar env ou arquivo `0600`. | Não (política inegociável de segredos). | **Mantida (`divergence` — segurança)** |

## Divergências Diferenciais G2.1 (Oráculo `ariga.io/atlas@ac90f89c` — 45 Schemas + 200 Pares)

A compatibilidade SQLite do Stratum é provada em módulo de teste separado (`test/atlasoracle`, fora do binário principal) usando a biblioteca Apache-2.0 `ariga.io/atlas` no commit `ac90f89c` como oráculo em processo:

- **45 schemas SQLite em HCL bidirecional** (`TestAtlasOracle_45Schemas_BidirectionalHCL`):
  - **45/45** passam no round-trip *lossless* do próprio Stratum (`0` mudanças).
  - **42/45** passam em ambos os sentidos contra o Atlas CE (`Atlas HCL -> Stratum == 0 mudanças` e `Stratum HCL -> Atlas == 0 mudanças`).
  - **3/45** atingem bugs reais do `ariga.io/atlas@ac90f89c` documentados abaixo (o Stratum **não** copia esses bugs).
- **200 pares de mudança (`from -> to`)** (`TestAtlasOracle_200ChangePairs_Convergence`):
  - **200/200** planos gerados pelo Stratum aplicam no banco de partida e convergem para o banco alvo com `0` mudanças residuais no oráculo Atlas CE (excluindo exclusivamente o bug #4 abaixo de `FindGeneratedIndex` para índices idênticos).
- **30 schemas reais ORM/manual** (`pkg/cli/b4_differential_test.go`): **30/30** recriados com `0` diff no Stratum (`stratum_all_30_exact=30/30`).

### Bugs e Divergências Documentadas do Atlas CE (`ac90f89c`) no SQLite

| # | Caso / Diferença | Comportamento Atlas CE (`ac90f89c`) | Comportamento Stratum (G2.1) | Motivo / Decisão |
| ---: | --- | --- | --- | --- |
| 1 | FK sem coluna de referência (`p int references p`) | `InspectRealm` falha com `sql: Scan error on column index 2, name "to": converting NULL to string is unsupported` (`05_self_ref_fk_no_ref_cols`) | Inspeciona sem erro, preserva `ref_table` no HCL e recria `REFERENCES "p"` corretamente | Bug real do Atlas CE; Stratum não copia. |
| 2 | Índice parcial com `where` minúsculo (`CREATE INDEX ... where active = 1`) | `InspectRealm` falha com `missing partial WHERE clause` (`31_partial_index_lower_where`) | Inspeciona e preserva o predicado `WHERE` independentemente de caixa | Bug real do Atlas CE; Stratum não copia. |
| 3 | `COLLATE` em parte de índice (`CREATE INDEX ... (tag COLLATE NOCASE, ts DESC)`) | `InspectRealm` descarta silenciosamente `COLLATE NOCASE` no HCL (`33_index_desc_collate`) | Preserva `collate = "NOCASE"` no bloco `on {}` do HCL e no DDL | Bug real do Atlas CE; Stratum não copia. |
| 4 | Auto-diff falso de `sqlite_autoindex_*` (`UNIQUE` inline/constraint) | `sql/sqlite/diff.go:173` (`FindGeneratedIndex`) instancia `schema.NewIndex(idx.Name)` sem `Parts`, gerando `DropIndex(sqlite_autoindex_*) + AddIndex(<table>_<cols>)` mesmo comparando a tabela contra ela mesma | Normaliza `sqlite.constraint = "unique"` e `sqlite_autoindex_*` sem falso diff; preserva `UNIQUE` dentro do `CREATE TABLE` | Bug real do Atlas CE; Stratum evita rebuild/drop espúrio. |
| 5 | Renomeação apenas de caixa no SQLite (`Users` -> `users`, `FullName` -> `fullname`) | Trata diferença de maiúsculas/minúsculas em SQLite como objeto distinto (pode gerar `CREATE TABLE` + `DROP TABLE`) | Identificadores SQLite são case-insensitive: gera `0` mudanças | Segurança: evita `DROP TABLE` destrutivo em banco case-insensitive. |
| 6 | `FOREIGN KEY` com `DEFERRABLE INITIALLY DEFERRED` (padrão Django) | Não modela `DEFERRABLE` no HCL SQLite | Suporta inspeção, HCL (`deferrable = "DEFERRABLE INITIALLY DEFERRED"`) e DDL completo | Fidelidade para schemas Django/ORM sem perda silenciosa. |
| 7 | `FOREIGN KEY` sem nome no DDL | Emite ``CONSTRAINT `0` FOREIGN KEY`` (usando o `id` numérico do `PRAGMA foreign_key_list`) | Aceita `"0"` do HCL do Atlas com `0` mudanças e emite `FOREIGN KEY` limpo no DDL | Compatibilidade bidirecional sem poluir DDL com nomes sintéticos. |
| 8 | Verificação de FK no rebuild 12 passos | Emite `PRAGMA foreign_keys = off/on` sem `PRAGMA foreign_key_check` | Inclui `PRAGMA foreign_key_check;` antes de `PRAGMA foreign_keys = on;` | Segurança: detecta violações de chave estrangeira antes de concluir o rebuild. |
| 9 | Aspas de identificadores no DDL | Usa crases (`` `tabela` ``) | Usa aspas duplas ANSI SQL (`"tabela"`) | Compatibilidade padrão SQLite/ANSI SQL e consistência entre dialetos. |
