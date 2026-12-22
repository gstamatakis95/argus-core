"""Language-neutral conformance cases: golden HTTP exchanges that every implementation of a domain must reproduce.

Each domain has `contracts/conformance/<domain>/cases.json`: an ordered list of steps run against ONE fresh, empty
instance. A step is a request (method, path, query, JSON body) and the expected response (status, media type, body).
The Python lab is the reference: `--record` runs the steps against it and writes the expectations. Any other
implementation (the Go gateway) is checked with `--base-url`:

    python tools/conformance.py                                  # every domain, in process, against the Python lab
    python tools/conformance.py --record                         # rewrite the expectations from the Python lab
    python tools/conformance.py --base-url http://127.0.0.1:8080 --domain registry   # any running implementation

Normalisation, applied to both sides before comparing (contracts/conformance/README.md):
- generated ids (`<3 letters>_<16 hex>`, e.g. `cha_e12a52d233cc4564`) become `<id:N>`, numbered by first appearance
  in the whole run, so two implementations match if they hand out ids in the same places;
- RFC 3339 timestamps become `<ts>`, and the day a mapping set was exported (`mapping_date: "2026-12-21"`) `<date>`;
- a step may `capture` values from its response (`{"cs": "changeset_id"}`, a dotted path, list indexes allowed) and
  later steps use them as `{{cs}}` in path, query or body.
"""

from __future__ import annotations

import argparse
import json
import re
import sys
from pathlib import Path
from typing import Any, Callable

ROOT = Path(__file__).resolve().parents[1]
CASES = ROOT / "contracts" / "conformance"
ID = re.compile(r"\b[a-z]{3}_[0-9a-f]{16}\b")
TS = re.compile(r"\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:\d{2})?")
DAY = re.compile(r'(?<=mapping_date: ")\d{4}-\d{2}-\d{2}(?=")')

Send = Callable[[str, str, dict[str, Any] | None, Any], tuple[int, str, str]]


class Normaliser:
    """Stable placeholders for generated ids across one run."""

    def __init__(self) -> None:
        self.ids: dict[str, str] = {}

    def text(self, s: str) -> str:
        timeless = DAY.sub("<date>", TS.sub("<ts>", s))
        return ID.sub(lambda m: self.ids.setdefault(m.group(0), f"<id:{len(self.ids) + 1}>"), timeless)

    def value(self, v: Any) -> Any:
        if isinstance(v, str):
            return self.text(v)
        if isinstance(v, list):
            return [self.value(x) for x in v]
        if isinstance(v, dict):
            return {self.text(k): self.value(x) for k, x in v.items()}
        return v


def _pick(obj: Any, path: str) -> Any:
    for part in path.split("."):
        obj = obj[int(part)] if isinstance(obj, list) else obj[part]
    return obj


def _fill(v: Any, vars_: dict[str, Any]) -> Any:
    if isinstance(v, str):
        return re.sub(r"\{\{(\w+)\}\}", lambda m: str(vars_[m.group(1)]), v)
    if isinstance(v, list):
        return [_fill(x, vars_) for x in v]
    if isinstance(v, dict):
        return {k: _fill(x, vars_) for k, x in v.items()}
    return v


def run(steps: list[dict[str, Any]], send: Send, record: bool = False) -> list[str]:
    """Run the steps in order; return the failures (or, with record, fill in each step's `expect`)."""
    norm, vars_, failures = Normaliser(), {}, []
    for s in steps:
        status, media, raw = send(s["method"], _fill(s["path"], vars_), _fill(s.get("query"), vars_), _fill(s.get("json"), vars_))
        try:
            body: Any = json.loads(raw)
            kind = "json"
        except ValueError:
            body, kind = raw, "text"
        for name, path in s.get("capture", {}).items():
            vars_[name] = _pick(body, path)
        got = {"status": status, "media_type": media.split(";")[0].strip(), kind: norm.value(body)}
        if record:
            s["expect"] = got
        elif got != s.get("expect"):
            exp = s.get("expect") or {}
            for k in sorted(set(got) | set(exp)):
                if got.get(k) != exp.get(k):
                    failures.append(f"{s['name']}: {k} differs\n  expected {json.dumps(exp.get(k))[:400]}\n  got      {json.dumps(got.get(k))[:400]}")
    return failures


def http_sender(base_url: str, token: str | None = None) -> Send:
    """A sender for any running implementation."""
    import httpx

    client = httpx.Client(base_url=base_url.rstrip("/"), timeout=30, headers={"authorization": f"Bearer {token}"} if token else {})

    def send(method: str, path: str, query: dict[str, Any] | None, body: Any) -> tuple[int, str, str]:
        r = client.request(method, path, params=query, json=body)
        return r.status_code, r.headers.get("content-type", ""), r.text

    return send


def lab_sender() -> Send:
    """The reference: a fresh Python lab in process (empty SQLite store, heuristic backend, no model calls)."""
    from fastapi.testclient import TestClient

    from ontosvc.backends.heuristic import HeuristicBackend
    from ontosvc.config import Settings
    from ontosvc.lab.http import create_app
    from ontosvc.service import Service
    from ontosvc.store import Store

    client = TestClient(create_app(Service(Store(), HeuristicBackend(), Settings(database_url="sqlite://"))))

    def send(method: str, path: str, query: dict[str, Any] | None, body: Any) -> tuple[int, str, str]:
        r = client.request(method, path, params=query, json=body)
        return r.status_code, r.headers.get("content-type", ""), r.text

    return send


def domains() -> list[str]:
    return sorted(p.parent.name for p in CASES.glob("*/cases.json"))


def main(argv: list[str]) -> int:
    ap = argparse.ArgumentParser(description=__doc__.split("\n\n")[0])
    ap.add_argument("--domain", action="append", help="domain(s) to run (default: all)")
    ap.add_argument("--base-url", help="check a running implementation instead of the in-process Python lab")
    ap.add_argument("--token", help="bearer token for --base-url")
    ap.add_argument("--record", action="store_true", help="write the expectations from the Python lab")
    a = ap.parse_args(argv)
    if a.record and a.base_url:
        ap.error("--record records from the Python lab, the reference; drop --base-url")
    bad = 0
    for d in a.domain or domains():
        path = CASES / d / "cases.json"
        doc = json.loads(path.read_text())
        send = http_sender(a.base_url, a.token) if a.base_url else lab_sender()
        failures = run(doc["steps"], send, record=a.record)
        if a.record:
            path.write_text(json.dumps(doc, indent=1, ensure_ascii=False) + "\n")
            print(f"recorded {d}: {len(doc['steps'])} steps")
            continue
        failed = {f.split(":", 1)[0] for f in failures}
        print(f"{'ok  ' if not failures else 'FAIL'} {d}: {len(doc['steps']) - len(failed)} of {len(doc['steps'])} steps match")
        for f in failures:
            print("  " + f)
        bad += bool(failures)
    return 1 if bad else 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
