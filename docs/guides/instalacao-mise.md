# Instalação do Stratum via mise

O Stratum segue as boas práticas oficiais do [mise-en-place](https://mise.jdx.dev/) para distribuição de CLIs em Go puro (`CGO_ENABLED=0`), sem necessidade de plugins legados (`asdf`/`vfox`).

## 1. Instalação via GitHub Releases (Recomendado — backend `github:`)

Assim que uma tag semântica (ex.: `v0.2.0`) for publicada no GitHub, o workflow [`.github/workflows/release.yml`](../../.github/workflows/release.yml) usa [`.goreleaser.yaml`](../../.goreleaser.yaml) para gerar:

- Archives por plataforma detectados automaticamente pelo `mise` (sem nenhuma opção extra):
  - `stratum_<versão>_linux_amd64.tar.gz` e `stratum_<versão>_linux_arm64.tar.gz`
  - `stratum_<versão>_darwin_amd64.tar.gz` e `stratum_<versão>_darwin_arm64.tar.gz`
  - `stratum_<versão>_windows_amd64.zip` e `stratum_<versão>_windows_arm64.zip`
- `checksums.txt` (SHA-256)
- **GitHub Artifact Attestations** (`actions/attest-build-provenance`), verificadas automaticamente pelo `mise` durante o download.

### Instalar globalmente
```sh
mise use -g github:<owner>/stratum
stratum version
```

### Instalar no projeto (`mise.toml`) com lockfile reprodutível
```sh
mise use github:<owner>/stratum@0.2.0
mise lock
git add mise.toml mise.lock
```

Isso grava no `mise.toml` do projeto:
```toml
[tools]
"github:<owner>/stratum" = "0.2.0"
```

No CI ou em outras máquinas, instale exatamente os binários e checksums fixados:
```sh
mise install --locked
```

> **Dica de segurança (`mise`)**: o backend `github:` já valida `checksums.txt` e GitHub Artifact Attestations por padrão. Para exigir attestations a partir da primeira release, é possível usar:
> ```toml
> [tools]
> "github:<owner>/stratum" = { version = "0.2.0", attestations_since = "0.2.0" }
> ```

## 2. Instalação a partir do código-fonte (backend `go:`)

Para quem preferir compilar diretamente via `go install` gerenciado pelo `mise` (após publicar o repositório e definir o module path completo `github.com/<owner>/stratum` no `go.mod`):

```sh
mise use go@1.26 go:github.com/<owner>/stratum/cmd/stratum
```

Ou no `mise.toml`:
```toml
[tools]
go = "1.26"
"go:github.com/<owner>/stratum/cmd/stratum" = { version = "latest", install_env = { CGO_ENABLED = "0" } }
```

## 3. Desenvolvimento local com `mise`

O repositório já inclui um [`mise.toml`](../../mise.toml) na raiz com a versão de Go e tasks prontas:

```sh
mise install
mise run build
mise run test
mise run check
mise run docs
```

## 4. Variáveis de ambiente e perfis (`mise.local.toml`, `MISE_ENV` e `.env`)

Para configurar URLs de banco, tokens e perfis (`preview`, `production`, `beta`) sem passar segredos no terminal, veja o guia completo em [Variáveis de Ambiente, Perfis `.env` e Integração com `mise`](./variaveis-ambiente-mise.md) e o modelo [`.env.example`](../../.env.example).

## 5. Evolução futura no ecossistema `mise`

Quando o Stratum atingir maturidade pública com releases estáveis:

1. **Publicar manifesto assinado `packslip`**: adicionar assinatura `packslip.sigstore.json` no workflow de release permite `mise use packslip:<owner>/stratum` e entrega nativa da skill [`skills/stratum/SKILL.md`](../../skills/stratum/SKILL.md) via `mise skills sync`.
2. **Receita no `aqua-registry` e shorthand oficial do `mise`**: enviar PR para o `aqua-registry` e depois para o registry do `mise`, habilitando a forma curta `mise use stratum`.
