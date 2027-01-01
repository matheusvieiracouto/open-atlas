# Guia de Contribuição (`CONTRIBUTING.md`)

## Licença e Independência de Fontes

- Todo código e documentação deste repositório são licenciados sob **Apache License 2.0** (`LICENSE`).
- **Independência de Fontes**: é estritamente proibido copiar código de binários proprietários do Atlas Pro, fazer engenharia reversa de binários distribuídos sob EULA/MSA, ou incorporar código com licença incompatível com Apache 2.0.
- Compatibilidade com o Atlas deve ser verificada contra documentação pública e contra o código-fonte Apache 2.0 do Atlas Community Edition (`UPSTREAM.md`).

## Versões e CI

- **Go**: versão mínima **1.26**; CI obrigatório em **Go 1.26 e Go 1.27**.
- **PostgreSQL**: matriz oficial **15, 16, 17, 18 e 19** (14 opcional; 12 e 13 fora de escopo).
- **SQLite**: `modernc.org/sqlite` (sem CGO obrigatório, SQLite >= 3.51.3).

## Regras de Qualidade e Rastreabilidade

1. **Uma única fonte normativa**: qualquer mudança de comportamento exige atualização da spec em `docs/specs/` ou `docs/providers/` antes do código.
2. **Rastreabilidade obrigatória**: rode `python3 scripts/validate_traceability.py` antes de qualquer commit; o script deve encerrar com código `0`.
3. **Política de `t.Skip`**: testes não podem usar `t.Skip` livremente. Apenas os motivos na lista aprovada por plataforma em [`docs/specs/testes.md`](docs/specs/testes.md) são aceitos, com justificativa explícita.
4. **Finais de linha LF**: respeite `.gitattributes` para preservar compatibilidade byte-a-byte de `atlas.sum`.
