"""Routes of the Ask screen: answers with cited facts on both time axes."""
from __future__ import annotations

from typing import Any
from fastapi import APIRouter, FastAPI, HTTPException
from ontosvc.ask import ask, suggestions, writer_status


# ---- routes and tools --------------------------------------------------------------------------------------------------
def install(app: FastAPI, svc: Any, dep: list[Any]) -> None:
    r = APIRouter(prefix="/ask", dependencies=dep, tags=["ask"])

    @r.get("")
    def ask_(q: str, valid_at: str | None = None, tx_at: str | None = None, world: str | None = None, known: str | None = None,
             entities: str = "", properties: str = "", mode: str = "rules") -> dict[str, Any]:
        """Answer a question from the graph. Every sentence cites the facts it rests on, and every fact its source quotes.
        A time in the question is read on the right axis: "in March" is a time in the world, "what did we believe in March"
        a time of our knowledge. `valid_at` / `tx_at` set the point to read at when the question names none; `world` / `known`
        (a day, an instant or `now`) set it whatever the question says. `entities` / `properties` are the ids the previous
        answer was about, for a follow-up that names none. `mode=rules` costs nothing; `mode=claude` has a model word the
        answer from the same facts."""
        if mode not in ("rules", "claude"):
            raise HTTPException(400, "mode is rules or claude")
        try:
            return ask(svc, q, valid_at, tx_at, world, known, [x for x in entities.split(",") if x], [x for x in properties.split(",") if x], mode)
        except ValueError as e:
            raise HTTPException(400, str(e)) from e

    @r.get("/suggest")
    def suggest() -> dict[str, Any]:
        """Starter questions written from what is in the graph."""
        return {**suggestions(svc), "writer": writer_status(svc)}

    app.include_router(r)
