# Spec: Gestão de Segredos e SCRAM-SHA-256 (`segredos`)

## 1. Objetivo
Definir como o Stratum lida com credenciais, tokens e senhas em SQL (`CREATE ROLE`, `USER MAPPING`, DSNs, tokens Turso/D1) sem quebrar o `PlanHash` nem vazar segredos em planos, logs ou `ReverseSQL`/`DisplaySQL`.

## 2. Escopo e Não-Escopo
- **Escopo**: referências de segredos (`SecretRef`), resolução em memória no momento da execução, geração local de verificador `SCRAM-SHA-256` (RFC 5803) para PostgreSQL, redação obrigatória de `DisplaySQL`/`ReverseSQL`/logs, e carregamento seguro de tokens remotos.
- **Não-Escopo**: cofres de segredos proprietários em nuvem (integração ocorre via variáveis de ambiente ou arquivos locais montados pelo orquestrador).

## 3. Requisitos Normativos

- **REQ-SEC-001 (Referências de Segredos no Plano)**:
  - Segredos nunca entram em texto puro no `ExecutionPlan`. Operações que precisam de credenciais carregam `SecretRef{Source: "env"|"file", Key: "..."}` em uma lista tipada na `Operation`, enquanto o template SQL usa placeholder determinístico (`{{secret:role_app_pwd}}`).
  - Dessa forma, o `PlanHash` é determinístico e imutável sem conter o segredo, e a resolução acontece em memória apenas na chamada ao driver no executor.
- **REQ-SEC-002 (Honestidade sobre Memória em Go)**:
  - Buffers `[]byte` temporários são zerados com `clear(buf)` como boa prática de redução de janela de exposição, **porém a especificação e a documentação NÃO prometem garantia criptográfica de apagamento em RAM**, pois em Go o garbage collector e conversões para `string` (exigidas por `database/sql` e `pgx`) podem manter cópias imutáveis na heap.
- **REQ-SEC-003 (`DisplaySQL` e `ReverseSQL` Livres de Segredos)**:
  - Tanto `DisplaySQL` quanto `ReverseSQL` (além de erros, logs estruturados e `atlas_schema_revisions.error_stmt`) **nunca** podem conter o valor resolvido de nenhum segredo ou URL com senha; exibem sempre `<REDACTED>` ou a referência `{{secret:...}}`.
- **REQ-SEC-004 (Verificador SCRAM-SHA-256 no PostgreSQL)**:
  - Para `CREATE ROLE ... PASSWORD` e `ALTER ROLE ... PASSWORD`, o Stratum suporta (e recomenda como padrão) gerar localmente o verificador pré-hasheado **RFC 5803**:
    `SCRAM-SHA-256$<iter>:<salt_b64>$<StoredKey_b64>:<ServerKey_b64>`
    usando apenas a stdlib do Go (`crypto/pbkdf2`, `crypto/hmac`, `crypto/sha256`, `crypto/rand`, `encoding/base64`, com `iterations >= 4096` e `salt = 16 bytes`).
  - **Limitação documentada (`CREATE USER MAPPING`)**: `postgres_fdw` exige senha em texto puro nas opções de `CREATE USER MAPPING` para autenticar no servidor remoto; a exceção moderna é `use_scram_passthrough` no **PostgreSQL 18+** (quando servidor local e remoto compartilham exatamente o mesmo verificador SCRAM-SHA-256 e autenticação SCRAM). Para senhas Unicode não-ASCII, aplicar normalização SASLprep (RFC 4013) antes do PBKDF2 ou restringir a ASCII imprimível com aviso explícito.
- **REQ-SEC-005 (Tokens de Provedores Remotos)**:
  - Tokens de autenticação para `libSQL`, `Turso Database` e `Cloudflare D1` são aceitos **apenas** via variável de ambiente (`STRATUM_TURSO_TOKEN`, `CLOUDFLARE_API_TOKEN`, etc.) ou caminho de arquivo com permissão restrita (`0600`), **nunca** via flag CLI em linha de comando.

## 4. Modos de Falha e Mitigações
- **FM-SEC-01**: Segredo vazado em `ExecutionPlan`, `ReverseSQL` ou `error_stmt` -> bloqueado por `REQ-SEC-001` e `REQ-SEC-003` + filtro de redação antes de gravar revisão/logs.
- **FM-SEC-02**: Senha em texto puro gravada em `log_statement = 'all'` no PostgreSQL -> mitigado por verificador SCRAM-SHA-256 pré-hasheado (`REQ-SEC-004`).

## 5. Testes Obrigatórios
- `TestSecret_PlanHashStableWithoutPlaintext` (G1)
- `TestSecret_DisplayReverseAndErrorStmtRedacted` (G1)
- `TestSecret_SCRAMSHA256VerifierValidInPG15And19` (G6)
- `TestSecret_RejectsRemoteTokenInCLIFlag` (G1)
