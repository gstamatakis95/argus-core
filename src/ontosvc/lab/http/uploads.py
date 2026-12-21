"""Routes for files dropped on the workbench."""
from __future__ import annotations

import re
from typing import Any
from urllib.parse import unquote
from fastapi import APIRouter, HTTPException, Query, Request
from starlette.concurrency import run_in_threadpool
from ontosvc.service import Service
from ontosvc.uploads import Uploads, clean_name, log


def build_router(svc: Service, dep: list[Any]) -> tuple[APIRouter, Uploads]:
    up = Uploads(svc)
    r = APIRouter(prefix="/ui/uploads", dependencies=dep, tags=["workbench"])

    @r.post("", status_code=202)
    async def add(request: Request, name: str = Query(description="File name with its extension; the extension decides how the file is read."),
                  modified: str | None = Query(default=None, description="Last-modified day of the file (YYYY-MM-DD); dates the source when the file itself carries no date.")) -> dict[str, Any]:
        """Hand over one file: the request body is the file itself. Answers at once; reading and extraction go on in the background."""
        size = request.headers.get("content-length", "")
        if size.isdigit() and int(size) > up.max_bytes:
            raise HTTPException(413, f"{clean_name(name)} is larger than {svc.settings.upload_max_mb} MB.")
        data = await request.body()
        by = unquote(request.headers.get("x-ontosvc-actor", ""))
        if modified and not re.fullmatch(r"\d{4}-\d{2}-\d{2}", modified):
            modified = None
        try:
            return await run_in_threadpool(up.accept, name, data, by, modified)
        except OverflowError as e:
            raise HTTPException(413, str(e)) from e
        except ValueError as e:
            raise HTTPException(415 if "kind of file" in str(e) else 400, str(e)) from e

    @r.get("")
    def recent(ids: str = "", limit: int = 30) -> dict[str, Any]:
        return up.list([i for i in ids.split(",") if i] or None, min(limit, 200))

    @r.get("/{upload_id}")
    def one(upload_id: str) -> dict[str, Any]:
        try:
            return up.get(upload_id)
        except KeyError as e:
            raise HTTPException(404, "no such upload") from e

    try:
        up.recover()
    except Exception:  # noqa: BLE001  never keep the API from starting
        log.exception("could not recover unfinished uploads")
    return r, up
