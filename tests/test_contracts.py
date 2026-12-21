"""Interfaces I3, I5 and I6 of docs/24: the UI's HTTP contract, the agent tools and the configuration, as checked-in
snapshots. A test fails when the code no longer matches them; `ONTOSVC_UPDATE_CONTRACTS=1 pytest core/tests/test_contracts.py`
rewrites them after an intended change, and the diff shows up in review."""
from __future__ import annotations

import json
import os
import re
from pathlib import Path

from ontosvc import store as S
from ontosvc.agent_tools import build_registry
from ontosvc.backends.heuristic import HeuristicBackend
from ontosvc.config import Settings
from ontosvc.lab.http import create_app
from ontosvc.service import Service

ROOT = Path(__file__).resolve().parents[2]
CONTRACTS = ROOT / "contracts"
UPDATE = os.environ.get("ONTOSVC_UPDATE_CONTRACTS") == "1"


def _svc() -> Service:
    return Service(S.Store("sqlite://"), HeuristicBackend(), Settings(database_url="sqlite://"))


def _check(name: str, data: object) -> None:
    path = CONTRACTS / name
    text = json.dumps(data, indent=1, sort_keys=True, default=str) + "\n"
    if UPDATE or not path.exists():
        path.write_text(text, encoding="utf-8")
    assert path.read_text(encoding="utf-8") == text, f"{name} is out of date: run ONTOSVC_UPDATE_CONTRACTS=1 pytest {__file__}"


def test_ui_api_matches_its_openapi_contract():
    spec = create_app(_svc()).openapi()
    spec.get("info", {}).pop("version", None)
    _check("ui-api.openapi.json", spec)


def test_agent_tools_match_their_snapshot():
    _check("agent-tools.json", build_registry(_svc()).schemas())


def test_every_setting_read_in_code_is_documented():
    """I6: every ONTOSVC_* variable the code reads appears in docs/configuration.md."""
    used = set()
    for f in (ROOT / "core" / "src").rglob("*.py"):
        used |= set(re.findall(r"""["'](ONTOSVC_[A-Z0-9_]+)["']""", f.read_text(encoding="utf-8")))
    for f in (ROOT / "platform" / "src").rglob("*.py"):
        used |= set(re.findall(r"""["'](ONTOSVC_[A-Z0-9_]+|ARGUS_[A-Z0-9_]+)["']""", f.read_text(encoding="utf-8")))
    doc = (ROOT / "docs" / "configuration.md").read_text(encoding="utf-8")
    missing = sorted(v for v in used if f"`{v}`" not in doc)
    assert not missing, f"undocumented settings: {missing}"
