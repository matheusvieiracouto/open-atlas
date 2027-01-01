#!/usr/bin/env python3
"""Linter de allowlist para t.Skip / t.Skipf / t.SkipNow em testes Go.
Falha se qualquer chamada de skip em pkg/ ou cmd/ não referenciar um código
aprovado SKIP-* documentado em docs/specs/testes.md.
"""
import os
import re
import sys

REPO_ROOT = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
APPROVED_CODES = {
    "SKIP-PG-UNAVAILABLE",     # apenas local; no CI ausência de PG é FALHA
    "SKIP-NO-DOCKER",
    "SKIP-WIN-UNIXSOCK",
    "SKIP-WIN-SYMLINK-PRIV",
    "SKIP-WIN-POSIX-MODE",
    "SKIP-UNIX-WINACL",
    "SKIP-REMOTE-CREDS",
    "SKIP-ATLAS-CE-MISSING",
}

SKIP_RE = re.compile(r"\bt\.(Skip|Skipf|SkipNow)\s*\(")
CODE_RE = re.compile(r"\b(SKIP-[A-Z0-9-]+)\b")


def main():
    violations = []
    checked_files = 0
    found_skips = 0

    for base in ("pkg", "cmd"):
        root_dir = os.path.join(REPO_ROOT, base)
        if not os.path.isdir(root_dir):
            continue
        for root, _, files in os.walk(root_dir):
            for fn in sorted(files):
                if not fn.endswith("_test.go"):
                    continue
                checked_files += 1
                full = os.path.join(root, fn)
                rel = os.path.relpath(full, REPO_ROOT)
                with open(full, "r", encoding="utf-8") as f:
                    lines = f.readlines()
                for idx, line in enumerate(lines, 1):
                    if SKIP_RE.search(line):
                        found_skips += 1
                        window = line + (lines[idx - 2] if idx >= 2 else "")
                        codes = CODE_RE.findall(window)
                        if not codes:
                            violations.append(
                                f"{rel}:{idx}: t.Skip sem código de allowlist aprovado ({sorted(APPROVED_CODES)})"
                            )
                        else:
                            unknown = [c for c in codes if c not in APPROVED_CODES]
                            if unknown:
                                violations.append(
                                    f"{rel}:{idx}: código(s) de skip não aprovado(s): {unknown}"
                                )
                            if os.environ.get("STRATUM_CI_REQUIRE_PG") == "1" and "SKIP-PG-UNAVAILABLE" in codes:
                                violations.append(f"{rel}:{idx}: SKIP-PG-UNAVAILABLE é proibido no CI com STRATUM_CI_REQUIRE_PG=1")

    print(f"Skip Allowlist Check: files={checked_files}, skips_found={found_skips}, violations={len(violations)}")
    if violations:
        for v in violations:
            print("  [FAIL]", v)
        sys.exit(1)
    print("STATUS: PASS")


if __name__ == "__main__":
    main()
