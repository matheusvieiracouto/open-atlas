# 01 — Princípios Normativos e Invariantes de Segurança

Estes princípios regem todas as especificações em `docs/specs/` e `docs/providers/`. Em caso de conflito entre conveniência e segurança de dados, **a segurança de dados vence**.

## 1. Fonte Única Normativa
Cada regra existe em exatamente um documento normativo (`docs/specs/*.md` ou `docs/providers/*.md`), identificada por um código `REQ-*`. Não existem "emendas paralelas" nem regras antigas mantidas por compatibilidade histórica.

## 2. Fail-Closed por Padrão
- **DevDB Guard**: se não houver prova ativa (advisory lock cruzado e, para objetos globais no PostgreSQL, `system_identifier` distinto) de que o banco `dev` é separado e descartável, a execução é bloqueada.
- **Objetos desconhecidos**: tabelas virtuais não suportadas, extensões, triggers ou índices que o parser/inspetor não compreende **bloqueiam** o planejamento — nunca geram `DROP` silencioso.
- **PRAGMA `foreign_keys = OFF`**: após enviar o comando fora da transação, o executor **relê** `PRAGMA foreign_keys` e aborta se o valor não for `0` (provado em [`poc/sqlite/poc01_02_test.go`](../poc/sqlite/poc01_02_test.go)).

## 3. Planos Imutáveis, Determinísticos e Auditáveis
- Todo SQL executável — incluindo recriação de views e triggers — é resolvido no **planejamento**, nunca descoberto dinamicamente na execução.
- Valores que só existem em tempo de execução (ex.: estado anterior de um `PRAGMA` ou contador atual de `sqlite_sequence`) são modelados como **operações tipadas** no plano (`RestoreSetting`, `PreserveSequence`), cobertas pelo `PlanHash` (ver [`docs/specs/plan.md`](specs/plan.md)).
- `PlanHash` cobre **todos** os campos do `ExecutionPlan` (inclusive estado desejado, versões, opções, backup e lint).

## 4. Divergências Sempre Explícitas
- Paridade estrita com o Atlas é o padrão (incluindo `atlas.sum` em bytes brutos e exit codes `0`/`1`).
- Toda divergência intencional por segurança (ex.: SQLite `ATTACH` authorizer na conexão de migração, bloqueio de `BEGIN`/`COMMIT` dentro de arquivos `.sql`) é registrada nas matrizes YAML em [`docs/compat/`](compat/REPORT.md) e, quando aplicável, possui flag explícita de opt-in/opt-out.

## 5. Segredos Fora de Artefatos e Limites Honestos
- `ExecutionPlan`, `DisplaySQL`, `ReverseSQL`, logs e tabelas de revisão nunca armazenam segredos em texto puro.
- Não fazemos promessas falsas sobre limpeza de memória do GC em Go (`clear(buf)` não apaga cópias imutáveis em `string`); mitigamos na origem com referências em memória e verificador SCRAM-SHA-256 no PostgreSQL.

## 6. Provas em Bancos Reais e `t.Skip` Restrito
- Contratos de provedores e modos de falha críticos são provados contra SQLite real (`modernc.org/sqlite`) e PostgreSQL 15–19 reais, nunca apenas mocks.
- `t.Skip` só é permitido para motivos pré-aprovados por plataforma em [`docs/specs/testes.md`](specs/testes.md).
