"""Routes for watches and change alerts."""
from __future__ import annotations

from typing import Any
from urllib.parse import unquote
from fastapi import APIRouter, HTTPException, Request
from ontosvc import bitemporal as bt
from ontosvc.service import Service
from ontosvc.alerts import Alerts, ExtendIn, IdsIn, PrefsIn, SnoozeIn, StateIn, WatchIn, WatchPatch


def install(app: Any, svc: Service, dep: list[Any]) -> Alerts:
    """Mount the alert routes. They live under /ui/team so that the team gate names the caller and the workbench
    treats them as present-only (alerts are about now, whatever point in time the screens are looking at)."""
    al = Alerts(svc, getattr(app.state, "team", None))
    app.include_router(build_router(al, dep))
    app.state.alerts = al
    return al


def build_router(al: Alerts, dep: list[Any]) -> APIRouter:
    r = APIRouter(prefix="/ui/team/alerts", dependencies=dep, tags=["alerts"])

    def who(request: Request) -> str:
        return unquote(request.headers.get("x-ontosvc-actor", "")) or "reviewer"

    def guard(fn: Any, *a: Any, **kw: Any) -> Any:
        try:
            return fn(*a, **kw)
        except KeyError as e:
            raise HTTPException(404, f"not found: {e}") from e
        except PermissionError as e:
            raise HTTPException(403, str(e)) from e
        except ValueError as e:
            raise HTTPException(400, str(e)) from e

    @r.get("")
    def list_(request: Request, kind: str = "", state: str = "open", entity_id: str = "", limit: int = 200) -> dict[str, Any]:
        """The caller's alerts, newest first, with counts per kind. Looks for new changes first when anything was written."""
        al.scan(force=False)
        return al.list(who(request), kind, state, entity_id, min(limit, 500))

    @r.get("/count")
    def count(request: Request) -> dict[str, Any]:
        """Open and unread alerts of the caller and the newest unread ones. The workbench polls this."""
        al.scan(force=False)
        return al.count(who(request))

    @r.post("/scan")
    def scan(today: str = "") -> dict[str, Any]:
        """Look for changes now. `today` (a day) moves the clock for end dates, to see what a later day would raise."""
        return guard(al.scan, bt.norm_time(today) if today else None)

    @r.post("/read")
    def read(request: Request, body: IdsIn) -> dict[str, Any]:
        return al.mark_read(who(request), body.ids)

    @r.post("/done")
    def done(request: Request, body: IdsIn) -> dict[str, Any]:
        return al.done_all(who(request), body.ids)

    @r.get("/watches")
    def my_watches(request: Request) -> list[dict[str, Any]]:
        return al.my_watches(who(request))

    @r.get("/watching")
    def watching(request: Request, kind: str, id: str) -> dict[str, Any]:  # noqa: A002
        return al.watching(who(request), kind, id)

    @r.post("/watches", status_code=201)
    def watch(request: Request, body: WatchIn) -> dict[str, Any]:
        return guard(al.watch, who(request), body)

    @r.patch("/watches/{wid}")
    def patch_watch(request: Request, wid: str, body: WatchPatch) -> dict[str, Any]:
        return guard(al.patch_watch, who(request), wid, body)

    @r.delete("/watches/{wid}")
    def unwatch(request: Request, wid: str) -> dict[str, Any]:
        return guard(al.unwatch, who(request), wid)

    @r.get("/prefs")
    def get_prefs(request: Request) -> dict[str, Any]:
        return al.get_prefs(who(request))

    @r.put("/prefs")
    def set_prefs(request: Request, body: PrefsIn) -> dict[str, Any]:
        return al.set_prefs(who(request), body)

    @r.post("/{aid}/state")
    def state(request: Request, aid: str, body: StateIn) -> dict[str, Any]:
        return guard(al.set_state, who(request), aid, body.state)

    @r.post("/{aid}/snooze")
    def snooze(request: Request, aid: str, body: SnoozeIn) -> dict[str, Any]:
        return guard(al.snooze, who(request), aid, body.days)

    @r.post("/{aid}/extend")
    def extend(request: Request, aid: str, body: ExtendIn) -> dict[str, Any]:
        return guard(al.extend, who(request), aid, body.valid_to)

    return r
