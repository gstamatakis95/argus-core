"""Telemetry is opt-in: off, it is invisible; on (memory sink), every hook reports catalogue metrics."""
import os
import subprocess
import sys
import warnings

import pytest
from fastapi.testclient import TestClient

from ontosvc import telemetry as T
from ontosvc.backends.heuristic import HeuristicBackend
from ontosvc.config import Settings
from ontosvc.lab.http import create_app
from ontosvc.lab.http.app import rum_snippet
from ontosvc.service import Service
from ontosvc.store import Store

from test_api import CALLS


@pytest.fixture
def mem():
    s = T.memory_sink()
    yield s
    T.configure("none")


def _client() -> tuple[TestClient, Service]:
    svc = Service(Store(), HeuristicBackend(), Settings(database_url="sqlite://"))
    return TestClient(create_app(svc)), svc


def test_off_by_default_and_never_imports_a_vendor_library():
    code = ("import sys; from ontosvc import telemetry as T; from ontosvc.lab.http import create_app; "
            "from ontosvc.service import Service; from ontosvc.store import Store; "
            "from ontosvc.backends.heuristic import HeuristicBackend; from ontosvc.config import Settings; "
            "create_app(Service(Store(), HeuristicBackend(), Settings(database_url='sqlite://'))); "
            "T.count('argus.runs', kind='discovery', outcome='done'); "
            "assert not T.enabled(); assert 'ddtrace' not in sys.modules and 'datadog' not in sys.modules; print('ok')")
    # ARGUS_TELEMETRY=none is the opt-out; with core alone it is also the default (test below)
    env = {**{k: v for k, v in os.environ.items() if not k.startswith(("ARGUS_TELEMETRY", "DD_"))}, "ARGUS_TELEMETRY": "none"}
    out = subprocess.run([sys.executable, "-c", code], capture_output=True, text=True, env=env, timeout=120)
    assert out.returncode == 0 and out.stdout.strip() == "ok", out.stderr


def test_core_alone_defaults_to_none(monkeypatch):
    from importlib.metadata import entry_points

    if any(ep.name == "default" for ep in entry_points(group=T.DEFAULT_ENTRY_POINT)):
        pytest.skip("a package that names a default sink is installed (the platform turns Datadog on)")
    monkeypatch.delenv("ARGUS_TELEMETRY", raising=False)
    assert T.default_sink() == "none"


def test_unknown_metric_is_a_bug_even_when_off():
    T.configure("none")
    with pytest.raises(KeyError):
        T.count("argus.not_in_the_catalogue")


def test_a_sink_that_cannot_load_turns_telemetry_off():
    with warnings.catch_warnings(record=True) as w:
        warnings.simplefilter("always")
        s = T.configure("no-such-sink")
    assert type(s) is T.NullSink and any("off" in str(x.message) for x in w)
    T.configure("none")


def test_tags_outside_the_closed_set_are_dropped(mem):
    T.count("argus.search.queries", mode="hybrid", query="secret text", user="dana@example.com")
    assert mem.points == [("argus.search.queries", "count", 1.0, {"mode": "hybrid"})]


def test_hooks_report_through_the_http_api(mem):
    c, svc = _client()
    for ref, text in CALLS:
        text = text.replace(". ", ".\n").replace("Agent:", "\nAgent:")
        r = c.post("/documents", json={"format": "transcript_text", "content": text, "ref": ref})
        assert r.status_code == 201, r.text
    assert c.post("/runs/discovery", json={"wait": True}).json()["status"] == "done"
    assert c.post("/runs/population", json={"wait": True}).json()["status"] == "done"
    c.get("/search", params={"q": "Acme"})
    assert mem.total("argus.http.requests", route="/documents", method="POST", status_class="2xx") == len(CALLS)
    assert mem.total("argus.ingest.documents", format="transcript_text") == len(CALLS)
    assert mem.total("argus.runs", kind="discovery", outcome="done") == 1
    assert mem.total("argus.runs", kind="population", outcome="done") == 1
    assert mem.total("argus.extraction.facts", outcome="committed") >= 1
    assert mem.total("argus.search.queries") >= 1
    assert any(n == "argus.run" for n, _, _ in mem.spans)
    # route templates, never raw paths with ids
    routes = {p[3].get("route") for p in mem.points if p[0] == "argus.http.requests"}
    assert all(r is None or r.startswith("/") for r in routes)
    # the knowledge base gauges come from the poll a sink runs once a minute
    T.poll_gauges()
    assert mem.total("argus.kb.documents") >= 1


def test_every_metric_has_a_known_kind_and_unit():
    for name, m in T.METRICS.items():
        assert name.startswith("argus.") and m.kind in ("count", "gauge", "histogram") and m.unit, name
    assert not T.TAGS & {"env", "service", "version", "user", "email", "query", "title", "ip"}


def test_rum_only_with_both_ids(monkeypatch):
    html = "<html><head></head><body></body></html>"
    assert rum_snippet(html) == html
    monkeypatch.setenv("ARGUS_RUM_APPLICATION_ID", "app")
    monkeypatch.setenv("ARGUS_RUM_CLIENT_TOKEN", "pub")
    out = rum_snippet(html)
    assert "datadog-rum.js" in out and '"defaultPrivacyLevel": "mask-user-input"' in out and out.endswith("</html>")
