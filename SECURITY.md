# Política de Segurança

## Relato de Vulnerabilidades

**Não abra uma issue pública** para relatar falhas de segurança.

Quando o repositório estiver hospedado no GitHub, use o **relato privado de vulnerabilidades (Private Vulnerability Reporting)** na aba *Security* do repositório.

## Limites Conhecidos

- `.stratum/approvals.json` protege contra clone/commit acidental via Git (HMAC com chave local externa em `os.UserConfigDir()/stratum/local_approval.key`, permissão `0600`), mas **não** protege contra um processo rodando sob a mesma conta de usuário do sistema operacional com acesso à chave. Em CI, use `--expect-plan-hash <sha256>`.
- Em Go, o *garbage collector* pode manter cópias transitórias de strings de segredos em memória; o Stratum minimiza a exposição nunca gravando segredos em planos, logs, `DisplaySQL`, `ReverseSQL` ou flags CLI.
- Tokens remotos e segredos são proibidos em argumentos CLI (`--token`, `--auth-token`, `?authToken=` etc.); use variáveis de ambiente ou arquivos com permissão `0600`.
