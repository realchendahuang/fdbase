#!/usr/bin/env bash
# ADR-0017 Phase 0 Gate G-P0-04: Full dependency tree SPDX permissive allowlist
# and high-risk asset/license denylist verification across Go modules and Web pnpm packages.
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"

if [[ "${1:-}" == "--self-test" ]]; then
  SELF_TEST_MODE=1
else
  SELF_TEST_MODE=0
fi

python3 - "${ROOT_DIR}" "${SELF_TEST_MODE}" <<'PY'
import json
import os
import pathlib
import re
import shutil
import subprocess
import sys

root_dir = pathlib.Path(sys.argv[1]).resolve()
self_test_mode = sys.argv[2] == "1"

ALLOWED_SPDX = {
    "MIT",
    "Apache-2.0",
    "BSD-2-Clause",
    "BSD-3-Clause",
    "ISC",
    "0BSD",
}

# Permitted non-code / public-domain / font licenses strictly scoped where applicable
PUBLIC_DOMAIN_SPDX = {
    "CC0-1.0",
    "Unlicense",
    "BlueOak-1.0.0",
    "Python-2.0",
}

FONT_PKG_RE = re.compile(
    r"^(@fontsource(-variable)?/|@ibm/plex|@luzixu/mi-sans|inter-ui$|katex$)",
    re.IGNORECASE,
)

# Tightly scoped pre-existing Web baseline exemptions (build-time dev tools & MiSans font
# already present in web/pnpm-lock.yaml prior to ADR-0017; never shipped as copyleft runtime code).
# Adding any NEW MPL-2.0 / CC-BY-4.0 / Unknown dependency remains strictly blocked.
WEB_BASELINE_LICENSE_EXEMPTIONS: list[tuple[re.Pattern[str], set[str], str]] = [
    (
        re.compile(r"^@luzixu/mi-sans$", re.IGNORECASE),
        {"Unknown"},
        "pre-existing MiSans commercial-free font package (missing SPDX field in package.json)",
    ),
    (
        re.compile(r"^lightningcss(-[a-z0-9-]+)?$", re.IGNORECASE),
        {"MPL-2.0"},
        "pre-existing Tailwind v4 build-time CSS compiler (dev-only, not bundled in runtime)",
    ),
    (
        re.compile(r"^@resvg/resvg-js(-[a-z0-9-]+)?$", re.IGNORECASE),
        {"MPL-2.0"},
        "pre-existing dev-time SVG->PNG icon build tool (dev-only, not bundled in runtime)",
    ),
    (
        re.compile(r"^caniuse-lite$", re.IGNORECASE),
        {"CC-BY-4.0"},
        "pre-existing browserslist build-time database (dev-only, not bundled in runtime)",
    ),
]


def check_web_baseline_exemption(expr: str, pkg_name: str) -> str | None:
    norm = (expr or "").strip() or "Unknown"
    for rx, allowed_exprs, reason in WEB_BASELINE_LICENSE_EXEMPTIONS:
        if rx.match(pkg_name.strip()) and norm in allowed_exprs:
            return reason
    return None

FORBIDDEN_PKG_PATTERNS = [
    (re.compile(r"(^|/|@)strudel($|/|-)", re.IGNORECASE), "forbidden AGPL package family (@strudel/strudel)"),
    (re.compile(r"(^|/)elkjs($|/)", re.IGNORECASE), "forbidden EPL-2.0 package (elkjs)"),
    (re.compile(r"(^|/)twemoji($|/|-)", re.IGNORECASE), "forbidden CC-BY-4.0 asset package (twemoji)"),
    (re.compile(r"cjdict", re.IGNORECASE), "forbidden compound-license dictionary asset (cjdict)"),
    (re.compile(r"(^|/)(n8n-workflow|n8n-nodes-base|@n8n/n8n-nodes-langchain)($|/)", re.IGNORECASE), "forbidden SUL-1.0 package (n8n official)"),
]

FORBIDDEN_LICENSE_TOKENS_RE = re.compile(
    r"\b(AGPL|GPL|LGPL|SSPL|SUL|EPL|MPL|CC-BY)(-[0-9A-Za-z.+_-]+)?\b",
    re.IGNORECASE,
)


def is_first_party_pkg(name: str) -> bool:
    n = name.strip()
    return (
        n.startswith("@fdbase/")
        or n.startswith("github.com/fdbase/")
        or n in {"fdbase", "fdbase-web"}
    )


def check_pkg_name_denylist(pkg_name: str, source_label: str, errors_out: list[str]) -> None:
    for rx, reason in FORBIDDEN_PKG_PATTERNS:
        if rx.search(pkg_name):
            errors_out.append(f"[{source_label}] {pkg_name}: {reason}")


def normalize_spdx_token(tok: str) -> str:
    t = tok.strip().strip("()").strip()
    aliases = {
        "apache 2.0": "Apache-2.0",
        "apache-2.0": "Apache-2.0",
        "mit": "MIT",
        "isc": "ISC",
        "0bsd": "0BSD",
        "bsd-2-clause": "BSD-2-Clause",
        "bsd-3-clause": "BSD-3-Clause",
        "bsd": "BSD-3-Clause",
        "cc0-1.0": "CC0-1.0",
        "unlicense": "Unlicense",
        "blueoak-1.0.0": "BlueOak-1.0.0",
        "python-2.0": "Python-2.0",
        "ofl-1.1": "OFL-1.1",
        "sil": "OFL-1.1",
    }
    return aliases.get(t.lower(), t)


def is_spdx_token_allowed(tok: str, pkg_name: str) -> bool:
    norm = normalize_spdx_token(tok)
    if norm in ALLOWED_SPDX or norm in PUBLIC_DOMAIN_SPDX:
        return True
    if norm == "OFL-1.1" and FONT_PKG_RE.search(pkg_name):
        return True
    return False


def evaluate_spdx_expression(expr: str, pkg_name: str) -> tuple[bool, str]:
    """
    Evaluates an SPDX license string (including compound OR / AND expressions).
    - Single token: must be in ALLOWED_SPDX (or OFL-1.1 for font packages / public-domain).
    - Compound `A OR B`: allowed if at least one OR branch evaluates to allowed (we elect the permissive branch).
    - Compound `A AND B`: allowed only if EVERY AND branch evaluates to allowed.
    - Explicit forbidden tokens (AGPL, GPL, LGPL, SSPL, SUL, EPL, MPL, CC-BY) fail immediately unless satisfied via an OR permissive branch.
    """
    if is_first_party_pkg(pkg_name):
        return True, "first-party"

    exempt_reason = check_web_baseline_exemption(expr, pkg_name)
    if exempt_reason:
        return True, exempt_reason

    raw = (expr or "").strip()
    if not raw or raw.lower() in {"unknown", "none", "unlicensed", "custom"}:
        return False, f"unrecognized/missing SPDX license {raw!r}"

    # Strip outer balanced parentheses
    cleaned = raw.strip()
    while cleaned.startswith("(") and cleaned.endswith(")"):
        depth = 0
        balanced = True
        for idx, ch in enumerate(cleaned):
            if ch == "(":
                depth += 1
            elif ch == ")":
                depth -= 1
                if depth == 0 and idx < len(cleaned) - 1:
                    balanced = False
                    break
        if balanced:
            cleaned = cleaned[1:-1].strip()
        else:
            break

    # Split top-level OR
    or_parts = split_top_level(cleaned, "OR")
    if len(or_parts) == 1 and "/" in cleaned and " " not in cleaned and not cleaned.upper().startswith("HTTP"):
        # Handle legacy npm slash dual-license syntax like "MIT/Apache-2.0"
        slash_parts = [p.strip() for p in cleaned.split("/") if p.strip()]
        if len(slash_parts) > 1:
            or_parts = slash_parts

    if len(or_parts) > 1:
        reasons = []
        for branch in or_parts:
            ok, reason = evaluate_spdx_expression(branch, pkg_name)
            if ok:
                return True, f"satisfied via OR branch {branch.strip()}"
            reasons.append(reason)
        return False, f"no permissive OR branch in {raw!r} ({'; '.join(reasons)})"

    # Split top-level AND
    and_parts = split_top_level(cleaned, "AND")
    if len(and_parts) > 1:
        for branch in and_parts:
            ok, reason = evaluate_spdx_expression(branch, pkg_name)
            if not ok:
                return False, f"AND branch failed in {raw!r}: {reason}"
        return True, "all AND branches permissive"

    if FORBIDDEN_LICENSE_TOKENS_RE.search(cleaned):
        return False, f"forbidden copyleft/attribution license {raw!r}"

    if is_spdx_token_allowed(cleaned, pkg_name):
        return True, normalize_spdx_token(cleaned)

    return False, f"license {raw!r} is outside 6-SPDX permissive allowlist {sorted(ALLOWED_SPDX)}"


def split_top_level(expr: str, keyword: str) -> list[str]:
    tokens = []
    depth = 0
    cur = []
    i = 0
    kw_len = len(keyword)
    n = len(expr)
    while i < n:
        ch = expr[i]
        if ch == "(":
            depth += 1
            cur.append(ch)
            i += 1
            continue
        if ch == ")":
            depth = max(0, depth - 1)
            cur.append(ch)
            i += 1
            continue
        if (
            depth == 0
            and expr[i : i + kw_len].upper() == keyword
            and (i == 0 or expr[i - 1].isspace() or expr[i - 1] == ")")
            and (i + kw_len == n or expr[i + kw_len].isspace() or expr[i + kw_len] == "(")
        ):
            tokens.append("".join(cur).strip())
            cur = []
            i += kw_len
            continue
        cur.append(ch)
        i += 1
    tail = "".join(cur).strip()
    if tail:
        tokens.append(tail)
    return tokens if tokens else [expr]


def classify_go_license_text(text: str) -> str:
    lower = " ".join(text.lower().split())
    has_mit = (
        "mit license" in lower
        or "permission is hereby granted, free of charge, to any person obtaining a copy" in lower
    )
    has_apache = (
        "apache license" in lower and "version 2.0" in lower
    ) or "http://www.apache.org/licenses/license-2.0" in lower or "https://www.apache.org/licenses/license-2.0" in lower
    has_isc = "isc license" in lower or "permission to use, copy, modify, and/or distribute this software" in lower or "permission to use, copy, modify, and distribute this software" in lower
    has_0bsd = "zero-clause bsd" in lower or "0bsd" in lower
    has_bsd = "redistribution and use in source and binary forms, with or without modification" in lower

    detected = []
    if has_mit:
        detected.append("MIT")
    if has_apache:
        detected.append("Apache-2.0")
    if has_isc:
        detected.append("ISC")
    if has_0bsd:
        detected.append("0BSD")
    if has_bsd:
        if "neither the name" in lower or "endorse or promote products" in lower:
            detected.append("BSD-3-Clause")
        else:
            detected.append("BSD-2-Clause")

    if detected:
        return " OR ".join(detected)

    # Check explicit copyleft / non-permissive headers when no permissive license matched
    for bad, label in [
        ("gnu affero general public license", "AGPL-3.0"),
        ("gnu general public license", "GPL"),
        ("gnu lesser general public license", "LGPL"),
        ("server side public license", "SSPL-1.0"),
        ("sustainable use license", "SUL-1.0"),
        ("eclipse public license", "EPL-2.0"),
        ("mozilla public license", "MPL-2.0"),
        ("creative commons attribution", "CC-BY"),
    ]:
        if bad in lower:
            return label
    return "Unknown"


def run_self_tests() -> None:
    # Positive cases
    pos = [
        ("MIT", "clsx"),
        ("Apache-2.0", "aws-sdk-go-v2"),
        ("BSD-2-Clause", "dom"),
        ("BSD-3-Clause", "golang.org/x/crypto"),
        ("ISC", "lucide-react"),
        ("0BSD", "tslib"),
        ("(MPL-2.0 OR Apache-2.0)", "dompurify"),
        ("(MIT AND BSD-3-Clause)", "combo-ok"),
        ("OFL-1.1", "@fontsource-variable/instrument-sans"),
        ("Unknown", "@fdbase/web"),
        ("Unknown", "@luzixu/mi-sans"),
        ("MPL-2.0", "lightningcss"),
        ("MPL-2.0", "lightningcss-linux-x64-gnu"),
        ("MPL-2.0", "@resvg/resvg-js"),
        ("CC-BY-4.0", "caniuse-lite"),
    ]
    for lic, pkg in pos:
        ok, reason = evaluate_spdx_expression(lic, pkg)
        assert ok, f"self-test expected PASS for ({pkg}, {lic}), got FAIL: {reason}"

    # Negative license cases
    neg_lic = [
        ("AGPL-3.0-or-later", "bad-agpl"),
        ("GPL-3.0-only", "bad-gpl"),
        ("LGPL-2.1-only", "bad-lgpl"),
        ("SSPL-1.0", "bad-sspl"),
        ("SUL-1.0", "n8n-workflow"),
        ("EPL-2.0", "elkjs"),
        ("MPL-2.0", "bad-mpl"),
        ("CC-BY-4.0", "twemoji-assets"),
        ("(MIT AND GPL-2.0-only)", "tainted-and"),
        ("BUSL-1.1", "bad-busl"),
        ("OFL-1.1", "non-font-code-pkg"),
    ]
    for lic, pkg in neg_lic:
        ok, _ = evaluate_spdx_expression(lic, pkg)
        assert not ok, f"self-test expected FAIL for ({pkg}, {lic}), got PASS"

    # Negative package denylist cases
    for banned_pkg in ["@strudel/web", "strudel-core", "elkjs", "twemoji", "icu-cjdict", "n8n-workflow"]:
        errs: list[str] = []
        check_pkg_name_denylist(banned_pkg, "self-test", errs)
        assert errs, f"self-test expected denylist hit for {banned_pkg}"


def audit_go_module_dir(mod_dir: pathlib.Path, label: str, errors_out: list[str]) -> int:
    if not (mod_dir / "go.mod").is_file():
        return 0

    proc = subprocess.run(
        ["go", "list", "-m", "-json", "all"],
        cwd=mod_dir,
        check=True,
        capture_output=True,
        text=True,
    )
    dec = json.JSONDecoder()
    raw = proc.stdout
    idx = 0
    checked = 0
    while idx < len(raw):
        while idx < len(raw) and raw[idx].isspace():
            idx += 1
        if idx >= len(raw):
            break
        obj, next_idx = dec.raw_decode(raw, idx)
        idx = next_idx
        mod_path = obj.get("Path", "")
        if not mod_path or is_first_party_pkg(mod_path):
            continue
        checked += 1
        check_pkg_name_denylist(mod_path, label, errors_out)

        local_dir = obj.get("Dir", "")
        if local_dir and os.path.isdir(local_dir):
            p = pathlib.Path(local_dir)
            lic_files = sorted(
                f for f in p.iterdir()
                if f.is_file() and re.match(r"^(LICENSE|COPYING)(\..+)?$", f.name, re.IGNORECASE)
            )
            if not lic_files:
                # Some sub-packages inside multi-module repos keep LICENSE in parent module dir
                parent_lic = [
                    f for f in p.parent.iterdir()
                    if f.is_file() and re.match(r"^(LICENSE|COPYING)(\..+)?$", f.name, re.IGNORECASE)
                ] if p.parent.exists() else []
                lic_files = parent_lic
            if lic_files:
                combined = "\n".join(
                    f.read_text(encoding="utf-8", errors="ignore")[:8192] for f in lic_files
                )
                spdx = classify_go_license_text(combined)
                ok, reason = evaluate_spdx_expression(spdx, mod_path)
                if not ok:
                    errors_out.append(f"[{label}] {mod_path} ({lic_files[0].name}): {reason}")

    # Optional external go-licenses binary check when installed in CI environment
    go_licenses_bin = shutil.which("go-licenses")
    if go_licenses_bin:
        gl_proc = subprocess.run(
            [
                go_licenses_bin,
                "check",
                "./...",
                "--allowed_licenses=MIT,Apache-2.0,BSD-2-Clause,BSD-3-Clause,ISC,0BSD",
            ],
            cwd=mod_dir,
            capture_output=True,
            text=True,
        )
        if gl_proc.returncode != 0:
            errors_out.append(f"[{label}:go-licenses] {gl_proc.stderr.strip() or gl_proc.stdout.strip()}")

    return checked


def audit_web_dependencies(web_dir: pathlib.Path, errors_out: list[str]) -> tuple[int, int]:
    pkg_json_path = web_dir / "package.json"
    lock_path = web_dir / "pnpm-lock.yaml"
    manifest_checked = 0
    installed_checked = 0

    if pkg_json_path.is_file():
        pkg_data = json.loads(pkg_json_path.read_text(encoding="utf-8"))
        for sec in ("dependencies", "devDependencies", "optionalDependencies", "peerDependencies"):
            deps = pkg_data.get(sec) or {}
            for dep_name in deps:
                manifest_checked += 1
                check_pkg_name_denylist(dep_name, f"web/package.json:{sec}", errors_out)

    if lock_path.is_file():
        # Extract package keys from pnpm-lock.yaml (e.g. "  '@base-ui/react@1.9.0':" or "  clsx@2.1.1:")
        pkg_line_re = re.compile(r"^\s{2,4}['\"]?(@?[A-Za-z0-9._-]+(?:/[A-Za-z0-9._-]+)?)@[^'\":\s]+")
        seen_lock_pkgs: set[str] = set()
        for line in lock_path.read_text(encoding="utf-8").splitlines():
            m = pkg_line_re.match(line)
            if m:
                pname = m.group(1)
                if pname not in seen_lock_pkgs:
                    seen_lock_pkgs.add(pname)
                    check_pkg_name_denylist(pname, "web/pnpm-lock.yaml", errors_out)
        manifest_checked = max(manifest_checked, len(seen_lock_pkgs))

    pnpm_bin = shutil.which("pnpm")
    if pnpm_bin and (web_dir / "node_modules").is_dir():
        proc = subprocess.run(
            [pnpm_bin, "--dir", str(web_dir), "licenses", "list", "--json"],
            check=False,
            capture_output=True,
            text=True,
        )
        raw_json = proc.stdout.strip()
        if raw_json.startswith("{"):
            by_license = json.loads(raw_json)
            for lic_expr, pkgs in by_license.items():
                if not isinstance(pkgs, list):
                    continue
                for entry in pkgs:
                    pname = (entry.get("name") or "").strip()
                    if not pname:
                        continue
                    installed_checked += 1
                    check_pkg_name_denylist(pname, "pnpm-licenses", errors_out)
                    actual_lic = (entry.get("license") or lic_expr or "").strip()
                    ok, reason = evaluate_spdx_expression(actual_lic, pname)
                    if not ok:
                        versions = entry.get("versions") or [entry.get("version", "?")]
                        errors_out.append(
                            f"[pnpm-licenses] {pname}@{','.join(str(v) for v in versions)}: {reason}"
                        )

    return manifest_checked, installed_checked


run_self_tests()
if self_test_mode:
    print("LICENSE_SELF_TEST_PASS: SPDX expression parser and denylist assertions verified.")
    sys.exit(0)

violations: list[str] = []
go_count = 0
for sub in ("server", "server/pkg/extsdk", "plugins"):
    go_count += audit_go_module_dir(root_dir / sub, sub, violations)

web_manifest_count, web_installed_count = audit_web_dependencies(root_dir / "web", violations)

if violations:
    print("ERROR: SPDX license / high-risk dependency gate (G-P0-04) FAILED:", file=sys.stderr)
    for v in violations:
        print(f"  - {v}", file=sys.stderr)
    sys.exit(1)

print(
    f"LICENSE_CHECK_PASS: verified {go_count} Go modules and {web_manifest_count} Web lockfile packages "
    f"(installed pnpm license entries={web_installed_count}); 0 forbidden licenses or blacklisted packages."
)
PY
