"""One HTTP surface over many scopes (tenant and namespace, see ontosvc/scope.py).

`ScopedApps` is an ASGI app that hands each request to the workbench app of its scope. Every scope gets its own
`create_app(Service(Store(url, scope, backend=shared)))`, built on first use and kept in a small LRU, so the routes
stay written for one store and cannot reach another scope's data by mistake.

Who decides the scope is the caller's business, through `resolve(asgi_scope) -> Scope`:

    the lab       the default tenant; the namespace from the `ontosvc_ns` cookie (set by the workbench's picker),
                  the `x-ontosvc-namespace` header or `?ns=`. One person on one machine: nothing is secret here.
    the platform  the tenant from the verified sign-in token, never from anything the browser chose.

`/ui/namespaces` lists and creates the namespaces of the request's tenant.
"""
from __future__ import annotations

import http.cookies
import json
import threading
import urllib.parse
from collections import OrderedDict
from typing import Any, Awaitable, Callable

from ontosvc import store as S
from ontosvc.scope import DEFAULT_NAMESPACE, DEFAULT_TENANT, Scope, ScopeError

Resolve = Callable[[dict[str, Any]], Scope]
COOKIE = "ontosvc_ns"
HEADER = b"x-ontosvc-namespace"


def lab_resolve(scope: dict[str, Any], tenant: str = DEFAULT_TENANT) -> Scope:
    """The lab's rule: default tenant, namespace chosen by the browser."""
    ns = ""
    for k, v in scope.get("headers") or []:
        if k == HEADER:
            ns = v.decode("latin-1")
        elif k == b"cookie" and not ns:
            c = http.cookies.SimpleCookie()
            try:
                c.load(v.decode("latin-1"))
            except http.cookies.CookieError:
                continue
            if COOKIE in c:
                ns = urllib.parse.unquote(c[COOKIE].value)
    if not ns:
        q = urllib.parse.parse_qs((scope.get("query_string") or b"").decode("latin-1"))
        ns = (q.get("ns") or [""])[0]
    return Scope(tenant, ns or DEFAULT_NAMESPACE)


class ScopedApps:
    def __init__(self, make_service: Callable[[Scope], Any], resolve: Resolve = lab_resolve, max_apps: int = 16,
                 build: Callable[[Any], Any] | None = None):
        """`make_service(scope)` returns the Service of a scope (sharing one database backend between scopes);
        `build(service)` turns it into an ASGI app (default: the workbench app)."""
        if build is None:
            from .app import create_app as build
        self.make_service, self.resolve, self.build, self.max_apps = make_service, resolve, build, max_apps
        self.apps: OrderedDict[Scope, Any] = OrderedDict()
        self.services: dict[Scope, Any] = {}
        self.lock = threading.Lock()

    def service(self, scope: Scope) -> Any:
        self.app(scope)
        return self.services[scope]

    def app(self, scope: Scope) -> Any:
        with self.lock:
            if scope not in self.apps:
                svc = self.make_service(scope)
                self.apps[scope], self.services[scope] = self.build(svc), svc
                while len(self.apps) > self.max_apps:
                    old, _ = self.apps.popitem(last=False)
                    self.services.pop(old, None)
            self.apps.move_to_end(scope)
            return self.apps[scope]

    def namespaces(self, tenant: str) -> list[dict[str, Any]]:
        """The namespaces of a tenant that hold anything, with their titles, oldest first."""
        svc = self.service(Scope(tenant, DEFAULT_NAMESPACE))
        raw = svc.store.backend
        with raw.read() as t:
            bind = getattr(raw, "bind_scope", None)
            if callable(bind):  # a backend that enforces the scope itself: open every namespace of this tenant
                bind(t, Scope(tenant, DEFAULT_NAMESPACE), all_namespaces=True)
            names = [r["k0"] for r in t.group(S.versions, [S.versions.c.namespace], S.versions.c.tenant == tenant)]
            meta = {r["namespace"]: r["value"] for r in t.select(S.kv, [S.kv.c.tenant == tenant, S.kv.c.key == "namespace"])}
        names = sorted(set(names) | set(meta) | {DEFAULT_NAMESPACE}, key=lambda n: ((meta.get(n) or {}).get("created_at") or "", n))
        return [{"name": n, "title": (meta.get(n) or {}).get("title") or n} for n in names]

    async def __call__(self, scope: dict[str, Any], receive: Callable[[], Awaitable[Any]], send: Callable[[Any], Awaitable[None]]) -> None:
        if scope["type"] == "lifespan":
            while True:  # nothing to start: each scope's app is built on its first request
                msg = await receive()
                if msg["type"] == "lifespan.startup":
                    await send({"type": "lifespan.startup.complete"})
                elif msg["type"] == "lifespan.shutdown":
                    await send({"type": "lifespan.shutdown.complete"})
                    return
        try:
            s = self.resolve(scope)
        except ScopeError as e:
            return await _json(send, 400, {"detail": str(e)})
        if scope["type"] == "http" and scope["path"] == "/ui/namespaces":
            return await self._namespaces(s, scope, receive, send)
        await self.app(s)(scope, receive, send)

    async def _namespaces(self, s: Scope, scope: dict[str, Any], receive: Any, send: Any) -> None:
        if scope["method"] == "POST":
            body = b""
            while True:
                m = await receive()
                body += m.get("body", b"")
                if not m.get("more_body"):
                    break
            try:
                req = json.loads(body or b"{}")
                new = Scope(s.tenant, str(req.get("name", "")).strip().lower())
            except (ValueError, ScopeError) as e:
                return await _json(send, 400, {"detail": str(e)})
            st = self.service(new).store
            if st.kv_get("namespace") is None:
                st.kv_set("namespace", {"title": str(req.get("title") or new.namespace)[:200], "created_at": S.now()})
        await _json(send, 200, {"tenant": s.tenant, "current": s.namespace, "namespaces": self.namespaces(s.tenant)})


async def _json(send: Any, status: int, body: Any) -> None:
    data = json.dumps(body).encode()
    await send({"type": "http.response.start", "status": status,
                "headers": [(b"content-type", b"application/json"), (b"content-length", str(len(data)).encode())]})
    await send({"type": "http.response.body", "body": data})


def lab_apps(svc: Any) -> ScopedApps:
    """The lab server: `svc` answers for its own scope (the default one), and every other namespace of its tenant gets
    a Service of its own on the same database and the same kind of extraction backend."""
    from ontosvc.config import make_backend
    from ontosvc.service import Service

    home = svc.store.scope

    def make(scope: Scope) -> Any:
        if scope == home:
            return svc
        st = S.Store(svc.store.url, scope, backend=svc.store.backend)
        return Service(st, make_backend(svc.settings.backend), settings=svc.settings)

    return ScopedApps(make, resolve=lambda sc: lab_resolve(sc, home.tenant))
