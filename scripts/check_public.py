#!/usr/bin/env python3
"""Check repository files (and optionally git history) for public-readiness leaks (A14)."""

import argparse
import re
import subprocess
import sys
import tempfile
from pathlib import Path

PATTERNS = [
    ("local_working_dir", re.compile(r"/working_dir/")),
    ("local_home_dir", re.compile(r"/home/[A-Za-z0-9._-]+(?:/|\b)")),
    ("local_macos_users_dir", re.compile(r"/Users/[A-Za-z0-9._-]+(?:/|\b)")),
    ("internal_tool_ref", re.compile(r"google:show_file")),
    ("prohibited_claim_zero_risk", re.compile(r"zero risco de licen[cç]a", re.IGNORECASE)),
    ("email_address", re.compile(r"\b[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}\b")),
    ("url_with_password", re.compile(r"\b[a-z][a-z0-9+.-]*://[^/\s:@]+:[^/\s@]+@[^\s]+", re.IGNORECASE)),
    ("secret_private_key", re.compile(r"-----BEGIN (?:RSA |EC |OPENSSH )?PRIVATE KEY-----")),
    ("secret_aws_key", re.compile(r"AKIA[0-9A-Z]{16}")),
    ("secret_github_token", re.compile(r"gh[pousr]_[A-Za-z0-9]{36,}")),
    ("secret_sk_key", re.compile(r"\bsk-[A-Za-z0-9_-]{20,}\b")),
    ("prohibited_term_clean_room", re.compile(r"clean[- ]?room", re.IGNORECASE)),
]

FORBIDDEN_FILENAMES = {
    ".env",
    "approvals.json",
}
FORBIDDEN_SUFFIXES = (".db", ".sqlite", ".sqlite3", ".db-wal", ".db-shm")

# Files that legitimately document policy rules or synthetic test fixtures.
ALLOW_CLEAN_ROOM_MENTION = {"AGENTS.md", "UPSTREAM.md", "scripts/check_public.py"}
ALLOW_TEST_FIXTURES = {
    "scripts/check_public.py",
    "pkg/secret/g1_1_repro_test.go",
    "pkg/secret/g1_2_repro_test.go",
    "pkg/secret/secret_test.go",
    "pkg/plan/approval_test.go",
    "pkg/plan/plan_test.go",
    "pkg/plan/g1_1_repro_test.go",
    "pkg/plan/g1_2_repro_test.go",
    "docs/gates/evidencias/G1.1/antes_falhas_go.txt",
    "docs/gates/evidencias/G1.2/antes_falhas.txt",
    ".github/workflows/ci.yml",
}
ALLOW_HOME_PATH = {
    "scripts/check_public.py",
    "docs/gates/evidencias/G1.2/antes_falhas.txt",
    "docs/gates/evidencias/G1.3/aceite_antes_ae99c39.txt",
    "docs/gates/evidencias/G1.3/aceite_depois_pg19.txt",
    "docs/gates/evidencias/G1.3/aceite_depois_pg15_go127.txt",
    "docs/gates/evidencias/G1.3/subagente_rodada_1.md",
    "docs/gates/evidencias/G1.3/subagente_rodada_2.md",
    "docs/gates/evidencias/G1.3/subagente_rodada_3.md",
    "docs/gates/evidencias/G1.3/subagente_rodada_4.md",
    "docs/gates/evidencias/G1.3/subagente_rodada_5.md",
    "docs/gates/evidencias/G1.3/subagente_rodada_6.md",
}
ALLOW_EMAIL = {
    "SECURITY.md",
    "docs/gates/evidencias/G1.1/relatorio_subagente_Q.md",
    "docs/gates/evidencias/G1.1/relatorio_subagente_T.md",
    "docs/gates/evidencias/G1.1/relatorio_subagente_P.md",
    "docs/gates/evidencias/G1.2/antes_falhas.txt",
    "scripts/check_public.py",
}

SKIP_DIRS = {".git", "bin", "vendor", "tmp", ".stratum"}
SKIP_EXTS = {".png", ".jpg", ".jpeg", ".gif", ".zip", ".tar", ".gz", ".bin", ".exe", ".sum"}


def check_text(rel_path: str, text: str) -> list[str]:
    findings: list[str] = []
    for lineno, line in enumerate(text.splitlines(), 1):
        for name, rx in PATTERNS:
            if name == "prohibited_term_clean_room" and rel_path in ALLOW_CLEAN_ROOM_MENTION:
                continue
            if name in ("local_working_dir", "local_home_dir", "local_macos_users_dir", "internal_tool_ref") and rel_path in ALLOW_HOME_PATH:
                continue
            if name == "url_with_password" and rel_path in ALLOW_TEST_FIXTURES:
                continue
            if name == "email_address" and (rel_path in ALLOW_EMAIL or "example.com" in line or "users.noreply" in line):
                continue
            if name == "email_address" and rel_path.endswith("_test.go"):
                continue
            if name in ("secret_sk_key", "url_with_password") and rel_path == "scripts/check_public.py":
                continue
            if name == "local_home_dir" and ("/home/user" in line or "/home/runner" in line):
                continue
            if rx.search(line):
                findings.append(f"{rel_path}:{lineno}: [{name}] {line.strip()[:120]}")
    return findings


def scan_worktree(root: Path) -> list[str]:
    findings: list[str] = []
    for p in sorted(root.rglob("*")):
        if not p.is_file():
            continue
        rel = p.relative_to(root).as_posix()
        parts = set(p.relative_to(root).parts)
        if parts & SKIP_DIRS:
            continue
        if p.name in FORBIDDEN_FILENAMES or p.name.endswith(FORBIDDEN_SUFFIXES):
            findings.append(f"{rel}: [forbidden_file] sensitive/database file present in repository")
            continue
        if p.suffix.lower() in SKIP_EXTS:
            continue
        if p.stat().st_size > 2 * 1024 * 1024:
            continue
        try:
            text = p.read_text(encoding="utf-8")
        except UnicodeDecodeError:
            continue
        findings.extend(check_text(rel, text))
    return findings


def scan_history(root: Path) -> list[str]:
    findings: list[str] = []
    proc = subprocess.run(
        ["git", "log", "-p", "--all", "--no-color"],
        cwd=root,
        capture_output=True,
        text=True,
        errors="replace",
        check=False,
    )
    if proc.returncode != 0:
        return [f"git log failed: {proc.stderr.strip()}"]
    current_file = "<history>"
    for line in proc.stdout.splitlines():
        if line.startswith("+++ b/"):
            current_file = line[6:]
            continue
        if not line.startswith("+") or line.startswith("+++"):
            continue
        content = line[1:]
        for name, rx in PATTERNS:
            if name == "prohibited_term_clean_room" and current_file in ALLOW_CLEAN_ROOM_MENTION:
                continue
            if name == "email_address" and (current_file in ALLOW_EMAIL or "example.com" in content):
                continue
            if name == "url_with_password" and current_file in ALLOW_TEST_FIXTURES:
                continue
            if rx.search(content):
                findings.append(f"history:{current_file}: [{name}] {content.strip()[:120]}")
    return findings


def self_test() -> int:
    with tempfile.TemporaryDirectory() as td:
        d = Path(td)
        (d / "leak.txt").write_text(
            "email=maria@empresa.com.br\n"
            "postgres://u:secretpass@db/app\n"
            "/Users/maria/proj\n"
            "/home/maria/proj\n"
            "sk-1234567890abcdef1234567890abcdef\n",
            encoding="utf-8",
        )
        (d / ".env").write_text("KEY=VAL\n", encoding="utf-8")
        (d / "prod.db").write_bytes(b"sqlite")
        found = scan_worktree(d)
        joined = "\n".join(found)
        for required in ("email_address", "url_with_password", "local_macos_users_dir", "local_home_dir", "secret_sk_key", "forbidden_file"):
            if required not in joined:
                print(f"SELF-TEST FAIL: missing detection for {required}\nGot:\n{joined}", file=sys.stderr)
                return 1
        if "prod.db" not in joined or ".env" not in joined:
            print(f"SELF-TEST FAIL: did not flag .env and prod.db\nGot:\n{joined}", file=sys.stderr)
            return 1
    print("SELF-TEST OK (detected email, URL password, /Users/maria, /home/maria, sk- key, .env, prod.db)")
    return 0


def main() -> int:
    parser = argparse.ArgumentParser(description="Check repo for public-readiness leaks.")
    parser.add_argument("--history", action="store_true", help="Also scan full git history (fails on findings).")
    parser.add_argument("--self-test", action="store_true", help="Run built-in self-test.")
    parser.add_argument("--root", default=".", help="Repository root.")
    args = parser.parse_args()

    if args.self_test:
        return self_test()

    root = Path(args.root).resolve()
    findings = scan_worktree(root)
    hist_findings: list[str] = []
    if args.history:
        hist_findings = scan_history(root)

    if findings:
        print(f"FAIL: {len(findings)} leak(s) found in working tree:", file=sys.stderr)
        for item in findings:
            print("  " + item, file=sys.stderr)
    if hist_findings:
        print(f"FAIL: {len(hist_findings)} finding(s) in git history:", file=sys.stderr)
        for item in hist_findings[:30]:
            print("  " + item, file=sys.stderr)
        if len(hist_findings) > 30:
            print(f"  ... ({len(hist_findings) - 30} more)", file=sys.stderr)

    if findings or hist_findings:
        return 1

    print("OK: working tree clean (no public-readiness leaks detected).")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
