# Relatório de Compatibilidade (GERADO AUTOMATICAMENTE)

> **Fonte de verdade**: arquivos YAML em `docs/compat/*.yaml` (1 item atômico por linha).
> **Auditoria de divergências**: [`DIVERGENCIAS.md`](DIVERGENCIAS.md) (apenas segurança e escopo mantidos como `divergence`; recursos aditivos são `extension`).
> **Separação obrigatória**: `Meta (No Escopo)` é o alvo planejado; `Implementado` conta itens com código (`implemented` ou `tested`); `Comprovado por Teste` conta apenas itens com `status: tested` e `test_ref` verificável.
> **Regra de 100%**: `100% = (itens no escopo com status: tested) / (Meta no escopo)`. Itens `unsupported` ficam fora do denominador.

## Resumo por Matriz (Meta vs Implementado vs Comprovado)

| Matriz | Arquivo | Total | Meta Strict | Meta Divergência | Meta Extensão | Não Suportado | Meta (No Escopo) | Implementado | Comprovado por Teste | % Comprovado |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| CLI, Config, Migrations e Lint | [`cli_config_lint.yaml`](cli_config_lint.yaml) | 82 | 69 | 1 | 4 | 8 | 74 | 74 | 74 | 100.0% |
| Cloudflare D1 | [`d1.yaml`](d1.yaml) | 10 | 5 | 3 | 1 | 1 | 9 | 9 | 9 | 100.0% |
| libSQL | [`libsql.yaml`](libsql.yaml) | 10 | 7 | 2 | 0 | 1 | 9 | 9 | 9 | 100.0% |
| PostgreSQL | [`postgres.yaml`](postgres.yaml) | 34 | 27 | 5 | 0 | 2 | 32 | 32 | 32 | 100.0% |
| SQLite | [`sqlite.yaml`](sqlite.yaml) | 25 | 19 | 5 | 1 | 0 | 25 | 25 | 25 | 100.0% |
| Turso | [`turso.yaml`](turso.yaml) | 6 | 4 | 2 | 0 | 0 | 6 | 6 | 6 | 100.0% |
| **TOTAL** | — | **167** | **131** | **18** | **6** | **12** | **155** | **155** | **155** | **100.0%** |

## Matriz CLI, Config HCL, Migrations e Lint

| ID | Categoria | Item | Paridade | Gate | Requisito | Status | Teste | Observação |
| --- | --- | --- | --- | --- | --- | --- | --- | --- |
| `CLI-01` | command | schema inspect | `strict` | G2 | `REQ-CLI-001` | `tested` | `pkg/cli/b4_differential_test.go::TestB4_CLI_InspectAndDiff_FlagsFormatsAndPlannedMessages` | Inspeção em HCL, SQL e JSON |
| `CLI-02` | command | schema diff | `strict` | G2 | `REQ-DIF-001` | `tested` | `pkg/cli/b4_differential_test.go::TestB4_CLI_InspectAndDiff_FlagsFormatsAndPlannedMessages` | Comparação entre dois estados |
| `CLI-03` | command | schema apply | `strict` | G4b | `REQ-CLI-001` | `tested` | `pkg/cli/g4b_schema_commands_test.go::TestG4b_SchemaApply_DryRun_ApprovalGuard_PlanHash_Backup_And_Apply` | Aplicação declarativa direta com aprovação e recuperação |
| `CLI-04` | command | schema fmt | `strict` | G4b | `REQ-HCL-001` | `tested` | `pkg/cli/schema_fmt_test.go::TestSchemaFmt_FormatsHCLFilesInPlaceAndRejectsInvalidHCL` | Formatação canônica HCL |
| `CLI-05` | command | schema clean | `strict` | G4b | `REQ-DEV-003` | `tested` | `pkg/cli/g4b_schema_commands_test.go::TestG4b_SchemaClean_ApprovalGuard_DryRun_And_FKClean` | Limpeza protegida pelo DevDB Guard |
| `CLI-06` | command | schema test | `strict` | G4b | `REQ-TST-001` | `tested` | `pkg/cli/g4b_schema_commands_test.go::TestG4b_SchemaTest_HCL_ExecAssertCatch_And_NonSQLiteFailClosed` | Testes declarativos de schema |
| `CLI-07` | command | schema plan | `strict` | G8 | `REQ-PLN-001` | `tested` | `pkg/cli/g8_commands_test.go::TestG8_CLI07_SchemaPlanGenerateSaveAndInspect` | Geração, gravação (--out) e inspeção verificada (--plan) de ExecutionPlan com PlanHash compatível com schema apply |
| `CLI-08` | command | migrate diff | `strict` | G3 | `REQ-MIG-001` | `tested` | `pkg/cli/migrate_cmd_test.go::TestMigrateDiff_Hash_Validate_EndToEnd` | Gera migration versionada + atualiza atlas.sum |
| `CLI-09` | command | migrate apply | `strict` | G3 | `REQ-MIG-002` | `tested` | `pkg/cli/migrate_apply_test.go::TestMigrateStatusAndApply_SQLite_EndToEnd` | Execução versionada com tabela atlas_schema_revisions |
| `CLI-10` | command | migrate hash | `strict` | G3 | `REQ-MIG-001` | `tested` | `pkg/cli/migrate_cmd_test.go::TestMigrateDiff_Hash_Validate_EndToEnd` | atlas.sum idêntico byte a byte ao Atlas CE |
| `CLI-11` | command | migrate validate | `strict` | G3 | `REQ-MIG-001` | `tested` | `pkg/cli/migrate_cmd_test.go::TestMigrateDiff_Hash_Validate_EndToEnd` | Validação de integridade + replay em dev database |
| `CLI-12A` | command | migrate status | `strict` | G4a | `REQ-MIG-002` | `tested` | `pkg/cli/migrate_apply_test.go::TestMigrateStatusAndApply_SQLite_EndToEnd` | Status de revisões aplicadas e pendentes |
| `CLI-12B` | command | migrate drift | `strict` | G4a | `REQ-MIG-002` | `tested` | `pkg/cli/g4a_commands_test.go::TestMigrateDrift_CLI12B` | Detecção de drift entre banco real e histórico |
| `CLI-12C` | command | migrate lint | `strict` | G4a | `REQ-LNT-001` | `tested` | `pkg/cli/migrate_lint_test.go::TestMigrateLint_CLI12C_And_ConfigCFG15` | Análise estática de segurança em migrations |
| `CLI-12D` | command | migrate test | `strict` | G4a | `REQ-TST-001` | `tested` | `pkg/cli/g4a_commands_test.go::TestMigrateTest_CLI12D` | Testes automatizados sobre diretório de migrations |
| `CLI-13` | command | migrate down | `strict` | G4b | `REQ-MIG-002` | `tested` | `pkg/cli/g4b_migrate_lifecycle_test.go::TestG4b_MigrateDown_DryRun_ApprovalGuard_Revert_And_RevisionsCleanup` | Reversão controlada de revisões |
| `CLI-14` | command | migrate new | `strict` | G3 | `REQ-MIG-001` | `tested` | `pkg/cli/migrate_cmd_test.go::TestMigrateNew_CLI14` | Criação de arquivo de migration em branco |
| `CLI-15` | command | migrate set | `strict` | G8 | `REQ-MIG-002` | `tested` | `pkg/cli/g8_commands_test.go::TestG8_CLI15_MigrateSetBaselineAndReset` | Marcação atômica de baseline/resolved ou reset em atlas_schema_revisions (SQLite e PostgreSQL) |
| `CLI-16` | command | migrate checkpoint | `strict` | G4b | `REQ-MIG-001` | `tested` | `pkg/cli/g4b_migrate_lifecycle_test.go::TestG4b_MigrateCheckpoint_ConsolidatesAndUpdatesSum` | Consolidação de histórico em checkpoint |
| `CLI-17` | command | migrate rebase | `strict` | G4b | `REQ-MIG-001` | `tested` | `pkg/cli/g4b_migrate_lifecycle_test.go::TestG4b_MigrateRebase_RenamesAndRecalculatesSum` | Reordenação segura de arquivos de migration |
| `CLI-18` | command | migrate edit | `strict` | G4b | `REQ-MIG-001` | `tested` | `pkg/cli/g4b_migrate_lifecycle_test.go::TestG4b_MigrateEdit_EditorAndSumRecalculation` | Edição de migration com recálculo de atlas.sum |
| `CLI-19` | command | migrate rm | `strict` | G4b | `REQ-MIG-001` | `tested` | `pkg/cli/g4b_migrate_lifecycle_test.go::TestG4b_MigrateRm_BlocksApplied_RemovesUnapplied_And_UpdatesSum` | Remoção de migration não aplicada com recálculo de hash |
| `CLI-19B` | command | migrate import | `strict` | G8 | `REQ-MIG-005` | `tested` | `pkg/cli/g8_commands_test.go::TestG8_CLI19B_MigrateImportAllFormats` | Importação de Flyway, Goose, golang-migrate e Prisma com geração de atlas.sum e validação |
| `CLI-19C` | command | restore | `extension` | G4a | `REQ-BAK-002` | `tested` | `pkg/cli/g4a_commands_test.go::TestRestore_CLI19C` | Extensão aditiva local: restauração SQLite via Online Backup API |
| `CLI-19D` | command | version | `strict` | G1 | `REQ-CLI-001` | `tested` | `pkg/cli/cli_test.go::TestCLI_VersionCommand` | Versão do binário e build metadata |
| `CLI-20A` | flag | --config (-c) | `strict` | G2 | `REQ-CFG-001` | `tested` | `pkg/cli/g21_item5_atlas_usage_test.go::TestG21_Item5_CommonAtlasUsageWorks` | Caminho do arquivo atlas.hcl ou stratum.hcl |
| `CLI-20B` | flag | --env | `strict` | G2 | `REQ-CFG-001` | `tested` | `pkg/cli/g21_item5_atlas_usage_test.go::TestG21_Item5_CommonAtlasUsageWorks` | Seleção do bloco env no arquivo HCL |
| `CLI-20C` | flag | --var | `strict` | G2 | `REQ-CFG-001` | `tested` | `pkg/cli/g21_item5_atlas_usage_test.go::TestG21_Item5_CommonAtlasUsageWorks` | Passagem de variável HCL via CLI |
| `CLI-20D` | flag | --url (-u) | `strict` | G1 | `REQ-CLI-001` | `tested` | `pkg/cli/b4_differential_test.go::TestB4_CLI_InspectAndDiff_FlagsFormatsAndPlannedMessages` | URL do banco alvo (sqlite://, sqlite3://, postgres://, postgresql://, libsql://, d1://, turso://, file://; rejeita esquemas cloud) |
| `CLI-20E` | flag | --dev-url | `strict` | G2 | `REQ-DEV-001` | `tested` | `pkg/devdb/devdb_test.go::TestB5_DevURLSafetyGuard` | URL do dev database descartável |
| `CLI-20F` | flag | --dir | `strict` | G3 | `REQ-MIG-001` | `tested` | `pkg/cli/migrate_cmd_test.go::TestMigrateDiff_Hash_Validate_EndToEnd` | Diretório de migrations |
| `CLI-20G` | flag | --format | `strict` | G2 | `REQ-CLI-001` | `tested` | `pkg/cli/b4_differential_test.go::TestB4_CLI_InspectAndDiff_FlagsFormatsAndPlannedMessages` | Formatação Go template ou JSON da saída |
| `CLI-20H` | flag | --dry-run | `strict` | G3 | `REQ-PLN-001` | `tested` | `pkg/cli/migrate_apply_test.go::TestMigrateStatusAndApply_SQLite_EndToEnd` | Exibe plano sem aplicar mudanças |
| `CLI-20I` | flag | --auto-approve | `strict` | G3 | `REQ-PLN-003` | `tested` | `pkg/cli/g4b_schema_commands_test.go::TestG4b_SchemaApply_DryRun_ApprovalGuard_PlanHash_Backup_And_Apply` | Aplica sem prompt interativo |
| `CLI-20J` | flag | --expect-plan-hash | `extension` | G1 | `REQ-PLN-003` | `tested` | `pkg/cli/migrate_apply_test.go::TestMigrateApply_ExpectPlanHash_CLI20J` | Extensão aditiva de segurança para CI (valida PlanHash antes de mutar o banco; ExitSafetyBlock=4 em divergência) |
| `CLI-20K` | flag | --detailed-exit-codes | `extension` | G1 | `REQ-CLI-002` | `tested` | `pkg/cli/cli_test.go::TestCLI_ExitCodesDefaultAndDetailed` | Extensão opt-in para códigos 2, 3 e 4 (padrão é 0 e 1 Atlas) |
| `CLI-20L` | flag | --allow-attach | `extension` | G3 | `REQ-SQL-004` | `tested` | `pkg/cli/migrate_allow_attach_test.go::TestMigrateApply_AllowAttach_CLI20L` | Extensão opt-in para liberar SQLITE_ATTACH em Conn1 |
| `CLI-90A` | cloud | login | `unsupported` | G1 | `REQ-CLI-003` | `tested` | `pkg/cli/cli_test.go::TestCLI_OutOfScopeCloudCommandsAndSchemesRejected` | Fora de escopo 100% local; retorna erro claro |
| `CLI-90B` | cloud | logout | `unsupported` | G1 | `REQ-CLI-003` | `tested` | `pkg/cli/cli_test.go::TestCLI_OutOfScopeCloudCommandsAndSchemesRejected` | Fora de escopo 100% local; retorna erro claro |
| `CLI-90C` | cloud | whoami | `unsupported` | G1 | `REQ-CLI-003` | `tested` | `pkg/cli/cli_test.go::TestCLI_OutOfScopeCloudCommandsAndSchemesRejected` | Fora de escopo 100% local; retorna erro claro |
| `CLI-91A` | cloud | schema push | `unsupported` | G1 | `REQ-CLI-003` | `tested` | `pkg/cli/cli_test.go::TestCLI_OutOfScopeCloudCommandsAndSchemesRejected` | Fora de escopo 100% local; retorna erro claro |
| `CLI-91B` | cloud | migrate push | `unsupported` | G1 | `REQ-CLI-003` | `tested` | `pkg/cli/cli_test.go::TestCLI_OutOfScopeCloudCommandsAndSchemesRejected` | Fora de escopo 100% local; retorna erro claro |
| `CLI-92` | cloud | atlas:// URL scheme | `unsupported` | G1 | `REQ-CLI-003` | `tested` | `pkg/cli/cli_test.go::TestCLI_OutOfScopeCloudCommandsAndSchemesRejected` | Fora de escopo 100% local; rejeitado explicitamente |
| `CLI-93A` | cloud | registry | `unsupported` | G1 | `REQ-CLI-003` | `tested` | `pkg/cli/cli_test.go::TestCLI_OutOfScopeCloudCommandsAndSchemesRejected` | Fora de escopo 100% local; retorna erro claro |
| `CLI-93B` | cloud | data "remote_dir" | `unsupported` | G1 | `REQ-CLI-003` | `tested` | `pkg/cli/cli_test.go::TestCLI_OutOfScopeCloudCommandsAndSchemesRejected` | Fora de escopo 100% local; rejeitado explicitamente |
| `CFG-07A` | hcl_func | getenv() | `strict` | G2 | `REQ-CFG-002` | `tested` | `pkg/config/config_test.go::TestB3_AtlasHCL_FullFeatures` | Leitura de variável de ambiente em HCL |
| `CFG-07B` | hcl_func | file() | `strict` | G2 | `REQ-CFG-002` | `tested` | `pkg/config/config_test.go::TestB3_AtlasHCL_FullFeatures` | Leitura de arquivo local em HCL |
| `CFG-07C` | hcl_func | fileset() | `strict` | G2 | `REQ-CFG-002` | `tested` | `pkg/config/funcs_test.go::TestHCLFunctions_CFG07` | Expansão glob determinística ordenada |
| `CFG-07D` | hcl_func | urlescape() | `strict` | G2 | `REQ-CFG-002` | `tested` | `pkg/config/funcs_test.go::TestHCLFunctions_CFG07` | Escape de componentes de URL |
| `CFG-07E` | hcl_func | urlsetpath() | `strict` | G2 | `REQ-CFG-002` | `tested` | `pkg/config/funcs_test.go::TestHCLFunctions_CFG07` | Substituição de path em URL |
| `CFG-07F` | hcl_func | jsondecode() | `strict` | G2 | `REQ-CFG-002` | `tested` | `pkg/config/funcs_test.go::TestHCLFunctions_CFG07` | Decodificação JSON em HCL |
| `CFG-07G` | hcl_func | yamldecode() | `strict` | G2 | `REQ-CFG-002` | `tested` | `pkg/config/funcs_test.go::TestHCLFunctions_YAMLDecode_CFG07G` | Decodificação YAML em HCL |
| `CFG-07H` | hcl_func | merge() | `strict` | G2 | `REQ-CFG-002` | `tested` | `pkg/config/funcs_test.go::TestHCLFunctions_CFG07` | Fusão de mapas em HCL |
| `CFG-07I` | hcl_func | concat() | `strict` | G2 | `REQ-CFG-002` | `tested` | `pkg/config/funcs_test.go::TestHCLFunctions_CFG07` | Concatenação de listas em HCL |
| `CFG-07J` | hcl_func | split() | `strict` | G2 | `REQ-CFG-002` | `tested` | `pkg/config/funcs_test.go::TestHCLFunctions_CFG07` | Separação de string por delimitador em HCL |
| `CFG-07K` | hcl_func | join() | `strict` | G2 | `REQ-CFG-002` | `tested` | `pkg/config/funcs_test.go::TestHCLFunctions_CFG07` | Junção de lista em string em HCL |
| `CFG-07L` | hcl_func | format() | `strict` | G2 | `REQ-CFG-002` | `tested` | `pkg/config/funcs_test.go::TestHCLFunctions_CFG07` | Formatação printf de string em HCL |
| `CFG-07M` | hcl_func | coalesce() | `strict` | G2 | `REQ-CFG-002` | `tested` | `pkg/config/funcs_test.go::TestHCLFunctions_CFG07` | Retorna primeiro valor não nulo em HCL |
| `CFG-07N` | hcl_func | try() | `strict` | G2 | `REQ-CFG-002` | `tested` | `pkg/config/funcs_test.go::TestHCLFunctions_CFG07` | Avalia expressões HCL com fallback em erro |
| `CFG-15` | config_block | lint { ... } block | `strict` | G3 | `REQ-CFG-005` | `tested` | `pkg/cli/migrate_lint_test.go::TestMigrateLint_CLI12C_And_ConfigCFG15` | Configuração de severidade de regras de lint |
| `CFG-16` | config_block | data "external_schema" | `strict` | G2 | `REQ-CFG-003` | `tested` | `pkg/config/config_test.go::TestB3_AtlasHCL_FullFeatures` | Execução de ORM externo (Prisma, GORM, Drizzle, SQLAlchemy) com allowlist de env |
| `CFG-17` | config_block | docker:// dev URL | `strict` | G5 | `REQ-CFG-006` | `tested` | `pkg/devdb/docker_devdb_test.go::TestG5_CFG17_DockerDevURL` | Opcional no G5; Docker ou Podman |
| `MIG-11` | directive | -- atlas:txmode none | `strict` | G3 | `REQ-MIG-003` | `tested` | `pkg/cli/migrate_apply_test.go::TestMigrateStatusAndApply_SQLite_EndToEnd` | Execução statement-a-statement fora de transação |
| `MIG-12` | directive | -- atlas:nolint | `strict` | G3 | `REQ-LNT-003` | `tested` | `pkg/lint/lint_test.go::TestLint_DestructiveAndDataDependent_G3` | Supressão por código de regra |
| `MIG-13` | directive | -- atlas:sum ignore | `strict` | G3 | `REQ-MIG-001` | `tested` | `pkg/migdir/dir_test.go::TestHashFile_RoundTrip_And_IgnoreDirective` | Exclusão do cálculo do atlas.sum |
| `MIG-14` | directive | -- atlas:pos | `strict` | G2 | `REQ-MIG-004` | `tested` | `pkg/migdir/pos_test.go::TestAtlasPos_MIG14` | Formato canônico ariga/atlas-provider-* validado |
| `MIG-15` | directive | Bloqueio de controle manual de transação SQL | `divergence` | G3 | `REQ-MIG-003` | `tested` | `pkg/migdir/dir_test.go::TestValidateDir_MIG15` | Divergência de segurança: bloqueia BEGIN, COMMIT, ROLLBACK e SAVEPOINT mesmo sem lint |
| `LNT-01` | lint_rule | DS101 (DROP SCHEMA) | `strict` | G3 | `REQ-LNT-001` | `tested` | `pkg/lint/lint_test.go::TestLint_DestructiveAndDataDependent_G3` | Destrutiva |
| `LNT-02` | lint_rule | DS102 (DROP TABLE) | `strict` | G3 | `REQ-LNT-001` | `tested` | `pkg/lint/lint_test.go::TestLint_DestructiveAndDataDependent_G3` | Destrutiva |
| `LNT-03` | lint_rule | DS103 (DROP COLUMN) | `strict` | G3 | `REQ-LNT-001` | `tested` | `pkg/lint/lint_test.go::TestLint_DestructiveAndDataDependent_G3` | Destrutiva |
| `LNT-04A` | lint_rule | DS104 (DROP VIEW) | `strict` | G3 | `REQ-LNT-001` | `tested` | `pkg/lint/lint_test.go::TestLint_DestructiveAndDataDependent_G3` | Destrutiva de view |
| `LNT-04B` | lint_rule | DS104 (DROP TRIGGER) | `strict` | G3 | `REQ-LNT-001` | `tested` | `pkg/lint/lint_test.go::TestLint_DestructiveAndDataDependent_G3` | Destrutiva de trigger |
| `LNT-05A` | lint_rule | DD101 (ADD NOT NULL sem default) | `strict` | G3 | `REQ-LNT-001` | `tested` | `pkg/lint/lint_test.go::TestLint_DestructiveAndDataDependent_G3` | Dependente de dados |
| `LNT-05B` | lint_rule | DD102 (ADD UNIQUE INDEX em tabela existente) | `strict` | G3 | `REQ-LNT-001` | `tested` | `pkg/lint/lint_test.go::TestLint_DestructiveAndDataDependent_G3` | Dependente de dados |
| `LNT-05C` | lint_rule | DD103 (Conversão de tipo com perda) | `strict` | G3 | `REQ-LNT-001` | `tested` | `pkg/lint/lint_test.go::TestLint_DestructiveAndDataDependent_G3` | Dependente de dados |
| `LNT-06A` | lint_rule | PG101 (INDEX sem CONCURRENTLY) | `strict` | G5 | `REQ-LNT-002` | `tested` | `pkg/lint/pg_rules_test.go::TestG5_PG101_IndexWithoutConcurrently` | Lock de escrita em PostgreSQL |
| `LNT-06B` | lint_rule | PG102 (ADD CONSTRAINT sem NOT VALID) | `strict` | G5 | `REQ-LNT-002` | `tested` | `pkg/lint/pg_rules_test.go::TestG5_PG102_AddConstraintWithoutNotValid` | AccessExclusiveLock em PostgreSQL |
| `LNT-06C` | lint_rule | PG103 (ALTER COLUMN TYPE com rewrite) | `strict` | G5 | `REQ-LNT-002` | `tested` | `pkg/lint/pg_rules_test.go::TestG5_PG103_AlterColumnTypeRewrite` | Table rewrite em PostgreSQL |
| `LNT-07A` | lint_rule | PG104 (Ausência de lock_timeout) | `strict` | G5 | `REQ-LNT-002` | `tested` | `pkg/lint/pg_rules_test.go::TestG5_PG104_MissingLockTimeout` | Risco de fila de locks |
| `LNT-07B` | lint_rule | PG105 (Mistura tx e non-tx sem txmode none) | `strict` | G5 | `REQ-LNT-002` | `tested` | `pkg/lint/pg_rules_test.go::TestG5_PG105_NonTxWithoutTxModeNone` | Erro de transação em PostgreSQL |
| `LNT-08` | lint_rule | PG106 (ADD COLUMN NOT NULL default volátil) | `strict` | G5 | `REQ-LNT-002` | `tested` | `pkg/lint/pg_rules_test.go::TestG5_PG106_VolatileNotNullDefault` | Reescrita de tabela em PostgreSQL |
| `LNT-09` | lint_rule | Custom HCL lint rules | `strict` | G4b | `REQ-LNT-004` | `tested` | `pkg/cli/g4b_migrate_lifecycle_test.go::TestG4b_CustomHCLLintRules_LNT09_ErrorWarningAndNolint` | Regras declarativas customizadas em HCL |

## Matriz de Compatibilidade Cloudflare D1

| ID | Categoria | Item | Paridade | Gate | Requisito | Status | Teste | Observação |
| --- | --- | --- | --- | --- | --- | --- | --- | --- |
| `D1-01A` | transport | Cliente HTTP REST API v4 (/d1/database/{id}/query) | `strict` | G10 | `REQ-D1-001` | `tested` | `pkg/provider/d1/d1_test.go::TestG10_D101A_ParseDSNAndQueryEnvelopeRetry429` | Execução de queries individuais via API v4 |
| `D1-01B` | transport | Execução batch HTTP no D1 | `strict` | G10 | `REQ-D1-001` | `tested` | `pkg/provider/d1/d1_test.go::TestG10_D101B_BatchAtomicAndRollback` | Envio em lote respeitando limites da API |
| `D1-02` | safety | Bloqueio de rebuild quando há FK ON DELETE CASCADE | `divergence` | G10 | `REQ-D1-002` | `tested` | `pkg/provider/d1/d1_test.go::TestG10_D102_RebuildBlockedOnCascadeIncomingAndOutgoing` | Divergência de segurança: PRAGMA defer_foreign_keys não impede cascata no DROP TABLE |
| `D1-03` | limits | Validação estática de limites D1 (100KB, 100 cols, 100 params, 30s) | `divergence` | G10 | `REQ-D1-002` | `tested` | `pkg/provider/d1/d1_test.go::TestG10_D103_StaticLimitsBlockedBeforeAPI` | Divergência de segurança: bloqueia localmente antes da API |
| `D1-04A` | compat | Exclusão automática da tabela interna _cf_KV | `strict` | G10 | `REQ-D1-003` | `tested` | `pkg/provider/d1/d1_test.go::TestG10_D104AB_ExcludesInternalCfKVAndD1Migrations` | Ignorada no diff e inspect |
| `D1-04B` | compat | Exclusão automática da tabela interna d1_migrations | `strict` | G10 | `REQ-D1-003` | `tested` | `pkg/provider/d1/d1_test.go::TestG10_D104AB_ExcludesInternalCfKVAndD1Migrations` | Ignorada no diff e inspect |
| `D1-05` | compat | Coexistência Wrangler (--export-wrangler) | `strict` | G10 | `REQ-D1-003` | `tested` | `pkg/provider/d1/d1_test.go::TestG10_D105_ExportWranglerMigrations` | Exportação para ./migrations/*.sql |
| `D1-06` | backup | Registro de bookmark Time Travel com aviso de restore destrutivo | `extension` | G10 | `REQ-D1-004` | `tested` | `pkg/provider/d1/d1_test.go::TestG10_D106_TimeTravelBookmarkAuditAndWarning` | Extensão aditiva: registra bookmark (7d Free, 30d Paid, 10 restores em 10min) |
| `D1-07` | security | CLOUDFLARE_API_TOKEN via env ou arquivo 0600 | `divergence` | G10 | `REQ-SEC-002` | `tested` | `pkg/provider/d1/d1_test.go::TestG10_D107_TokenSecurity0600AndRedaction` | Divergência de segurança: proibido em flag CLI |
| `D1-90` | tx | Transações interativas SQL no D1 (BEGIN, COMMIT, SAVEPOINT) | `unsupported` | G10 | `REQ-D1-001` | `planned` | `pkg/provider/d1/d1_test.go::TestG10_D190_RejectsInteractiveTransactions` | Limitação nativa do Cloudflare D1 |

## Matriz de Compatibilidade libSQL

| ID | Categoria | Item | Paridade | Gate | Requisito | Status | Teste | Observação |
| --- | --- | --- | --- | --- | --- | --- | --- | --- |
| `LIB-01` | transport | Transporte puro Go Hrana (HTTP e WebSocket sem CGO) | `strict` | G9 | `REQ-LIB-001` | `tested` | `pkg/provider/libsql/libsql_test.go::TestG9_LIB01_HTTPAndWSTransportZeroCGO` | Zero dependência CGO (HTTP /v2/pipeline e RFC 6455 WebSocket) |
| `LIB-02A` | ddl | Inspeção e diff de tabelas libSQL | `strict` | G9 | `REQ-LIB-002` | `tested` | `pkg/provider/libsql/libsql_test.go::TestG9_LIB02ABCD_InspectAndDiffTablesIndexesViewsTriggers` | Tabelas e colunas SQLite via Hrana |
| `LIB-02B` | ddl | Inspeção e diff de índices libSQL | `strict` | G9 | `REQ-LIB-002` | `tested` | `pkg/provider/libsql/libsql_test.go::TestG9_LIB02ABCD_InspectAndDiffTablesIndexesViewsTriggers` | Índices SQLite via Hrana |
| `LIB-02C` | ddl | Inspeção e diff de views libSQL | `strict` | G9 | `REQ-LIB-002` | `tested` | `pkg/provider/libsql/libsql_test.go::TestG9_LIB02ABCD_InspectAndDiffTablesIndexesViewsTriggers` | Views SQLite via Hrana |
| `LIB-02D` | ddl | Inspeção e diff de triggers libSQL | `strict` | G9 | `REQ-LIB-002` | `tested` | `pkg/provider/libsql/libsql_test.go::TestG9_LIB02ABCD_InspectAndDiffTablesIndexesViewsTriggers` | Triggers SQLite via Hrana |
| `LIB-03` | tx | Transação remota Hrana e batch atômico | `strict` | G9 | `REQ-LIB-002` | `tested` | `pkg/provider/libsql/libsql_test.go::TestG9_LIB03_InteractiveTxAndAtomicBatch` | Controle de timeout, stream/baton e batch remoto |
| `LIB-04` | lock | Lock lógico remoto com TTL (lease) | `divergence` | G9 | `REQ-LIB-003` | `tested` | `pkg/provider/libsql/libsql_test.go::TestG9_LIB04_RemoteLeaseLockTTLAndContention` | Divergência de segurança: sem flock local disponível |
| `LIB-05` | security | Auth token libSQL via env ou arquivo 0600 | `divergence` | G9 | `REQ-SEC-002` | `tested` | `pkg/provider/libsql/libsql_test.go::TestG9_LIB05_TokenSecurity0600AndRedaction` | Divergência de segurança: proibido em flag CLI e URL |
| `LIB-06` | backup | Checklist de Turso PITR (--from-db) para libSQL | `strict` | G9 | `REQ-LIB-004` | `tested` | `pkg/provider/libsql/libsql_test.go::TestG9_LIB06_PITRChecklistAndNoLocalBackup` | Integração documental com PITR |
| `LIB-90` | replicas | Réplicas embarcadas via go-libsql (CGO) | `unsupported` | G9 | `REQ-LIB-005` | `planned` | `pkg/provider/libsql/libsql_test.go::TestG9_LIB90_RejectsEmbeddedReplicasAndGoLibSQL` | Exige CGO; fora do escopo binário estático puro Go |

## Matriz de Compatibilidade PostgreSQL (15 a 19; 14 opcional)

| ID | Categoria | Item | Paridade | Gate | Requisito | Status | Teste | Observação |
| --- | --- | --- | --- | --- | --- | --- | --- | --- |
| `PG-01A` | ddl | Schemas PostgreSQL | `strict` | G5 | `REQ-PG-001` | `tested` | `pkg/provider/postgres/g5_features_test.go::TestG5_PG01A_SchemasCreateAndDrop` | CREATE e DROP SCHEMA |
| `PG-01B` | ddl | Tabelas e colunas PostgreSQL | `strict` | G5 | `REQ-PG-001` | `tested` | `pkg/cli/postgres_cli_test.go::TestPostgresCLI_InspectDiffMigrateAndGuards` | CREATE, ALTER e DROP TABLE e colunas |
| `PG-01C` | ddl | PRIMARY KEY PostgreSQL | `strict` | G5 | `REQ-PG-001` | `tested` | `pkg/cli/postgres_cli_test.go::TestPostgresCLI_InspectDiffMigrateAndGuards` | Chave primária (inspeção, DDL e diff testados em PG live) |
| `PG-01D` | ddl | FOREIGN KEY PostgreSQL | `strict` | G5 | `REQ-PG-001` | `tested` | `pkg/cli/postgres_cli_test.go::TestPostgresCLI_InspectDiffMigrateAndGuards` | Chaves estrangeiras (inspeção, DDL e diff testados em PG live; NOT VALID em evolução) |
| `PG-01E` | ddl | CHECK constraint PostgreSQL | `strict` | G5 | `REQ-PG-001` | `tested` | `pkg/cli/postgres_cli_test.go::TestPostgresCLI_InspectDiffMigrateAndGuards` | Restrições CHECK (inspeção, DDL e diff testados em PG live) |
| `PG-01F` | ddl | Índices PostgreSQL (B-Tree, GIN, GiST, parcial, expressão) | `strict` | G5 | `REQ-PG-001` | `tested` | `pkg/provider/postgres/g5_features_test.go::TestG5_PG01F_AdvancedIndexesInspectAndDiff` | Inspeção e diff de índices |
| `PG-02` | safety | DevDB Guard com advisory lock cruzado | `divergence` | G5 | `REQ-DEV-001` | `tested` | `pkg/cli/postgres_cli_test.go::TestPostgresCLI_InspectDiffMigrateAndGuards` | Divergência de segurança: bloqueia aliases, sockets, PgBouncer e dev não vazio (POC 7) |
| `PG-03` | safety | DevDB Guard em cluster separado para objetos globais | `divergence` | G5 | `REQ-DEV-002` | `tested` | `pkg/cli/postgres_cli_test.go::TestPostgresCLI_InspectDiffMigrateAndGuards` | Divergência de segurança: aviso PG-03 de mesmo cluster verificado em PG live (POC 7) |
| `PG-04` | safety | Bloqueio de PgBouncer transaction pooling em lock de sessão | `divergence` | G5 | `REQ-PG-002` | `tested` | `pkg/provider/postgres/g5_features_test.go::TestG5_PG04_BlockPgBouncerTransactionPoolingOnSessionLock` | Divergência de segurança: provado em POC 7 com PgBouncer 1.26.2 |
| `PG-05A` | ddl | CREATE INDEX CONCURRENTLY com statement_timeout seguro | `strict` | G5 | `REQ-PG-003` | `tested` | `pkg/cli/postgres_cli_test.go::TestPostgresCLI_InspectDiffMigrateAndGuards` | Provado em POC 8 Parte C (PG 15 e PG 19) |
| `PG-05B` | ddl | DROP INDEX CONCURRENTLY | `strict` | G5 | `REQ-PG-003` | `tested` | `pkg/cli/postgres_cli_test.go::TestPostgresCLI_InspectDiffMigrateAndGuards` | Remoção não bloqueante fora de transação |
| `PG-06` | recovery | Detecção e bloqueio de índice inválido (indisvalid=false) | `divergence` | G7 | `REQ-PG-003` | `tested` | `pkg/cli/postgres_cli_test.go::TestPostgresCLI_InspectDiffMigrateAndGuards` | Divergência de segurança: detecção fail-closed de indisvalid=false via InspectSchema (POC 8 Parte A) |
| `PG-07` | recovery | Reconciliação pós-queda durante e após COMMIT (AtomicTx) | `strict` | G7 | `REQ-EXE-005` | `tested` | `pkg/provider/postgres/g7_reconcile_pg_test.go::TestG7_PG07_PostCrashReconciliationDuringAndAfterCommit` | Reconciliação transparente sobre atlas_schema_revisions em queda durante e antes do COMMIT (proxy TCP ao vivo PG 19) |
| `PG-08A` | ddl | Tipos ENUM PostgreSQL | `strict` | G6 | `REQ-PG-004` | `tested` | `pkg/provider/postgres/g6_features_test.go::TestG6_PG08A_EnumRoundTripAndDrop` | CREATE e DROP TYPE AS ENUM com inspeção, diff idempotente e guarda destrutiva |
| `PG-08B` | ddl | ALTER TYPE ADD VALUE | `strict` | G6 | `REQ-PG-004` | `tested` | `pkg/provider/postgres/g6_features_test.go::TestG6_PG08B_EnumAlterAddValue` | ALTER TYPE ADD VALUE IF NOT EXISTS (append e BEFORE) isolado em TxModeNone para evitar SQLSTATE 55P04 |
| `PG-09A` | ddl | Views PostgreSQL | `strict` | G6 | `REQ-PG-004` | `tested` | `pkg/provider/postgres/g6_features_test.go::TestG6_PG09A_ViewRoundTripAndDrop` | CREATE e DROP VIEW com inspeção pg_get_viewdef, exclusão de _RETURN e fail-closed em view_options |
| `PG-09B` | ddl | Materialized views PostgreSQL | `strict` | G6 | `REQ-PG-004` | `tested` | `pkg/provider/postgres/g6_features_test.go::TestG6_PG09B_MaterializedViewRoundTripAndDrop` | CREATE e DROP MATERIALIZED VIEW com índices in-place (sem DROP MV ao alterar índice) |
| `PG-09C` | ddl | Triggers PostgreSQL | `strict` | G6 | `REQ-PG-004` | `tested` | `pkg/provider/postgres/g6_features_test.go::TestG6_PG09C_TriggerRoundTripAndDrop` | CREATE e DROP TRIGGER em tabelas com inspeção pg_get_triggerdef, guarda destrutiva e fail-closed em triggers desabilitados |
| `PG-09D` | ddl | Functions PostgreSQL | `strict` | G6 | `REQ-PG-004` | `tested` | `pkg/provider/postgres/g6_features_test.go::TestG6_PG09D_FunctionRoundTripAndDrop` | CREATE e DROP FUNCTION com inspeção pg_get_functiondef, normalização de assinatura e validação SQL |
| `PG-09E` | ddl | Procedures PostgreSQL | `strict` | G6 | `REQ-PG-004` | `tested` | `pkg/provider/postgres/g6_features_test.go::TestG6_PG09E_ProcedureRoundTripAndDrop` | CREATE e DROP PROCEDURE com inspeção pg_get_functiondef, validação SQL e execução CALL comprovada |
| `PG-09F` | ddl | Sequences PostgreSQL | `strict` | G6 | `REQ-PG-004` | `tested` | `pkg/provider/postgres/g6_features_test.go::TestG6_PG09F_SequenceRoundTripAndDrop` | CREATE, ALTER in-place (preservando estado) e DROP SEQUENCE com fail-closed em sequences não-bigint |
| `PG-10A` | ddl | Extensions PostgreSQL | `strict` | G6 | `REQ-PG-004` | `tested` | `pkg/provider/postgres/g6_features_test.go::TestG6_PG10A_ExtensionRoundTripAndDrop` | CREATE, ALTER UPDATE e DROP EXTENSION com absorção limpa de objetos deptype='e' do schema |
| `PG-10B` | ddl | Tabelas particionadas PostgreSQL | `strict` | G6 | `REQ-PG-004` | `tested` | `pkg/provider/postgres/g6_features_test.go::TestG6_PG10B_PartitionedTableRoundTripAndDrop` | CREATE TABLE ... PARTITION BY RANGE/LIST/HASH com inspeção pg_partitioned_table e fail-closed em partições filhas |
| `PG-10C` | ddl | Row-Level Security (RLS) PostgreSQL | `strict` | G6 | `REQ-PG-004` | `tested` | `pkg/provider/postgres/g6_pg18_19_test.go::TestG6_PG10C_RLSAndPoliciesRoundTripAndDrop` | ENABLE/DISABLE ROW LEVEL SECURITY e CREATE/DROP POLICY (PERMISSIVE/RESTRICTIVE, USING/WITH CHECK) com fail-closed em FORCE RLS |
| `PG-11` | security | CREATE e ALTER ROLE com verificador SCRAM-SHA-256 (RFC 5803) | `divergence` | G6 | `REQ-SEC-004` | `tested` | `pkg/provider/postgres/g6_pg18_19_test.go::TestG6_PG11_RoleSCRAMSHA256VerifierAndLiveAuth` | Divergência de segurança: verificador SCRAM-SHA-256 (RFC 5803) calculado localmente em Go sem senha em texto puro na rede, SQL ou log_statement |
| `PG-12A` | pg18 | PG 18 GENERATED VIRTUAL | `strict` | G6 | `REQ-PG-005` | `tested` | `pkg/provider/postgres/g6_pg18_19_test.go::TestG6_PG12A_GeneratedVirtualAndStoredRoundTrip` | Colunas geradas VIRTUAL (PG 18+) e STORED com inspeção, SET EXPRESSION AS e guarda de versão PG 18+ |
| `PG-12B` | pg18 | PG 18 named NOT NULL | `strict` | G6 | `REQ-PG-005` | `tested` | `pkg/provider/postgres/g6_pg18_19_test.go::TestG6_PG12B_NamedNotNullConstraintRoundTrip` | Constraints NOT NULL nomeadas do PG 18+ (CREATE/ALTER/DROP) com fail-closed em NO INHERIT e guarda de versão |
| `PG-12C` | pg18 | PG 18 use_scram_passthrough | `strict` | G6 | `REQ-PG-005` | `tested` | `pkg/provider/postgres/g6_pg18_19_test.go::TestG6_PG12C_SCRAMPassthroughDetectionAndSupport` | Detecção em Identity/pg_foreign_server e suporte ADD/SET use_scram_passthrough com guarda PG 18+ |
| `PG-13A` | pg19 | PG 19 REPACK CONCURRENTLY | `strict` | G6 | `REQ-PG-005` | `tested` | `pkg/provider/postgres/g6_pg18_19_test.go::TestG6_PG13A_RepackConcurrentlyLivePG19` | Operação REPACK (CONCURRENTLY) com USING INDEX, TxModeNone, guarda statement_timeout e versão PG 19+ |
| `PG-13B` | pg19 | PG 19 ALTER CONSTRAINT ENFORCED | `strict` | G6 | `REQ-PG-005` | `tested` | `pkg/provider/postgres/g6_pg18_19_test.go::TestG6_PG13B_AlterConstraintEnforcedAndNotEnforced` | Inspeção conenforced e alternância in-place ENFORCED/NOT ENFORCED em FKs e CHECKs com guarda PG 18+ |
| `PG-13C` | pg19 | PG 19 forward Foreign Keys | `strict` | G6 | `REQ-PG-005` | `tested` | `pkg/provider/postgres/g6_pg18_19_test.go::TestG6_PG13C_ForwardForeignKeysLivePG19` | Diferimento de ADD FOREIGN KEY para suportar forward FKs, ciclos e FKs existing->new em um único plano |
| `PG-14` | compat | Alternância Atlas CE e Stratum sem drift (PG 15-19) | `strict` | G7 | `REQ-MIG-002` | `tested` | `pkg/provider/postgres/a5_revisions_pg_test.go::TestA5_BidirectionalAtlasCEPostgres` | Testes cruzados com binário Atlas CE |
| `PG-90A` | legacy | PostgreSQL 12 (EOL) | `unsupported` | G5 | `REQ-PG-001` | `planned` | — | Removido por decisão do Gate 0 |
| `PG-90B` | legacy | PostgreSQL 13 (EOL) | `unsupported` | G5 | `REQ-PG-001` | `planned` | — | Removido por decisão do Gate 0 |

## Matriz de Compatibilidade SQLite

| ID | Categoria | Item | Paridade | Gate | Requisito | Status | Teste | Observação |
| --- | --- | --- | --- | --- | --- | --- | --- | --- |
| `SQL-01A` | ddl | CREATE TABLE | `strict` | G2 | `REQ-SQL-001` | `tested` | `pkg/aceite/b1_real_schemas_test.go::TestAceite_B1_30RealSQLiteSchemas` | Criação de tabela padrão e WITHOUT ROWID/STRICT |
| `SQL-01B` | ddl | ALTER TABLE simples | `strict` | G2 | `REQ-SQL-001` | `tested` | `pkg/provider/sqlite/b2_alter_rebuild_test.go::TestB2_NativeAlterTableVs12StepRebuild` | ADD COLUMN e DROP COLUMN nativos sem rebuild (renames nunca são adivinhados) |
| `SQL-01C` | ddl | DROP TABLE | `strict` | G2 | `REQ-SQL-001` | `tested` | `pkg/diff/g1_1_repro_test.go::TestRepro_ToStateNilBlockedWithoutAllowDestructive` | Exclusão de tabela com verificação de dependências |
| `SQL-02A` | ddl | Índice B-Tree padrão | `strict` | G2 | `REQ-SQL-001` | `tested` | `pkg/aceite/b1_real_schemas_test.go::TestAceite_B1_30RealSQLiteSchemas` | CREATE e DROP INDEX normal |
| `SQL-02B` | ddl | Índice UNIQUE | `strict` | G2 | `REQ-SQL-001` | `tested` | `pkg/aceite/b1_real_schemas_test.go::TestAceite_B1_30RealSQLiteSchemas` | CREATE UNIQUE INDEX |
| `SQL-02C` | ddl | Índice parcial (WHERE) | `strict` | G2 | `REQ-SQL-001` | `tested` | `pkg/aceite/b1_real_schemas_test.go::TestAceite_B1_30RealSQLiteSchemas` | Índice com cláusula WHERE |
| `SQL-02D` | ddl | Índice de expressão | `strict` | G2 | `REQ-SQL-001` | `tested` | `pkg/aceite/b1_real_schemas_test.go::TestAceite_B1_30RealSQLiteSchemas` | Índice sobre expressão SQL |
| `SQL-03A` | ddl | Foreign Key padrão | `strict` | G3 | `REQ-SQL-002` | `tested` | `pkg/aceite/b1_real_schemas_test.go::TestAceite_B1_30RealSQLiteSchemas` | Restrição referencial padrão |
| `SQL-03B` | ddl | Foreign Key ON DELETE CASCADE | `strict` | G3 | `REQ-SQL-002` | `tested` | `pkg/provider/sqlite/b2_alter_rebuild_test.go::TestSQLite_Rebuild12Step_PreservesOnDeleteCascadeChildRows` | Protegida contra disparo acidental no rebuild (POC 1 e 2) |
| `SQL-03C` | ddl | Foreign Key autorreferente | `strict` | G3 | `REQ-SQL-002` | `tested` | `pkg/aceite/b1_real_schemas_test.go::TestAceite_B1_30RealSQLiteSchemas` | Inspeção, diff e round-trip HCL de FK autorreferente |
| `SQL-04A` | ddl | CHECK constraint | `strict` | G3 | `REQ-SQL-001` | `tested` | `pkg/aceite/b1_real_schemas_test.go::TestAceite_B1_30RealSQLiteSchemas` | Inspeção e diff de CHECK |
| `SQL-04B` | ddl | Coluna gerada VIRTUAL | `strict` | G3 | `REQ-SQL-001` | `tested` | `pkg/aceite/b1_real_schemas_test.go::TestAceite_B1_30RealSQLiteSchemas` | Coluna GENERATED ALWAYS AS (...) VIRTUAL |
| `SQL-04C` | ddl | Coluna gerada STORED | `strict` | G3 | `REQ-SQL-001` | `tested` | `pkg/provider/sqlite/g1_2_repro_test.go::TestG12_Audit_SQLiteGeneratedSymlinkAndAllowAttach` | Coluna GENERATED ALWAYS AS (...) STORED |
| `SQL-05` | ddl | Rebuild 12 passos com verificação de conteúdo esperado | `divergence` | G3 | `REQ-SQL-002` | `tested` | `pkg/provider/sqlite/g3_safety_rebuild_test.go::TestSQLite_G3_RebuildTypedHashVerification_SQL05` | Divergência de segurança: hash tipado (typeof+valor) e bloqueio de conversão com perda |
| `SQL-06` | safety | PRAGMA foreign_keys = OFF com releitura obrigatória | `divergence` | G3 | `REQ-SQL-002` | `tested` | `pkg/provider/sqlite/g3_safety_rebuild_test.go::TestSQLite_G3_PragmaForeignKeysOffReRead_SQL06` | Divergência de segurança: aborta se releitura != 0 (POC 2) |
| `SQL-07` | safety | Backup VACUUM INTO em Conn2 sob Conn1 BEGIN IMMEDIATE | `divergence` | G3 | `REQ-BAK-001` | `tested` | `pkg/provider/sqlite/g3_safety_rebuild_test.go::TestSQLite_G3_BackupVacuumInto_SQL07` | Divergência de segurança: exige >= 3,5x espaço livre; opt-out --no-backup (POC 3 e 6) |
| `SQL-08A` | ddl | Views preservadas durante rebuild | `strict` | G3 | `REQ-SQL-003` | `tested` | `pkg/provider/sqlite/g3_safety_rebuild_test.go::TestSQLite_G3_RebuildPreservesViewsAndExternalTriggers_SQL08A_SQL08C` | Drop e recriação ordenada de views dependentes (HCL-12) |
| `SQL-08B` | ddl | Triggers próprios preservados durante rebuild | `strict` | G3 | `REQ-SQL-003` | `tested` | `pkg/provider/sqlite/views_triggers_test.go::TestSQLite_ViewsAndTriggers_InspectDiffHCLAndRebuild` | Recriação de triggers da tabela reconstruída (HCL-14) |
| `SQL-08C` | ddl | Triggers externos preservados durante rebuild | `strict` | G3 | `REQ-SQL-003` | `tested` | `pkg/provider/sqlite/g3_safety_rebuild_test.go::TestSQLite_G3_RebuildPreservesViewsAndExternalTriggers_SQL08A_SQL08C` | Recriação de triggers de outras tabelas que referenciam a alterada |
| `SQL-09A` | ddl | FTS5 exclusão automática de tabelas sombra | `strict` | G3 | `REQ-SQL-005` | `tested` | `pkg/provider/sqlite/g3_safety_rebuild_test.go::TestSQLite_G3_FTS5ShadowExclusionAndIndexRebuild_SQL09A_SQL09B` | Ignora _data, _idx, _content, _docsize e _config no diff |
| `SQL-09B` | ddl | FTS5 rebuild de índice | `strict` | G3 | `REQ-SQL-005` | `tested` | `pkg/provider/sqlite/g3_safety_rebuild_test.go::TestSQLite_G3_FTS5ShadowExclusionAndIndexRebuild_SQL09A_SQL09B` | Reconstrução segura de índice FTS5 |
| `SQL-10` | safety | Authorizer bloqueando SQLITE_ATTACH em Conn1 | `divergence` | G3 | `REQ-SQL-004` | `tested` | `pkg/provider/sqlite/g3_safety_rebuild_test.go::TestSQLite_G3_AuthorizerBlocksAttach_SQL10` | Divergência de segurança (POC 5); opt-in --allow-attach |
| `SQL-11` | recovery | Restauração via Online Backup API (NewRestore) | `extension` | G4a | `REQ-BAK-002` | `tested` | `pkg/provider/sqlite/g4a_restore_test.go::TestSQLite_G4a_OnlineBackupRestore_SQL11` | Extensão aditiva local: superior a file-swap em WAL (POC 3) |
| `SQL-12` | safety | Bloqueio fail-closed em tabelas virtuais desconhecidas | `divergence` | G2 | `REQ-SQL-005` | `tested` | `pkg/aceite/b1_real_schemas_test.go::TestAceite_B1_ViewsTriggersVirtualTablesRemainUnsupported` | Divergência de segurança: nunca emite DROP silencioso |
| `SQL-13` | compat | Alternância Atlas CE e Stratum sem drift (SQLite) | `strict` | G4a | `REQ-MIG-002` | `tested` | `pkg/executor/a5_revisions_test.go::TestA5_BidirectionalAtlasCESQLite` | Suite de compatibilidade cruzada com binário Atlas CE |

## Matriz de Compatibilidade Turso (engine Rust / turso://)

| ID | Categoria | Item | Paridade | Gate | Requisito | Status | Teste | Observação |
| --- | --- | --- | --- | --- | --- | --- | --- | --- |
| `TRS-01` | provider | Provedor turso:// distinto de libsql:// com detecção de capacidades | `strict` | G11 | `REQ-TRS-001` | `tested` | `pkg/provider/turso/turso_test.go::TestG11_TUR01_ProviderDistinctFromLibSQL` | Separação explícita entre libsql:// e turso:// |
| `TRS-02` | transport | Transporte sem CGO (tursogo-serverless HTTP ou tursogo purego) | `strict` | G11 | `REQ-TRS-002` | `tested` | `pkg/provider/turso/turso_test.go::TestG11_TUR02_ZeroCGOTransportAndRejectsGoLibSQL` | Zero dependência CGO |
| `TRS-03` | ddl | Inspeção, diff e apply compatíveis com capacidades da engine Rust | `strict` | G11 | `REQ-TRS-003` | `tested` | `pkg/provider/turso/turso_test.go::TestG11_TUR03_CapabilitiesInspectDiffAndApply` | Declarado via Capabilities do provedor |
| `TRS-04` | sync | Turso Sync CDC (Pull obrigatório antes de inspecionar ou migrar) | `divergence` | G11 | `REQ-TRS-004` | `tested` | `pkg/provider/turso/turso_test.go::TestG11_TUR04_SyncCDCPullMandatoryAndOfflineBlocked` | Divergência de segurança: bloqueia aplicação sobre réplica defasada |
| `TRS-05` | security | Auth token Turso via env ou arquivo 0600 | `divergence` | G11 | `REQ-SEC-002` | `tested` | `pkg/provider/turso/turso_test.go::TestG11_TUR05_TokenEnvFile0600AndRedaction` | Divergência de segurança: proibido em flag CLI |
| `TRS-06` | backup | Checklist de PITR Turso (--from-db --timestamp) | `strict` | G11 | `REQ-TRS-005` | `tested` | `pkg/provider/turso/turso_test.go::TestG11_TUR06_PITRChecklistAndNilBackupProvider` | Procedimento documentado de recuperação |
