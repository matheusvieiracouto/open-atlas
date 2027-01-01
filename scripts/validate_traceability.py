#!/usr/bin/env python3
"""Validador de rastreabilidade do repositório Stratum:
Verifica req -> task -> test -> evidence, IDs duplicados, requisitos sem teste,
agrupamento indevido de múltiplos itens na matriz de compatibilidade,
links Markdown quebrados e totais divergentes em docs/compat/REPORT.md.
"""
import glob
import os
import re
import sys
import yaml

REPO_ROOT = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
errors = []

VALID_PARITIES = {"strict", "divergence", "extension", "unsupported"}
VALID_STATUSES = {"planned", "implemented", "tested"}


def err(msg):
    errors.append(msg)


def collect_defined_reqs():
    """Extrai todos os REQ-* definidos em docs/specs/*.md e docs/providers/*.md."""
    req_pattern = re.compile(r"\*\*(REQ-[A-Z0-9]+-\d{3})(?:\s*\([^)]*\))?\*\*:")
    reqs = {}
    spec_files = sorted(
        glob.glob(os.path.join(REPO_ROOT, "docs", "specs", "*.md"))
        + glob.glob(os.path.join(REPO_ROOT, "docs", "providers", "*.md"))
    )
    for sf in spec_files:
        rel = os.path.relpath(sf, REPO_ROOT)
        with open(sf, "r", encoding="utf-8") as f:
            content = f.read()
        for m in req_pattern.finditer(content):
            rid = m.group(1)
            if rid in reqs:
                err(f"DUPLICATE_REQ: {rid} definido em {reqs[rid]} e {rel}")
            reqs[rid] = rel
    return reqs


def collect_tasks():
    """Carrega todas as tarefas e épicos em tasks/*.yaml."""
    tasks = {}
    req_to_tasks = {}
    task_files = sorted(glob.glob(os.path.join(REPO_ROOT, "tasks", "*.yaml")))
    for tf in task_files:
        rel = os.path.relpath(tf, REPO_ROOT)
        with open(tf, "r", encoding="utf-8") as f:
            data = yaml.safe_load(f)
        for t in data.get("tasks", []):
            tid = t["id"]
            if tid in tasks:
                err(f"DUPLICATE_TASK: {tid} em {tasks[tid]['file']} e {rel}")
            t["file"] = rel
            tasks[tid] = t
            if not t.get("tests"):
                err(f"TASK_WITHOUT_TESTS: {tid} ({rel}) não possui testes vinculados")
            ev = t.get("evidence", "")
            if not ev or not os.path.exists(os.path.join(REPO_ROOT, ev)):
                err(f"MISSING_TASK_EVIDENCE: {tid} aponta para evidência inexistente: {ev}")
            for r in t.get("reqs", []):
                req_to_tasks.setdefault(r, []).append(tid)
    return tasks, req_to_tasks


def check_not_grouped(cid, rel, name):
    """Acusa linhas da matriz que agrupam múltiplos comandos, flags, funções ou objetos."""
    # Remove URLs/paths legítimos (ex.: atlas://, docker://, libsql://, turso://, /d1/database/{id}/query)
    sanitized = re.sub(r"[a-zA-Z0-9_-]+://", "", name)
    sanitized = re.sub(r"/d1/database/\{id\}/query", "", sanitized)
    # 1) Barra usada para agrupar itens distintos (ex.: "login / logout", "CREATE / DROP", "VIRTUAL/STORED")
    if "/" in sanitized:
        err(f"GROUPED_COMPAT_ITEM: {cid} ({rel}) agrupa múltiplos itens via '/': {name!r}")
        return
    # 2) Múltiplas chamadas de função na mesma linha (ex.: "merge() concat()")
    if len(re.findall(r"[a-zA-Z_][a-zA-Z0-9_]*\(\)", sanitized)) > 1:
        err(f"GROUPED_COMPAT_ITEM: {cid} ({rel}) agrupa múltiplas funções HCL: {name!r}")
        return
    # 3) Lista de 3+ itens separados por vírgula fora de parênteses (ex.: "Schemas, tabelas, colunas, PKs")
    outside_parens = re.sub(r"\([^)]*\)", "", sanitized)
    if outside_parens.count(",") >= 2:
        err(f"GROUPED_COMPAT_ITEM: {cid} ({rel}) agrupa múltiplos itens separados por vírgula: {name!r}")
        return


def validate_compat(defined_reqs):
    """Valida unicidade, atomicidade, referências a REQ-*, status e totais em REPORT.md."""
    seen_ids = {}
    total_all = total_strict = total_div = total_ext = total_unsup = 0
    total_impl = total_tested = 0

    for yf in sorted(glob.glob(os.path.join(REPO_ROOT, "docs", "compat", "*.yaml"))):
        rel = os.path.relpath(yf, REPO_ROOT)
        with open(yf, "r", encoding="utf-8") as f:
            data = yaml.safe_load(f)
        for item in data.get("items", []):
            cid = item["id"]
            if cid in seen_ids:
                err(f"DUPLICATE_COMPAT_ID: {cid} em {seen_ids[cid]} e {rel}")
            seen_ids[cid] = rel

            check_not_grouped(cid, rel, item.get("name", ""))

            req = item.get("req")
            if req not in defined_reqs:
                err(f"UNKNOWN_REQ_IN_COMPAT: {cid} ({rel}) referencia requisito inexistente {req}")

            parity = item.get("parity")
            if parity not in VALID_PARITIES:
                err(f"INVALID_PARITY: {cid} ({rel}) tem parity={parity}")
            else:
                total_all += 1
                if parity == "strict":
                    total_strict += 1
                elif parity == "divergence":
                    total_div += 1
                elif parity == "extension":
                    total_ext += 1
                elif parity == "unsupported":
                    total_unsup += 1

            status = item.get("status")
            if status not in VALID_STATUSES:
                err(f"INVALID_STATUS: {cid} ({rel}) tem status={status} (válidos: {sorted(VALID_STATUSES)})")
            if parity != "unsupported":
                if status in ("implemented", "tested"):
                    total_impl += 1
                if status == "tested":
                    total_tested += 1
                    if not item.get("test_ref"):
                        err(f"TESTED_WITHOUT_REF: {cid} ({rel}) tem status=tested sem test_ref")

    in_scope = total_strict + total_div + total_ext
    pct = (100.0 * total_tested / in_scope) if in_scope else 100.0

    # Verificar totais no REPORT.md
    report_path = os.path.join(REPO_ROOT, "docs", "compat", "REPORT.md")
    if not os.path.exists(report_path):
        err("MISSING_REPORT: docs/compat/REPORT.md não encontrado")
    else:
        with open(report_path, "r", encoding="utf-8") as f:
            txt = f.read()
        expected_total_row = (
            f"| **TOTAL** | — | **{total_all}** | **{total_strict}** | **{total_div}** "
            f"| **{total_ext}** | **{total_unsup}** | **{in_scope}** | **{total_impl}** "
            f"| **{total_tested}** | **{pct:.1f}%** |"
        )
        if expected_total_row not in txt:
            err(f"MISMATCHED_REPORT_TOTALS: linha esperada não encontrada em REPORT.md: {expected_total_row}")
    return len(seen_ids), total_strict, total_div, total_ext, total_unsup, in_scope, total_impl, total_tested


def validate_failure_modes(defined_reqs, tasks):
    """Valida docs/failure-modes/failure-modes.yaml."""
    fm_path = os.path.join(REPO_ROOT, "docs", "failure-modes", "failure-modes.yaml")
    with open(fm_path, "r", encoding="utf-8") as f:
        data = yaml.safe_load(f)
    seen = set()
    for fm in data.get("failure_modes", []):
        fid = fm["id"]
        if fid in seen:
            err(f"DUPLICATE_FM: {fid}")
        seen.add(fid)
        if fm["req"] not in defined_reqs:
            err(f"UNKNOWN_REQ_IN_FM: {fid} referencia requisito inexistente {fm['req']}")
        if fm["task"] not in tasks:
            err(f"UNKNOWN_TASK_IN_FM: {fid} referencia tarefa inexistente {fm['task']}")
        if not fm.get("test"):
            err(f"FM_WITHOUT_TEST: {fid}")
        ev = fm.get("evidence", "")
        if not ev or not os.path.exists(os.path.join(REPO_ROOT, ev)):
            err(f"MISSING_FM_EVIDENCE: {fid} aponta para evidência inexistente: {ev}")
    return len(seen)


def validate_markdown_links():
    """Verifica todos os links relativos [texto](caminho) em todos os arquivos .md do repositório."""
    link_re = re.compile(r"\[[^\]]+\]\(([^)]+)\)")
    checked = 0
    for root, dirs, files in os.walk(REPO_ROOT):
        dirs[:] = [d for d in dirs if d not in (".git", "bin")]
        for fn in files:
            if not fn.endswith(".md"):
                continue
            full = os.path.join(root, fn)
            rel_md = os.path.relpath(full, REPO_ROOT)
            with open(full, "r", encoding="utf-8") as f:
                content = f.read()
            for m in link_re.finditer(content):
                target = m.group(1).strip()
                if target.startswith(("http://", "https://", "mailto:", "#")):
                    continue
                target_no_anchor = target.split("#")[0]
                if not target_no_anchor:
                    continue
                checked += 1
                resolved = os.path.normpath(os.path.join(root, target_no_anchor))
                if not os.path.exists(resolved):
                    err(f"BROKEN_LINK: {rel_md} -> {target} (resolvido: {os.path.relpath(resolved, REPO_ROOT)})")
    return checked



# G1.2 B1 check: verify every test_ref on status=tested/implemented items exists on disk
def _check_test_refs_exist(repo_root, compat_dir):
    import re as _re
    errs = []
    for fn in sorted(os.listdir(compat_dir)):
        if not fn.endswith(".yaml"):
            continue
        fp = os.path.join(compat_dir, fn)
        txt = open(fp, encoding="utf-8").read()
        blocks = txt.split("\n- id:")
        for blk in blocks[1:]:
            id_line = blk.splitlines()[0].strip()
            m_st = _re.search(r"^\s*status:\s*(\S+)", blk, _re.M)
            m_tr = _re.search(r"^\s*test_ref:\s*(\S+)", blk, _re.M)
            if not m_st or not m_tr:
                continue
            status = m_st.group(1)
            tref = m_tr.group(1)
            if status in ("tested", "implemented") and "::" in tref:
                rel_file, test_fn = tref.split("::", 1)
                abs_file = os.path.join(repo_root, rel_file)
                if not os.path.isfile(abs_file):
                    errs.append(f"{fn}:{id_line}: test_ref file missing: {rel_file}")
                else:
                    src = open(abs_file, encoding="utf-8").read()
                    if f"func {test_fn}(" not in src:
                        errs.append(f"{fn}:{id_line}: test_ref func missing in {rel_file}: {test_fn}")
    return errs

def main():
    defined_reqs = collect_defined_reqs()
    tasks, req_to_tasks = collect_tasks()

    for rid, src in sorted(defined_reqs.items()):
        if rid not in req_to_tasks:
            err(f"UNTESTED_OR_UNMAPPED_REQ: {rid} ({src}) não está mapeado em nenhuma tarefa em tasks/*.yaml")

    for r, tids in req_to_tasks.items():
        if r not in defined_reqs:
            err(f"UNKNOWN_REQ_IN_TASK: {r} referenciado por {tids} não existe nas specs")

    compat_count, st, dv, ex, un, in_scope, impl, tested = validate_compat(defined_reqs)
    fm_count = validate_failure_modes(defined_reqs, tasks)
    links_checked = validate_markdown_links()

    print("=== Stratum Traceability & Integrity Report ===")
    print(f"Requirements (REQ-*):      {len(defined_reqs)}")
    print(f"Tasks & Epics:             {len(tasks)}")
    print(f"Compat Matrix Total:       {compat_count} (unsupported={un})")
    print(f"  Meta (No Escopo):        {in_scope} (strict={st}, divergence={dv}, extension={ex})")
    print(f"  Implementado:            {impl}/{in_scope}")
    print(f"  Comprovado por Teste:    {tested}/{in_scope} ({(100.0*tested/in_scope) if in_scope else 100.0:.1f}%)")
    print(f"Failure Modes (FM-*):      {fm_count}")
    print(f"Markdown Links Checked:    {links_checked}")
    print(f"Errors Found:              {len(errors)}")
    if errors:
        print("\n--- ERRORS ---")
        for e in errors:
            print("  [FAIL]", e)
        sys.exit(1)
    print("\nSTATUS: PASS (0 errors)")


def _run_b1_post():
    errs = _check_test_refs_exist(REPO_ROOT, os.path.join(REPO_ROOT, "docs", "compat"))
    if errs:
        print("B1 test_ref check FAILED:")
        for e in errs:
            print("  [FAIL]", e)
        sys.exit(1)
    print("B1 test_ref existence check: PASS")

if __name__ == "__main__":
    main()
    _run_b1_post()
