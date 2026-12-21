"""Routes for people, roles, discussion, assignment and the role gate."""
from __future__ import annotations

from typing import Any
from urllib.parse import unquote
from fastapi import APIRouter, HTTPException, Request, Response
from ontosvc.ontology import OpError
from ontosvc.service import Service
from ontosvc.team import AssignIn, CommentIn, DecideIn, DraftIn, MemberIn, MemberPatch, OwnerIn, ProposalIn, PulseIn, ReadIn, ResolveIn, Team, TeamGate, ViewIn, VoteIn


def install(app: Any, svc: Service, dep: list[Any]) -> Team:
    """Mount the team routes and put the gate in front of the whole API."""
    team = Team(svc)
    app.include_router(build_router(team, dep))
    app.add_middleware(TeamGate, team=team)
    app.state.team = team
    return team


def build_router(team: Team, dep: list[Any]) -> APIRouter:
    r = APIRouter(prefix="/ui/team", dependencies=dep, tags=["team"])

    def who(request: Request) -> str:
        return unquote(request.headers.get("x-ontosvc-actor", "")) or "reviewer"

    def guard(fn: Any, *a: Any, **kw: Any) -> Any:
        try:
            return fn(*a, **kw)
        except KeyError as e:
            raise HTTPException(404, f"not found: {e}") from e
        except PermissionError as e:
            raise HTTPException(403, str(e)) from e
        except (ValueError, OpError, RuntimeError) as e:
            raise HTTPException(409 if isinstance(e, OpError) else 400, str(e)) from e

    @r.get("/me")
    def me(request: Request) -> dict[str, Any]:
        return team.me(who(request))

    @r.post("/pulse")
    def pulse(body: PulseIn, request: Request) -> dict[str, Any]:
        return team.pulse(who(request), body.route)

    @r.get("/members")
    def members_() -> list[dict[str, Any]]:
        return team.members_view()

    @r.post("/members", status_code=201)
    def add_member(body: MemberIn, request: Request) -> dict[str, Any]:
        return guard(team.add_member, body, who(request))

    @r.patch("/members/{mid}")
    def patch_member(mid: str, body: MemberPatch, request: Request) -> dict[str, Any]:
        return guard(team.patch_member, mid, body, who(request))

    @r.post("/members/{mid}/token")
    def rotate(mid: str) -> dict[str, Any]:
        return guard(team.rotate_token, mid)

    @r.get("/marks")
    def marks() -> dict[str, dict[str, Any]]:
        return team.marks()

    @r.get("/comments")
    def threads(target_id: str) -> list[dict[str, Any]]:
        return team.threads(target_id)

    @r.post("/comments", status_code=201)
    def comment(body: CommentIn, request: Request) -> dict[str, Any]:
        return guard(team.comment, body, who(request))

    @r.post("/comments/{thread_id}/resolve")
    def resolve(thread_id: str, body: ResolveIn, request: Request) -> dict[str, Any]:
        return guard(team.resolve, thread_id, body.resolved, who(request))

    @r.get("/discussions")
    def discussions(request: Request, state: str = "open", who_: str = "") -> dict[str, Any]:
        return team.discussions(state, who_, who(request))

    @r.post("/assign")
    def assign(body: AssignIn, request: Request) -> dict[str, Any]:
        return guard(team.assign, body, who(request))

    @r.post("/assign/{target_id}/done")
    def finish(target_id: str, request: Request) -> dict[str, Any]:
        return team.finish(target_id, who(request))

    @r.post("/owners")
    def owner(body: OwnerIn, request: Request) -> dict[str, Any]:
        return guard(team.set_owner, body, who(request))

    @r.get("/inbox")
    def inbox(request: Request) -> dict[str, Any]:
        return team.inbox(who(request))

    @r.post("/notifications/read")
    def read(body: ReadIn, request: Request) -> dict[str, Any]:
        return team.read(who(request), body.ids)

    @r.get("/activity")
    def activity(member: str = "", kind: str = "", limit: int = 80) -> dict[str, Any]:
        return team.activity(member, kind, min(limit, 300))

    @r.get("/queue")
    def queue(request: Request, scope: str = "all", kind: str = "", offset: int = 0, limit: int = 25, order: str = "active") -> dict[str, Any]:
        return team.work_queue(who(request), scope, kind, offset, min(limit, 200), order)

    @r.get("/conflicts")
    def conflicts() -> dict[str, Any]:
        return team.conflicts()

    @r.get("/compare")
    def compare(frm: str, to: str | None = None) -> dict[str, Any]:
        return guard(team.compare, frm, to)

    @r.get("/quality")
    def quality() -> dict[str, Any]:
        return team.quality()

    @r.get("/views")
    def views(request: Request) -> list[dict[str, Any]]:
        return team.views(who(request))

    @r.post("/views", status_code=201)
    def save_view(body: ViewIn, request: Request) -> dict[str, Any]:
        return guard(team.save_view, body, who(request))

    @r.delete("/views/{vid}")
    def delete_view(vid: str, request: Request) -> dict[str, Any]:
        return guard(team.delete_view, vid, who(request))

    @r.get("/proposals")
    def proposals_(status: str = "") -> list[dict[str, Any]]:
        return team.proposals_list(status)

    @r.post("/proposals/draft")
    def draft(body: DraftIn) -> dict[str, Any]:
        return guard(team.draft, body)

    @r.post("/proposals", status_code=201)
    def propose(body: ProposalIn, request: Request) -> dict[str, Any]:
        return guard(team.propose, body, who(request))

    @r.get("/proposals/{pid}")
    def proposal(pid: str) -> dict[str, Any]:
        return guard(team.proposal, pid)

    @r.post("/proposals/{pid}/vote")
    def vote(pid: str, body: VoteIn, request: Request) -> dict[str, Any]:
        return guard(team.vote, pid, body.vote, who(request))

    @r.post("/proposals/{pid}/{action}")
    def decide(pid: str, action: str, body: DecideIn, request: Request) -> dict[str, Any]:
        if action not in ("apply", "decline", "withdraw"):
            raise HTTPException(404, "apply, decline or withdraw")
        return guard(team.decide, pid, action, body.note, who(request))

    @r.get("/glossary")
    def glossary() -> list[dict[str, Any]]:
        return team.glossary()

    @r.get("/export/{what}")
    def export(what: str, request: Request, format: str = "csv") -> Response:
        text, mime, name = guard(team.export, what, format, dict(request.query_params))
        return Response(text, media_type=mime, headers={"content-disposition": f'attachment; filename="{name}"'})

    return r
