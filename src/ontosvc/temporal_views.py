"""The two time axes over HTTP.

Two things live here. `TimeTravel` is a middleware: any GET with `valid_at` and/or `tx_at` in its query
string (or the `X-Valid-At` / `X-Tx-At` headers) is answered as of that point of the plane, by every
existing route, with no change to the route. `valid_at` is a day or instant in the world, `tx_at` an
instant of our own knowledge. A write sent with either is refused: the past is read-only.

The `/temporal` routes are the queries that need more than one point: history of one thing, ranges on
either axis, what was learned in a window, the difference between two points, an entity's timeline and
the valid-by-transaction plane of one property. They also carry the writes that are about time itself:
setting a valid interval by hand, deleting a source with its cascade, and merging duplicate facts.
"""
from __future__ import annotations

import json
from typing import Any
from urllib.parse import parse_qsl

from pydantic import BaseModel

from . import bitemporal as bt
from . import store as S
from .service import Service

NO_VIEW = ("/ui/team/pulse", "/ui/team/me", "/ui/team/notifications", "/temporal/diff", "/app/", "/health")


class TimeTravel:
    def __init__(self, app: Any, svc: Any = None):
        self.app, self.svc = app, svc

    async def __call__(self, scope: dict[str, Any], receive: Any, send: Any) -> None:
        if scope["type"] != "http":
            return await self.app(scope, receive, send)
        qs = dict(parse_qsl(scope.get("query_string", b"").decode()))
        hd = {k.decode().lower(): v.decode("latin-1") for k, v in scope["headers"]}
        valid_at, tx_at = qs.get("valid_at") or hd.get("x-valid-at"), qs.get("tx_at") or hd.get("x-tx-at")
        path = scope.get("path", "")
        if not (valid_at or tx_at) or path.startswith(NO_VIEW):
            return await self.app(scope, receive, send)
        try:
            point = bt.Point.of(valid_at, tx_at)
        except ValueError as e:
            return await _reply(send, 400, {"detail": f"valid_at and tx_at must be ISO-8601 dates or instants: {e}"})
        if scope["method"] not in ("GET", "HEAD", "OPTIONS") and not path.startswith("/temporal/sparql"):
            return await _reply(send, 409, {"detail": "this request names a point in time (valid_at / tx_at); the past is read-only"})
        with S.view(point.valid_at, point.tx_at):
            await self.app(scope, receive, send)


async def _reply(send: Any, status: int, body: dict[str, Any]) -> None:
    raw = json.dumps(body).encode()
    await send({"type": "http.response.start", "status": status,
                "headers": [(b"content-type", b"application/json"), (b"content-length", str(len(raw)).encode())]})
    await send({"type": "http.response.body", "body": raw})


class ValidityIn(BaseModel):
    valid_from: str | None = None
    valid_to: str | None = None
    reviewer: str = "reviewer"
    reason: str = ""


class SparqlIn(BaseModel):
    query: str
    history: bool = False  # also load every version of every fact as a statement with its two intervals


class Labels:
    """Names for ids, read from current belief so that an old version still shows a readable label."""

    def __init__(self, store: S.Store):
        self.ents = {e["id"]: e for e in store.raw_rows(S.entities)}
        with S.view():
            self.o = store.ontology()

    def ent(self, eid: str | None) -> str | None:
        seen: set[str] = set()
        while eid and eid in self.ents and eid not in seen:
            seen.add(eid)
            e = self.ents[eid]
            if e["status"] != "merged" or not e["merged_into"]:
                return e["name"]
            eid = e["merged_into"]
        return None

    def prop(self, pid: str) -> str:
        p = self.o.properties.get(self.o.resolve(pid) or pid)
        return p.label if p else pid

    def fact(self, d: dict[str, Any]) -> dict[str, Any]:
        return {"id": d.get("id"), "subject_id": d.get("subject_id"), "subject": self.ent(d.get("subject_id")),
                "property_id": d.get("property_id"), "property": self.prop(d.get("property_id") or ""),
                "object_id": d.get("object_id"), "value": self.ent(d["object_id"]) if d.get("object_id") else d.get("value_norm") or d.get("value"),
                "assertion_status": d.get("assertion_status"), "state": d.get("status"), "confidence": d.get("confidence"),
                "origin": d.get("origin"), "locked": bool(d.get("locked")), "merged_into": d.get("merged_into"),
                "temporal": (d.get("features") or {}).get("temporal")}

    def describe(self, kind: str, d: dict[str, Any]) -> str:
        if kind == "assertions":
            f = self.fact(d)
            return f"{f['subject']} · {f['property']} · {f['value']}"
        if kind in ("class", "property"):
            return d.get("label") or d.get("id") or ""
        return str(d.get("name") or d.get("title") or d.get("label") or d.get("quote") or d.get("tag") or d.get("text") or d.get("id") or "")[:140]


def _version(v: dict[str, Any], lab: Labels, data: bool = True) -> dict[str, Any]:
    out = {k: v[k] for k in ("vid", "kind", "id", "valid_from", "valid_to", "tx_from", "tx_to", "author_kind", "author", "reason", "prev_vid")}
    out["label"] = lab.describe(v["kind"], v["data"] or {})
    if v["kind"] == "assertions":
        out["fact"] = lab.fact(v["data"] or {})
    if "changed" in v:
        out["changed"] = v["changed"]
    if data:
        out["data"] = v["data"]
    return out


def timeline(store: S.Store, entity_id: str, tx_at: str | None = None, T: Any = None) -> dict[str, Any]:
    """An entity along valid time, as believed at `tx_at`: one lane per property, one bar per fact."""
    T, lab = T or store.temporal, Labels(store)
    tx_at = bt.norm_time(tx_at)
    slices = [v for v in T.snapshot("entities", None, tx_at) if v["id"] == entity_id]
    if not slices:
        hist = T.history("entities", entity_id)
        if not hist:
            raise KeyError(entity_id)
    lanes: dict[str, dict[str, Any]] = {}
    marks: set[str] = set()
    for v in T.facts_of(entity_id):
        d = v["data"]
        marks.add(v["tx_from"])
        if v["tx_to"]:
            marks.add(v["tx_to"])
        if not ((tx_at is None and v["tx_to"] is None) or (tx_at is not None and bt.contains(v["tx_from"], v["tx_to"], tx_at))):
            continue
        if d.get("status") in ("merged",):
            continue
        inverse = d.get("object_id") == entity_id and d.get("subject_id") != entity_id
        key = d["property_id"] + ("~" if inverse else "")
        p = lab.o.properties.get(lab.o.resolve(d["property_id"]) or "")
        lane = lanes.setdefault(key, {"property_id": d["property_id"], "property": lab.prop(d["property_id"]), "inverse": inverse,
                                      "cardinality": p.cardinality if p else None, "bars": []})
        f = lab.fact(d)
        lane["bars"].append({"id": v["id"], "vid": v["vid"], "valid_from": v["valid_from"], "valid_to": v["valid_to"],
                             "tx_from": v["tx_from"], "value": f["subject"] if inverse else f["value"], "state": f["state"],
                             "assertion_status": f["assertion_status"], "origin": f["origin"], "locked": f["locked"],
                             "confidence": f["confidence"], "author_kind": v["author_kind"], "temporal": f["temporal"]})
    for lane in lanes.values():
        lane["bars"].sort(key=lambda b: (bt.lo(b["valid_from"]), b["tx_from"]))
    return {"entity": {"id": entity_id, "name": lab.ent(entity_id),
                       "slices": [{"valid_from": v["valid_from"], "valid_to": v["valid_to"], "name": v["data"].get("name"),
                                   "class_id": v["data"].get("class_id"), "status": v["data"].get("status"), "tx_from": v["tx_from"]}
                                  for v in sorted(slices, key=lambda v: bt.lo(v["valid_from"]))]},
            "tx_at": tx_at, "lanes": sorted(lanes.values(), key=lambda x: (x["inverse"], x["property"])),
            "tx_marks": sorted(marks)}


def plane(store: S.Store, entity_id: str, property_id: str, T: Any = None) -> dict[str, Any]:
    """Every version of every fact of one subject and property, as rectangles of the valid-by-transaction plane."""
    lab = Labels(store)
    rects = []
    for v in (T or store.temporal).facts_of(entity_id, property_id, as_subject=True):
        d = v["data"]
        f = lab.fact(d)
        rects.append({"id": v["id"], "vid": v["vid"], "value": f["value"], "state": f["state"], "assertion_status": f["assertion_status"],
                      "valid_from": v["valid_from"], "valid_to": v["valid_to"], "tx_from": v["tx_from"], "tx_to": v["tx_to"],
                      "author_kind": v["author_kind"], "author": v["author"], "reason": v["reason"]})
    return {"entity": lab.ent(entity_id), "property": lab.prop(property_id), "rects": rects}


def set_fact_validity(svc: Service, fid: str, body: ValidityIn) -> dict[str, Any]:
    """A person states when a fact held. The fact is locked, so no later run moves the interval."""
    st = svc.store
    a = st.get(S.assertions, fid)
    if a is None:
        raise KeyError(fid)
    vf, vt = bt.norm_time(body.valid_from), bt.norm_time(body.valid_to)
    if vf and vt and vf >= vt:
        raise ValueError("valid_from must be before valid_to")
    with st.acting("human", body.reviewer, body.reason or "valid interval set by hand", atomic=True):
        vals: dict[str, Any] = {"valid_from": vf, "valid_to": vt, "locked": True}
        if a["status"] in ("committed", "superseded"):
            vals["status"] = "superseded" if vt and vt <= bt.today() else "committed"
        st.update(S.assertions, S.assertions.c.id == fid, **vals)
        st.set_tag("fact", fid, "REVIEWED", body.reviewer)
        st.log_abox({"op": "set_validity", "id": fid, "valid_from": vf, "valid_to": vt, "reason": body.reason}, "human", body.reviewer)
        p = st.ontology().properties.get(a["property_id"])
        if p is not None and p.cardinality == "one" and a["assertion_status"] == "asserted":
            from .cascade import retime

            retime(st, a["subject_id"], a["property_id"])
    return {"id": fid, "valid_from": vf, "valid_to": vt}
