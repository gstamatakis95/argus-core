"""The core/platform boundary (argus-platform docs/24 section 3, interface I1), checked on the source without installing anything.

  1. core (ontosvc) never imports the platform (ontoplatform).
  2. Only the lab router (ontosvc.lab) imports web frameworks; domain modules stay free of FastAPI and Starlette.
  3. The platform imports only core's public modules.

Exit code 1 and one line per violation when any rule is broken.
"""
from __future__ import annotations

import ast
import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
CORE = ROOT / "src" / "ontosvc"
# argus-platform runs this file against its own package: python check_boundary.py <path to src/ontoplatform>
PLATFORM = Path(sys.argv[1]).resolve() if len(sys.argv) > 1 else ROOT / "missing"
WEB = ("fastapi", "starlette", "uvicorn")
PUBLIC = ("ontosvc.interfaces", "ontosvc.service", "ontosvc.agent_tools", "ontosvc.lab.http", "ontosvc.config", "ontosvc.store", "ontosvc.telemetry",
          "ontosvc.wiki", "ontosvc.testing", "ontosvc.cli")


def imports(path: Path, package: str) -> list[tuple[int, str]]:
    """Absolute module names imported by one file (relative imports resolved against its package)."""
    tree = ast.parse(path.read_text(encoding="utf-8"))
    out = []
    for n in ast.walk(tree):
        if isinstance(n, ast.Import):
            out += [(n.lineno, a.name) for a in n.names]
        elif isinstance(n, ast.ImportFrom):
            if n.level:
                base = package.split(".")[: len(package.split(".")) - n.level + 1]
                mod = ".".join(base + ([n.module] if n.module else []))
            else:
                mod = n.module or ""
            out.append((n.lineno, mod))
            out += [(n.lineno, f"{mod}.{a.name}") for a in n.names if not n.level and mod == "ontosvc"]
    return out


def package_of(path: Path, top: Path, name: str) -> str:
    rel = path.relative_to(top).with_suffix("")
    parts = [name, *rel.parts]
    return ".".join(parts if parts[-1] == "__init__" else parts[:-1]).removesuffix(".__init__")


def main() -> int:
    bad = []
    for f in sorted(CORE.rglob("*.py")):
        pkg = package_of(f, CORE, "ontosvc")
        lab = f.is_relative_to(CORE / "lab") or f.name == "cli.py"  # the lab router and the command line that serves it
        for line, mod in imports(f, pkg):
            if mod.split(".")[0] == "ontoplatform":
                bad.append(f"{f.relative_to(ROOT)}:{line}: core imports the platform ({mod})")
            if not lab and mod.split(".")[0] in WEB:
                bad.append(f"{f.relative_to(ROOT)}:{line}: domain module imports {mod}; routes belong in ontosvc/lab/http")
    for f in sorted(PLATFORM.rglob("*.py")) if PLATFORM.exists() else []:
        pkg = package_of(f, PLATFORM, "ontoplatform")
        for line, mod in imports(f, pkg):
            if mod.split(".")[0] == "ontosvc" and mod != "ontosvc" and not any(mod == p or mod.startswith(p + ".") for p in PUBLIC):
                bad.append(f"{f}:{line}: platform imports private core module {mod} (public: {', '.join(PUBLIC)})")
    for b in bad:
        print(b)
    print(f"boundary: {'FAILED, ' + str(len(bad)) + ' violation(s)' if bad else 'ok'}", file=sys.stderr)
    return 1 if bad else 0


if __name__ == "__main__":
    raise SystemExit(main())
