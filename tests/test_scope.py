"""Tenant and namespace: two scopes on one database never see or touch each other's rows."""
import pytest

from ontosvc import store as S
from ontosvc.backends.heuristic import HeuristicBackend
from ontosvc.db.backends import open_backend
from ontosvc.evals import gold as G
from ontosvc.evals import harness as H
from ontosvc.scope import DEFAULT, Scope, ScopeError
from ontosvc.service import Service
from ontosvc.team import members


def call(ref, *lines):
    return {"id": ref, "date": "2026-03-01", "title": ref,
            "turns": [{"speaker": "Dana Agent", "role": "agent", "text": t} for t in lines]}


@pytest.fixture()
def two():
    db = open_backend("sqlite://")
    a = S.Store("sqlite://", Scope("acme", "support"), backend=db)
    b = S.Store("sqlite://", Scope("globex", "default"), backend=db)
    return a, b


def test_scope_names_are_checked():
    assert Scope.parse("") == DEFAULT and Scope.parse("acme") == Scope("acme", "default")
    assert Scope.parse("acme/claims").key == "acme/claims" and Scope("acme", "claims").slug == "acme--claims"
    for bad in ("", "Acme", "a/b", "-x", "x" * 64, "a b"):
        with pytest.raises(ScopeError):
            Scope(bad)


def test_every_table_carries_the_scope_in_its_keys():
    for t in S.md.sorted_tables:
        assert "tenant" in t.c and "namespace" in t.c, t.name
        if t.name != "oplog":  # its sequence number is global; everything else is keyed within a scope
            assert {"tenant", "namespace"} <= {c.name for c in t.primary_key.columns}, t.name
    for t in S.md.sorted_tables:
        for u in [c for c in t.constraints if c.__class__.__name__ == "UniqueConstraint"]:
            assert {"tenant", "namespace"} <= {c.name for c in u.columns}, t.name


def test_rows_stay_in_their_scope(two):
    a, b = two
    rid = a.add_rule("forbid_type", {"label": "thing"}, "dana")
    a.kv_set("k", 1)
    b.kv_set("k", 2)  # the same natural key in another scope is another row
    assert a.kv_get("k") == 1 and b.kv_get("k") == 2
    assert a.get(S.rules, rid) is not None and b.get(S.rules, rid) is None
    assert b.update(S.rules, S.rules.c.id == rid, active=False) == 0 and b.delete(S.rules, S.rules.c.id == rid) == 0
    assert a.get(S.rules, rid)["active"] is True
    assert b.count(S.versions) < a.count(S.versions) and not b.temporal.history("rules", rid)
    assert a.raw_rows(S.rules)[0]["tenant"] == "acme" and a.db.describe()["namespace"] == "support"


def test_a_row_for_another_scope_is_refused(two):
    a, _ = two
    with pytest.raises(ScopeError):
        a.insert(S.rules, kind="x", payload={}, tenant="globex")
    rid = a.add_rule("forbid_type", {"label": "thing"}, "dana")
    with pytest.raises(ScopeError):
        a.update(S.rules, S.rules.c.id == rid, namespace="other")


def test_names_are_unique_per_namespace(two):
    a, b = two
    a.create_all()
    a.insert(members, name="Dana", role="admin")
    b.insert(members, name="Dana", role="viewer")  # no clash with acme's Dana
    with pytest.raises(Exception):
        a.insert(members, name="Dana", role="viewer")


def test_each_scope_has_its_own_ontology_documents_and_facts(two):
    a, b = two
    sa_, sb = Service(a, HeuristicBackend()), Service(b, HeuristicBackend())
    H.seed_gold_ontology(a, H.Gold(G.generate("saas_support")))
    sa_.ingest_content(call("c1", "Brightwater Energy is on the Enterprise plan."), "transcript_json", "c1")
    assert a.ontology().classes and not b.ontology().classes
    assert a.count(S.documents) == 1 and b.count(S.documents) == 0
    sb.ingest_content(call("c1", "Juniper Labs is on the Starter plan."), "transcript_json", "c1")  # same source ref, other tenant
    assert b.count(S.documents) == 1 and a.count(S.documents) == 1
    assert {r["source_ref"] for r in a.raw_rows(S.documents)} == {"c1"} == {r["source_ref"] for r in b.raw_rows(S.documents)}
    with S.view(tx_at=S.now()):  # time travel reads the scope's own version log
        assert b.count(S.documents) == 1 and not b.ontology().classes


def test_the_lab_serves_each_namespace_from_its_own_store():
    from fastapi.testclient import TestClient

    from ontosvc.lab.http.scoped import lab_apps

    svc = Service(S.Store("sqlite://"), HeuristicBackend())
    c = TestClient(lab_apps(svc))
    assert c.get("/ui/namespaces").json()["namespaces"] == [{"name": "default", "title": "default"}]
    made = c.post("/ui/namespaces", json={"name": "claims", "title": "Claims"}).json()
    assert [n["name"] for n in made["namespaces"]] == ["default", "claims"]
    assert c.post("/ui/namespaces", json={"name": "Not OK"}).status_code == 400
    c.cookies.set("ontosvc_ns", "claims")
    assert c.get("/ui/namespaces").json()["current"] == "claims" and c.get("/health").status_code == 200
    assert c.get("/health", headers={"x-ontosvc-namespace": "Bad Name"}).status_code == 400
    claims = S.Store("sqlite://", Scope("default", "claims"), backend=svc.store.backend)
    assert claims.kv_get("namespace")["title"] == "Claims" and svc.store.kv_get("namespace") is None
