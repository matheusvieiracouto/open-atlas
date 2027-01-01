# Spec: Plano Imutável, Operações Tipadas e Aprovação (`plan`)

## 1. Objetivo
Definir o modelo `pkg/plan.ExecutionPlan`, seu hash canônico `PlanHash`, operações tipadas para valores lidos em tempo de execução, redação de `DisplaySQL`/`ReverseSQL`, a justificativa e proteção anti-clone de `.stratum/approvals.json`, e o uso de `--expect-plan-hash` em CI.

## 2. Escopo e Não-Escopo
- **Escopo**: estrutura de `ExecutionPlan`, serialização canônica para SHA-256, operações tipadas (`OpCaptureSetting`, `OpRestoreSetting`, `OpPreserveSequence`, `OpVerifyRebuildExpected`, `OpVerifyFKDelta`), aprovação local em `.stratum/approvals.json` e verificação em CI.
- **Não-Escopo**: assinatura criptográfica KMS/HSM externa (pode ser acoplada externamente via `--expect-plan-hash`).

## 3. Requisitos Normativos

- **REQ-PLN-001**: `ExecutionPlan` contém obrigatoriamente: `SchemaVersion`, `ToolVersion`, `TargetIdentity` (engine, versão do servidor, `DatabaseID`, capacidades), `FromStateHash`, `ToStateHash`, `DesiredStateRef`, `Options` (`PlanOptions`), `BackupSpec`, `LintReport`, `Groups` (`[]PlanGroup` com `TxMode` explícito e `Operations`) e `PlanHash`.
- **REQ-PLN-002**: `PlanHash` é o SHA-256 da serialização canônica (JSON determinístico com chaves ordenadas, sem o campo `PlanHash` — `json:"-"` na estrutura de cálculo) cobrindo **todos** os campos de `ExecutionPlan`. Um teste de mutação (`TestPlan_HashCoversAllFields`) deve provar via reflexão que alterar qualquer campo (incluindo campos aninhados em `TargetIdentity`, `Capabilities`, `Options`, `BackupSpec`, `LintReport`, `Groups`, `Operations`, `TypedOp`) altera `PlanHash`.
- **REQ-PLN-003**: Todo SQL estrutural — inclusive `DROP`/`CREATE` de views e triggers dependentes — é resolvido **no planejamento**. Se o estado do banco mudar entre o planejamento e a execução (`FromStateHash` divergente), o executor **aborta** antes de aplicar.
- **REQ-PLN-004**: **Operações tipadas para valores lidos em tempo de execução**: valores que só existem no momento da execução (ex.: valor anterior de `PRAGMA foreign_keys`, valor atual de `sqlite_sequence` para uma tabela reconstruída, `statement_timeout` prévio) NÃO invalidam o plano imutável nem usam SQL ad-hoc não planejado. São declarados no plano como `Operation` com `TypedOp *TypedOperation` (`OpCaptureSetting`, `OpRestoreSetting`, `OpPreserveSequence`, `OpVerifyRebuildExpected`, `OpVerifyFKDelta`) cujos parâmetros de destino são cobertos por `PlanHash` e cujos valores dinâmicos são preenchidos em memória (`RuntimeState`) pelo executor.
- **REQ-PLN-005**: `DisplaySQL` e `ReverseSQL` em qualquer operação **nunca** podem conter segredos em texto puro; referências a segredos usam `SecretRef` (`REQ-SEC-001` e `REQ-SEC-003`).
- **REQ-PLN-006**: **Localização, justificativa e garantia anti-clone de `.stratum/approvals.json` + `--expect-plan-hash`**:
  - **Por que `.stratum/approvals.json` fica no diretório do projeto**: facilita o fluxo local por repositório (cada projeto tem seu próprio histórico de aprovações locais e planos revisados sem poluir diretórios globais com caminhos ambíguos), mantendo tudo sob um único diretório `.stratum/`.
  - **Obrigatório no `.gitignore`**: `.stratum/` e `.stratum/approvals.json` **devem** constar no `.gitignore` do repositório.
  - **Garantia anti-clone (clonar o repositório NUNCA traz uma aprovação válida)**:
    1. **Chave HMAC fora do repositório**: cada entrada em `.stratum/approvals.json` armazena `Signature = HMAC-SHA256(local_key, PlanHash + "|" + DatabaseID + "|" + MachineID + "|" + ExpiresAt)`, onde `local_key` (32 bytes aleatórios, permissão `0600`) é gerada e mantida **exclusivamente** fora do repositório em `os.UserConfigDir()/stratum/local_approval.key` (nunca commitada). Em outra máquina ou clone, a chave não bate e a aprovação é rejeitada imediatamente.
    2. **Vínculo ao banco alvo (`DatabaseID`) e validade (`ExpiresAt`)**: mesmo na mesma máquina, uma aprovação só vale para o `PlanHash` exato, o `DatabaseID` alvo e antes do `ExpiresAt`.
    3. **Recusa se rastreado pelo Git**: se `.stratum/approvals.json` estiver rastreado no índice Git (`git ls-files --error-unmatch .stratum/approvals.json` retornar `0`), o Stratum **recusa** a aprovação com erro de segurança e instrui remover o arquivo do histórico Git (`git rm --cached`).
  - **Limites honestos**: `approvals.json` protege contra cópia/clone acidental ou malicioso via Git e contra corrupção, mas **não** protege contra um processo rodando sob a mesma conta do sistema operacional com acesso à `local_approval.key`.
  - **CI/CD**: em pipelines automatizados, a integridade ponta-a-ponta exige passar `--expect-plan-hash <sha256>` obtido da etapa de revisão separada; se o hash calculado divergir, o comando aborta antes de abrir transação de escrita.

## 4. Modos de Falha e Mitigações
- **FM-PLN-01**: Drift entre `plan` e `apply` -> mitigado por verificação de `FromStateHash` sob lock exclusivo antes da primeira escrita (`REQ-PLN-003`).
- **FM-PLN-02**: Campo adicionado a `ExecutionPlan` esquecido fora do hash -> bloqueado em CI por `TestPlan_HashCoversAllFields` (`REQ-PLN-002`).
- **FM-PLN-03**: Commit acidental de `.stratum/approvals.json` aprovando plano em outra máquina -> bloqueado por HMAC com chave externa + `DatabaseID` + recusa de arquivo rastreado no Git (`REQ-PLN-006`).

## 5. Testes Obrigatórios
- `TestPlan_HashCoversAllFields` (G1)
- `TestPlan_TypedRuntimeOperationsInHash` (G1)
- `TestPlan_ApprovalRejectsForeignKeyOrGitTracked` (G1)
- `TestPlan_ExpectPlanHashMismatchAborts` (G1)
- `TestPlan_AbortOnStateChangeBeforeApply` (G3)
- `TestPlan_DisplayAndReverseSQLNeverContainSecrets` (G1)
