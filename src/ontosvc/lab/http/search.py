"""Routes for hybrid search, time travel and index status."""
from __future__ import annotations

from typing import Any
from fastapi import APIRouter, HTTPException
from ontosvc.search.core import When
from ontosvc.search.query import _filters, run_search


def _when(valid_at: str | None, tx_at: str | None, valid_from: str | None, valid_to: str | None, tx_from: str | None, tx_to: str | None) -> When:
    try:
        return When(valid_at, tx_at, valid_from, valid_to, tx_from, tx_to)
    except ValueError as e:
        raise HTTPException(400, str(e)) from e



def build_router(svc: Any, dep: list[Any]) -> APIRouter:
    r = APIRouter(prefix="/search", dependencies=dep, tags=["search"])

    @r.get("")
    def search(q: str, kinds: str = "", mode: str = "hybrid", limit: int = 10, class_id: str | None = None, review: str | None = None,
               property_id: str | None = None, entity_id: str | None = None, doc_id: str | None = None, valid_at: str | None = None,
               tx_at: str | None = None, valid_from: str | None = None, valid_to: str | None = None, tx_from: str | None = None,
               tx_to: str | None = None, budget_tokens: int | None = None, trace: bool = False) -> dict[str, Any]:
        """Hybrid search over entities, facts, source passages and the schema: BM25 and vector retrieval fused by reciprocal rank.
        `valid_*` and `tx_*` restrict by valid time and transaction time, as a point (`_at`) or a period (`_from`, `_to`)."""
        try:
            return run_search(svc, q, [k for k in kinds.split(",") if k] or None, mode, max(1, min(limit, 200)),
                              _filters(class_id, review, property_id, entity_id, doc_id), _when(valid_at, tx_at, valid_from, valid_to, tx_from, tx_to),
                              budget_tokens, trace)
        except ValueError as e:
            raise HTTPException(400, str(e)) from e

    @r.get("/status")
    def status() -> dict[str, Any]:
        """Which engine answers, how many documents of each kind are indexed, and where the index is in the version log."""
        return svc.search.status()

    @r.post("/reindex")
    def reindex(kinds: str = "") -> dict[str, int]:
        """Rebuild the search documents from the rows."""
        return svc.search.reindex([k for k in kinds.split(",") if k] or None)

    @r.get("/similar/{entity_id}")
    def similar(entity_id: str, limit: int = 10) -> list[dict[str, Any]]:
        """Entities that may be the same thing as this one (by name and by vector)."""
        e = svc.store.entity(entity_id)
        if e is None:
            raise HTTPException(404, f"not found: {entity_id}")
        r = svc.search.search(" ".join([e["name"], *(e.get("aliases") or [])]), ["entities"], "hybrid", limit + 1)
        return [x for x in r["results"] if x["id"] != e["id"]][:limit]

    return r
