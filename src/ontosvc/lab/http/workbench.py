"""Routes behind the workbench screens: browse, search, correct."""
from __future__ import annotations

from typing import Any
from fastapi import APIRouter, HTTPException
from ontosvc.ontology import OpError
from ontosvc.service import Service
from ontosvc.explore import EntityNew, EntityPatch, Explorer, FactEdit, FactNew, MergeMany, NotDuplicate, RetypeMany


def build_router(svc: Service, dep: list[Any]) -> APIRouter:
    ex = Explorer(svc)
    r = APIRouter(prefix="/ui", dependencies=dep, tags=["workbench"])

    def guard(fn: Any, *a: Any, **kw: Any) -> Any:
        try:
            return fn(*a, **kw)
        except KeyError as e:
            raise HTTPException(404, f"not found: {e}") from e
        except (ValueError, OpError, RuntimeError) as e:
            raise HTTPException(409 if isinstance(e, OpError) else 400, str(e)) from e

    @r.get("/summary")
    def summary() -> dict[str, Any]:
        return ex.summary()

    @r.get("/graph")
    def graph(version: str | None = None) -> dict[str, Any]:
        return guard(ex.graph, version)

    @r.get("/elements/{eid}")
    def element(eid: str) -> dict[str, Any]:
        return guard(ex.element, eid)

    @r.get("/entities")
    def entities(q: str = "", class_id: str = "", review: str = "", sort: str = "name", offset: int = 0, limit: int = 50) -> dict[str, Any]:
        return ex.entities(q, class_id, review, sort, offset, min(limit, 500))

    @r.post("/entities", status_code=201)
    def add_entity(body: EntityNew) -> dict[str, Any]:
        return guard(ex.add_entity, body)

    @r.post("/entities/merge")
    def merge_many(body: MergeMany) -> dict[str, Any]:
        return guard(ex.merge_many, body)

    @r.post("/entities/retype")
    def retype_many(body: RetypeMany) -> dict[str, Any]:
        return guard(ex.retype_many, body)

    @r.post("/entities/not-duplicate")
    def not_duplicate(body: NotDuplicate) -> dict[str, Any]:
        return guard(ex.not_duplicate, body)

    @r.get("/entities/{eid}")
    def entity(eid: str) -> dict[str, Any]:
        return guard(ex.entity, eid)

    @r.patch("/entities/{eid}")
    def patch_entity(eid: str, body: EntityPatch) -> dict[str, Any]:
        return guard(ex.patch_entity, eid, body)

    @r.get("/facts")
    def facts(q: str = "", review: str = "", state: str = "live", property_id: str = "", class_id: str = "", entity_id: str = "",
              doc_id: str = "", flagged: bool | None = None, min_conf: float | None = None, max_conf: float | None = None,
              sort: str = "recent", offset: int = 0, limit: int = 50) -> dict[str, Any]:
        return ex.facts(q, review, state, property_id, class_id, entity_id, doc_id, flagged, min_conf, max_conf, sort, offset,
                        min(limit, 500))

    @r.post("/facts", status_code=201)
    def add_fact(body: FactNew) -> dict[str, Any]:
        return guard(ex.add_fact, body)

    @r.get("/facts/{fid}")
    def fact(fid: str) -> dict[str, Any]:
        return guard(ex.fact, fid)

    @r.post("/facts/{fid}/edit")
    def edit_fact(fid: str, body: FactEdit) -> dict[str, Any]:
        return guard(ex.edit_fact, fid, body)

    @r.get("/queue")
    def queue(kind: str = "", offset: int = 0, limit: int = 30) -> dict[str, Any]:
        return ex.queue(kind, offset, min(limit, 200))

    @r.get("/changesets")
    def changesets() -> list[dict[str, Any]]:
        return ex.changesets()

    @r.get("/changesets/{cs_id}")
    def changeset(cs_id: str) -> dict[str, Any]:
        return guard(ex.changeset, cs_id)

    @r.get("/documents")
    def documents(q: str = "", source_type: str = "", offset: int = 0, limit: int = 50) -> dict[str, Any]:
        return ex.documents(q, source_type, offset, min(limit, 500))

    @r.get("/documents/{doc_id}")
    def document(doc_id: str) -> dict[str, Any]:
        return guard(ex.document, doc_id)

    @r.get("/search")
    def search(q: str = "") -> dict[str, Any]:
        return ex.search(q)

    @r.get("/history")
    def history(layer: str = "", humans_only: bool = False, before: int | None = None, limit: int = 60) -> dict[str, Any]:
        return ex.history(layer, humans_only, before, min(limit, 200))

    @r.get("/rules")
    def rules() -> list[dict[str, Any]]:
        return ex.rules()

    @r.get("/versions")
    def versions() -> list[dict[str, Any]]:
        return ex.versions()

    return r
