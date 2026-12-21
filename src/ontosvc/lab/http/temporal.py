"""Time-travel reads on every route, history, ranges and diffs."""
from __future__ import annotations

from typing import Any
from fastapi import APIRouter, FastAPI, HTTPException, Response
from ontosvc import bitemporal as bt
from ontosvc import store as S
from ontosvc.cascade import delete_document
from ontosvc.dedupe import find_duplicates, merge_duplicates
from ontosvc.service import Service
from ontosvc.temporal_views import Labels, SparqlIn, TimeTravel, ValidityIn, _version, plane, set_fact_validity, timeline


def install(app: FastAPI, svc: Service, dep: list[Any]) -> None:
    st = svc.store

    class _Log:
        """The version log as the read routes see it."""
        def __getattr__(self, name: str) -> Any:
            return getattr(st.temporal if name == "check" else svc.history(), name)

    T: Any = _Log()
    r = APIRouter(prefix="/temporal", dependencies=dep, tags=["temporal"])

    def guard(fn: Any, *a: Any, **kw: Any) -> Any:
        try:
            return fn(*a, **kw)
        except KeyError as e:
            raise HTTPException(404, f"not found: {e}") from e
        except ValueError as e:
            raise HTTPException(400, str(e)) from e

    def point() -> bt.Point:
        return S.current_view() or bt.Point()

    @r.get("/axes")
    def axes() -> dict[str, Any]:
        """Extent of both axes and the moments belief changed."""
        return {**T.axes(), "now": bt.today()}

    @r.get("/snapshot/{kind}")
    def snapshot(kind: str, limit: int = 1000, world: bool = True) -> dict[str, Any]:
        """Versions of `kind` believed at tx_at and true at valid_at (both from the query string; default now)."""
        p, lab = point(), Labels(st)
        vs = T.snapshot(kind, p.valid_at, p.tx_at, valid_filter=world)
        return {"kind": kind, "valid_at": p.valid_at, "tx_at": p.tx_at, "total": len(vs), "items": [_version(v, lab) for v in vs[:limit]]}

    @r.get("/history/{kind}/{id_}")
    def history(kind: str, id_: str) -> dict[str, Any]:
        """Every version of one thing: what we believed, from when to when, who changed it and why."""
        lab = Labels(st)
        vs = T.history({"fact": "assertions", "entity": "entities"}.get(kind, kind), id_)
        if not vs:
            raise HTTPException(404, "no versions")
        return {"kind": kind, "id": id_, "versions": [_version(v, lab) for v in vs]}

    @r.get("/range")
    def range_(kind: str | None = None, valid_from: str | None = None, valid_to: str | None = None,
               tx_from: str | None = None, tx_to: str | None = None, limit: int = 1000) -> dict[str, Any]:
        """Versions overlapping a valid-time range and a transaction-time range."""
        lab = Labels(st)
        vs = guard(lambda: T.range(kind, bt.norm_time(valid_from), bt.norm_time(valid_to), bt.norm_time(tx_from), bt.norm_time(tx_to), limit))
        return {"total": len(vs), "items": [_version(v, lab, data=False) for v in vs]}

    @r.get("/learned")
    def learned(tx_from: str | None = None, tx_to: str | None = None, kind: str | None = None, limit: int = 500) -> dict[str, Any]:
        """What was discovered, corrected or retired in a window of transaction time."""
        lab = Labels(st)
        vs = guard(lambda: T.learned(bt.norm_time(tx_from), bt.norm_time(tx_to), kind, limit))
        return {"total": len(vs), "items": [_version(v, lab, data=False) for v in vs]}

    @r.get("/diff")
    def diff(kind: str = "assertions", from_valid: str | None = None, from_tx: str | None = None,
             to_valid: str | None = None, to_tx: str | None = None) -> dict[str, Any]:
        """What differs between two points of the plane. Same tx, two valid times: how the world changed.
        Same valid time, two tx: what we learned or corrected about that moment."""
        lab = Labels(st)
        a, b = guard(bt.Point.of, from_valid, from_tx), guard(bt.Point.of, to_valid, to_tx)
        d = T.diff({"fact": "assertions", "entity": "entities"}.get(kind, kind), a, b)
        if kind in ("assertions", "fact"):  # a fact that is merged, retracted or rejected is not part of either world
            dead = ("merged", "retracted", "rejected")
            d["added"] = [v for v in d["added"] if v["data"].get("status") not in dead]
            d["removed"] = [v for v in d["removed"] if v["data"].get("status") not in dead]
        return {"kind": kind, "from": a.__dict__, "to": b.__dict__,
                "added": [_version(v, lab, data=False) for v in d["added"]],
                "removed": [_version(v, lab, data=False) for v in d["removed"]],
                "changed": [{**{k: c[k] for k in ("id", "fields", "author_kind", "author", "reason")},
                             "label": lab.describe({"fact": "assertions"}.get(kind, kind), c["data"])} for c in d["changed"]]}

    @r.get("/timeline/{entity_id}")
    def timeline_(entity_id: str) -> dict[str, Any]:
        return guard(timeline, st, entity_id, point().tx_at, svc.history())

    @r.get("/plane/{entity_id}/{property_id}")
    def plane_(entity_id: str, property_id: str) -> dict[str, Any]:
        return plane(st, entity_id, property_id, svc.history())

    @r.get("/check")
    def check() -> dict[str, Any]:
        """The structural invariants of the version log. Empty lists mean they hold."""
        bad = T.check([t for t in S.md.sorted_tables if st.versioned(t)])
        return {"ok": not any(bad.values()), "violations": {k: v[:50] for k, v in bad.items()}}

    @r.post("/facts/{fid}/validity")
    def fact_validity(fid: str, body: ValidityIn) -> dict[str, Any]:
        return guard(set_fact_validity, svc, fid, body)

    @r.post("/entities/{eid}/validity")
    def entity_validity(eid: str, body: ValidityIn) -> dict[str, Any]:
        """When the entity itself existed in the world."""
        e = st.entity(eid)
        if e is None:
            raise HTTPException(404, "no such entity")
        vf, vt = guard(bt.norm_time, body.valid_from), guard(bt.norm_time, body.valid_to)
        with st.acting("human", body.reviewer, body.reason or "valid interval set by hand"):
            st.update(S.entities, S.entities.c.id == e["id"], valid_from=vf, valid_to=vt, locked=True)
            st.set_tag("entity", e["id"], "REVIEWED", body.reviewer)
        return {"id": e["id"], "valid_from": vf, "valid_to": vt}

    @r.get("/duplicates")
    def duplicates() -> list[dict[str, Any]]:
        lab = Labels(st)
        return [{"survivor": lab.fact(g[0]), "duplicates": [lab.fact(x) for x in g[1:]]} for g in find_duplicates(st)]

    @r.post("/duplicates/merge")
    def merge_dupes(reviewer: str = "reviewer") -> dict[str, Any]:
        with st.acting("human", reviewer, "merge near-duplicate facts"):
            return merge_duplicates(st, reason="near-duplicate facts")

    @r.post("/sparql")
    def sparql(body: SparqlIn) -> dict[str, Any]:
        """Read-only SPARQL over the knowledge base at the viewed point. With `history`, every version of every
        fact is also present as an rdf:Statement carrying bt:validFrom, bt:validTo, bt:txFrom and bt:txTo."""
        from ontosvc.export import kb_graph, kb_history_graph

        if not body.query.lstrip().lower().startswith(("select", "prefix", "ask")):
            raise HTTPException(400, "only SELECT and ASK queries are allowed")
        g = kb_graph(st, st.ontology())
        if body.history:
            g += kb_history_graph(st)
        try:
            res = g.query(body.query)
        except Exception as e:
            raise HTTPException(400, str(e)[:400]) from e
        if res.type == "ASK":
            return {"ask": bool(res.askAnswer)}
        return {"vars": [str(v) for v in res.vars or []], "rows": [[None if x is None else str(x) for x in row] for row in list(res)[:1000]]}

    @r.get("/export")
    def export_history(format: str = "turtle") -> Response:
        """The whole bitemporal knowledge base as RDF: schema element versions and fact versions with both intervals."""
        from ontosvc.export import kb_history_graph, schema_history_graph

        g = schema_history_graph(st) + kb_history_graph(st)
        from ontosvc.export import instance_review

        instance_review(g, st)  # the review status of each fact, on its current version
        return Response(g.serialize(format="trig" if format == "trig" else "turtle"), media_type="text/turtle")

    @r.get("/query")
    def snapshot_query(valid_at: str = "2026-05-01", tx_at: str = "2026-06-05T00:00:00+00:00") -> dict[str, Any]:
        """How a snapshot is asked of the store: one row per version, two interval tests, compiled for the store's own SQL dialect."""
        import sqlalchemy as sa

        V = S.versions
        q = sa.select(V).where(V.c.kind == "assertions", bt._tx_clause(V, bt.norm_time(tx_at)), bt._valid_clause(V, bt.norm_time(valid_at) or "")).order_by(V.c.id, V.c.tx_from)
        dialect = getattr(getattr(st.db, "engine", None), "dialect", None)
        sql = str(q.compile(dialect=dialect, compile_kwargs={"literal_binds": True})) if dialect is not None else str(q)
        sample = T.range("assertions", limit=1)
        return {"query": sql, "example_version": sample[0] if sample else None, "store": st.db.describe()}

    app.include_router(r)

    @app.delete("/documents/{doc_id}", dependencies=dep, tags=["temporal"])
    def remove_document(doc_id: str, reviewer: str = "reviewer", purge: bool = False) -> dict[str, Any]:
        """Delete a source and cascade: its evidence and mentions leave current belief, facts with no other source
        are retracted, cut timelines are rejoined. History stays unless `purge` erases the stored text."""
        return guard(delete_document, st, doc_id, reviewer, "human", purge)

    app.add_middleware(TimeTravel, svc=svc)
