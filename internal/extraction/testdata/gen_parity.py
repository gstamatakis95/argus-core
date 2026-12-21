"""Writes parity.json.gz: what the Python heuristic pipeline does on the saas_support gold corpus (train and test).

Run from the repository root with `PYTHONPATH=src python internal/extraction/testdata/gen_parity.py`. The Go tests
read the documents, their chunks and segments from the file, run the Go pipeline and compare: the extraction of
every document, the discovery change set (ids replaced by labels) and the facts population wrote.
"""
import gzip
import json
import sys
from pathlib import Path

from ontosvc import store as S
from ontosvc.backends.heuristic import HeuristicBackend
from ontosvc.discovery import Discovery, Params, gather
from ontosvc.evals import gold as G
from ontosvc.evals.harness import Gold, ingest_gold
from ontosvc.extraction import extract_document, schema_view
from ontosvc.ingest import load_chunks
from ontosvc.population import Population, PopParams
from ontosvc.store import Store
from ontosvc.text import HashEmbedder, seed_ids


def dump_dx(dx):
    return {"doc_id": dx.doc_id, "dropped": dx.dropped_ungrounded,
            "mentions": [m.model_dump() for m in dx.mentions],
            "facts": [f.model_dump() for f in dx.facts], "hints": [h.model_dump() for h in dx.hints]}


def main(out: str) -> None:
    seed_ids(20261221)
    gold = Gold(G.generate("saas_support"))
    store = Store()
    train, test = gold.docs("train"), gold.docs("test")
    located = ingest_gold(store, gold, train + test)
    train_ids = [located[d["id"]]["doc_id"] for d in train]
    test_ids = [located[d["id"]]["doc_id"] for d in test]
    docs = []
    for did in train_ids + test_ids:
        d = store.get(S.documents, did)
        docs.append({"id": did, "title": d["title"], "source_type": d["source_type"], "source_ref": d["source_ref"],
                     "revision": d["revision"], "body": d["body"], "meta": d["meta"] or {},
                     "chunks": [{"id": c.id, "idx": c.idx, "start": c.start, "end": c.end, "text": c.text,
                                 "segments": c.segments} for c in load_chunks(store, did)]})
    be = HeuristicBackend()
    onto = store.ontology()
    p = Params()
    dxs = gather(store, be, train_ids, onto, p)
    # every pass of gather, recomputed as gather does it
    from collections import defaultdict
    from ontosvc.extraction import name_key
    from ontosvc.text import norm_label
    inst = defaultdict(set)
    passes = []
    lex = []
    for _ in range(p.max_passes):
        view = schema_view(onto, store, closed=False, lexicon=lex)
        cur = [extract_document(store, be, d, view) for d in train_ids]
        passes.append({"lexicon": lex, "docs": [dump_dx(x) for x in cur]})
        inst = defaultdict(set)
        for dx in cur:
            for m in dx.mentions:
                if m.type_label and not m.pronoun:
                    inst[norm_label(m.type_label)].add(name_key(m.text))
            for h in dx.hints:
                if h.kind == "definition":
                    inst[norm_label(h.a)].update({"#def1", "#def2"})
        new = sorted(k for k, v in inst.items() if len(v) >= 2)
        if new == lex:
            break
        lex = new
    emb = HashEmbedder()
    disc = Discovery(store, be, Params(), emb).run(train_ids)
    ops = [r["op"] for r in store.rows(S.change_ops, S.change_ops.c.changeset_id == disc["changeset_id"], order=S.change_ops.c.idx)]
    meta = [{"confidence": r["confidence"], "support": r["support"], "evidence": r["evidence"]}
            for r in store.rows(S.change_ops, S.change_ops.c.changeset_id == disc["changeset_id"], order=S.change_ops.c.idx)]
    after = store.ontology()
    pp = PopParams(commit_threshold=0.75)
    pop_train = Population(store, be, pp, emb).run(train_ids)
    pop_test = Population(store, be, pp, emb).run(test_ids)
    ents = {e["id"]: e for e in store.rows(S.entities)}
    lab = lambda x: (after.classes[x].label if x in after.classes else after.properties[x].label if x in after.properties else x)
    facts = []
    for a in store.rows(S.assertions):
        facts.append({"s": ents[a["subject_id"]]["name"], "p": lab(a["property_id"]),
                      "o": ents[a["object_id"]]["name"] if a["object_id"] else a["value_norm"],
                      "status": a["status"], "assertion_status": a["assertion_status"], "valid_from": a["valid_from"],
                      "valid_to": a["valid_to"], "confidence": a["confidence"],
                      "evidence": len(store.rows(S.evidence, S.evidence.c.target_id == a["id"]))})
    entities = sorted([{"name": e["name"], "class": lab(e["class_id"]), "aliases": e["aliases"], "status": e["status"]}
                       for e in store.rows(S.entities)], key=lambda e: (e["name"], e["class"]))
    res = {"docs": docs, "train": train_ids, "test": test_ids, "passes": passes,
           "gather": [dump_dx(x) for x in dxs],
           "discovery": {k: v for k, v in disc.items() if k != "changeset_id"}, "ops": ops, "op_meta": meta,
           "population": {"train": pop_train, "test": pop_test}, "facts": facts, "entities": entities}
    data = json.dumps(res, indent=0, sort_keys=True).encode()
    Path(out).write_bytes(gzip.compress(data, 9, mtime=0) if out.endswith(".gz") else data)


if __name__ == "__main__":
    main(sys.argv[1] if len(sys.argv) > 1 else "internal/extraction/testdata/parity.json.gz")
