"""The language-neutral conformance cases (contracts/conformance/<domain>/cases.json) pass on the Python lab.

The same files check every other implementation (tools/conformance.py --base-url). A failure here means the
reference changed: if on purpose, re-record with `python tools/conformance.py --record` and review the diff."""
import json
import sys
from pathlib import Path

import pytest

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT / "tools"))
import conformance as C  # noqa: E402


@pytest.mark.parametrize("domain", C.domains())
def test_conformance_cases_match_the_python_lab(domain):
    doc = json.loads((C.CASES / domain / "cases.json").read_text())
    assert doc["steps"] and all("expect" in s for s in doc["steps"]), "record the expectations first"
    failures = C.run(doc["steps"], C.lab_sender())
    assert not failures, "\n".join(failures)


def test_normaliser_numbers_ids_by_first_appearance():
    n = C.Normaliser()
    got = n.value({"a": "cha_0123456789abcdef", "b": ["fct_aaaaaaaaaaaaaaaa", "cha_0123456789abcdef"],
                   "at": "2026-12-21T20:00:45.274082+00:00", "keep": "cls_customer"})
    assert got == {"a": "<id:1>", "b": ["<id:2>", "<id:1>"], "at": "<ts>", "keep": "cls_customer"}
    assert n.text('# mapping_date: "2026-12-22"') == '# mapping_date: "<date>"'


def test_shacl_export_is_stable():
    from ontosvc.export import to_shacl
    from ontosvc.ontology import Ontology, apply_op

    def build() -> str:
        o = Ontology()
        apply_op(o, {"op": "add_class", "id": "cls_a", "label": "a"}, "human")
        apply_op(o, {"op": "add_class", "id": "cls_b", "label": "b"}, "human")
        apply_op(o, {"op": "set_disjoint", "a": "cls_a", "b": "cls_b"}, "human")
        for i in range(6):
            apply_op(o, {"op": "add_property", "id": f"prop_{i}", "kind": "data", "label": f"p{i}", "domain": "cls_a",
                         "range": "enum", "enum_values": ["x", "y"]}, "human")
        return to_shacl(o).serialize(format="turtle")

    assert len({build() for _ in range(5)}) == 1
