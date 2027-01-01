# AGENTS.md — Regras de Engenharia do Repositório Stratum

## 1. Missão e Prioridades
Stratum (nome provisório) é uma CLI 100% local e independente em Go (>= 1.26, zero CGO) de migrations e checagem de schema para SQLite (`modernc.org/sqlite`) e PostgreSQL 15–19 (`pgx/v5`). Prioridade absoluta:

`nunca perder dados > correção > compatibilidade > desempenho > conveniência`

## 2. Estado Atual
- **Contratos congelados** (`pkg/plan/`, `pkg/schema/`, `pkg/provider/provider.go`); CLI local ativa com SQLite (`VIEW`/`TRIGGER`, 12-step rebuild, `migrate diff/hash/validate` com paridade `atlas.sum`) e PostgreSQL 15–19 (`PG-02..PG-06`).
- Código de produção existe em `pkg/` e `cmd/` (contratos ainda não congelados; G2 aguarda aprovação).
- Ordem de foco dos bancos: **SQLite -> PostgreSQL -> Turso -> D1**.

## 3. Regras Obrigatórias
1. **Regra de prontidão**: nenhuma funcionalidade está pronta sem **documentação gerada** (`go generate ./...`) e **exemplo testado** (`txtar` executado no CI).
2. **Fonte única**: comandos, flags, padrões, variáveis, códigos de saída, erros, regras de lint, diretivas, campos de config e capacidades por banco são declarados uma única vez em estruturas Go (`pkg/clispec` / `cmd/gen-docs`).
3. **Sem vazamentos pessoais ou de ambiente**: nunca grave caminhos pessoais, e-mails reais, chaves, tokens, senhas em URL, `.env`, bancos (`*.db*`), dumps ou `approvals.json` no código, docs ou histórico. Rode `python3 scripts/check_public.py` antes de fechar qualquer gate.
4. **Independência de fontes**: use apenas as fontes permitidas registradas em `UPSTREAM.md` (`github.com/ariga/atlas@ac90f89c` código e `skills/`, e `doc/md@95f5959183f6c4df4d5f433507aea1c9fc43ce62`). Nunca consulte `atlasgo.io`. Não use o termo "clean-room".
5. **Licença oficial**: `LICENSE` deve ser sempre o texto literal da Apache 2.0 (SHA-256 `cfc7749b96f63bd31c3c42b5c471bf756814053e847c10f3eb003417bc523d30`). Dependências permitidas: `MIT`, `BSD`, `Apache-2.0`, `ISC`, `PostgreSQL`, `MPL-2.0`.
6. **Segurança e dados**: nunca pule backup, verificação de conteúdo, releitura de `PRAGMA foreign_keys` ou `fsync` para ganhar tempo. Diferença desconhecida no diff ou objeto não suportado no catálogo é **erro**, nunca "sem mudanças".
7. **Entrega em ZIP**: ao final de cada gate, PR importante ou pausa para decisão, gere `stratum-<gate>-<AAAAMMDD-HHMM>-<commit>.zip` com `git status` limpo, contendo `.git/`, excluindo `.stratum/`, `*.db*`, caches e binários compilados. Valide extraindo em pasta limpa e rodando `git fsck --full`, `python3 scripts/validate_traceability.py`, `python3 scripts/check_public.py` e `go test ./...`.
8. **Proibições**: nunca crie remote, nunca publique e nunca acesse bancos reais do usuário.

## 4. Regras de Veracidade (Obrigatórias)
1. Estados permitidos: `"feito"`, `"parcial"` ou `"não feito"`. Um item só pode ser `"feito"` com teste citado pelo nome que falhou antes e passa depois, sem `SKIP` na evidência.
2. Não terminar um item é aceitável; omitir isso não é.
3. `docs/gates/status.yaml` é validado no CI por `scripts/check_status.py` (falha se o teste não existir em `go test -list`, tiver `SKIP` na evidência ou não for citado na evidência).
4. Nunca rebaixe severidade nem adie itens pedidos pelo usuário sem contestar com evidência.
