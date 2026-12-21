"""The two time axes, and the queries over them.

Every stored thing has a *valid* interval (when it was true in the world) and a *transaction* interval
(when we believed it: from the moment we discovered or recorded it until we replaced that belief).
Both are half-open, `[from, to)`. A missing bound means unbounded. Times are ISO-8601 UTC strings, so
they compare as text: a date (`2026-03-03`) sorts before every instant of that day.

`store.versions` holds one row per version of every row of every table. This module reads it:
snapshot at a point, history of one thing, range scans, diffs between two points, an entity's
timeline, and the invariants the evaluation checks. Nothing here writes.
"""
from __future__ import annotations

import datetime as dt
import re
from dataclasses import dataclass
from typing import Any, Iterable

import sqlalchemy as sa

OPEN_LO, OPEN_HI = "", "￿"
_DATE = re.compile(r"^\d{4}-\d{2}-\d{2}$")


def micros(ts: dt.datetime) -> str:
    return ts.astimezone(dt.timezone.utc).strftime("%Y-%m-%dT%H:%M:%S.%f+00:00")


def norm_time(v: str | None) -> str | None:
    """Normalise a caller-supplied time. A plain date stays a date; anything else becomes a UTC instant."""
    if v is None:
        return None
    v = str(v).strip()
    if not v or v.lower() in ("now", "null", "none"):
        return None
    if _DATE.match(v):
        dt.date.fromisoformat(v)
        return v
    if re.match(r"^\d{4}-\d{2}$", v):
        return v + "-01"
    if re.match(r"^\d{4}$", v):
        return v + "-01-01"
    t = dt.datetime.fromisoformat(v.replace("Z", "+00:00").replace(" ", "T", 1) if "T" not in v else v.replace("Z", "+00:00"))
    if t.tzinfo is None:
        t = t.replace(tzinfo=dt.timezone.utc)
    return micros(t)


def lo(v: str | None) -> str:
    return v or OPEN_LO


def hi(v: str | None) -> str:
    return v or OPEN_HI


def contains(frm: str | None, to: str | None, at: str) -> bool:
    """Is `at` inside [frm, to)?"""
    return lo(frm) <= at < hi(to)


def overlaps(a_from: str | None, a_to: str | None, b_from: str | None, b_to: str | None) -> bool:
    return lo(a_from) < hi(b_to) and lo(b_from) < hi(a_to)


def allen(a_from: str | None, a_to: str | None, b_from: str | None, b_to: str | None) -> str:
    """Allen's relation of interval a to interval b (13 relations)."""
    a1, a2, b1, b2 = lo(a_from), hi(a_to), lo(b_from), hi(b_to)
    if a2 < b1:
        return "before"
    if a2 == b1:
        return "meets"
    if b2 < a1:
        return "after"
    if b2 == a1:
        return "met_by"
    if a1 == b1 and a2 == b2:
        return "equals"
    if a1 == b1:
        return "starts" if a2 < b2 else "started_by"
    if a2 == b2:
        return "finishes" if a1 > b1 else "finished_by"
    if a1 > b1 and a2 < b2:
        return "during"
    if a1 < b1 and a2 > b2:
        return "contains"
    return "overlaps" if a1 < b1 else "overlapped_by"


@dataclass(frozen=True)
class Point:
    """A point in the two-axis plane. None on an axis means 'now' (valid) or 'latest belief' (tx)."""
    valid_at: str | None = None
    tx_at: str | None = None

    @classmethod
    def of(cls, valid_at: str | None = None, tx_at: str | None = None) -> "Point":
        return cls(norm_time(valid_at), norm_time(tx_at))


def today() -> str:
    return micros(dt.datetime.now(dt.timezone.utc))


# ---- reads over store.versions ---------------------------------------------------------------------

def _tx_clause(V: sa.Table, tx_at: str | None) -> Any:
    if tx_at is None:
        return V.c.tx_to.is_(None)
    return (V.c.tx_from <= tx_at) & (V.c.tx_to.is_(None) | (V.c.tx_to > tx_at))


def _valid_clause(V: sa.Table, valid_at: str) -> Any:
    return (V.c.valid_from.is_(None) | (V.c.valid_from <= valid_at)) & (V.c.valid_to.is_(None) | (V.c.valid_to > valid_at))


def _row(d: dict[str, Any]) -> dict[str, Any]:
    return {"vid": d["vid"], "kind": d["kind"], "id": d["id"], "valid_from": d["valid_from"], "valid_to": d["valid_to"],
            "tx_from": d["tx_from"], "tx_to": d["tx_to"], "author_kind": d["author_kind"], "author": d["author"],
            "reason": d["reason"], "prev_vid": d["prev_vid"], "data": d["data"]}


class Temporal:
    """Read side of the version store. `store` is a `Store`; all queries hit `versions` only."""

    def __init__(self, store: Any):
        from . import store as S

        self.store, self.V = store, S.versions

    def _q(self, *where: Any, order: Any = None, limit: int | None = None) -> list[dict[str, Any]]:
        order = order if isinstance(order, (list, tuple)) else [order if order is not None else self.V.c.tx_from]
        return [_row(r) for r in self.store.raw_rows(self.V, *where, order=order, limit=limit)]

    # -- point ------------------------------------------------------------------------------------
    def snapshot(self, kind: str, valid_at: str | None = None, tx_at: str | None = None,
                 valid_filter: bool = True) -> list[dict[str, Any]]:
        """Versions believed at `tx_at` and (when `valid_at` is given) true at `valid_at`."""
        w = [self.V.c.kind == kind, _tx_clause(self.V, tx_at)]
        if valid_at is not None and valid_filter:
            w.append(_valid_clause(self.V, valid_at))
        return self._q(*w, order=[self.V.c.id, self.V.c.tx_from])

    def get(self, kind: str, id_: str, tx_at: str | None = None) -> dict[str, Any] | None:
        r = self._q(self.V.c.kind == kind, self.V.c.id == id_, _tx_clause(self.V, tx_at))
        return r[-1] if r else None

    # -- one thing over time ----------------------------------------------------------------------
    def versions_of(self, kind: str, id_: str) -> list[dict[str, Any]]:
        """Every version of one thing, oldest belief first."""
        return self._q(self.V.c.kind == kind, self.V.c.id == id_)

    def facts_of(self, entity_id: str, property_id: str | None = None, as_subject: bool = False) -> list[dict[str, Any]]:
        """Every version of every fact that has the entity at one end (or only as its subject), oldest belief first."""
        ends = ("subject_id",) if as_subject else ("subject_id", "object_id")
        return [v for v in self.range("assertions", limit=200000)
                if entity_id in [v["data"].get(k) for k in ends] and (property_id is None or v["data"].get("property_id") == property_id)]

    def history(self, kind: str, id_: str) -> list[dict[str, Any]]:
        """Every version of one thing, oldest belief first, with the fields that changed at each step."""
        out = self.versions_of(kind, id_)
        prev: dict[str, Any] | None = None
        for v in out:
            v["changed"] = changed_fields(prev["data"] if prev else None, v["data"])
            if prev and (prev["valid_from"], prev["valid_to"]) != (v["valid_from"], v["valid_to"]):
                v["changed"]["valid"] = {"from": [prev["valid_from"], prev["valid_to"]], "to": [v["valid_from"], v["valid_to"]]}
            prev = v
        return out

    # -- ranges -----------------------------------------------------------------------------------
    def range(self, kind: str | None = None, valid_from: str | None = None, valid_to: str | None = None,
              tx_from: str | None = None, tx_to: str | None = None, limit: int = 5000) -> list[dict[str, Any]]:
        """Versions whose valid interval overlaps [valid_from, valid_to) and whose belief interval overlaps
        [tx_from, tx_to). Leave an axis out to not restrict it."""
        V, w = self.V, []
        if kind:
            w.append(V.c.kind == kind)
        if valid_to is not None:
            w.append(V.c.valid_from.is_(None) | (V.c.valid_from < valid_to))
        if valid_from is not None:
            w.append(V.c.valid_to.is_(None) | (V.c.valid_to > valid_from))
        if tx_to is not None:
            w.append(V.c.tx_from < tx_to)
        if tx_from is not None:
            w.append(V.c.tx_to.is_(None) | (V.c.tx_to > tx_from))
        return self._q(*w, order=[V.c.tx_from, V.c.vid], limit=limit)

    def learned(self, tx_from: str | None, tx_to: str | None = None, kind: str | None = None, limit: int = 2000) -> list[dict[str, Any]]:
        """What we discovered or changed our mind about in a window of transaction time: versions that began in it."""
        V, w = self.V, []
        if kind:
            w.append(V.c.kind == kind)
        if tx_from is not None:
            w.append(V.c.tx_from >= tx_from)
        if tx_to is not None:
            w.append(V.c.tx_from < tx_to)
        return self._q(*w, order=[V.c.tx_from, V.c.vid], limit=limit)

    # -- diff -------------------------------------------------------------------------------------
    def diff(self, kind: str, a: Point, b: Point, valid_filter: bool = True) -> dict[str, list[dict[str, Any]]]:
        """What differs between two points of the plane. Moving along the valid axis shows how the world
        changed; moving along the transaction axis shows what we learned or corrected."""
        sa_ = {v["id"]: v for v in self.snapshot(kind, a.valid_at, a.tx_at, valid_filter and a.valid_at is not None)}
        sb_ = {v["id"]: v for v in self.snapshot(kind, b.valid_at, b.tx_at, valid_filter and b.valid_at is not None)}
        out: dict[str, list[dict[str, Any]]] = {"added": [], "removed": [], "changed": []}
        for i, v in sb_.items():
            if i not in sa_:
                out["added"].append(v)
            elif sa_[i]["vid"] != v["vid"]:
                ch = changed_fields(sa_[i]["data"], v["data"])
                if (sa_[i]["valid_from"], sa_[i]["valid_to"]) != (v["valid_from"], v["valid_to"]):
                    ch["valid"] = {"from": [sa_[i]["valid_from"], sa_[i]["valid_to"]], "to": [v["valid_from"], v["valid_to"]]}
                if ch:
                    out["changed"].append({"id": i, "from_vid": sa_[i]["vid"], "to_vid": v["vid"], "fields": ch, "data": v["data"],
                                           "author_kind": v["author_kind"], "author": v["author"], "reason": v["reason"]})
        out["removed"] = [v for i, v in sa_.items() if i not in sb_]
        return out

    # -- axes -------------------------------------------------------------------------------------
    def axes(self) -> dict[str, Any]:
        """Extent of both axes and the moments at which belief changed, for sliders."""
        V, db = self.V, self.store.db
        with db.read() as t:
            tx_min, tx_max, n = t.agg(V, [("min", V.c.tx_from), ("max", V.c.tx_from), ("count", None)])
            vmin, vmax = t.agg(V, [("min", V.c.valid_from), ("max", sa.func.coalesce(V.c.valid_to, V.c.valid_from))], V.c.kind == "assertions")
            marks = [{"at": r["k0"], "author_kind": r["k1"], "n": r["n"]} for r in t.group(V, [sa.func.substr(V.c.tx_from, 1, 19), V.c.author_kind])]
        return {"tx": {"min": tx_min, "max": tx_max}, "valid": {"min": vmin, "max": vmax}, "versions": int(n or 0),
                "tx_marks": marks[-400:]}

    # -- invariants -------------------------------------------------------------------------------
    def check(self, tables: Iterable[sa.Table] = ()) -> dict[str, list[str]]:
        """The structural rules of the model. Each returns the violations found (empty = holds).

        well_formed   every interval has from < to on both axes
        tx_chain      two versions of one thing believed at the same time never overlap in valid time
                      (no point of the plane has two states)
        projection    the current tables equal the open versions (nothing changed behind the log's back)
        """
        V = self.V
        bad: dict[str, list[str]] = {"well_formed": [], "tx_chain": [], "projection": []}
        rows = self.store.raw_rows(V, order=[V.c.kind, V.c.id, V.c.tx_from], cols=["vid", "kind", "id", "valid_from", "valid_to", "tx_from", "tx_to"])
        live: dict[tuple[str, str], list[dict[str, Any]]] = {}
        for r in rows:
            if r["tx_to"] is not None and not r["tx_from"] <= r["tx_to"]:
                bad["well_formed"].append(f"{r['vid']}: tx {r['tx_from']} > {r['tx_to']}")
            if r["valid_from"] and r["valid_to"] and not r["valid_from"] <= r["valid_to"]:
                bad["well_formed"].append(f"{r['vid']}: valid {r['valid_from']} > {r['valid_to']}")
            k = (r["kind"], r["id"])
            mine = live[k] = [x for x in live.get(k, []) if x["tx_to"] is None or x["tx_to"] > r["tx_from"]]
            for x in mine:  # believed at the same time: then they must be about different stretches of valid time
                if overlaps(x["valid_from"], x["valid_to"], r["valid_from"], r["valid_to"]):
                    bad["tx_chain"].append(f"{k}: {x['vid']} and {r['vid']} are both believed at {r['tx_from']} for overlapping valid time")
            mine.append(r)
        for t in tables:
            cur = {}
            for v in sorted(self.snapshot(t.name), key=lambda v: lo(v["valid_from"])):
                cur[v["id"]] = v["data"]  # with several valid-time slices the table holds the latest one
            key = self.store.key_of(t)
            base = {str(r[key]): self.store.clean(t, r) for r in self.store.raw_rows(t)}
            for i in set(cur) | set(base):
                if cur.get(i) != base.get(i):
                    bad["projection"].append(f"{t.name}/{i}")
        return bad


def changed_fields(a: dict[str, Any] | None, b: dict[str, Any] | None) -> dict[str, Any]:
    a, b = a or {}, b or {}
    return {k: {"from": a.get(k), "to": b.get(k)} for k in sorted(set(a) | set(b)) if a.get(k) != b.get(k)}


def coalesce(intervals: Iterable[tuple[str | None, str | None]]) -> list[tuple[str | None, str | None]]:
    """Merge overlapping or touching intervals."""
    out: list[list[str]] = []
    for f, t in sorted(((lo(f), hi(t)) for f, t in intervals)):
        if out and f <= out[-1][1]:
            out[-1][1] = max(out[-1][1], t)
        else:
            out.append([f, t])
    return [(f or None, None if t == OPEN_HI else t) for f, t in out]
