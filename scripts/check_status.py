#!/usr/bin/env python3
"""Valida docs/gates/status.yaml (Regra de Veracidade G1.2).

Falha se qualquer item marcado como `feito`:
1. Não tiver `arquivo`, `teste` ou `evidencia` preenchidos.
2. Tiver arquivo de evidência inexistente.
3. Para `tipo_teste: go`: o teste não existir em `go test -list . ./...`.
4. Para `tipo_teste: go` ou `poc`: o teste aparecer como `SKIP` na evidência
   ou não aparecer como `--- PASS: <teste>` na evidência.
"""
import os
import re
import subprocess
import sys

REPO_ROOT = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
STATUS_PATH = os.path.join(REPO_ROOT, "docs", "gates", "status.yaml")
GO_BIN = os.environ.get("GO_BIN", "go")

VALID_STATES = {"feito", "parcial", "não feito"}


def parse_items(path):
    text = open(path, encoding="utf-8").read()
    items = []
    cur = None
    for raw in text.splitlines():
        line = raw.strip()
        if not line or line.startswith("#"):
            continue
        if line.startswith("- id:"):
            if cur:
                items.append(cur)
            cur = {"id": line.split(":", 1)[1].strip()}
        elif cur is not None and ":" in line:
            k, v = line.split(":", 1)
            cur[k.strip()] = v.strip().strip('"').strip("'")
    if cur:
        items.append(cur)
    return items


def collect_go_tests():
    out = subprocess.check_output([GO_BIN, "test", "-list", ".", "./..."], cwd=REPO_ROOT, text=True)
    tests = set()
    for line in out.splitlines():
        line = line.strip()
        if line.startswith(("Test", "Fuzz", "Benchmark", "Example")):
            tests.add(line)
    return tests


def main():
    if not os.path.isfile(STATUS_PATH):
        print(f"FAIL: missing {STATUS_PATH}")
        sys.exit(1)

    items = parse_items(STATUS_PATH)
    go_tests = collect_go_tests()
    errors = []

    for it in items:
        iid = it.get("id", "?")
        estado = it.get("estado", "")
        if estado not in VALID_STATES:
            errors.append(f"{iid}: estado inválido {estado!r}")
            continue
        if estado != "feito":
            continue

        teste = it.get("teste", "")
        ev_rel = it.get("evidencia", "")
        tipo = it.get("tipo_teste", "go")
        arq = it.get("arquivo", "")
        if not arq or not teste or not ev_rel:
            errors.append(f"{iid}: item feito sem arquivo/teste/evidencia")
            continue
        if iid.startswith("G1.3-"):
            if not it.get("o_que_o_teste_prova", "") or not it.get("o_que_nao_prova", ""):
                errors.append(f"{iid}: item G1.3 feito deve declarar o_que_o_teste_prova e o_que_nao_prova")
                continue
        for part in [x.strip() for x in arq.split(",") if x.strip()]:
            p_abs = os.path.join(REPO_ROOT, part)
            if not os.path.exists(p_abs):
                errors.append(f"{iid}: arquivo citado não existe no disco: {part}")

        ev_abs = os.path.join(REPO_ROOT, ev_rel)
        if not os.path.isfile(ev_abs):
            errors.append(f"{iid}: evidência inexistente: {ev_rel}")
            continue
        ev_txt = open(ev_abs, encoding="utf-8", errors="replace").read()

        if tipo == "go":
            if teste not in go_tests:
                errors.append(f"{iid}: teste Go {teste!r} não encontrado em `go test -list . ./...`")
            if re.search(rf"--- SKIP:\s+{re.escape(teste)}\b", ev_txt):
                errors.append(f"{iid}: teste {teste!r} aparece como SKIP em {ev_rel}")
            if not re.search(rf"--- PASS:\s+{re.escape(teste)}\b", ev_txt):
                errors.append(f"{iid}: teste {teste!r} não aparece como PASS em {ev_rel}")
        elif tipo == "poc":
            if re.search(rf"--- SKIP:\s+{re.escape(teste)}\b", ev_txt):
                errors.append(f"{iid}: teste POC {teste!r} aparece como SKIP em {ev_rel}")
            if not re.search(rf"--- PASS:\s+{re.escape(teste)}\b", ev_txt):
                errors.append(f"{iid}: teste POC {teste!r} não aparece como PASS em {ev_rel}")
        else:
            if teste not in ev_txt:
                errors.append(f"{iid}: evidência {ev_rel} não cita {teste!r}")

    print(f"Status Check: items={len(items)}, go_tests_indexed={len(go_tests)}, errors={len(errors)}")
    if errors:
        for e in errors:
            print("  [FAIL]", e)
        sys.exit(1)
    print("STATUS: PASS")


if __name__ == "__main__":
    main()
