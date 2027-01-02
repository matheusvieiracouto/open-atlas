---
title: Benchmarks Reais
nav_order: 4
---

# Benchmarks e Validação em Servidores Reais

Todos os números abaixo foram coletados diretamente com o binário estático `CGO_ENABLED=0` do Stratum contra instâncias reais de **`sqld 0.24.32`** (SQLite 3.45.1) e **`PostgreSQL 15.20`** em Linux x86_64.

## 1. Turso / libSQL (`sqld 0.24.32`) — Escala (50 Tabelas / 20 Migrações)

Mediana de 3 execuções em banco limpo por rodada (50 tabelas inter-relacionadas com FKs, índices compostos, CHECKs, 5 views e 5 triggers):

| Operação | `libsql` HTTP | `libsql` WebSocket | `turso` HTTP | `turso` WebSocket | Observação |
|---|---:|---:|---:|---:|---|
| **`migrate apply` (20 arquivos)** | 172,32 ms | **95,69 ms** | 158,33 ms | **94,27 ms** | WS é **1,7–1,8× mais rápido** que HTTP |
| **`schema inspect --format json`** | 17,52 ms | **16,63 ms** | **16,58 ms** | 16,78 ms | Payload idêntico: `121.460` bytes |
| **`schema diff` (steady state)** | 31,15 ms | **28,04 ms** | 30,46 ms | 29,50 ms | 0 falsos positivos pós-R7 |

## 2. Stress de Frame WebSocket (> 1 MB) e Estabilidade Sequencial

- **Payload único de `1.066.708` bytes** (comentário UTF-8 + 250 linhas com JSON, emojis e CJK):
  - `libsql://...?transport=ws`: **58,51 ms** (`apply`) / **6,73 ms** (`inspect`)
  - `turso://...?transport=ws`: **57,83 ms** (`apply`) / **5,00 ms** (`inspect`)
  - Integridade: **250/250 linhas** preservadas, 0 erros de fragmentação RFC 6455.
- **100 chamadas sequenciais rápidas** (50 WS + 50 HTTP alternando `migrate status` e `schema inspect`):
  - **WebSocket**: 50/50 OK, mediana **3,73 ms**, p95 **4,70 ms**, drift `-0,02 ms`.
  - **HTTP**: 50/50 OK, mediana **4,22 ms**, p95 **5,17 ms**, drift `-0,04 ms`.

## 3. PostgreSQL 15.20 Real

| Cenário | Latência | Evidência |
|---|---|---|
| **Multi-schema (`public`, `billing`, `auth`, ENUMs, GIN, parcial/expressão, GENERATED STORED, view)** | **136,8 ms** | 12 operações aplicadas; round-trip SQL com **0 falsos positivos** |
| **30 tabelas / 15 migrações + `CREATE INDEX CONCURRENTLY`** | **49 ms** (`apply`) / **35 ms** (`inspect`) | Saída JSON `32.098` bytes |
| **4 processos `migrate apply` concorrentes (`pg_sleep(0.3)`)** | **410 ms** (wall time) | Advisory lock exclusivo em `pg_locks`, 0 duplicações, 0 locks residuais |

## 4. Microbenchmark do Motor de Diff (`go test -bench`)

```sh
go test -bench=BenchmarkDiff_200Tables -benchmem ./pkg/diff
```

- `BenchmarkDiff_200Tables_NoChange`: **~2,68 ms/op**
- `BenchmarkDiff_200Tables_AddAll`: **~1,34 ms/op**
