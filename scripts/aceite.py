#!/usr/bin/env python3
"""Runner oficial de `make aceite` para o Stratum (Parte A + Parte B / G2.1).

Registra GO_BIN, versão do Go, ACEITE_SEED e executa todas as suítes de aceite
(Parte A A1-A8, Parte B B1-B7, e módulo separado test/atlasoracle), agregando
falhas (nunca para na primeira) e falhando se qualquer `--- SKIP:` aparecer
nas suítes obrigatórias.
"""
import os
import re
import shutil
import subprocess
import sys

REPO_ROOT = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
SKIP_RE = re.compile(r"^\s*--- SKIP:", re.MULTILINE)


def run_suite(label, cmd, cwd, env, allow_skip=False):
    print(f"\n>>> [{label}] Running: {' '.join(cmd)} (cwd={os.path.relpath(cwd, REPO_ROOT)})")
    sys.stdout.flush()
    proc = subprocess.run(cmd, cwd=cwd, env=env, text=True, capture_output=True)
    if proc.stdout:
        sys.stdout.write(proc.stdout)
    if proc.stderr:
        sys.stderr.write(proc.stderr)
    sys.stdout.flush()
    sys.stderr.flush()

    failed = proc.returncode != 0
    skips = SKIP_RE.findall(proc.stdout or "")
    if skips and not allow_skip:
        print(f"ERROR: [{label}] detected {len(skips)} unexpected SKIP(s) in required suite!", file=sys.stderr)
        failed = True
    return not failed


def main():
    go_bin = os.environ.get("GO_BIN", "go")
    if not shutil.which(go_bin) and not os.path.isfile(go_bin):
        print(f"ERROR: go binary not found: {go_bin} (set GO_BIN)", file=sys.stderr)
        sys.exit(1)

    seed = os.environ.get("ACEITE_SEED", "20261229")
    env = os.environ.copy()
    env["ACEITE_SEED"] = seed

    ver = subprocess.check_output([go_bin, "version"], text=True).strip()
    pg_set = bool(env.get("STRATUM_TEST_PG_URL"))
    print("=== STRATUM MAKE ACEITE (PARTE A + PARTE B + ATLAS ORACLE) ===")
    print(f"GO_BIN={go_bin} ({ver})")
    print(f"ACEITE_SEED={seed}")
    print(f"STRATUM_TEST_PG_URL={'<set>' if pg_set else '<unset>'}")
    sys.stdout.flush()

    # When PG URL is unset, PG-only aceite tests legitimately skip; when set, zero skips allowed anywhere.
    suites = [
        ("Parte A + B1 (aceite)", [go_bin, "test", "-v", "-p", "1", "-count=1", "-timeout", "600s", "./pkg/aceite/..."], REPO_ROOT, not pg_set),
        ("Parte B2 + B6 (sqlite)", [go_bin, "test", "-v", "-count=1", "-run", "TestB2_|TestB6_", "./pkg/provider/sqlite"], REPO_ROOT, False),
        ("Parte B3-B5 + B7 + G2.1 Fixes (cli/hcl/config/loader/devdb)", [go_bin, "test", "-v", "-race", "-count=1", "-timeout", "300s",
         "./pkg/hclschema", "./pkg/config", "./pkg/loader", "./pkg/devdb", "./pkg/cli", "./pkg/clispec"], REPO_ROOT, False),
        ("Parte B4 Oracle (test/atlasoracle)", [go_bin, "test", "-v", "-race", "-count=1", "-timeout", "300s", "./..."], os.path.join(REPO_ROOT, "test", "atlasoracle"), False),
    ]

    failures = []
    for label, cmd, cwd, allow_skip in suites:
        ok = run_suite(label, cmd, cwd, env, allow_skip=allow_skip)
        if not ok:
            failures.append(label)

    if failures:
        print(f"\n=== STRATUM MAKE ACEITE: FAILED ({len(failures)} suite(s): {', '.join(failures)}) ===", file=sys.stderr)
        sys.exit(1)

    print("\n=== STRATUM MAKE ACEITE: ALL PASS ===")
    sys.exit(0)


if __name__ == "__main__":
    main()
