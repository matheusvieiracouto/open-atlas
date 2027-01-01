#!/usr/bin/env python3
"""Export a clean repository copy without .git and verify public readiness."""

import argparse
import shutil
import subprocess
import sys
from pathlib import Path

EXCLUDE_NAMES = {".git", ".stratum", "bin", "tmp", "__pycache__"}


def ignore_fn(_src: str, names: list[str]) -> set[str]:
    return {n for n in names if n in EXCLUDE_NAMES or n.endswith(".zip")}


def main() -> int:
    parser = argparse.ArgumentParser(description="Export clean repo without .git.")
    parser.add_argument("--out", required=True, help="Output directory (must not exist).")
    args = parser.parse_args()

    root = Path(__file__).resolve().parent.parent
    out = Path(args.out).resolve()
    if out.exists():
        print(f"FAIL: output path already exists: {out}", file=sys.stderr)
        return 1

    shutil.copytree(root, out, ignore=ignore_fn)
    print(f"Exported clean copy to {out}")

    for script in ("scripts/check_public.py", "scripts/check_licenses.py"):
        proc = subprocess.run([sys.executable, str(out / script)], cwd=out, check=False)
        if proc.returncode != 0:
            return proc.returncode

    print("OK: clean export verified.")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
