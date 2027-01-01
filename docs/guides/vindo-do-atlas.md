# Vindo do Atlas CE para o Stratum (G2.1 — SQLite)

O Stratum é 100% local e compatível com os fluxos de `schema inspect`, `schema diff` e `atlas.hcl` do Atlas CE (`ac90f89c`), com proteções extras de integridade comprovadas por testes automatizados.

## O que funciona igual (comprovado em testes)

- **Inspeção**: `stratum schema inspect -u "sqlite://app.db"` emite HCL compatível com o Atlas (ou `--format '{{ sql . }}'` / `--format json`), abrindo o banco em modo somente leitura (falha se o arquivo não existir).
- **Diff**: `stratum schema diff --from "sqlite://app.db" --to "file://schema.sql" --dev-url "sqlite://dev?mode=memory"` (ou `sqlite://file?mode=memory`, `env://url`, `env://src`, `env://dev`) calcula o plano SQL sem modificar nenhum arquivo ou banco.
- **Projeto (`atlas.hcl`)**: blocos `env` (inclusive `for_each = toset([...])` e `name`), `variable`, `locals`, `getenv()`, `file()`, `data "external_schema"` (lista `argv`, sem shell, com timeout encerrando o grupo de processos), blocos `diff {}` (top-level ou por `env`, com `skip { drop_schema, drop_table, drop_column, add_index, drop_index, modify_column }`), `lint {}`, `--env`, `--var` e `--config`.
- **Filtros**: `--exclude` e `--include` com suporte a colunas (`users.secret`, `users.s*`, `*.secret`), wildcards e seletores `[type=...]`; `--schema` e `schemas = [...]` falham com erro explícito se o schema não existir.
- **Compatibilidade HCL SQLite**: provada bidirecionalmente contra a biblioteca Apache-2.0 `ariga.io/atlas@ac90f89c` em 45 schemas e 200 pares de mudança (`test/atlasoracle`), incluindo `check` sem rótulo, FK autorreferente, `double precision`, FK sem nome (`"0"`), `UNIQUE` inline/nomeada, colunas geradas (`VIRTUAL`/`STORED`), `WITHOUT ROWID`, `STRICT`, `datetime(6)`, `DEFERRABLE`, `DEFAULT 0x10`, `DEFAULT "texto"` e default multilinhas.

## Diferenças importantes de segurança

1. **Sem Atlas Cloud**: blocos `cloud {}`, `data "remote_dir"` e URLs `atlas://` falham imediatamente com erro explícito.
2. **Comandos de leitura nunca alteram nada**: `schema inspect` e `schema diff` executam SQL de arquivo/`external_schema` em sandbox no motor SQLite (Authorizer bloqueando `ATTACH`, `DETACH`, `VACUUM INTO`, `load_extension` e `writable_schema`), abrem bancos alvo somente leitura e deixam `--dev-url` em arquivo vazio exatamente como começou.
3. **Nada some em silêncio**: tabelas que não podem ser representadas falham com objeto e motivo (sem HCL parcial no stdout); views, triggers e tabelas virtuais ainda não suportadas são listadas individualmente no stderr.
4. **Proteções de configuração aplicadas ou recusadas**: todo campo aceito em `atlas.hcl` tem efeito real (por exemplo, `diff.skip.*`) ou falha explicitamente (por exemplo, `concurrent_index` no SQLite).
5. **Renomeação apenas de caixa no SQLite**: como identificadores SQLite são case-insensitive, mudar apenas maiúsculas/minúsculas de tabela ou coluna gera `0` mudanças em vez de `CREATE`/`DROP` destrutivos.
6. **Somente leitura/plano no G2.1**: comandos de escrita (`schema apply`, `migrate apply`, `migrate diff`, `migrate lint`) respondem `"ainda não suportado"` indicando o gate previsto (`G2.2`/`G2.3`). Veja a lista completa em [Matriz de Compatibilidade](../compat/compat-matrix.md) e [Divergências](../compat/DIVERGENCIAS.md).
