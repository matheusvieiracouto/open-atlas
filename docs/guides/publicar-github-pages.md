---
title: Publicar no GitHub Pages
nav_order: 6
---

# Publicando a Documentação Estática no GitHub Pages

Este repositório já está configurado com [`docs/_config.yml`](../_config.yml) e [`docs/index.md`](../index.md) para funcionar nativamente no **GitHub Pages** — sem precisar instalar Node.js, Hugo ou rodar build manual.

## Passo a passo (3 cliques)

1. Suba este repositório para o GitHub (branch `main`).
2. Abra **Settings → Pages** no repositório.
3. Em **Build and deployment**:
   - **Source**: selecione **Deploy from a branch**.
   - **Branch**: selecione `main` e a pasta `/docs`.
   - Clique em **Save**.

Em cerca de 1 minuto, o GitHub publicará automaticamente toda a documentação estática em `https://<seu-usuario>.github.io/<nome-do-repo>/`, com:
- Tema moderno com barra lateral automática (`just-the-docs`, modo escuro);
- Busca instantânea em todos os guias, especificações, ADRs e referência CLI;
- Âncoras clicáveis em todos os títulos e links internos sincronizados com o `README.md`.
