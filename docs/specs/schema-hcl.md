# Spec: Schema HCL e SQL (`schema-hcl`)

## 1. Objetivo
Definir a representação neutra (`pkg/schema`) e o carregamento de schemas desejados a partir de arquivos `.hcl`, `.sql` (único ou diretório) e `external_schema`, incluindo preservação de `atlas:pos`, views (`HCL-12`) e triggers (`HCL-14`).

## 2. Escopo e Não-Escopo
- **Escopo**: `schema`, `table`, `column`, `primary_key`, `foreign_key`, `index`, `check`, `view` (`HCL-12`), `trigger` (`HCL-14`), `enum`, `function`, `sequence`, `extension`, `role`, `policy` (RLS), comentário `atlas:pos`.
- **Não-Escopo**: dialetos MySQL/SQL Server/Oracle neste roadmap.

## 3. Requisitos Normativos

- **REQ-HCL-001**: Modelar `pkg/schema` como AST puro sem dependências de driver, representando `Realm`, `Schema`, `Table`, `Column`, `PrimaryKey`, `ForeignKey`, `Index`, `Check`, `View`, `Trigger`, `Enum`, `Function`, `Sequence`, `Extension`, `Role`, `Policy` e `UnsupportedObject`.
- **REQ-HCL-002**: Suportar definição e leitura de **views (`HCL-12`)** e **triggers (`HCL-14`)** já no **G3** para SQLite (e G6 para PostgreSQL), com dependências explícitas entre tabelas, views e triggers.
- **REQ-HCL-003**: Preservar a diretiva de comentário **`-- atlas:pos <alvo> <arquivo>:<linha>`** (verificada em `ariga/atlas-provider-gorm`, `atlas-provider-typeorm`, `atlas-provider-doctrine` e `entgo.io/ent`), propagando origem de arquivo/linha para diagnósticos de `lint` e `diff`.
- **REQ-HCL-004**: Carregar schemas desejados a partir de `file://schema.hcl`, `file://schema.sql`, diretórios mistos e `data.external_schema`, preservando ordem determinística de objetos.
- **REQ-HCL-005**: Quando um schema SQL contém objetos fora do subconjunto suportado pelo provedor (ex.: tabela virtual SQLite não-FTS5 ou extensão PG desconhecida), marcá-lo explicitamente como `UnsupportedObject` para bloqueio seguro (`REQ-DIF-003`).

## 4. Modos de Falha e Mitigações
- **FM-HCL-01**: Perda silenciosa de `view` ou `trigger` durante leitura de schema SQLite -> mitigado pela inclusão obrigatória de `HCL-12` e `HCL-14` no G3 junto com rebuild (`REQ-SQL-003`).

## 5. Testes Obrigatórios
- `TestSchemaHCL_TablesKeysIndexes` (G2)
- `TestSchemaHCL_ViewsAndTriggers_G3` (G3)
- `TestSchemaHCL_AtlasPosPreservation` (G2)
- `TestSchemaHCL_UnsupportedObjectTagged` (G2)
