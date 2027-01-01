# ADR-006: Códigos de Saída `0`/`1` por Padrão + `--detailed-exit-codes` Opt-In

- **Status**: Aceito (Gate 0.5 — verificado em `ariga/atlas@ac90f89c`)
- **Contexto**: A v1 usava código `2` para diff e a v2 usava `3`, criando conflito. Inspeção direta em `cmd/atlas/main.go:65` e `cmdapi.go` provou que o Atlas CLI nativo usa **apenas `0` e `1`** (inclusive `schema diff` sai com `0` mesmo quando há diferenças; `migrate lint` e `migrate drift` saem com `1`).
- **Decisão**: Adotar `0`/`1` como comportamento padrão (paridade estrita com Atlas) e oferecer códigos detalhados (`2` lint, `3` diff/drift, `4` bloqueio de segurança) **somente** mediante flag explícita `--detailed-exit-codes` (ou `STRATUM_DETAILED_EXIT_CODES=1`).
