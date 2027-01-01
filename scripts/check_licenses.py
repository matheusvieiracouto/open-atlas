#!/usr/bin/env python3
"""Verify Go module dependencies and repository LICENSE file."""

import hashlib
import subprocess
import sys
from pathlib import Path

APACHE2_SHA256 = "cfc7749b96f63bd31c3c42b5c471bf756814053e847c10f3eb003417bc523d30"
ALLOWED_DEP_PREFIXES = (
    "github.com/google/go-cmp",
    "github.com/jackc/",
    "golang.org/x/",
    "modernc.org/",
    "github.com/dustin/go-humanize",
    "github.com/google/uuid",
    "github.com/mattn/go-isatty",
    "github.com/ncruces/go-strftime",
    "github.com/remyoudompheng/bigfft",
    "github.com/stretchr/",
    "github.com/rogpeppe/go-internal",
    "github.com/kr/",
    "gopkg.in/yaml.v3",
    "github.com/tetratelabs/wazero",
)


def main() -> int:
    root = Path(__file__).resolve().parent.parent
    lic = root / "LICENSE"
    if not lic.exists():
        print("FAIL: LICENSE file missing", file=sys.stderr)
        return 1
    sha = hashlib.sha256(lic.read_bytes()).hexdigest()
    if sha != APACHE2_SHA256:
        print(f"FAIL: LICENSE SHA-256 mismatch: got {sha}, want {APACHE2_SHA256}", file=sys.stderr)
        return 1

    for mod_dir in sorted({p.parent for p in root.rglob("go.mod")}):
        rel = mod_dir.relative_to(root).as_posix()
        proc = subprocess.run(
            ["go", "list", "-m", "all"],
            cwd=mod_dir,
            capture_output=True,
            text=True,
            check=False,
        )
        if proc.returncode != 0:
            print(f"WARN: go list -m all failed in {rel}: {proc.stderr.strip()}")
            continue
        for line in proc.stdout.splitlines()[1:]:
            mod = line.split()[0]
            if mod.startswith("stratum"):
                continue
            if not any(mod.startswith(p) for p in ALLOWED_DEP_PREFIXES):
                print(f"WARN: unreviewed dependency in {rel}: {mod}")
    print(f"OK: LICENSE matches Apache-2.0 ({sha[:12]}...)")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
