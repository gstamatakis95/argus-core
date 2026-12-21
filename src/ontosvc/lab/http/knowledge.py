"""Routes of the knowledge passes: duplicates, contradictions, summaries."""
from __future__ import annotations

from typing import Any
from fastapi import APIRouter, HTTPException
from ontosvc import contradiction as C
from ontosvc import resolution as R
from ontosvc import store as S
from ontosvc import summaries as M
from ontosvc.knowledge import SummaryText, Who, after_population, describe_item, modes


def build_knowledge_router(svc: Any, dep: list[Any]) -> APIRouter:
    r = APIRouter(dependencies=dep, tags=["knowledge"])
    st = svc.store

    def guard(fn: Any, *a: Any, **kw: Any) -> Any:
        try:
            return fn(*a, **kw)
        except KeyError as e:
            raise HTTPException(404, f"not found: {e}") from e
        except ValueError as e:
            raise HTTPException(400, str(e)) from e

    def summ() -> M.Summaries:
        return M.Summaries(st, svc.backend, modes()["summaries"] if modes()["summaries"] != "off" else "template")

    @r.post("/knowledge/run")
    def run(only: str = "") -> dict[str, Any]:
        """Run entity resolution, contradiction handling and the summary refresh now (all three, or `only=a,b`)."""
        return after_population(st, svc.backend, [x for x in only.split(",") if x] or None)

    # ---- summaries -------------------------------------------------------------------------
    @r.get("/entities/{eid}/summary")
    def summary(eid: str) -> dict[str, Any]:
        if st.entity(eid) is None:
            raise HTTPException(404, "no such entity")
        return summ().get(eid) or {"entity_id": eid, "text": "", "sentences": [], "proof_count": 0, "fact_count": 0, "version": 0,
                                   "stale": False, "locked": False}

    @r.get("/entities/{eid}/summary/history")
    def summary_history(eid: str) -> list[dict[str, Any]]:
        return summ().history(eid)

    @r.post("/entities/{eid}/summary/refresh")
    def summary_refresh(eid: str) -> dict[str, Any]:
        e = st.entity(eid)
        if e is None:
            raise HTTPException(404, "no such entity")
        s = summ()
        s.refresh([e["id"]])
        return s.get(e["id"]) or {"entity_id": e["id"], "text": "", "sentences": []}

    @r.put("/entities/{eid}/summary")
    def summary_write(eid: str, body: SummaryText) -> dict[str, Any]:
        return guard(summ().write, eid, body.text, body.reviewer)

    @r.post("/entities/{eid}/summary/release")
    def summary_release(eid: str, body: Who) -> dict[str, Any]:
        return guard(summ().release, eid, body.reviewer) or {}

    # ---- entity resolution -----------------------------------------------------------------
    @r.get("/resolution/candidates")
    def candidates(limit: int = 100) -> list[dict[str, Any]]:
        """Scored pairs with the evidence for each, and what a run would do with them. Changes nothing."""
        res = R.Resolver(st)
        out = []
        for ev in res.candidates()[:limit]:
            out.append({**ev, "names": [res.ents[ev["a"]]["name"], res.ents[ev["b"]]["name"]], "decision": res.decision(ev)})
        return out

    @r.get("/resolution/merges")
    def merges(status: str = "", entity_id: str = "") -> list[dict[str, Any]]:
        st.create_all()
        w = [R.entity_merges.c.status == status] if status else []
        if entity_id:
            w.append((R.entity_merges.c.target_id == entity_id) | (R.entity_merges.c.source_id == entity_id))
        rows = st.rows(R.entity_merges, *w, order=R.entity_merges.c.created_at.desc(), limit=200)
        names = {e["id"]: e["name"] for e in st.rows(S.entities, S.entities.c.id.in_([x for m in rows for x in (m["source_id"], m["target_id"])]))} if rows else {}
        return [{**m, "source_name": names.get(m["source_id"]), "target_name": names.get(m["target_id"])} for m in rows]

    @r.post("/resolution/merges/{merge_id}/undo")
    def merge_undo(merge_id: str, body: Who) -> dict[str, Any]:
        out = guard(R.undo_merge, st, merge_id, body.reviewer)
        summ().refresh()
        return out

    # ---- contradictions --------------------------------------------------------------------
    @r.get("/contradictions")
    def contradictions(assertion_id: str = "", entity_id: str = "", status: str = "applied") -> list[dict[str, Any]]:
        """Facts whose validity was ended by a newer fact, with both facts and the wording that decided."""
        out = []
        mine = None
        if entity_id:
            mine = {a["id"] for a in st.rows(S.assertions, (S.assertions.c.subject_id == entity_id) | (S.assertions.c.object_id == entity_id))}
        for l in C.links(st, assertion_id or None, status or None):
            if mine is not None and l["b_id"] not in mine:
                continue
            d = describe_item(st, {"kind": "contradiction", "payload": {"pair": [l["a_id"], l["b_id"]], "reason": l["reason"],
                                                                         "detail": l["detail"], "valid_to": l["ended_at"]}})
            out.append({**l, "newer": d["newer"], "older": d["older"]})
        return out

    @r.post("/contradictions/{link_id}/undo")
    def contradiction_undo(link_id: str, body: Who) -> dict[str, Any]:
        out = guard(C.undo, st, link_id, body.reviewer)
        summ().refresh()
        return out

    return r
