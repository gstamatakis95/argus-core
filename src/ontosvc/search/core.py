"""Search: hybrid retrieval (full text + vectors, fused by reciprocal rank) over projected documents.

With a search engine configured (ONTOSVC_SEARCH_URL, an adapter such as the platform's OpenSearch index) the
documents live in that engine and are ranked by its full-text and vector indexes. They are kept current by
following the version log, the store's outbox (follow.py): every write appends versions, and a refresh rebuilds
exactly the documents those versions touch (the dependency map in project.py).

Without one, the same `search()` runs in process over the same documents (LocalIndex).

Rank fusion is done here, so a trace shows which retriever found each result and with what rank.
"""
from __future__ import annotations

import math
import re
import time
from collections import Counter, defaultdict
from dataclasses import dataclass
from typing import Any


from .. import store as S
from .embed import make_embedder
from .project import Projector, iso

SEARCHABLE = ("entities", "facts", "chunks", "schema", "documents")
RRF_K = 60
_WORD = re.compile(r"[a-z0-9]+")

LEXICAL = {
    "entities": ["name^4", "name.prefix^2", "name.prefix._2gram", "aliases^3", "aliases.prefix", "summary"],
    "facts": ["text^2", "subject_name^2", "object_name^2", "property_label", "value_norm", "quotes"],
    "chunks": ["text", "title"],
    "schema": ["label^4", "label.prefix^2", "aliases^3", "definition"],
    "documents": ["title^3", "body"],
}
BASE = {
    "entities": [{"term": {"status": "active"}}],
    "facts": [{"term": {"live": True}}],
    "chunks": [{"bool": {"must_not": {"term": {"status": "superseded"}}}}],
    "schema": [{"term": {"active": True}}],
    "documents": [{"bool": {"must_not": {"term": {"status": "superseded"}}}}],
}
HAS_VECTOR = ("entities", "facts", "chunks", "schema")


@dataclass
class When:
    """A point or a period on each time axis. Valid time: when a fact holds in the world. Transaction time: when the
    system believed it. A point asks "what held at t"; a period asks "what held at any moment of it"."""
    valid_at: str | None = None
    tx_at: str | None = None
    valid_from: str | None = None
    valid_to: str | None = None
    tx_from: str | None = None
    tx_to: str | None = None

    def __post_init__(self) -> None:
        for k, v in vars(self).items():
            if v and iso(v) is None:
                raise ValueError(f"{k} is not an ISO-8601 date or time: {v!r}")

    @property
    def any(self) -> bool:
        return any(vars(self).values())

    @property
    def travels(self) -> bool:
        """True when the question is about an earlier state of belief: the search then runs over that point."""
        return bool(self.tx_at or self.tx_from or self.tx_to)

    def holds(self, doc: dict[str, Any]) -> bool:
        """The same test in process, for the fallback."""
        for axis, at, frm, to in (("valid", self.valid_at, self.valid_from, self.valid_to), ("tx", self.tx_at, self.tx_from, self.tx_to)):
            a, b = doc.get(f"{axis}_from") or "", doc.get(f"{axis}_to") or "9999"
            if at and not (a <= at < b):
                return False
            if (frm or to) and not (a < (to or "9999") and (frm or "") < b):
                return False
        return True


def rrf(rankings: dict[str, list[str]], k: int = RRF_K) -> list[tuple[str, float, dict[str, int]]]:
    """Reciprocal rank fusion: score(d) = sum over retrievers of 1 / (k + rank). Returns (id, score, rank per retriever)."""
    score: dict[str, float] = defaultdict(float)
    ranks: dict[str, dict[str, int]] = defaultdict(dict)
    for name, ids in rankings.items():
        for i, d in enumerate(ids, 1):
            score[d] += 1.0 / (k + i)
            ranks[d][name] = i
    return [(d, round(s, 6), ranks[d]) for d, s in sorted(score.items(), key=lambda x: (-x[1], x[0]))]


def present(kind: str, src: dict[str, Any]) -> dict[str, Any]:
    """One search result in the shape agents and the search box read."""
    t = {k: src.get(k) for k in ("valid_from", "valid_to", "tx_from", "tx_to")}
    if kind == "facts":
        v = src.get("view") or {}
        return {"kind": "fact", "id": src["id"], "label": src.get("text"), "text": src.get("text"), "subject": src.get("subject_name"),
                "subject_id": src.get("subject_id"), "property": src.get("property_label"), "property_id": src.get("property_id"),
                "object": src.get("object_name") or src.get("value_norm"), "object_id": src.get("object_id"), "confidence": src.get("confidence"),
                "review": src.get("review"), "stance": src.get("stance"), "state": src.get("state"), "proof_count": src.get("proof_count"),
                "evidence": [{"quote": e.get("quote"), "doc_id": e.get("doc_id"), "doc_title": e.get("doc_title")} for e in (v.get("evidence") or [])[:3]], **t}
    if kind == "entities":
        return {"kind": "entity", "id": src["id"], "label": src.get("name"), "text": src.get("summary") or src.get("name"), "aliases": src.get("aliases"),
                "class_id": src.get("class_id"), "review": src.get("review"), "facts": src.get("facts"), "documents": src.get("documents"), **t}
    if kind == "chunks":
        return {"kind": "passage", "id": src["id"], "label": src.get("title"), "text": src.get("text"), "doc_id": src.get("doc_id"),
                "start": src.get("start"), "end": src.get("end"), "source_type": src.get("source_type"), **t}
    if kind == "schema":
        return {"kind": src.get("kind"), "id": src["id"], "label": src.get("label"), "text": src.get("definition") or src.get("hint") or "",
                "aliases": src.get("aliases"), "review": src.get("review"), **t}
    if kind == "documents":
        return {"kind": "document", "id": src["id"], "label": src.get("title"), "text": (src.get("body") or "")[:400], "source_type": src.get("source_type"), **t}
    raise ValueError(f"unknown kind {kind!r}")


class LocalIndex:
    """In-process index for the embedded store: the same documents, BM25 and cosine over them. Rebuilt when the
    version log moves (every write appends to it)."""

    def __init__(self, projector: Projector):
        self.p = projector
        self.stamp: tuple[Any, ...] | None = None
        self.docs: dict[str, dict[str, dict[str, Any]]] = {}
        self.toks: dict[str, dict[str, list[str]]] = {}
        self.df: dict[str, Counter[str]] = {}
        self.checked = 0.0
        self.seen: tuple[Any, ...] | None = None

    def _stamp(self) -> tuple[Any, ...]:
        st = self.p.st
        return (st.agg(S.versions, ("count", None), ("max", S.versions.c.tx_from), ("max", S.versions.c.tx_to)),
                st.agg(S.oplog, ("max", S.oplog.c.seq)), S.current_view())

    @staticmethod
    def text_of(kind: str, d: dict[str, Any]) -> str:
        parts: list[Any] = {"entities": [d.get("name"), *(d.get("aliases") or []), d.get("summary")], "facts": [d.get("text"), *(d.get("quotes") or [])],
                            "chunks": [d.get("text"), d.get("title")], "schema": [d.get("label"), *(d.get("aliases") or []), d.get("definition")],
                            "documents": [d.get("title"), d.get("body")]}[kind]
        return " ".join(str(x) for x in parts if x)

    def refresh(self) -> None:
        # Writes in this process bump the backend's generation, so they are seen at once; another process writing
        # the same file is noticed within two seconds.
        quick = (getattr(self.p.st.db, "generation", None), S.current_view())
        if quick == self.seen and time.time() - self.checked < 2.0:
            return
        stamp = self._stamp()
        self.checked, self.seen = time.time(), quick
        if stamp == self.stamp:
            return
        for kind in SEARCHABLE:
            build = getattr(self.p, kind)
            self.docs[kind] = {d["id"]: d for page in self.p.pages(kind) for d in build(page)}
            self.toks[kind] = {i: _WORD.findall(self.text_of(kind, d).lower()) for i, d in self.docs[kind].items()}
            self.df[kind] = Counter(t for toks in self.toks[kind].values() for t in set(toks))
        self.stamp = stamp

    @staticmethod
    def passes(kind: str, d: dict[str, Any], filters: dict[str, Any], when: When) -> bool:
        if kind == "entities" and d["status"] != "active" or kind == "facts" and not d["live"] or kind == "schema" and not d["active"]:
            return False
        if kind in ("chunks", "documents") and d.get("status") == "superseded":
            return False
        for k, v in filters.items():
            have = d.get(k)
            want = v if isinstance(v, list) else [v]
            if not (set(have) & set(want) if isinstance(have, list) else have in want):
                return False
        return when.holds(d) if when.any else True

    def rank(self, kind: str, q: str, qvec: list[float] | None, size: int, filters: dict[str, Any], when: When) -> dict[str, list[str]]:
        self.refresh()
        docs = {i: d for i, d in self.docs[kind].items() if self.passes(kind, d, filters, when)}
        out: dict[str, list[str]] = {}
        qt = _WORD.findall(q.lower())
        n = max(1, len(self.docs[kind]))
        avg = sum(len(t) for t in self.toks[kind].values()) / n or 1.0
        scores = {}
        for i in docs:
            toks = self.toks[kind][i]
            tf = Counter(toks)
            s = 0.0
            for t in qt:
                f = tf.get(t, 0) or (0.5 if any(x.startswith(t) for x in tf) else 0)  # a typed prefix still matches
                if f:
                    idf = math.log(1 + (n - self.df[kind].get(t, 0) + 0.5) / (self.df[kind].get(t, 0) + 0.5))
                    s += idf * f * 2.2 / (f + 1.2 * (0.25 + 0.75 * len(toks) / avg))
            if s > 0:
                head = _WORD.findall(str(docs[i].get("name") or docs[i].get("label") or docs[i].get("title") or "").lower())
                # a match in the name counts for more than one in the running text, as the field boosts do in the search engine's query
                scores[i] = s * (1 + 2 * sum(1 for t in qt if any(h.startswith(t) for h in head)) / len(qt))
        out["lexical"] = sorted(scores, key=lambda i: (-scores[i], i))[:size]
        if qvec is not None and kind in HAS_VECTOR:
            sims = {i: sum(a * b for a, b in zip(qvec, d["vector"])) for i, d in docs.items() if d.get("vector")}
            out["vector"] = [i for i in sorted(sims, key=lambda i: (-sims[i], i))[:size] if sims[i] > 0.15]
        return out


class Search:
    def __init__(self, store: Any, embedder: Any = None, index_url: str | None = None, **_: Any):
        import os

        self.st = store
        self.embedder = embedder or make_embedder()
        self.projector = Projector(store, self.embedder)
        self.local = LocalIndex(self.projector)
        self.graph: Any = None  # the out-of-process index (follow.LogIndex), when one is configured
        url = os.environ.get("ONTOSVC_SEARCH_URL", "") if index_url is None else index_url
        if url:
            from .follow import open_index

            self.graph = open_index(url, self)
        self._past: dict[tuple[Any, ...], LocalIndex] = {}

    @property
    def enabled(self) -> bool:
        """True when a search engine answers; False for the in-process index."""
        return self.graph is not None

    @property
    def engine(self) -> str:
        return self.graph.engine if self.graph is not None else "in-process"

    # ---- index maintenance -------------------------------------------------------------------------------
    def refresh(self) -> dict[str, Any]:
        """Bring the index up to date with the version log (the in-process index checks on every search)."""
        if self.graph is not None:
            return self.graph.refresh(force=True)
        self.local.checked = 0
        self.local.refresh()
        return {"engine": "in-process"}

    def reindex(self, kinds: list[str] | None = None, log: Any = None) -> dict[str, int]:
        """Rebuild documents from the rows."""
        if self.graph is not None:
            return self.graph.rebuild(kinds, log)
        self.local.stamp = None
        self.local.checked = 0
        self.local.refresh()
        return {k: len(v) for k, v in self.local.docs.items()}

    def ensure(self) -> dict[str, int]:
        return self.graph.refresh() if self.graph is not None else {}

    def status(self) -> dict[str, Any]:
        out: dict[str, Any] = {"engine": self.engine, "embedder": self.embedder.name, "store": self.st.db.describe()}
        if self.graph is not None:
            out.update(self.graph.status())
        else:
            self.local.refresh()
            out["documents"] = {k: len(v) for k, v in self.local.docs.items()}
        return out

    def _index_at(self, when: When) -> tuple[LocalIndex, Any]:
        """An in-process index of the documents as they were at a point of transaction time."""
        key = (when.valid_at, when.tx_at)
        if key not in self._past:
            while len(self._past) >= 4:
                self._past.pop(next(iter(self._past)))
            self._past[key] = LocalIndex(self.projector)
        return self._past[key], S.view(when.valid_at, when.tx_at)

    # ---- hybrid search -----------------------------------------------------------------------------------
    def search(self, q: str, kinds: list[str] | None = None, mode: str = "hybrid", limit: int = 10, filters: dict[str, Any] | None = None,
               when: When | None = None, budget_tokens: int | None = None, trace: bool = False, pool: int = 50) -> dict[str, Any]:
        """Search every requested kind and return one fused, ranked list per kind plus an overall list.

        mode: lexical (full text), vector (nearest neighbours), hybrid (both, fused by reciprocal rank).
        filters: exact-match field filters, e.g. {"class_path": "cls_x", "review": ["ACCEPTED", "REVIEWED"]}.
        when: point or period on valid time, or a point of transaction time (what we believed then: the search runs
              over the documents as they were at that point).
        budget_tokens: stop adding results once their text would exceed this many tokens (4 characters per token).
        """
        if mode not in ("hybrid", "lexical", "vector"):
            raise ValueError("mode is one of hybrid, lexical, vector")
        when = when or When()
        filters = filters or {}
        kinds = [k for k in (kinds or ["entities", "facts", "chunks", "schema"])]
        bad = [k for k in kinds if k not in SEARCHABLE]
        if bad:
            raise ValueError(f"unknown kind {bad[0]!r} (entities, facts, chunks, schema, documents)")
        if when.tx_from or when.tx_to:
            raise ValueError("transaction time is searched at a point: give tx_at (and optionally valid_at)")
        q = (q or "").strip()
        t0 = time.time()
        index, view = (self._index_at(when) if when.tx_at else (self.local, None))
        use_graph = self.graph is not None and view is None
        tr: dict[str, Any] = {"mode": mode, "engine": self.engine if use_graph else "in-process", "embedder": self.embedder.name, "retrievers": []}
        if not q:
            return {"query": q, "results": [], "by_kind": {}, **({"trace": tr} if trace else {})}
        qvec = self.embedder.embed([q])[0] if mode != "lexical" else None
        rankings: dict[str, dict[str, list[str]]] = {}
        sources: dict[str, dict[str, dict[str, Any]]] = defaultdict(dict)
        local_when = When(valid_at=when.valid_at, valid_from=when.valid_from, valid_to=when.valid_to)
        for kind in kinds:
            if use_graph:
                got, docs, took = self.graph.rank(kind, q, qvec, pool, filters, local_when, mode)
                rankings[kind], sources[kind] = got, docs
                tr["retrievers"] += [{"kind": kind, "retriever": n, "hits": len(ids), "took_ms": took.get(n)} for n, ids in got.items()]
                continue
            if view is not None:
                with view:
                    got = index.rank(kind, q, qvec, pool, filters, local_when)
            else:
                got = index.rank(kind, q, qvec, pool, filters, local_when)
            rankings[kind] = {n: ids for n, ids in got.items() if mode == "hybrid" or n == mode}
            sources[kind] = index.docs[kind]
            tr["retrievers"] += [{"kind": kind, "retriever": n, "hits": len(ids)} for n, ids in rankings[kind].items()]
        by_kind: dict[str, list[dict[str, Any]]] = {}
        merged: list[dict[str, Any]] = []
        for kind, rk in rankings.items():
            rows = []
            for i, score, ranks in rrf(rk)[:limit]:
                rows.append({**present(kind, sources[kind][i]), "score": score, **({"ranks": ranks} if trace else {})})
            by_kind[kind] = rows
            merged += rows
        merged.sort(key=lambda r: (-r["score"], r["id"]))
        merged = merged[:limit]
        used = 0
        if budget_tokens:
            kept = []
            for r in merged:
                cost = max(1, len((r.get("text") or "") + (r.get("label") or "")) // 4)
                if kept and used + cost > budget_tokens:
                    break
                kept.append(r)
                used += cost
            merged = kept
        out: dict[str, Any] = {"query": q, "results": merged, "by_kind": by_kind}
        if budget_tokens:
            out["tokens"] = used
        if trace:
            tr["took_ms"] = round((time.time() - t0) * 1000, 1)
            tr["fusion"] = {"method": "reciprocal rank", "k": RRF_K}
            out["trace"] = tr
        return out
