"""Search use cases shared by the lab router and the agent tools: filters per read model and one merged ranked search."""
from __future__ import annotations

from typing import Any

from .. import telemetry
from .core import When


def _filters(class_id: str | None = None, review: str | None = None, property_id: str | None = None, entity_id: str | None = None,
             doc_id: str | None = None) -> dict[str, dict[str, Any]]:
    """Per read model, the exact-match filters that make sense for it."""
    rv = [r for r in (review or "").upper().split(",") if r]
    f: dict[str, dict[str, Any]] = {"entities": {}, "facts": {}, "chunks": {}, "schema": {}, "documents": {}}
    if class_id:
        f["entities"]["class_path"] = class_id
        f["facts"]["classes"] = class_id
    if rv:
        f["entities"]["review"] = f["facts"]["review"] = f["schema"]["review"] = rv
    if property_id:
        f["facts"]["property_id"] = property_id
    if entity_id:
        f["facts"]["ends"] = entity_id
    if doc_id:
        f["facts"]["doc_ids"] = doc_id
        f["chunks"]["doc_id"] = doc_id
    return f


def run_search(svc: Any, q: str, kinds: list[str] | None, mode: str, limit: int, filters: dict[str, dict[str, Any]], when: When,
               budget_tokens: int | None, trace: bool) -> dict[str, Any]:
    """One hybrid search per kind (filters differ by kind), merged into one ranked list."""
    kinds = kinds or ["entities", "facts", "chunks", "schema"]
    s = svc.search
    with telemetry.span("argus.search", resource=mode, mode=mode, kinds=",".join(kinds), limit=limit,
                        past=bool(when.valid_at or when.tx_at)), telemetry.timed("argus.search.latency", mode=mode):
        parts = [s.search(q, [k], mode, limit, filters.get(k) or None, when, None, trace) for k in kinds]
    telemetry.count("argus.search.queries", mode=mode)
    merged = sorted((r for p in parts for r in p["results"]), key=lambda r: (-r["score"], r["id"]))[:limit]
    out: dict[str, Any] = {"query": q.strip(), "results": merged, "by_kind": {k: v for p in parts for k, v in p["by_kind"].items()}}
    if budget_tokens:
        used, kept = 0, []
        for r in merged:
            cost = max(1, len((r.get("text") or "") + (r.get("label") or "")) // 4)
            if kept and used + cost > budget_tokens:
                break
            kept.append(r)
            used += cost
        out.update(results=kept, tokens=used, budget_tokens=budget_tokens)
    telemetry.histogram("argus.search.results", len(out["results"]), mode=mode)
    if trace:
        out["trace"] = {**parts[0]["trace"], "retrievers": [x for p in parts for x in p["trace"]["retrievers"]],
                        "took_ms": round(sum(p["trace"].get("took_ms", 0) for p in parts), 1)} if parts and "trace" in parts[0] else {}
    return out




def register_tools(server: Any, svc: Any) -> None:
    """Retrieval tools for agents on the MCP server."""

    @server.tool()
    def search(query: str, kinds: list[str] | None = None, mode: str = "hybrid", limit: int = 10, budget_tokens: int | None = None,
               valid_at: str | None = None, tx_at: str | None = None, trace: bool = False) -> dict[str, Any]:
        """Hybrid search (keywords and meaning, fused by reciprocal rank) over entities, facts, source passages and the schema.
        kinds: any of entities, facts, chunks, schema, documents. budget_tokens caps the size of the answer.
        valid_at: only what held in the world at that time. tx_at: what the system believed at that time. trace: show which retriever found what."""
        return run_search(svc, query, kinds, mode, max(1, min(limit, 50)), {}, When(valid_at=valid_at, tx_at=tx_at), budget_tokens, trace)

    @server.tool()
    def search_facts(query: str, entity_id: str | None = None, property_id: str | None = None, class_id: str | None = None,
                     review: str | None = None, valid_at: str | None = None, limit: int = 15, budget_tokens: int | None = None,
                     trace: bool = False) -> dict[str, Any]:
        """Find facts by meaning or wording, each with confidence, review status, both time axes and up to three source quotes.
        Narrow by entity, property, class or review status (comma-separated: ACCEPTED, REVIEWED, UNREVIEWED)."""
        return run_search(svc, query, ["facts"], "hybrid", max(1, min(limit, 50)), _filters(class_id, review, property_id, entity_id),
                          When(valid_at=valid_at), budget_tokens, trace)

    @server.tool()
    def neighbours(entity_id: str, depth: int = 1, limit: int = 40) -> dict[str, Any]:
        """The entities linked to this one and the facts that link them, up to two steps away."""
        from ..graphview import GraphView

        g = GraphView(svc).graph(focus=entity_id, depth=depth, limit=max(2, min(limit, 200)))
        names = {n["id"]: n["name"] for n in g["nodes"]}
        return {"nodes": [{"id": n["id"], "name": n["name"], "class": n["class"], "more_neighbours": n["more"]} for n in g["nodes"]],
                "edges": [{"subject": names.get(e["source"]), "property": e["label"], "object": names.get(e["target"]), "facts": e["count"],
                           "confidence": e["confidence"], "review": e["review"]} for e in g["edges"]], "truncated": g["truncated"]}

    @server.tool()
    def facts_as_of(valid_at: str | None = None, tx_at: str | None = None, subject_id: str | None = None, property_id: str | None = None,
                    query: str = "", limit: int = 30) -> dict[str, Any]:
        """Time travel: the facts as the system believed them at tx_at (transaction time) that held in the world at valid_at (valid time).
        Leave tx_at out for the current belief. `query` narrows to facts whose wording matches."""
        from .. import store as S
        from ..explore import Explorer

        with S.view(valid_at, tx_at):
            ex = Explorer(svc)
            r = ex.facts(q=query, property_id=property_id or "", entity_id=subject_id or "", limit=max(1, min(limit, 200)))
        items = [f for f in r["items"] if not subject_id or (f.get("subject") or {}).get("id") == subject_id]
        return {"total": len(items) if subject_id else r["total"], "valid_at": valid_at, "tx_at": tx_at,
                "items": [{"id": f["id"], "subject": (f.get("subject") or {}).get("name"), "property": f["property"]["label"],
                           "object": (f.get("object") or {}).get("name") if f.get("object") else f.get("value"), "confidence": f.get("confidence"),
                           "review": f.get("review"), "valid_from": f.get("valid_from"), "valid_to": f.get("valid_to")} for f in items]}
