"""Writes world.json and expected.json for the Go ask and search tests from the Python reference.

Run from the repository root: python3 internal/search/searchtest/testdata/gen_fixture.py. The world is evals.replay.read_dated (80
dated calls, each learned the day after it took place); the expected answers are ask() on the rules path with
today fixed, and hybrid searches over the same world.
"""
import datetime as dt
import json
import pathlib

from ontosvc import store as S
from ontosvc.ask import ask, suggestions
from ontosvc.evals.replay import read_dated
from ontosvc.search.core import When
from ontosvc.search.query import run_search, _filters
from ontosvc.service import Service

TODAY = dt.date(2026, 12, 17)
OUT = pathlib.Path(__file__).parent

CASES = [
    ("which plan is juniper retail on", {}),
    ("Which plan was Juniper Retail on in March?", {}),
    ("How many seats did Juniper Retail have on 1 March 2026?", {}),
    ("What do we know about Juniper Retail?", {}),
    ("Who subscribes to Summit?", {}),
    ("What is the history of what Juniper Retail subscribes to?", {}),
    ("What did we learn in March?", {}),
    ("What did we believe on 1 April 2026 about Juniper Retail's plan?", {}),
    ("What did we believe last March about what Juniper Retail uses?", {}),
    ("What did we believe in 2025 about Juniper Retail?", {}),
    ("What changed about Juniper Retail since June 2026?", {}),
    ("How many accounts are on Summit?", {}),
    ("Which accounts have more than 500 seats?", {}),
    ("Does Juniper Retail use Custom Roles?", {}),
    ("list the plans", {}),
    ("who is the ceo of acme", {}),
    ("What do we know about Juniper?", {}),
    ("What do we know about Junipr Retail?", {}),
    ("Which plan is Juniper Retail on?", {}),
    ("Which plan was Juniper Retail on in March?", {"world": "now"}),
    ("Which plan was Juniper Retail on in March?", {"world": "2026-04-30"}),
    ("Which plan is Juniper Retail on?", {"valid_at": "2026-03-10"}),
    ("Which plan was Juniper Retail on in March?", {"valid_at": "2026-08-01"}),
    ("Which plan is Juniper Retail on?", {"known_at": "2026-04-01"}),
    ("Which plan is Juniper Retail on?", {"valid_at": "2026-03-10", "tx_at": "2026-04-01T00:00:00Z"}),
    ("Which accounts on Scale use Audit Log?", {}),
    ("What did we believe on 1 April 2026 about what Juniper Retail uses?", {}),
    ("summit plan pricing", {}),
]
SEARCHES = [
    ("juniper", None, "hybrid", {}),
    ("juniper retail", ["entities"], "hybrid", {}),
    ("junip", ["entities"], "lexical", {}),
    ("Junipr Retale", ["entities"], "vector", {}),
    ("summit", ["facts"], "hybrid", {}),
    ("seats", ["facts"], "lexical", {}),
    ("plan", ["schema"], "hybrid", {}),
    ("custom roles", ["chunks"], "hybrid", {}),
    ("audit log", ["documents"], "lexical", {}),
]


def clean(a):
    a = json.loads(json.dumps(a, default=str))
    a["stats"].pop("took_ms", None)
    a["stats"].pop("reads", None)
    a["stats"].pop("engine", None)
    return a


def main():
    svc = Service(S.Store("sqlite://"))
    read_dated(svc)
    st = svc.store
    world = {"today": TODAY.isoformat()}
    for t in ("entities", "assertions", "evidence", "mentions", "versions", "documents", "chunks", "review_tags"):
        world[t] = json.loads(json.dumps(st.raw_rows(S.md.tables[t]), default=str))
        for r in world[t]:
            r.pop("tenant", None)
            r.pop("namespace", None)
    from ontosvc.summaries import entity_summaries

    world["entity_summaries"] = json.loads(json.dumps(st.raw_rows(entity_summaries), default=str))
    for r in world["entity_summaries"]:
        r.pop("tenant", None)
        r.pop("namespace", None)
    o = st.ontology()
    world["classes"] = [{"id": c.id, "label": c.label, "aliases": list(c.aliases), "definition": c.definition, "parent": c.parent,
                         "status": c.status, "origin": c.origin, "locked": c.locked} for c in o.classes.values()]
    world["properties"] = [{"id": p.id, "label": p.label, "aliases": list(p.aliases), "definition": p.definition, "kind": p.kind,
                            "domain": p.domain, "range": p.range, "cardinality": p.cardinality, "status": p.status, "origin": p.origin,
                            "locked": p.locked} for p in o.properties.values()]
    world["ontology_version"] = o.version_str
    cases, seen = [], set()
    todo = list(CASES)
    sg = suggestions(svc)
    todo += [(x["q"], {}) for x in sg["questions"]]
    while todo:
        q, kw = todo.pop(0)
        key = (q, json.dumps(kw, sort_keys=True))
        if key in seen:
            continue
        seen.add(key)
        a = clean(ask(svc, q, today=TODAY, **kw))
        cases.append({"q": q, "kw": kw, "out": a})
        if not kw:
            todo += [(f, {}) for f in a["followups"]]
    first = next(c["out"] for c in cases if c["q"] == "Which plan is Juniper Retail on?" and not c["kw"])
    ctx = first["context"]
    for q in ("and in March?", "who is the ceo of acme"):
        kw = {"ctx_entities": ctx["entity_ids"], "ctx_properties": ctx["property_ids"]}
        cases.append({"q": q, "kw": kw, "out": clean(ask(svc, q, today=TODAY, **kw))})
    searches = []
    for q, kinds, mode, f in SEARCHES:
        r = run_search(svc, q, kinds, mode, 10, _filters(**f), When(), None, True)
        searches.append({"q": q, "kinds": kinds, "mode": mode, "filters": f,
                         "results": [{"kind": x["kind"], "id": x["id"], "label": x["label"], "score": x["score"], "ranks": x.get("ranks")}
                                     for x in r["results"]]})
    (OUT / "world.json").write_text(json.dumps(world, indent=0, sort_keys=True, ensure_ascii=False))
    (OUT / "expected.json").write_text(json.dumps({"today": TODAY.isoformat(), "suggestions": sg["questions"], "cases": cases,
                                                   "searches": searches}, indent=1, ensure_ascii=False))
    print(len(cases), "cases", len(searches), "searches")


if __name__ == "__main__":
    main()
