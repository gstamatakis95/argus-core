"""Routes of the Timeline screen."""
from __future__ import annotations

from typing import Any
from fastapi import APIRouter, FastAPI, HTTPException
from ontosvc import store as S
from ontosvc.service import Service
from ontosvc.film import film


def install(app: FastAPI, svc: Service, dep: list[Any]) -> None:
    r = APIRouter(prefix="/temporal", dependencies=dep, tags=["temporal"])

    @r.get("/film")
    def film_(focus: str = "", limit: int = 150) -> dict[str, Any]:
        """Every version of every fact in a slice of the graph, plus the steps of the knowledge axis: what a screen
        needs to show the graph at any (valid_at, tx_at) without asking again. `focus` is an entity id."""
        with S.view():  # always the whole record, whatever point the caller is looking at
            try:
                return film(svc, focus, limit)
            except KeyError as e:
                raise HTTPException(404, f"no such entity: {e}") from e

    app.include_router(r)
