"""Record what rdflib answers to the questions in cases.json over graph.ttl (run with `python -I record.py`; needs
rdflib 7.6.0). A case keeps its name and query, everything else is rewritten."""

import json
from pathlib import Path

from rdflib import Graph

HERE = Path(__file__).resolve().parent
PREFIXES = """PREFIX rdf: <http://www.w3.org/1999/02/22-rdf-syntax-ns#>
PREFIX rdfs: <http://www.w3.org/2000/01/rdf-schema#>
PREFIX xsd: <http://www.w3.org/2001/XMLSchema#>
PREFIX prov: <http://www.w3.org/ns/prov#>
PREFIX ont: <https://ontosvc.example/ont/>
PREFIX id: <https://ontosvc.example/id/>
PREFIX bt: <https://ontosvc.example/bitemporal#>
"""


def main() -> None:
    g = Graph().parse(HERE / "graph.ttl", format="turtle")
    doc = json.loads((HERE / "cases.json").read_text())
    doc["prefixes"] = PREFIXES
    for c in doc["cases"]:
        for k in ("ask", "vars", "rows", "count"):
            c.pop(k, None)
        res = g.query(PREFIXES + c["query"])
        if res.type == "ASK":
            c["ask"] = bool(res.askAnswer)
            continue
        c["vars"] = [str(v) for v in res.vars or []]
        c["rows"] = [[None if x is None else str(x) for x in row] for row in res]
    (HERE / "cases.json").write_text(json.dumps(doc, indent=1, ensure_ascii=False) + "\n")


if __name__ == "__main__":
    main()
