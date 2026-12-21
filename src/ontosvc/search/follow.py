"""The port for a search engine outside the process, and the part every such engine shares: following the log.

A `LogIndex` keeps one engine's copy of the projected documents (project.py) current by following the version log,
which is the store's transactional outbox: every write appends versions (and TBox ops) in the same transaction as
its rows. `refresh()` reads the versions that opened or closed since its cursor, asks the dependency map which
documents they touch, and rewrites those. The cursor lives in the engine next to the documents, so any process can
run the refresh: the request that wants to read its own write, or the platform's relay that keeps lag low.

An adapter (the platform's OpenSearch index) implements the storage hooks and `rank`; adapters are registered
under the `ontosvc.search_indexes` entry point group by URL scheme and chosen by ONTOSVC_SEARCH_URL. Without one,
search runs in process (core.LocalIndex).
"""
from __future__ import annotations

import threading
import time
from collections import defaultdict
from typing import Any, Iterable

from .. import store as S
from .. import telemetry
from .project import KINDS

INDEX_ENTRY_POINTS = "ontosvc.search_indexes"
REV = 1  # raise when the shape of a stored document changes: indexes are then rebuilt
HAS_VECTOR = ("entities", "facts", "chunks", "schema")
OVERLAP_S = 5.0  # versions are re-read this far behind the cursor: a transaction that took its time is never missed


class LogIndex:
    """Base of every out-of-process search index. Subclasses implement the hooks marked `adapter`."""

    engine = "?"

    def __init__(self, search: Any):
        self.search, self.st, self.p = search, search.st, search.projector
        self.dims = search.embedder.dims
        self.lock = threading.Lock()
        self.checked = 0.0
        self._gen = -1  # the store's write generation at the last refresh
        self._seen: dict[str, Any] = {}  # vid -> tx_to of versions inside the overlap window, already applied
        self.last: dict[str, Any] = {}

    # ---- adapter hooks ---------------------------------------------------------------------------------------
    def setup(self) -> None:
        """Create the indexes (idempotent); recreate any whose vector size differs from `self.dims`."""
        raise NotImplementedError

    def state(self) -> dict[str, Any] | None:
        """The stored cursor and build stamp, or None before the first build."""
        raise NotImplementedError

    def set_state(self, **vals: Any) -> None:
        raise NotImplementedError

    def put(self, kind: str, docs: list[dict[str, Any]]) -> None:
        """Write (insert or replace) projected documents of one kind, visible to the next search."""
        raise NotImplementedError

    def remove(self, kind: str, ids: list[str]) -> None:
        raise NotImplementedError

    def drop(self, kind: str) -> None:
        """Remove every document of one kind."""
        raise NotImplementedError

    def _fact_links(self, fact_ids: list[str]) -> Iterable[tuple[list[str] | None, list[str] | None]]:
        """For stored fact documents: their `ends` (entity ids) and `doc_ids`, as last written."""
        raise NotImplementedError

    def counts(self) -> dict[str, int]:
        raise NotImplementedError

    def rank(self, kind: str, q: str, qvec: list[float] | None, size: int, filters: dict[str, Any], when: Any,
             mode: str) -> tuple[dict[str, list[str]], dict[str, dict[str, Any]], dict[str, float]]:
        """Ranked ids per retriever ("lexical", "vector"), the documents they name, and the time each took in ms."""
        raise NotImplementedError

    # ---- writing documents -----------------------------------------------------------------------------------
    def _write(self, kind: str, ids: list[str] | None) -> dict[str, int]:
        """Rebuild the named documents (all of them for None) and remove the ones whose row is gone."""
        n_up = n_del = 0
        pages = self.p.pages(kind) if ids is None else ([ids] if kind == "schema" else [ids[i:i + 400] for i in range(0, len(ids), 400)])
        for page in pages:
            docs = self.p.schema(None if ids is None else page) if kind == "schema" else getattr(self.p, kind)(page)
            keep = {d["id"] for d in docs}
            gone = [i for i in page if i not in keep] if ids is not None else []
            if gone:
                self.remove(kind, gone)
                n_del += len(gone)
            if docs:
                self.put(kind, docs)
            n_up += len(docs)
        return {"written": n_up, "removed": n_del}

    def rebuild(self, kinds: list[str] | None = None, log: Any = None) -> dict[str, int]:
        """Build the named kinds (default: all) from the rows. The cursor is taken first, so nothing written during
        the build is missed by the next refresh."""
        with self.lock:
            return self._rebuild(kinds, log)

    def _rebuild(self, kinds: list[str] | None = None, log: Any = None) -> dict[str, int]:
        self.setup()
        cur = self._cursor()
        out = {}
        for kind in kinds or list(KINDS):
            self.drop(kind)
            out[kind] = self._write(kind, None)["written"]
            if log:
                log(f"{kind}: {out[kind]} documents")
        self.set_state(tx=cur["tx"], seq=cur["seq"], dims=self.dims, rev=REV, embedder=self.search.embedder.name, built_at=S.now())
        self._seen.clear()
        self.checked = time.time()
        return out

    def _cursor(self) -> dict[str, Any]:
        V, O = S.versions, S.oplog
        a, b = self.st.raw_agg(V, ("max", V.c.tx_from), ("max", V.c.tx_to))
        return {"tx": max(a or "", b or ""), "seq": int(self.st.raw_agg(O, ("max", O.c.seq))[0] or 0)}

    # ---- following the log -------------------------------------------------------------------------------------
    def _quiet(self) -> bool:
        """Nothing written by this process since the last refresh, and another process had its chance recently."""
        return getattr(self.st.db, "generation", 0) == self._gen and time.time() - self.checked < 2.0

    def lag_seconds(self) -> float | None:
        """How far the index is behind the newest version in the log (None before the first build)."""
        st = self.state()
        if st is None:
            return None
        newest = self._cursor()["tx"]
        return max(0.0, _secs(newest) - _secs(st.get("tx") or "")) if newest else 0.0

    def refresh(self, force: bool = False) -> dict[str, Any]:
        """Apply what the version log says changed since the last refresh. Cheap when nothing did: a write in this
        process is noticed at once (read your own writes), one in another process within two seconds."""
        if not force and self._quiet():
            return {}
        t0 = time.perf_counter()
        try:
            out = self._refresh(force)
        except Exception:
            telemetry.count("argus.relay.errors")
            raise
        if out:
            telemetry.count("argus.relay.batches")
            telemetry.count("argus.relay.versions", out.get("versions", 0))
            telemetry.count("argus.relay.ops", out.get("ops", 0))
            telemetry.histogram("argus.relay.batch.duration", time.perf_counter() - t0)
            # how far behind the log the read side was when this batch started (0 once it has caught up)
            telemetry.gauge("argus.relay.lag_seconds", max(0.0, time.time() - _secs(out.get("_oldest", "")))
                            if out.get("_oldest") else 0.0)
            out.pop("_oldest", None)
        return out

    def _refresh(self, force: bool) -> dict[str, Any]:
        with self.lock:
            if not force and self._quiet():
                return {}
            self._gen = getattr(self.st.db, "generation", 0)
            self.checked = time.time()
            st = self.state()
            if st is None or st.get("dims") != self.dims or st.get("rev") != REV or st.get("embedder") != self.search.embedder.name:
                return {"rebuilt": self._rebuild()}
            t0 = time.time()
            V, O = S.versions, S.oplog
            since = st.get("tx") or ""
            back = _minus(since, OVERLAP_S)
            rows = self.st.raw_rows(V, (V.c.tx_from > back) | (V.c.tx_to > back), cols=["vid", "kind", "id", "data", "tx_from", "tx_to"])
            fresh = [r for r in rows if self._seen.get(r["vid"], "-") != r["tx_to"]]
            ops = self.st.raw_rows(O, O.c.seq > int(st.get("seq") or 0), order=O.c.seq)
            if not fresh and not ops:
                return {}
            affected: dict[str, set[str]] = defaultdict(set)
            for r in fresh:
                data = r["data"] if isinstance(r["data"], dict) else {}
                row = {**data, ("target_id" if r["kind"] == "review_tags" else "id"): r["id"]}
                for kind, ids in self.p.affected(r["kind"], row).items():
                    affected[kind] |= ids
            for r in ops:
                for kind, ids in self.p.affected("oplog", r).items():
                    affected[kind] |= ids
            # a fact that moved to other entities leaves its old ends with other counts; its old documents named them
            facts = sorted(affected.get("facts") or ())
            for i in range(0, len(facts), 1000):
                for ends, doc_ids in self._fact_links(facts[i:i + 1000]):
                    affected["entities"] |= set(ends or [])
                    affected["documents"] |= set(doc_ids or [])
            stats = {}
            for kind in KINDS:
                ids = affected.get(kind)
                if not ids:
                    continue
                if kind == "schema" and "*" in ids:
                    self.drop("schema")
                    stats[kind] = self._write(kind, None)
                else:
                    stats[kind] = self._write(kind, sorted(i for i in ids if i != "*"))
            newest = max([since, *(r["tx_from"] or "" for r in rows), *(r["tx_to"] or "" for r in rows)])
            edge = _minus(newest, OVERLAP_S)
            self._seen = {r["vid"]: r["tx_to"] for r in rows if (r["tx_from"] or "") > edge or (r["tx_to"] or "") > edge}
            self.set_state(tx=newest, seq=max([int(st.get("seq") or 0), *(int(r["seq"]) for r in ops)]))
            self.last = {"versions": len(fresh), "ops": len(ops), "written": stats, "took_ms": round((time.time() - t0) * 1000, 1), "at": S.now()}
            oldest = min([*(r["tx_from"] or "" for r in fresh if r["tx_from"]), *(r.get("created_at") or "" for r in ops if r.get("created_at"))],
                         default="")
            return {**self.last, "_oldest": oldest}

    def status(self) -> dict[str, Any]:
        self.refresh()
        return {"documents": self.counts(), "state": self.state(), "last_refresh": self.last}


def open_index(url: str, search: Any) -> LogIndex:
    """The adapter registered for the URL's scheme (`opensearch` for http(s) URLs given as opensearch+https://...)."""
    from importlib.metadata import entry_points

    scheme = url.split(":", 1)[0].split("+", 1)[0]
    for ep in entry_points(group=INDEX_ENTRY_POINTS):
        if ep.name == scheme:
            return ep.load()(url, search)  # type: ignore[no-any-return]
    raise ValueError(f"no search index for {scheme}:// (install ontoplatform for opensearch)")


def _secs(ts: str) -> float:
    import datetime as dt

    if not ts:
        return 0.0
    t = dt.datetime.fromisoformat(ts.replace("Z", "+00:00"))
    if t.tzinfo is None:
        t = t.replace(tzinfo=dt.timezone.utc)
    return t.timestamp()


def _minus(ts: str, seconds: float) -> str:
    """An ISO time `seconds` earlier (the log's times are UTC with microseconds; text order is time order)."""
    import datetime as dt

    if not ts:
        return ""
    try:
        t = dt.datetime.fromisoformat(ts.replace("Z", "+00:00"))
    except ValueError:
        return ""
    if t.tzinfo is None:
        t = t.replace(tzinfo=dt.timezone.utc)
    return (t - dt.timedelta(seconds=seconds)).astimezone(dt.timezone.utc).strftime("%Y-%m-%dT%H:%M:%S.%f+00:00")
