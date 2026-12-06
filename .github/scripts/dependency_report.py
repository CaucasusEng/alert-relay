#!/usr/bin/env python3
"""Writes a Markdown report of outdated dependencies and pinned tools.

Only package metadata is read (go list, npm outdated, the Go module proxy); no
third-party code is built or run. Usage:

    dependency_report.py REPORT.md [VULN_OUTPUT.txt]

It prints "outdated=true" or "outdated=false" on stdout, for $GITHUB_OUTPUT.
"""
import json
import re
import shutil
import subprocess
import sys
from datetime import datetime, timezone
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]

# Modules that stay on their current version on purpose, with the reason.
HELD = {
    "github.com/go-viper/mapstructure/v2": "v2.5.0 prefixes unknown-key errors with the struct name, which breaks the strict config error text.",
}
# Updated by .github/workflows/whatsmeow-bump.yml instead of Dependabot.
WHATSMEOW = "go.mau.fi/whatsmeow"


def run(cmd, cwd=ROOT, check=True):
    """Runs a command and returns its stdout; a failing command raises unless check is false."""
    exe = shutil.which(cmd[0])
    if exe is None:
        raise RuntimeError(f"{cmd[0]} is not installed")
    res = subprocess.run([exe, *cmd[1:]], cwd=cwd, capture_output=True, text=True, check=False)
    if check and res.returncode != 0:
        raise RuntimeError(f"{' '.join(cmd)} failed: {res.stderr.strip()[:300]}")
    return res.stdout


def json_stream(text):
    """Yields every JSON value of a concatenated JSON stream, as printed by go list -json."""
    dec = json.JSONDecoder()
    i = 0
    while i < len(text):
        while i < len(text) and text[i].isspace():
            i += 1
        if i >= len(text):
            return
        obj, i = dec.raw_decode(text, i)
        yield obj


def table(header, rows):
    """Renders a Markdown table."""
    out = ["| " + " | ".join(header) + " |", "|" + "---|" * len(header)]
    out += ["| " + " | ".join(r) + " |" for r in rows]
    return "\n".join(out)


def go_modules():
    """Returns (outdated, held, whatsmeow) rows for the direct Go dependencies."""
    outdated, held, wm = [], [], []
    for m in json_stream(run(["go", "list", "-m", "-u", "-json", "all"])):
        upd = m.get("Update")
        if not upd or m.get("Main") or m.get("Indirect"):
            continue
        row = [f"`{m['Path']}`", m.get("Version", ""), upd["Version"]]
        if m["Path"] == WHATSMEOW:
            wm.append(row)
        elif m["Path"] in HELD:
            held.append(row + [HELD[m["Path"]]])
        else:
            outdated.append(row)
    return sorted(outdated), held, wm


def latest(path):
    """Returns the newest release of a Go module from the module proxy, or '' if it cannot be read."""
    try:
        return json.loads(run(["go", "list", "-m", "-json", f"{path}@latest"]))["Version"]
    except (RuntimeError, KeyError, json.JSONDecodeError):
        return ""


def pinned_tools():
    """Returns rows for the tool versions pinned in the Makefile and the asset generator."""
    mk = (ROOT / "Makefile").read_text(encoding="utf-8")
    gen = (ROOT / "internal/httpapi/web/gen/main.go").read_text(encoding="utf-8")

    def pin(pattern, text):
        m = re.search(pattern, text)
        return m.group(1) if m else ""

    tools = [
        ("golangci-lint", "github.com/golangci/golangci-lint/v2", "v" + pin(r"GOLANGCI_LINT_VERSION\s*:=\s*(\S+)", mk).lstrip("v")),
        ("govulncheck", "golang.org/x/vuln", pin(r"GOVULNCHECK_VERSION\s*:=\s*(\S+)", mk)),
        ("gosec", "github.com/securego/gosec/v2", pin(r"GOSEC_VERSION\s*:=\s*(\S+)", mk)),
        ("minify (asset build)", "github.com/tdewolff/minify/v2", pin(r'minifyVersion\s*=\s*"([^"]+)"', gen)),
    ]
    rows = []
    for name, path, cur in tools:
        new = latest(path)
        if cur and new and new != cur:
            rows.append([f"`{name}`", cur, new])
    return rows


def npm_tools():
    """Returns rows for the npm dev tools of tools/web that have a newer version."""
    out = run(["npm", "outdated", "--json"], cwd=ROOT / "tools/web", check=False).strip()
    if not out:
        return []
    data = json.loads(out)
    return sorted([f"`{n}`", v.get("current", "?"), v.get("latest", "?")] for n, v in data.items())


def main():
    """Builds the report, writes it to the given file and prints the outdated flag."""
    report_path = Path(sys.argv[1])
    vuln_path = Path(sys.argv[2]) if len(sys.argv) > 2 else None

    outdated, held, wm = go_modules()
    tools = pinned_tools()
    npm = npm_tools()
    vuln = vuln_path.read_text(encoding="utf-8").strip() if vuln_path and vuln_path.exists() else ""
    has_vuln = bool(vuln) and "No vulnerabilities found" not in vuln

    lines = [
        "# Monthly dependency report",
        "",
        f"Generated {datetime.now(timezone.utc).strftime('%Y-%m-%d')} by `.github/workflows/dependency-check.yml`. "
        "Nothing here was changed: update what you want, run `make check`, and close this issue when done.",
        "",
    ]
    if outdated:
        lines += ["## Go modules with a newer version", "", table(["Module", "Current", "Latest"], outdated), ""]
    if wm:
        lines += ["## WhatsApp library", "", table(["Module", "Current", "Latest"], wm),
                  "", "A weekly job (`whatsmeow-bump.yml`) opens a pull request for this one.", ""]
    if tools:
        lines += ["## Pinned tools", "", table(["Tool", "Pinned", "Latest"], tools),
                  "", "The pins are in the `Makefile` and `internal/httpapi/web/gen/main.go`.", ""]
    if npm:
        lines += ["## Web tools (`tools/web`)", "", table(["Package", "Current", "Latest"], npm), ""]
    if has_vuln:
        lines += ["## Known vulnerabilities (govulncheck)", "", "```", vuln[-6000:], "```", ""]
    if held:
        lines += ["## Held back on purpose", "", table(["Module", "Current", "Latest", "Why"], held), ""]

    is_outdated = bool(outdated or wm or tools or npm or has_vuln)
    if not is_outdated:
        lines += ["Everything is up to date and govulncheck found nothing.", ""]
    report_path.write_text("\n".join(lines), encoding="utf-8")
    print(f"outdated={'true' if is_outdated else 'false'}")


if __name__ == "__main__":
    main()
