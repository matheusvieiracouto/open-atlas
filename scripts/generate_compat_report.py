#!/usr/bin/env python3
"""Gera docs/compat/REPORT.md, docs/failure-modes/README.md e a seção de compatibilidade no README.md a partir dos YAMLs canônicos."""
import glob
import os
import re
import yaml

REPO_ROOT = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))

README_START_MARKER = "<!-- COMPAT_MATRIX_START -->"
README_END_MARKER = "<!-- COMPAT_MATRIX_END -->"

# Ordem lógica para exibição pública no README (núcleo ativo primeiro, provedores futuros depois).
README_MATRIX_ORDER = [
    "cli_config_lint.yaml",
    "sqlite.yaml",
    "postgres.yaml",
    "libsql.yaml",
    "turso.yaml",
    "d1.yaml",
]

ACTIVE_CORE_FILES = {
    "cli_config_lint.yaml",
    "sqlite.yaml",
    "postgres.yaml",
}


def progress_bar(pct: float, width: int = 12) -> str:
    clamped = max(0.0, min(100.0, pct))
    filled = int(round((clamped / 100.0) * width))
    return "█" * filled + "░" * (width - filled)


def status_badge(item: dict) -> str:
    if item.get("parity") == "unsupported":
        return "🚫 Fora de escopo"
    st = item.get("status", "planned")
    if st == "tested":
        return "✅ Suportado"
    if st == "implemented":
        return "🟡 Parcial"
    return "⬜ Planejado"


def parity_badge(parity: str) -> str:
    mapping = {
        "strict": "`strict`",
        "divergence": "`divergência`",
        "extension": "`extensão`",
        "unsupported": "`cloud/fora`",
    }
    return mapping.get(parity, f"`{parity}`")


def escape_md_cell(text: str) -> str:
    return str(text).replace("|", "\\|").replace("\n", " ").strip()


def load_matrices():
    yaml_files = sorted(glob.glob(os.path.join(REPO_ROOT, "docs", "compat", "*.yaml")))
    matrices = []
    for yf in yaml_files:
        with open(yf, "r", encoding="utf-8") as f:
            matrices.append((os.path.basename(yf), yaml.safe_load(f)))
    return matrices


def compute_stats(items: list) -> dict:
    total = len(items)
    strict = sum(1 for i in items if i["parity"] == "strict")
    div = sum(1 for i in items if i["parity"] == "divergence")
    ext = sum(1 for i in items if i["parity"] == "extension")
    unsup = sum(1 for i in items if i["parity"] == "unsupported")
    in_scope = strict + div + ext
    implemented = sum(
        1 for i in items
        if i["parity"] != "unsupported" and i.get("status") in ("implemented", "tested")
    )
    tested = sum(
        1 for i in items
        if i["parity"] != "unsupported" and i.get("status") == "tested"
    )
    partial = sum(
        1 for i in items
        if i["parity"] != "unsupported" and i.get("status") == "implemented"
    )
    planned = sum(
        1 for i in items
        if i["parity"] != "unsupported" and i.get("status") not in ("implemented", "tested")
    )
    pct = (100.0 * tested / in_scope) if in_scope else 100.0
    return {
        "total": total,
        "strict": strict,
        "div": div,
        "ext": ext,
        "unsup": unsup,
        "in_scope": in_scope,
        "implemented": implemented,
        "tested": tested,
        "partial": partial,
        "planned": planned,
        "pct": pct,
    }


def generate_compat_report(matrices):
    lines = [
        "# Relatório de Compatibilidade (GERADO AUTOMATICAMENTE)",
        "",
        "> **Fonte de verdade**: arquivos YAML em `docs/compat/*.yaml` (1 item atômico por linha).",
        "> **Auditoria de divergências**: [`DIVERGENCIAS.md`](DIVERGENCIAS.md) (apenas segurança e escopo mantidos como `divergence`; recursos aditivos são `extension`).",
        "> **Separação obrigatória**: `Meta (No Escopo)` é o alvo planejado; `Implementado` conta itens com código (`implemented` ou `tested`); `Comprovado por Teste` conta apenas itens com `status: tested` e `test_ref` verificável.",
        "> **Regra de 100%**: `100% = (itens no escopo com status: tested) / (Meta no escopo)`. Itens `unsupported` ficam fora do denominador.",
        "",
        "## Resumo por Matriz (Meta vs Implementado vs Comprovado)",
        "",
        "| Matriz | Arquivo | Total | Meta Strict | Meta Divergência | Meta Extensão | Não Suportado | Meta (No Escopo) | Implementado | Comprovado por Teste | % Comprovado |",
        "| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |",
    ]

    grand_total = grand_strict = grand_div = grand_ext = grand_unsup = 0
    grand_scope = grand_impl = grand_tested = 0

    for fname, data in matrices:
        st = compute_stats(data.get("items", []))
        grand_total += st["total"]
        grand_strict += st["strict"]
        grand_div += st["div"]
        grand_ext += st["ext"]
        grand_unsup += st["unsup"]
        grand_scope += st["in_scope"]
        grand_impl += st["implemented"]
        grand_tested += st["tested"]

        lines.append(
            f"| {data['matrix']} | [`{fname}`]({fname}) | {st['total']} | {st['strict']} | {st['div']} | {st['ext']} | {st['unsup']} | {st['in_scope']} | {st['implemented']} | {st['tested']} | {st['pct']:.1f}% |"
        )

    grand_pct = (100.0 * grand_tested / grand_scope) if grand_scope else 100.0
    lines.append(
        f"| **TOTAL** | — | **{grand_total}** | **{grand_strict}** | **{grand_div}** | **{grand_ext}** | **{grand_unsup}** | **{grand_scope}** | **{grand_impl}** | **{grand_tested}** | **{grand_pct:.1f}%** |"
    )
    lines.append("")

    for fname, data in matrices:
        lines.append(f"## {data['title']}")
        lines.append("")
        lines.append("| ID | Categoria | Item | Paridade | Gate | Requisito | Status | Teste | Observação |")
        lines.append("| --- | --- | --- | --- | --- | --- | --- | --- | --- |")
        for i in data.get("items", []):
            tref = i.get("test_ref", "—")
            if tref and tref != "—":
                tref = f"`{tref}`"
            lines.append(
                f"| `{i['id']}` | {i['category']} | {i['name']} | `{i['parity']}` | {i['gate']} | `{i['req']}` | `{i['status']}` | {tref} | {i['note']} |"
            )
        lines.append("")

    out_path = os.path.join(REPO_ROOT, "docs", "compat", "REPORT.md")
    with open(out_path, "w", encoding="utf-8", newline="\n") as f:
        f.write("\n".join(lines))
    return grand_total, grand_scope, grand_strict, grand_div, grand_ext, grand_unsup, grand_impl, grand_tested


def update_readme_compat_section(matrices):
    readme_path = os.path.join(REPO_ROOT, "README.md")
    if not os.path.exists(readme_path):
        return False

    with open(readme_path, "r", encoding="utf-8") as f:
        content = f.read()

    if README_START_MARKER not in content or README_END_MARKER not in content:
        return False

    by_name = {fname: data for fname, data in matrices}
    ordered = []
    for fname in README_MATRIX_ORDER:
        if fname in by_name:
            ordered.append((fname, by_name[fname]))
    for fname, data in matrices:
        if fname not in README_MATRIX_ORDER:
            ordered.append((fname, data))

    grand_tested = grand_partial = grand_planned = grand_unsup = grand_scope = 0
    core_tested = core_scope = 0

    summary_rows = []
    for fname, data in ordered:
        st = compute_stats(data.get("items", []))
        grand_tested += st["tested"]
        grand_partial += st["partial"]
        grand_planned += st["planned"]
        grand_unsup += st["unsup"]
        grand_scope += st["in_scope"]
        if fname in ACTIVE_CORE_FILES:
            core_tested += st["tested"]
            core_scope += st["in_scope"]

        bar = progress_bar(st["pct"], width=10)
        summary_rows.append(
            f"| [{data['matrix']}](docs/compat/{fname}) | `{bar}` **{st['pct']:.1f}%** | {st['tested']} | {st['partial']} | {st['planned']} | {st['unsup']} | {st['in_scope']} |"
        )

    grand_pct = (100.0 * grand_tested / grand_scope) if grand_scope else 100.0
    core_pct = (100.0 * core_tested / core_scope) if core_scope else 100.0

    summary_rows.append(
        f"| **TOTAL GERAL** | `{progress_bar(grand_pct, width=10)}` **{grand_pct:.1f}%** | **{grand_tested}** | **{grand_partial}** | **{grand_planned}** | **{grand_unsup}** | **{grand_scope}** |"
    )

    unsup_rows = []
    for fname, data in ordered:
        for item in data.get("items", []):
            if item.get("parity") == "unsupported":
                unsup_rows.append(
                    f"| `{item['id']}` | {escape_md_cell(data['matrix'])} | `{escape_md_cell(item['name'])}` | {escape_md_cell(item['note'])} |"
                )

    block = [
        README_START_MARKER,
        "<!-- Gerado automaticamente por scripts/generate_compat_report.py a partir de docs/compat/*.yaml. Não edite manualmente. -->",
        "",
        f"- **Cobertura Geral (No Escopo):** `{progress_bar(grand_pct, width=20)}` **{grand_tested}/{grand_scope} ({grand_pct:.1f}%)** comprovados por teste automatizado",
        f"- **Núcleo Ativo (CLI/Config/Lint + SQLite + PostgreSQL 15–19):** `{progress_bar(core_pct, width=20)}` **{core_tested}/{core_scope} ({core_pct:.1f}%)** comprovados por teste automatizado",
        f"- **Fora de Escopo (100% Local — Atlas Cloud):** **{grand_unsup}** itens rejeitados explicitamente (`login`, `logout`, `whoami`, `registry`, `schema/migrate push`, `atlas://`, `cloud {{}}`, `remote_dir`)",
        "",
        "| Área / Provedor | Cobertura Comprovada | ✅ Suportado | 🟡 Parcial | ⬜ Planejado | 🚫 Fora de Escopo | Meta (No Escopo) |",
        "| --- | --- | ---: | ---: | ---: | ---: | ---: |",
        *summary_rows,
        "",
        "> **Legenda:** `✅ Suportado` = implementado e comprovado por teste automatizado (`status: tested`) · `🟡 Parcial` = implementado sem cobertura completa de teste (`status: implemented`) · `⬜ Planejado` = no roadmap (`status: planned`) · `🚫 Fora de escopo` = Atlas Cloud / não aplicável (`parity: unsupported`).  ",
        "> **Paridade:** `strict` = comportamento idêntico ao Atlas CE · `divergência` = decisão intencional de segurança/local-only (ver [`docs/compat/DIVERGENCIAS.md`](docs/compat/DIVERGENCIAS.md)) · `extensão` = recurso exclusivo do Stratum. Relatório completo com `test_ref` em [`docs/compat/REPORT.md`](docs/compat/REPORT.md).",
        "",
        "### Itens Intencionalmente Fora de Escopo (com Justificativa)",
        "",
        "Estes itens **não entram no denominador da meta de 100%** por decisão arquitetural explícita (ferramenta 100% local, binário estático puro Go sem CGO, versões EOL descartadas ou limitações nativas do provedor):",
        "",
        "| ID | Área / Provedor | Recurso | Justificativa |",
        "| --- | --- | --- | --- |",
        *unsup_rows,
        "",
        "### Mapeamento Completo por Área (Expansível)",
        "",
    ]

    for fname, data in ordered:
        items = data.get("items", [])
        st = compute_stats(items)
        bar = progress_bar(st["pct"], width=10)
        scope_tag = "Núcleo ativo" if fname in ACTIVE_CORE_FILES else ("Provedor remoto ativo" if st["tested"] == st["in_scope"] and st["in_scope"] > 0 else "Provedor futuro")
        block.extend([
            "<details>",
            f"<summary><strong>{data['matrix']}</strong> ({scope_tag}) — <code>{bar}</code> <strong>{st['tested']}/{st['in_scope']} ({st['pct']:.1f}%)</strong> suportados · {st['planned']} planejados · {st['unsup']} fora de escopo</summary>",
            "",
            "| ID | Categoria | Recurso | Status | Paridade | Gate | Notas |",
            "| --- | --- | --- | --- | --- | --- | --- |",
        ])
        for item in items:
            block.append(
                f"| `{item['id']}` | {escape_md_cell(item['category'])} | {escape_md_cell(item['name'])} | {status_badge(item)} | {parity_badge(item['parity'])} | {escape_md_cell(item['gate'])} | {escape_md_cell(item['note'])} |"
            )
        block.extend([
            "",
            "</details>",
            "",
        ])

    block.append(README_END_MARKER)
    replacement = "\n".join(block)

    pattern = re.compile(
        re.escape(README_START_MARKER) + r".*?" + re.escape(README_END_MARKER),
        re.DOTALL,
    )
    new_content = pattern.sub(replacement, content, count=1)
    with open(readme_path, "w", encoding="utf-8", newline="\n") as f:
        f.write(new_content)
    return True


def generate_failure_modes_readme():
    fm_path = os.path.join(REPO_ROOT, "docs", "failure-modes", "failure-modes.yaml")
    with open(fm_path, "r", encoding="utf-8") as f:
        data = yaml.safe_load(f)

    lines = [
        "# Catálogo de Modos de Falha (GERADO AUTOMATICAMENTE)",
        "",
        "> **Fonte de verdade**: [`failure-modes.yaml`](failure-modes.yaml).",
        "",
        "| ID | Severidade | Modo de Falha | Requisito | Tarefa | Teste | Evidência |",
        "| --- | --- | --- | --- | --- | --- | --- |",
    ]
    for fm in data.get("failure_modes", []):
        ev = fm["evidence"]
        ev_link = f"[`{ev}`](../../{ev})"
        lines.append(
            f"| `{fm['id']}` | `{fm['severity']}` | {fm['title']} | `{fm['req']}` | `{fm['task']}` | `{fm['test']}` | {ev_link} |"
        )
    lines.append("")

    out_path = os.path.join(REPO_ROOT, "docs", "failure-modes", "README.md")
    with open(out_path, "w", encoding="utf-8", newline="\n") as f:
        f.write("\n".join(lines))
    return len(data.get("failure_modes", []))


if __name__ == "__main__":
    matrices = load_matrices()
    gt, gs, gst, gd, ge, gu, gi, gts = generate_compat_report(matrices)
    readme_updated = update_readme_compat_section(matrices)
    fm_cnt = generate_failure_modes_readme()
    print(
        f"Generated docs/compat/REPORT.md: total={gt} | "
        f"meta_in_scope={gs} (strict={gst}, divergence={gd}, extension={ge}; unsupported={gu}) | "
        f"implemented={gi} | tested={gts}"
    )
    print(f"Updated README.md compatibility section: {readme_updated}")
    print(f"Generated docs/failure-modes/README.md: failure_modes={fm_cnt}")
