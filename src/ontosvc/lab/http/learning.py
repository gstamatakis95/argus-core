"""Routes of the Learning screen and the learned review order."""
from __future__ import annotations

from typing import Any
from ontosvc.active import Active


def install(app: Any, svc: Any, dep: list[Any]) -> Active:
    """Attach the learner to the service (the team queue finds it there) and mount the Learning routes."""
    from fastapi import APIRouter

    svc.active = Active(svc)
    r = APIRouter(prefix="/ui/learn", dependencies=dep, tags=["learning"])

    @r.get("")
    def learning() -> dict[str, Any]:
        return svc.active.overview()

    app.include_router(r)
    return svc.active
