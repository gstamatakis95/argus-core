"""The passes that run over the whole knowledge base after population, and their HTTP routes.

    population  ->  entity resolution  ->  contradiction handling  ->  entity summaries

Each pass is idempotent and reads the store as it finds it, so they can also be run on their own, in any order, at any
time (eventual consistency: a later run brings everything in line). None of them calls a model unless it is switched
to `model` mode in the environment:

    ONTOSVC_RESOLUTION     auto (merge strong pairs, suggest the rest) | suggest (never merge) | off
    ONTOSVC_CONTRADICTION  rules | model | off
    ONTOSVC_SUMMARIES      template | model | off
"""
from __future__ import annotations

import os
from typing import Any

from pydantic import BaseModel

from . import contradiction as C
from . import resolution as R
from . import store as S
from . import summaries as M


def modes() -> dict[str, str]:
    return {"resolution": os.environ.get("ONTOSVC_RESOLUTION", "auto"),
            "contradiction": os.environ.get("ONTOSVC_CONTRADICTION", "rules"),
            "summaries": os.environ.get("ONTOSVC_SUMMARIES", "template")}


def after_population(store: S.Store, backend: Any = None, only: list[str] | None = None) -> dict[str, Any]:
    """Run the passes in order. Returns one stats dict per pass."""
    m, out = modes(), {}
    todo = only or ["resolution", "contradiction", "summaries"]
    if "resolution" in todo and m["resolution"] != "off":
        out["resolution"] = R.Resolver(store, R.ResParams(auto_merge=m["resolution"] == "auto")).run()
    if "contradiction" in todo and m["contradiction"] != "off":
        out["contradiction"] = C.Contradictions(store, backend, m["contradiction"]).run()
    if "summaries" in todo and m["summaries"] != "off":
        out["summaries"] = M.Summaries(store, backend, m["summaries"]).refresh()
    return out


def describe_item(store: S.Store, item: dict[str, Any]) -> dict[str, Any]:
    """What the review queue shows for a `duplicate` or `contradiction` item."""
    p = item["payload"] or {}
    if item["kind"] == "duplicate":
        o = store.ontology()
        ents = [store.entity(i) for i in p.get("pair", [])]
        return {"pair": [{"id": e["id"], "name": e["name"], "aliases": e["aliases"], "class_id": e["class_id"],
                          "class": o.classes[e["class_id"]].label if e["class_id"] in o.classes else None}
                         for e in ents if e], "evidence": p.get("evidence", {}),
                "resolved": len({e["id"] for e in ents if e}) < 2}
    if item["kind"] == "contradiction":
        o = store.ontology()
        facts = []
        for aid in p.get("pair", []):
            a = store.get(S.assertions, aid)
            if a is None:
                continue
            s, ob = store.entity(a["subject_id"]), (store.entity(a["object_id"]) if a["object_id"] else None)
            pr = o.properties.get(a["property_id"])
            facts.append({"id": a["id"], "subject": s["name"] if s else None, "property": pr.label if pr else a["property_id"],
                          "object": ob["name"] if ob else (a["value_norm"] or a["value"]), "assertion_status": a["assertion_status"],
                          "valid_from": a["valid_from"], "valid_to": a["valid_to"], "locked": a["locked"],
                          "quotes": [e["quote"] for e in store.evidence_for(a["id"])[:2]]})
        return {"newer": facts[0] if facts else None, "older": facts[1] if len(facts) > 1 else None, "reason": p.get("reason"),
                "detail": p.get("detail"), "note": p.get("note"), "valid_to": p.get("valid_to")}
    return {}


class SummaryText(BaseModel):
    text: str
    reviewer: str = "reviewer"


class Who(BaseModel):
    reviewer: str = "reviewer"
