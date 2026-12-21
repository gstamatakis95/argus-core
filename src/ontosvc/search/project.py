"""Projection: the denormalised documents search ranks, built from the rows.

One function per kind takes a list of ids and returns the documents for the rows that exist; an id that comes
back without a document no longer exists (or should not be shown) and is removed from the index. The same
functions serve the full build and the incremental refresh that follows the version log, so a document always
has one definition. Rows are read through the store, so a projection made under a view is of that point.

`affected()` is the dependency map: given one changed row, which read-model documents must be rebuilt.
"""
from __future__ import annotations

import datetime as dt
import re
import time
from collections import defaultdict
from types import SimpleNamespace
from typing import Any, Iterable, Iterator

import sqlalchemy as sa

from .. import store as S
from ..store import Store

KINDS = ("entities", "facts", "documents", "chunks", "schema")
LIVE = ("committed", "pending")
_ISO = re.compile(r"^\d{4}(-\d{2}(-\d{2}([T ]\d{2}:\d{2}(:\d{2}(\.\d+)?)?(Z|[+-]\d{2}:?\d{2})?)?)?)?$")
MIN_T = "0001-01-01T00:00:00Z"
# ops that change a label or the class tree, and with it what entity and fact documents say
_SCHEMA_RIPPLE = {"rename", "set_parent", "merge", "split", "deprecate", "_restore", "set_domain_range"}


def iso(v: Any) -> str | None:
    """A value that is an ISO date or instant, or None. Free-text dates in the source stay out of the range fields."""
    if not isinstance(v, str) or not _ISO.match(v.strip()):
        return None
    return v.strip().replace(" ", "T")


def ms(v: Any) -> int | None:
    """Epoch milliseconds of a time as the log writes it (a day, or a UTC instant); None when it is not one."""
    if not v:
        return None
    try:
        s = str(v).strip()
        s += {4: "-01-01", 7: "-01"}.get(len(s), "")
        t = dt.datetime.fromisoformat(s.replace("Z", "+00:00").replace(" ", "T", 1))
        return int((t if t.tzinfo else t.replace(tzinfo=dt.timezone.utc)).timestamp() * 1000)
    except ValueError:
        return None


def span(frm: Any, to: Any) -> dict[str, str]:
    """Half-open [from, to) as a date_range value; a missing bound is open. Times are kept to the millisecond: an
    interval that opens and closes inside one (a version replaced at once) is stored as that single millisecond."""
    a, b = iso(frm), iso(to)
    out = {"gte": a or MIN_T}
    if b and (a is None or b > a):
        ma, mb = ms(a), ms(b)
        out.update({"lte": a} if a is not None and ma is not None and mb is not None and mb <= ma else {"lt": b})
    return out


def times(row: dict[str, Any]) -> dict[str, Any]:
    """Both time axes of a row. Valid time: when it holds in the world. Transaction time: when the system believed it."""
    tx_from, tx_to = row.get("tx_from") or row.get("created_at") or row.get("at"), row.get("tx_to")
    return {"valid_from": iso(row.get("valid_from")), "valid_to": iso(row.get("valid_to")), "tx_from": iso(tx_from), "tx_to": iso(tx_to),
            "valid": span(row.get("valid_from"), row.get("valid_to")), "tx": span(tx_from, tx_to), "current": tx_to is None}


def now_us() -> int:
    return time.time_ns() // 1000


class Projector:
    def __init__(self, store: Store, embedder: Any = None):
        from ..explore import Explorer

        self.st = store
        self.embedder = embedder
        self.ex = Explorer(SimpleNamespace(store=store))  # type: ignore[arg-type]  # only its row-to-view helpers are used

    # ---- small helpers -----------------------------------------------------------------------------
    @staticmethod
    def has_table(name: str) -> bool:
        return name in S.md.tables

    def by_ids(self, table: sa.Table, ids: Iterable[Any], col: str = "id", cols: list[Any] | None = None) -> list[dict[str, Any]]:
        ids = [i for i in dict.fromkeys(ids) if i is not None and i != ""]
        names = [c if isinstance(c, str) else c.name for c in cols] if cols else None
        out: list[dict[str, Any]] = []
        for i in range(0, len(ids), 500):
            out += self.st.rows(table, table.c[col].in_(ids[i:i + 500]), cols=names)
        return out

    def ids(self, table: sa.Table, after: Any = "", limit: int = 500, col: str = "id") -> list[Any]:
        return [r[col] for r in self.st.rows(table, table.c[col] > after, order=table.c[col], limit=limit, cols=[col])]

    def pages(self, kind: str, size: int = 400) -> Iterator[list[str]]:
        """Every id of a read model, in pages, by keyset so the scan stays cheap on a large table."""
        if kind == "schema":
            o = self.st.ontology()
            yield [*o.classes, *o.properties]
            return
        table = {"entities": S.entities, "facts": S.assertions, "documents": S.documents, "chunks": S.chunks}[kind]
        last = ""
        while page := self.ids(table, last, size):
            yield page
            last = page[-1]

    def _entities(self, ids: Iterable[str]) -> dict[str, dict[str, Any]]:
        """Entity rows by id, including the rows a merged entity redirects to."""
        ents: dict[str, dict[str, Any]] = {}
        want = set(ids)
        for _ in range(8):
            want -= set(ents)
            if not want:
                break
            rows = self.by_ids(S.entities, want)
            ents.update({e["id"]: e for e in rows})
            want = {e["merged_into"] for e in rows if e["status"] == "merged" and e["merged_into"]}
        return ents

    def _tags(self, ids: Iterable[str]) -> dict[str, str]:
        return {r["target_id"]: r["tag"] for r in self.by_ids(S.review_tags, ids, "target_id")}

    def _vectors(self, docs: list[dict[str, Any]], text: Any) -> None:
        if self.embedder is not None and docs:
            for d, v in zip(docs, self.embedder.embed([text(d) for d in docs])):
                d["vector"] = v

    # ---- facts -------------------------------------------------------------------------------------
    def facts(self, ids: list[str]) -> list[dict[str, Any]]:
        rows = self.by_ids(S.assertions, ids)
        if not rows:
            return []
        o = self.st.ontology()
        ents = self._entities(x for a in rows for x in (a["subject_id"], a["object_id"]))
        fids = [a["id"] for a in rows]
        ctx = {"o": o, "ents": ents, "tags": self._tags([*fids, *ents])}
        ev: dict[str, list[dict[str, Any]]] = defaultdict(list)
        ev_rows = self.by_ids(S.evidence, fids, "target_id")
        titles = {d["id"]: d["title"] or d["source_ref"] for d in self.by_ids(
            S.documents, {e["doc_id"] for e in ev_rows}, cols=[S.documents.c.id, S.documents.c.title, S.documents.c.source_ref])}
        for e in sorted(ev_rows, key=lambda e: e["start"] or 0):
            ev[e["target_id"]].append({**e, "doc_title": titles.get(e["doc_id"], e["doc_id"])})
        items = {i["target_id"]: i for i in self.by_ids(S.review_items, fids, "target_id") if i["status"] == "open"}
        out = []
        for a in rows:
            view = self.ex._fact(a, ctx, ev[a["id"]])
            it = items.get(a["id"])
            view["open_item"] = {"id": it["id"], "kind": it["kind"]} if it else None
            s, ob = view["subject"], view["object"]
            paths = {side: ([e["class_id"], *o.ancestors(e["class_id"])] if e and e["class_id"] in o.classes else ([e["class_id"]] if e else []))
                     for side, e in (("s", s), ("o", ob))}
            obj_text = ob["name"] if ob else ("" if view["value"] is None else str(view["value"]))
            link = bool(s and ob and s["id"] != ob["id"])
            out.append({
                "id": a["id"], "subject_id": s["id"] if s else a["subject_id"], "object_id": ob["id"] if ob else a["object_id"],
                "ends": [x["id"] for x in (s, ob) if x] or [a["subject_id"]],
                "subject_name": s["name"] if s else None, "object_name": ob["name"] if ob else None,
                "subject_class": s["class_id"] if s else None, "object_class": ob["class_id"] if ob else None,
                "subject_class_path": paths["s"], "object_class_path": paths["o"], "classes": sorted({*paths["s"], *paths["o"]}),
                "property_id": a["property_id"], "property_label": view["property"]["label"],
                "text": " ".join(x for x in (s["name"] if s else "", view["property"]["label"], obj_text) if x),
                "value_norm": a["value_norm"], "quotes": [e["quote"] for e in ev[a["id"]] if e["quote"]][:20],
                "doc_ids": sorted({e["doc_id"] for e in ev[a["id"]]}), "proof_count": len(ev[a["id"]]), "has_source": bool(ev[a["id"]]),
                "stance": a["assertion_status"], "confidence": a["confidence"], "state": a["status"], "live": a["status"] in LIVE,
                "review": view["review"], "flagged": view["flagged"], "flagged_open": view["flagged"] and view["review"] == "UNREVIEWED",
                "origin": a["origin"], "locked": bool(a["locked"]), "link": link,
                "edge_key": f"{s['id']}|{a['property_id']}|{ob['id']}" if link else None, "run_id": a["run_id"],
                "created_at": iso(a["created_at"]), **times(a), "view": view})
        self._vectors(out, lambda d: " ".join([d["text"], *d["quotes"][:2]]))
        return out

    # ---- entities ----------------------------------------------------------------------------------
    def entities(self, ids: list[str]) -> list[dict[str, Any]]:
        rows = self.by_ids(S.entities, ids)
        if not rows:
            return []
        o = self.st.ontology()
        eids = [e["id"] for e in rows]
        tag_rows = {r["target_id"]: r for r in self.by_ids(S.review_tags, eids, "target_id")}
        tags = {i: r["tag"] for i, r in tag_rows.items()}
        A = S.assertions
        nfacts: dict[str, int] = defaultdict(int)
        nbrs: dict[str, set[str]] = defaultdict(set)
        for i in range(0, len(eids), 500):
            part = eids[i:i + 500]
            for col in (A.c.subject_id, A.c.object_id):
                for r in self.st.group(A, col, where=[col.in_(part), A.c.status.in_(LIVE)]):
                    nfacts[r["k0"]] += r["n"]
            # distinct linked neighbours: one grouped scan, not a row load
            for a, b in ((A.c.subject_id, A.c.object_id), (A.c.object_id, A.c.subject_id)):
                for r in self.st.group(A, a, b, where=[a.in_(part), b.isnot(None), A.c.status.in_(LIVE)]):
                    if r["k0"] != r["k1"]:
                        nbrs[r["k0"]].add(r["k1"])
        # where each entity is mentioned: per source, how often, where first, and under which spellings
        M, D = S.mentions, S.documents
        per: dict[str, dict[str, dict[str, Any]]] = defaultdict(dict)
        for m in sorted(self.by_ids(M, eids, "entity_id"), key=lambda m: m["start"] or 0):
            d = per[m["entity_id"]].setdefault(m["doc_id"], {"id": m["doc_id"], "mentions": 0, "first": m["start"], "surface": set()})
            d["mentions"] += 1
            if len(d["surface"]) < 12:
                d["surface"].add(m["text"])
        titles = {d["id"]: d for d in self.by_ids(D, {k for v in per.values() for k in v}, cols=[D.c.id, D.c.title, D.c.source_type])}
        ndocs = {e: len(v) for e, v in per.items()}
        mdocs = {e: [{**d, "title": (titles.get(d["id"]) or {}).get("title", ""), "source_type": (titles.get(d["id"]) or {}).get("source_type"),
                      "surface": sorted(d["surface"])} for d in sorted(v.values(), key=lambda d: -d["mentions"])[:200]] for e, v in per.items()}
        summaries: dict[str, dict[str, Any]] = {}
        if self.has_table("entity_summaries"):  # written by the summaries feature when it is installed
            from ..summaries import entity_summaries as t  # the table as the store knows it, so a view of the past has it too

            for r in self.by_ids(t, eids, "entity_id"):
                if r.get("current", True):
                    summaries[r["entity_id"]] = r
        out = []
        for e in rows:
            tag = Store.tag_of(e, tags)
            aliases = e["aliases"] or []
            path = [e["class_id"], *o.ancestors(e["class_id"])] if e["class_id"] in o.classes else [e["class_id"]]
            view = {"id": e["id"], "name": e["name"], "aliases": aliases, "class_id": e["class_id"], "status": e["status"], "review": tag,
                    "locked": bool(e["locked"]), "origin": e["origin"], "facts": nfacts.get(e["id"], 0), "documents": ndocs.get(e["id"], 0),
                    "created_at": e["created_at"], "docs": mdocs.get(e["id"], []),
                    "reviewed_by": (tag_rows.get(e["id"]) or {}).get("by"), "reviewed_at": (tag_rows.get(e["id"]) or {}).get("at")}
            sm = summaries.get(e["id"])
            out.append({"id": e["id"], "name": e["name"], "aliases": aliases, "norm": e["norm"], "class_id": e["class_id"], "class_path": path,
                        "class_label": o.classes[e["class_id"]].label if e["class_id"] in o.classes else None,
                        "status": e["status"], "merged_into": e["merged_into"], "review": tag, "locked": bool(e["locked"]), "origin": e["origin"],
                        "facts": view["facts"], "documents": view["documents"], "degree": len(nbrs.get(e["id"], ())),
                        "summary": sm["text"] if sm else None, "proof_count": sm.get("proof_count") if sm else None,
                        "created_at": iso(e["created_at"]), **times(e), "view": view})
        self._vectors(out, lambda d: " ".join([d["name"], *d["aliases"]]))
        return out

    # ---- documents and passages ------------------------------------------------------------------------
    def documents(self, ids: list[str]) -> list[dict[str, Any]]:
        rows = self.by_ids(S.documents, ids)
        dids = [d["id"] for d in rows]
        E, M = S.evidence, S.mentions
        nf: dict[str, int] = defaultdict(int)
        ne: dict[str, int] = defaultdict(int)
        for i in range(0, len(dids), 500):
            for r in self.st.group(E, E.c.doc_id, E.c.target_id, where=[E.c.doc_id.in_(dids[i:i + 500]), E.c.target_kind == "assertion"]):
                nf[r["k0"]] += 1
            for r in self.st.group(M, M.c.doc_id, M.c.entity_id, where=[M.c.doc_id.in_(dids[i:i + 500])]):
                ne[r["k0"]] += 1
        out = []
        for d in rows:
            meta = d["meta"] or {}
            view = {"id": d["id"], "title": d["title"] or d["source_ref"], "source_type": d["source_type"], "source_ref": d["source_ref"],
                    "revision": d["revision"], "date": meta.get("date"), "facts": nf.get(d["id"], 0), "entities": ne.get(d["id"], 0),
                    "length": len(d["body"] or ""), "snippet": None}
            out.append({"id": d["id"], "title": view["title"], "body": d["body"], "source_type": d["source_type"], "source_ref": d["source_ref"],
                        "revision": d["revision"], "status": d["status"], "date": str(meta["date"]) if meta.get("date") else None,
                        "facts": view["facts"], "entities": view["entities"], "length": view["length"],
                        "created_at": iso(d["created_at"]), **times(d), "view": view})
        return out

    def chunks(self, ids: list[str]) -> list[dict[str, Any]]:
        rows = self.by_ids(S.chunks, ids)
        D = S.documents
        docs = {d["id"]: d for d in self.by_ids(D, {c["doc_id"] for c in rows},
                                                cols=[D.c.id, D.c.title, D.c.source_ref, D.c.source_type, D.c.status, D.c.created_at])}
        out = []
        for c in rows:
            d = docs.get(c["doc_id"])
            if d is None:
                continue  # the source is gone: the passage goes with it
            out.append({"id": c["id"], "doc_id": c["doc_id"], "idx": c["idx"], "start": c["start"], "end": c["end"], "text": c["text"],
                        "title": d["title"] or d["source_ref"], "source_type": d["source_type"], "status": d["status"],
                        "created_at": iso(d["created_at"]), **times(d)})
        self._vectors(out, lambda d: d["text"])
        return out

    def chunk_ids_of(self, doc_ids: Iterable[str]) -> list[str]:
        return [r["id"] for r in self.by_ids(S.chunks, doc_ids, "doc_id", cols=[S.chunks.c.id])]

    # ---- schema --------------------------------------------------------------------------------------
    def schema(self, ids: list[str] | None = None) -> list[dict[str, Any]]:
        o = self.st.ontology()
        tags = self.st.tags()
        log = self.st.rows(S.oplog, S.oplog.c.layer == "tbox", order=S.oplog.c.seq, cols=["op", "created_at"])
        born = {}
        for r in log:
            if r["op"].get("op") in ("add_class", "add_property") and r["op"].get("id"):
                born.setdefault(r["op"]["id"], r["created_at"])
        out = []
        for kind, els in (("class", o.classes.values()), ("property", o.properties.values())):
            for el in els:
                if ids is not None and el.id not in ids:
                    continue
                d = {"id": el.id, "kind": kind, "label": el.label, "aliases": list(el.aliases), "definition": el.definition,
                     "active": el.status == "accepted", "locked": bool(el.locked), "origin": el.origin,
                     "review": tags.get(el.id) or ("REVIEWED" if el.origin in ("human", "seed") else "UNREVIEWED"),
                     **times({"created_at": born.get(el.id)})}
                if kind == "class":
                    d.update(parent=el.parent, class_path=[el.id, *o.ancestors(el.id)], hint=el.definition)
                else:
                    dom = o.classes[el.domain].label if el.domain in o.classes else ""
                    rng = o.classes[el.range].label if el.range in o.classes else el.range
                    d.update(domain=el.domain, range=el.range, prop_kind=el.kind, cardinality=el.cardinality, hint=f"{dom} to {rng}")
                out.append(d)
        self._vectors(out, lambda d: " ".join(x for x in [d["label"], *d["aliases"], d["definition"] or ""] if x))
        return out

    # ---- dependency map --------------------------------------------------------------------------------
    def affected(self, table: str, row: dict[str, Any], before: dict[str, Any] | None = None) -> dict[str, set[str]]:
        """Read-model documents to rebuild after `row` of `table` changed. `before` is the old row when the stream has it."""
        out: dict[str, set[str]] = defaultdict(set)
        rows = [r for r in (row, before) if r]

        def add(kind: str, *ids: Any) -> None:
            out[kind].update(i for i in ids if isinstance(i, str) and i)

        for r in rows:
            if table == "assertions":
                add("facts", r.get("id"))
                add("entities", r.get("subject_id"), r.get("object_id"))
            elif table == "entities":
                add("entities", r.get("id"), r.get("merged_into"))
            elif table == "evidence":
                if r.get("target_kind", "assertion") == "assertion":
                    add("facts", r.get("target_id"))
                add("documents", r.get("doc_id"))
            elif table == "mentions":
                add("entities", r.get("entity_id"))
                add("documents", r.get("doc_id"))
            elif table == "review_tags":
                add({"assertion": "facts", "fact": "facts", "entity": "entities"}.get(r.get("target_kind") or "", "schema"), r.get("target_id"))
            elif table == "review_items":
                add("facts", r.get("target_id"))
            elif table == "documents":
                add("documents", r.get("id"))
            elif table == "chunks":
                add("chunks", r.get("id"))
            elif table == "entity_summaries":
                add("entities", r.get("entity_id"))
            elif table == "fact_links":
                add("facts", r.get("a_id"), r.get("b_id"))
            elif table in ("class", "property"):  # schema elements as the versions table names them
                add("schema", r.get("id"))
        if table == "entities" and row.get("id"):  # the facts of an entity carry its name and class
            A = S.assertions
            add("facts", *[r["id"] for r in self.st.rows(A, (A.c.subject_id == row["id"]) | (A.c.object_id == row["id"]), limit=50000, cols=["id"])])
        if table == "documents" and row.get("id"):
            add("chunks", *self.chunk_ids_of([row["id"]]))
        if table == "oplog" and (row.get("layer") or "tbox") == "tbox":
            op = row.get("op") or {}
            if isinstance(op, str):
                import json

                op = json.loads(op)
            touched = {v for k in ("id", "target", "source", "a", "b", "parent") if isinstance(v := op.get(k), str)}
            touched |= {p.get("id") for p in op.get("into", []) if isinstance(p, dict)}
            out["schema"] |= {t for t in touched if t} or {"*"}
            if op.get("op") in _SCHEMA_RIPPLE:
                o = self.st.ontology()
                classes = {c for t in touched if t in o.classes for c in (t, *o.descendants(t))} | {t for t in touched if t and t not in o.properties}
                props = {t for t in touched if t in o.properties}
                if classes:
                    eids = [r["id"] for r in self.by_ids(S.entities, classes, "class_id", cols=[S.entities.c.id])]
                    add("entities", *eids)
                    for col in ("subject_id", "object_id"):
                        add("facts", *[r["id"] for r in self.by_ids(S.assertions, eids, col, cols=[S.assertions.c.id])])
                    out["schema"].add("*")  # class paths of the subtree
                if props:
                    add("facts", *[r["id"] for r in self.by_ids(S.assertions, props, "property_id", cols=[S.assertions.c.id])])
        return out
