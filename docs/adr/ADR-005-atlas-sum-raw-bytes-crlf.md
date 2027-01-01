# ADR-005: `atlas.sum` sobre Bytes Brutos + Diagnóstico CRLF + `.gitattributes` LF

- **Status**: Aceito (Gate 0.5 — provado na POC 9)
- **Contexto**: Normalizar CRLF -> LF durante o cálculo de `atlas.sum` quebraria paridade com `NewHashFile` do Atlas em projetos que já tenham arquivos CRLF.
- **Decisão**: Calcular SHA-256 cumulativo exatamente sobre os **bytes brutos** (provado 100% byte-a-byte idêntico ao Atlas CE compilado em LF e CRLF na POC 9). Se a validação falhar e passar apenas após converter `\r\n` -> `\n`, emitir erro explicando explicitamente o problema de CRLF. Gerar `.gitattributes` com `eol=lf`.
