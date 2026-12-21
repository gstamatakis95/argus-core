"""Checks (default) or re-renders (``--write``) every diagram in docs/.

    python tools/diagrams.py           # check: what CI's docs job runs
    python tools/diagrams.py --write   # render every source to its .svg

Every diagram is an editable source under ``docs/diagrams/<doc>/`` with its rendered SVG
committed next to it, embedded in Markdown as ``[![alt](….svg)](….d2)`` so the picture
links to its source:

- ``NN-name.d2``: boxes and arrows, sequences, states, tables, drawn by D2 (pinned version
  below). Each source starts with ``...@../style``, the shared palette and classes.
- ``NN-name.chart.yaml``: a small data chart, drawn by ``tools/charts.py``.

The check fails when a tracked Markdown file has a Mermaid block, when ``d2`` is not the
pinned version, when a source does not compile or its committed SVG differs from a fresh
render, when an SVG has no source, when a source is linked from no Markdown file, or when
Markdown links a diagram file that does not exist. Renders are deterministic, so a byte
comparison is the staleness test. The d2 binary is ``$D2`` or ``d2`` on PATH; install it
from https://github.com/terrastruct/d2/releases/tag/v0.9.0 (the CI job checks its sha256).
"""

from __future__ import annotations

import os
import re
import subprocess
import sys
import tempfile
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))

import charts  # noqa: E402

D2_VERSION = "0.9.0"
# ELK lays out nested containers and routes edges between them more cleanly than dagre. Theme 0
# and 200 are only the base: docs/diagrams/style.d2 overrides both palettes. --scale=1 gives the
# SVG an intrinsic size so GitHub sizes it; --omit-version keeps renders identical across builds.
D2_FLAGS = ["--layout=elk", "--theme=0", "--dark-theme=200", "--pad=16", "--scale=1", "--omit-version"]

ROOT = Path(__file__).resolve().parent.parent
DIAGRAMS = ROOT / "docs" / "diagrams"
MERMAID = re.compile(r"^\s*(`{3,}|~{3,})\s*mermaid\b")
LINK = re.compile(r"\]\(([^)\s]+\.(?:d2|svg|chart\.yaml))\)")
INLINE_CODE = re.compile(r"(`+)[^`]*?\1")
ANSI = re.compile(r"\x1b\[[0-9;]*m")


def d2() -> str:
    """The d2 binary to run.

    Returns:
        ``$D2`` or ``d2``.
    """
    return os.environ.get("D2", "d2")


def rel(p: Path) -> str:
    """A path relative to the repository, for messages.

    Args:
        p: Any path inside the repository.

    Returns:
        The relative path.
    """
    return str(p.relative_to(ROOT))


def check_version() -> str | None:
    """Checks that the d2 binary is the pinned version.

    Returns:
        An error message, or None.
    """
    try:
        got = subprocess.run([d2(), "--version"], capture_output=True, text=True, check=False).stdout.strip()
    except OSError:
        got = ""
    if got == f"v{D2_VERSION}":
        return None
    return f"d2 {D2_VERSION} is required (found: {got or 'no d2'}); see the docstring of tools/diagrams.py"


def markdown_files() -> list[Path]:
    """Every Markdown file git tracks or would track.

    Returns:
        Absolute paths.
    """
    out = subprocess.run(["git", "ls-files", "-z", "--cached", "--others", "--exclude-standard", "--", "*.md"],
                         cwd=ROOT, capture_output=True, text=True, check=True).stdout
    return [ROOT / f for f in out.split("\0") if f and (ROOT / f).exists()]


def scan(md: Path) -> tuple[list[str], set[Path]]:
    """Finds Mermaid blocks and diagram links in one Markdown file.

    Args:
        md: The file.

    Returns:
        Errors, and the diagram files it links.
    """
    errors: list[str] = []
    links: set[Path] = set()
    for i, line in enumerate(md.read_text(encoding="utf-8").split("\n"), 1):
        if MERMAID.match(line):
            errors.append(f"{rel(md)}:{i}: Mermaid block; diagrams are D2 or chart files (tools/diagrams.py)")
        for m in LINK.finditer(INLINE_CODE.sub("", line)):
            if re.match(r"^[a-z]+:", m.group(1), re.I):
                continue
            target = (md.parent / m.group(1).split("#")[0]).resolve()
            if not target.exists():
                errors.append(f"{rel(md)}:{i}: links missing {m.group(1)}")
            links.add(target)
    return errors, links


def sources() -> list[Path]:
    """Every diagram source.

    Returns:
        ``.d2`` (except the shared style) and ``.chart.yaml`` files, sorted.
    """
    found = list(DIAGRAMS.rglob("*.d2")) + list(DIAGRAMS.rglob("*.chart.yaml"))
    return sorted(p for p in found if p.name != "style.d2")


def svg_of(src: Path) -> Path:
    """The rendered file of a source.

    Args:
        src: A source file.

    Returns:
        The ``.svg`` next to it.
    """
    name = src.name.removesuffix(".chart.yaml").removesuffix(".d2")
    return src.with_name(name + ".svg")


def render(src: Path, out: Path) -> str | None:
    """Renders one source.

    Args:
        src: A source file.
        out: Where to write the SVG.

    Returns:
        An error message, or None.
    """
    if src.name.endswith(".chart.yaml"):
        try:
            out.write_text(charts.render(src), encoding="utf-8")
        except Exception as e:  # noqa: BLE001 - any failure is reported as a broken chart
            return f"{rel(src)}: chart failed: {e}"
        return None
    r = subprocess.run([d2(), *D2_FLAGS, str(src), str(out)], cwd=ROOT, capture_output=True, text=True,
                       check=False)
    if r.returncode != 0:
        lines = [x for x in ANSI.sub("", r.stdout + r.stderr).split("\n") if x.strip()][:6]
        return f"{rel(src)}: d2 failed\n      " + "\n      ".join(lines)
    return None


def render_all(srcs: list[Path], write: bool) -> list[str]:
    """Renders sources over their SVGs, or into a scratch folder and compares.

    Args:
        srcs: Source files.
        write: Overwrite the committed SVGs instead of comparing.

    Returns:
        Errors.
    """
    errors: list[str] = []
    with tempfile.TemporaryDirectory(prefix="diagrams-") as tmp:
        for src in srcs:
            svg = svg_of(src)
            out = svg if write else Path(tmp) / rel(svg).replace("/", "__")
            err = render(src, out)
            if err:
                errors.append(err)
            elif not write and not svg.exists():
                errors.append(f"{rel(svg)}: missing; run python tools/diagrams.py --write")
            elif not write and out.read_bytes() != svg.read_bytes():
                errors.append(f"{rel(svg)}: stale; run python tools/diagrams.py --write")
    return errors


def check_pairs(srcs: list[Path], linked: set[Path]) -> list[str]:
    """Checks that every SVG has a source and every source is linked.

    Args:
        srcs: Source files.
        linked: Diagram files linked from Markdown.

    Returns:
        Errors.
    """
    errors = []
    rendered = {svg_of(s) for s in srcs}
    for svg in sorted(DIAGRAMS.rglob("*.svg")):
        if svg not in rendered:
            errors.append(f"{rel(svg)}: no source next to it")
    for s in srcs:
        if s not in linked:
            errors.append(f"{rel(s)}: linked from no Markdown file")
    return errors


def main(argv: list[str]) -> int:
    """Runs the check or the render.

    Args:
        argv: Command-line arguments.

    Returns:
        The exit code.
    """
    if any(a != "--write" for a in argv):
        print("usage: python tools/diagrams.py [--write]")
        return 2
    write = "--write" in argv
    errors: list[str] = []
    srcs = sources()
    need_d2 = any(s.suffix == ".d2" for s in srcs)
    v = check_version() if need_d2 else None
    if v:
        errors.append(v)
    elif write:
        errors += render_all(srcs, True)
    else:
        linked: set[Path] = set()
        docs = markdown_files()
        for md in docs:
            e, links = scan(md)
            errors += e
            linked |= links
        errors += check_pairs(srcs, linked)
        errors += render_all(srcs, False)
    for e in errors:
        print(f"FAIL  {e}")
    summary = f"{len(srcs)} diagrams" + ("" if write else ", every Markdown file") + f", d2 {D2_VERSION}"
    print(f"ok    {summary}" if not errors else f"{len(errors)} problem(s); {summary}")
    return 1 if errors else 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
