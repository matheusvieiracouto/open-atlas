# ADR-001: Core Próprio Apache 2.0 com Implementação Independente

- **Status**: Aceito (Gate 0.5)
- **Contexto**: Avaliamos fork integral de `ariga/atlas` vs. reescrita pura vs. core próprio com reutilização seletiva de formatos públicos. O módulo `cmd/atlas` do Atlas acopla SDKs AWS/GCP, `ent`, `lib/pq` e `mattn/go-sqlite3` (CGO), além de esconder lógica principal em `internal/`.
- **Decisão**: Construir core próprio em Go >= 1.26 sob **Apache 2.0**, zero CGO obrigatório, seguindo estritamente a política de fontes permitidas (`UPSTREAM.md`): compatibilidade verificada contra documentação pública e contra `ariga/atlas` Community Edition (`ac90f89c`), sem uso ou engenharia reversa de binários proprietários EULA/MSA.
- **Consequências**: Controle total sobre segurança de dados (DevDB Guard, rebuild 12 passos, Online Backup API, `PlanHash`) e risco de licença controlado via Apache 2.0; maior esforço inicial em G1–G3 compensado por arquitetura limpa e testável.
