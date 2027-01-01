# UPSTREAM — Fontes Permitidas, Proibidas e Código Copiado

Stratum é uma **implementação independente** em Go (Apache 2.0), inspirada no Atlas Community Edition e compatível com seus formatos locais. Não utilizamos o termo "clean-room" porque consultamos código Apache 2.0 do `ariga/atlas` para verificar formatos e convenções.

## Fontes Permitidas (`github.com/ariga/atlas`, Apache 2.0)

Nesta ordem de preferência:
1. Código-fonte em `github.com/ariga/atlas` no commit `ac90f89c`.
2. Pasta `doc/md` em `github.com/ariga/atlas` no commit `95f5959183f6c4df4d5f433507aea1c9fc43ce62` (2024-10-05 — último antes de sair do repositório).
3. Pasta `skills/` em `github.com/ariga/atlas` no commit `ac90f89c`.

Aprendemos o comportamento nessas fontes e escrevemos código, documentação e exemplos com nossas próprias palavras.

## Fontes Proibidas

- Site atual `atlasgo.io` (termos de uso exigem consentimento por escrito para uso em produto concorrente).
- Binários proprietários, contas Pro ou documentação restrita por EULA/MSA.

O que as fontes permitidas não cobrirem é projetado por nós: decidimos pelo mais seguro e simples, registramos em ADR e marcamos como `extension`.

## Código Copiado de Terceiros

Nenhum código foi copiado diretamente de `ariga/atlas` até o momento (lista vazia).

Se algum trecho vier a ser copiado de fonte Apache 2.0 no futuro, manteremos o cabeçalho original de copyright, indicaremos explicitamente as modificações e registraremos aqui origem, arquivo, licença e commit.
