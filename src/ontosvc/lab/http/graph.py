"""Routes of the graph view."""
from __future__ import annotations

from typing import Any
from fastapi import APIRouter, HTTPException
from ontosvc.service import Service
from ontosvc.graphview import GraphView


def build_router(svc: Service, dep: list[Any]) -> APIRouter:
    gv = GraphView(svc)
    r = APIRouter(prefix="/ui/instances", dependencies=dep, tags=["workbench"])

    @r.get("/graph")
    def graph(focus: str = "", depth: int = 1, class_id: str = "", property_id: str = "", review: str = "", min_conf: float = 0.0,
              flagged: bool = False, hide: str = "", limit: int = 150) -> dict[str, Any]:
        try:
            return gv.graph(focus, depth, class_id, property_id, review, min_conf, flagged, hide, limit)
        except KeyError as e:
            raise HTTPException(404, f"not found: {e}") from e

    @r.get("/facts")
    def facts(ids: str = "") -> list[dict[str, Any]]:
        return gv.facts(ids)

    @r.get("/paths")
    def paths(a: str, b: str, max_hops: int = 4, limit: int = 3) -> dict[str, Any]:
        """How two entities are connected: the shortest chains of facts between them, with a quote for each step."""
        try:
            return gv.paths(a, b, max_hops, max(1, min(limit, 10)))
        except KeyError as e:
            raise HTTPException(404, f"not found: {e}") from e

    return r
