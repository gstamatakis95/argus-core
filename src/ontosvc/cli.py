"""Command line of the lab: serve the workbench locally, ingest, run the agents, generate gold data and run evaluations."""
from __future__ import annotations

import json
import os
from pathlib import Path
from typing import Optional

import typer

app = typer.Typer(no_args_is_help=True, add_completion=False, help="Ontology service")
gold_app = typer.Typer(no_args_is_help=True, help="Synthetic gold sets")
app.add_typer(gold_app, name="gold")
search_app = typer.Typer(no_args_is_help=True, help="Hybrid search: the configured search engine, or in process")
app.add_typer(search_app, name="search")
db_app = typer.Typer(no_args_is_help=True, help="The store")
app.add_typer(db_app, name="db")


def _svc(db: Optional[str], backend: Optional[str]):
    from .config import Settings
    from .service import Service

    s = Settings.from_env()
    if db:
        s.database_url = db
    if backend:
        s.backend = backend
    return Service(settings=s)


def _banner(host: str, port: int) -> None:
    typer.echo(f"ontosvc lab: workbench on http://{host}:{port}/ (no auth: for one machine; the platform serves the same app with auth)", err=True)


@app.command()
def lab(host: str = "127.0.0.1", port: int = 8000, db: Optional[str] = None, backend: Optional[str] = None) -> None:
    """Serve the workbench UI and its HTTP API on this machine (no auth; binds to localhost by default)."""
    import uvicorn

    from .lab.http.scoped import lab_apps

    _banner(host, port)
    uvicorn.run(lab_apps(_svc(db, backend)), host=host, port=port)


app.command("serve", hidden=True, help="Old name of `lab`.")(lab)


@app.command()
def demo(db: str = typer.Option("sqlite:///demo.db", help="Database to fill. Use a fresh one."),
         domain: str = typer.Option("saas_support", help="saas_support | insurance_claims | knowledge | temporal"), serve_after: bool = typer.Option(True, "--serve/--no-serve"),
         host: str = "127.0.0.1", port: int = 8000,
         backdate: bool = typer.Option(False, help="temporal only: learn each call the day after it took place, so questions about past belief have an answer")) -> None:
    """Load the synthetic sample corpus, run both agents on it, and open the workbench on the result."""
    from . import store as S
    from .evals import gold as G
    from .evals import harness as H

    svc = _svc(db, "heuristic")
    if svc.store.count(S.documents):
        typer.echo("this database already has documents; serving it as it is", err=True)
    elif domain == "knowledge":  # the planted scenario of docs/11: duplicates under two names, facts that are later denied or replaced
        from .evals import knowledge as K
        from .knowledge import after_population

        K.build(svc.store)
        typer.echo(json.dumps(after_population(svc.store, svc.backend)))
    elif domain == "temporal" and backdate:  # the same calls, each learned the day after it took place (docs/16)
        from .evals.replay import read_dated
        from .team import seed_demo

        r = read_dated(svc)
        seed_demo(svc)
        typer.echo(f"{r['calls']} dated calls, learned between {r['learned_from'][:10]} and {r['learned_to'][:10]}; {r['versions']} versions on record")
    elif domain == "temporal":  # the dated calls of docs/13, read one at a time so that our knowledge has a history too
        from .evals import temporal as TE
        from .team import seed_demo

        run_ = TE.Run(svc.backend, svc)
        docs = sorted(TE.build_world()["docs"], key=lambda d: (d["date"], d["ref"]))
        for i, d in enumerate(docs[5:] + docs[:5]):  # the five oldest calls turn up last
            run_.read(d)
        seed_demo(svc)
        from .film import seed_story

        seed_story(svc)  # two corrections by people, so the knowledge axis shows more than the agents
        typer.echo(f"{len(docs)} dated calls read one at a time; {svc.store.temporal.axes()['versions']} versions on record")
    else:
        g = H.Gold(G.generate(domain))
        located = H.ingest_gold(svc.store, g, g.data["documents"])
        for kind in ("discovery", "population"):
            run = svc.run(kind)
            typer.echo(f"{kind}: {run['status']} {run['error'] or ''}")
        m = svc.metrics()["counts"]
        typer.echo(f"{m['documents']} sources, {m['entities']} entities, {sum(m['assertions'].values())} facts")
        from .team import seed_demo

        seed_demo(svc)  # five people with work in flight, so the team screens have something in them
        from .active import seed_demo as seed_learning
        from .evals.active import oracle

        n = seed_learning(svc, oracle(svc.store, g, located))  # two of them have reviewed a little already
        typer.echo(f"{n} facts reviewed by the demo team, so the Learning screen has a history")
    from .alerts import seed_demo as seed_alerts

    # watches, and a few new calls that raise alerts (only on a fresh database with a team); ONTOSVC_DEMO_ALERTS=0 leaves them out
    seeded = seed_alerts(svc) if os.environ.get("ONTOSVC_DEMO_ALERTS", "1") != "0" else {}
    if seeded:
        typer.echo(f"alerts: {json.dumps(seeded)}")
    from .align.service import Aligner

    if Aligner(svc.store).state() is None:  # first suggestions of mappings to schema.org and FIBO, for the Standards screen
        a = Aligner(svc.store).refresh()
        typer.echo(f"alignment: {a['suggestions']} candidate mappings to {', '.join(a['vocabularies'])}")
    if serve_after:
        import uvicorn

        from .lab.http.scoped import lab_apps

        _banner(host, port)
        uvicorn.run(lab_apps(svc), host=host, port=port)


@app.command()
def alerts(db: Optional[str] = None, today: str = typer.Option("", help="Pretend it is this day when checking end dates.")) -> None:
    """Look for contradicted, expired and changed facts since the last scan and alert the people concerned."""
    from .alerts import Alerts

    typer.echo(json.dumps(Alerts(_svc(db, "heuristic")).scan(today or None)))


@app.command()
def ask(question: str, db: Optional[str] = None, valid_at: Optional[str] = typer.Option(None, help="the day in the world to answer for, when the question names none"),
        tx_at: Optional[str] = typer.Option(None, help="the moment of knowledge to answer from, when the question names none"),
        claude: bool = typer.Option(False, help="have Claude word the answer from the retrieved facts (costs money; the default costs nothing)"),
        as_json: bool = typer.Option(False, "--json")) -> None:
    """Answer a question from the graph, with the facts and source quotes it rests on."""
    import re

    from .ask import ask as ask_

    a = ask_(_svc(db, "claude" if claude else None), question, valid_at, tx_at, mode="claude" if claude else "rules")
    if as_json:
        typer.echo(json.dumps(a, indent=1, default=str))
        return
    i = a["interpretation"]
    typer.echo(f"world: {i['valid']['label']}   knowledge: {i['known']['label']}   written by: {a['writer']}\n")
    typer.echo(re.sub(r"\*\*", "", a["answer"]))
    if a["compare"]:
        typer.echo("\nToday: " + re.sub(r"\*\*", "", a["compare"]["text"]))
    for n in a["notes"]:
        typer.echo(f"\nNote: {n}")
    for c in a["citations"]:
        typer.echo(f"\n[{c['n']}] {c['text']}" + (f"  ({c.get('valid_from') or '?'} to {c.get('valid_to') or 'open'}, {str(c.get('review')).lower()})" if c["kind"] == "fact" else ""))
        for e in c["evidence"]:
            typer.echo(f"      “{e['quote']}”  ({e['doc_title']})")


@app.command()
def ingest(path: Path, db: Optional[str] = None) -> None:
    """Ingest a file or a directory: transcripts (.json, .vtt, .srt, .txt), pages (.html, .md, .json) and documents (.pdf, .docx, .pptx)."""
    from . import ingest as I

    svc = _svc(db, "heuristic")
    ids = svc.sync_directory(str(path)) if path.is_dir() else [I.ingest(svc.store, I.parse_file(path), svc.redactor)]
    typer.echo(f"ingested {len(ids)} document(s)")


@app.command()
def discover(db: Optional[str] = None, backend: Optional[str] = None) -> None:
    """Find schema changes in the ingested documents and apply them. Review corrects them afterwards
    (set ONTOSVC_REVIEW_MODE=gated to hold them for review instead)."""
    svc = _svc(db, backend)
    run = svc.run("discovery")
    typer.echo(json.dumps({k: run[k] for k in ("status", "stats", "error")}, indent=1))


@app.command()
def populate(db: Optional[str] = None, backend: Optional[str] = None, only_new: bool = False) -> None:
    """Extract facts against the accepted ontology."""
    run = _svc(db, backend).run("population", only_new=only_new)
    typer.echo(json.dumps({k: run[k] for k in ("status", "stats", "error")}, indent=1))


@app.command()
def export(fmt: str = typer.Argument("owl", help="owl | shacl | linkml | jsonschema | json | sssom | jsonld-context | instances | instances-jsonld"),
           db: Optional[str] = None, mappings: str = typer.Option("accepted", help="accepted | all | none: which mappings to standard vocabularies to write"),
           review: bool = typer.Option(True, "--review/--no-review", help="write the review status of every element")) -> None:
    """Print the accepted ontology in an interchange format. OWL carries review status and accepted mappings."""
    from .export import export as ex

    st = _svc(db, "heuristic").store
    typer.echo(ex(st.ontology(), fmt, st, mappings, review)[0])


align_app = typer.Typer(help="Align the learned ontology to standard vocabularies (schema.org, FIBO, your own).", no_args_is_help=True)
app.add_typer(align_app, name="align")


@align_app.command("run")
def align_run(db: Optional[str] = None, embedder: Optional[str] = typer.Option(None, help="none | auto | m2v:<model> | st:<model>")) -> None:
    """Match every class and property against the vocabularies and store the suggestions. Decisions people made stay."""
    from .align.service import Aligner

    typer.echo(json.dumps(Aligner(_svc(db, "heuristic").store).refresh(embedder=embedder), indent=1))


@align_app.command("show")
def align_show(db: Optional[str] = None) -> None:
    """Print the best suggestion or decision for every class and property."""
    from .align.service import Aligner

    v = Aligner(_svc(db, "heuristic").store).view()
    for e in v["elements"]:
        cells = []
        for vid, s in e["slots"].items():
            t = s["accepted"] or s["suggestion"]
            cells.append(f"{vid}: " + (f"{t['term']} ({t['relation']}, {'accepted' if s['accepted'] else format(t['confidence'], '.2f')})" if t else s["state"].replace("_", " ")))
        typer.echo(f"{e['kind']:8} {e['label']:26} " + " | ".join(cells))


@align_app.command("accept")
def align_accept(min_confidence: float = typer.Option(0.9, help="accept every undecided suggestion at or above this"), db: Optional[str] = None,
                 reviewer: str = "cli") -> None:
    """Accept confident suggestions in bulk."""
    from .align.service import Aligner

    typer.echo(json.dumps(Aligner(_svc(db, "heuristic").store).bulk_accept(min_confidence, by=reviewer)["accepted"]))


@align_app.command("vocabularies")
def align_vocabs() -> None:
    """List the vocabularies the matcher knows."""
    from .align import vocab as V

    for v in V.registry().values():
        typer.echo(json.dumps(v.meta()))


@align_app.command("add-vocab")
def align_add_vocab(path: Path, vid: str = typer.Option(..., "--id", help="short id, e.g. org"), name: str = typer.Option(..., help="display name"),
                    namespace: list[str] = typer.Option(..., help="keep terms whose IRI starts with this (repeatable)"),
                    prefix: Optional[str] = typer.Option(None, help="CURIE prefix when there is one namespace"),
                    homepage: str = "", license: str = "", fmt: Optional[str] = typer.Option(None, "--format", help="rdflib format; guessed from the file name")) -> None:
    """Add any OWL or RDFS vocabulary (Turtle, RDF/XML, JSON-LD) to the matcher. It is stored in the state directory."""
    from rdflib import Graph

    from .align import vocab as V

    g = Graph()
    g.parse(str(path), format=fmt)
    v = V.from_rdf(g, vid, name, namespace, license=license, homepage=homepage, prefix=prefix)
    if not v.terms:
        raise typer.BadParameter("no class or property of that namespace was found in the file")
    V.dump(v, V.user_dir() / f"{vid}.json.gz")
    typer.echo(json.dumps(v.meta()))


@app.command("eval-align")
def eval_align(strict: bool = False, embedder: Optional[str] = None, rows: bool = False, fit: bool = False,
               known_fail: str = typer.Option("", help="Comma-separated gate metrics known to fail (e.g. ece): reported, not counted by --strict.")) -> None:
    """Score the alignment matcher on the labelled set of the two demo domains."""
    from .evals import alignment as A

    r = A.run(embedder)
    if fit:
        typer.echo(f"calibration fitted on saas_support: {A.fit([x for x in r['rows'] if x['domain'] == 'saas_support'])}")
    if rows:
        for x in r["rows"]:
            if x["top"] or x["ok"]:
                typer.echo(f"{x['domain'][:5]} {x['kind'][:5]:5} {x['label']:24} {x['vocab']:6} {str(x['top']):44} {x['conf']:.2f} rank={x['rank']} {x['verdict']}")
    typer.echo(json.dumps({k: r[k] for k in ("embedder", "missing_terms", "domains", "all", "gates")}, indent=1))
    allowed = {g.strip() for g in known_fail.split(",") if g.strip()}
    failed = [g["metric"] for g in r["gates"] if not g["pass"]]
    for m in failed:
        typer.echo(f"gate {m} failed{' (known failure, not counted)' if m in allowed else ''}", err=True)
    if strict and (r["missing_terms"] or any(m not in allowed for m in failed)):
        raise typer.Exit(1)


@app.command()
def validate(db: Optional[str] = None) -> None:
    """Run every tier 3 validity check. Exit code 1 when anything is violated."""
    from .validate import validate_all

    res = validate_all(_svc(db, "heuristic").store)
    typer.echo(json.dumps({"total": res["total"], "counts": res["counts"], "violations": res["violations"][:20]}, indent=1))
    raise typer.Exit(1 if res["total"] else 0)


@gold_app.command("generate")
def gold_generate(out: Path = Path("data/gold"), seed: int = 7) -> None:
    """Write the synthetic known-answer sets (documents with tagged mentions and facts, gold ontology, questions)."""
    from .evals.gold import write

    for p in write(out, seed):
        typer.echo(str(p))


@app.command("eval-knowledge")
def eval_knowledge(out: Optional[Path] = typer.Option(None, help="Write the result JSON here.")) -> None:
    """Score entity resolution, contradiction handling and summaries on the planted scenario. No model call.
    Exit code 1 if a hard gate fails."""
    from .evals import knowledge as K

    res = K.run()
    typer.echo(K.markdown(res))
    if out:
        out.parent.mkdir(parents=True, exist_ok=True)
        out.write_text(json.dumps(res, indent=1))
    raise typer.Exit(0 if res["summary"]["hard_gates_passed"] else 1)


@app.command("knowledge")
def knowledge_cmd(db: Optional[str] = None, only: str = typer.Option("", help="resolution,contradiction,summaries")) -> None:
    """Run entity resolution, contradiction handling and the summary refresh over the knowledge base now."""
    from .knowledge import after_population

    svc = _svc(db, None)
    typer.echo(json.dumps(after_population(svc.store, svc.backend, [x for x in only.split(",") if x] or None), indent=1))


@app.command("eval")
def eval_cmd(domain: str = typer.Option("saas_support", help="saas_support | insurance_claims"),
             split: str = typer.Option("test", help="test | holdout"), backend: str = "heuristic",
             out: Path = Path("eval_results"), runs: int = typer.Option(1, help="Use 3 for a sampling backend; gates take the worst run."),
             baseline: Optional[Path] = typer.Option(None, help="Previous results file for the regression test."),
             gold_file: Optional[Path] = typer.Option(None, help="Gold JSON; default regenerates the synthetic set from its seed."),
             budget_usd: Optional[float] = typer.Option(None, help="Hard spend cap for the Claude backend."),
             ablations: bool = True, subsample: bool = typer.Option(True, help="Also measure stability on 85% subsamples (three more discoveries)."),
             strict: bool = typer.Option(False, help="Exit 1 unless every gate passes.")) -> None:
    """Run all five tiers and the release gates. Exit code 1 if a hard gate fails or a regression is found."""
    from .config import make_backend
    from .evals import gold as G
    from .evals import harness as H
    from .evals import run as R
    from .evals.report import summary_markdown

    g = H.Gold.load(gold_file) if gold_file else H.Gold(G.generate(domain))
    kw = {"budget_usd": budget_usd} if (backend == "claude" and budget_usd is not None) else {}
    res = R.run_all(g, lambda: make_backend(backend, **kw), H.EvalConfig(split=split, subsample=subsample), runs=runs, ablations=ablations,
                    log=lambda s: typer.echo(s, err=True))
    tag = backend if backend == "heuristic" else "claude"
    path = R.save(res, out / f"{g.data['domain']}-{split}-{tag}.json")
    typer.echo(summary_markdown(res))
    typer.echo(f"\nresults: {path}")
    bad = not res["summary"]["hard_gates_passed"] or (strict and res["summary"]["failed"])
    if baseline:
        reg = R.regression(res, json.loads(baseline.read_text()))
        typer.echo(json.dumps(reg, indent=1))
        bad = bad or reg["regressed"]
    raise typer.Exit(1 if bad else 0)


@app.command("eval-temporal")
def eval_temporal(backend: str = "heuristic", out: Path = Path("eval_results"), seed: int = 11,
                  orders: int = typer.Option(4, help="How many other arrival orders to replay."),
                  strict: bool = typer.Option(False, help="Exit 1 unless every gate passes.")) -> None:
    """Temporal correctness gates for the two time axes: nothing lost, the past reproducible, arrival order
    irrelevant, people's edits kept, as-of accuracy on both axes. Exit code 1 if a hard gate fails."""
    from .config import make_backend
    from .evals import temporal as T

    res = T.run_temporal(lambda: make_backend(backend), seed=seed, orders=orders, log=lambda s: typer.echo(s, err=True))
    out.mkdir(parents=True, exist_ok=True)
    path = out / f"temporal-{backend}.json"
    path.write_text(json.dumps(res, indent=1))
    typer.echo(T.markdown(res))
    typer.echo(f"results: {path}")
    raise typer.Exit(1 if not res["summary"]["hard_gates_passed"] or (strict and res["summary"]["failed"]) else 0)


@app.command("eval-valid-time")
def eval_valid_time(backend: str = "claude", out: Path = Path("eval_results"),
                    sets: str = typer.Option("natural,plain", help="natural: calls as people talk; plain: the rule reader's own sentences.")) -> None:
    """How well valid time is read from wording: the rules, the model, and the model with the rules as fallback,
    on the same extracted facts. With the claude backend this makes model calls (about 200 small ones for both sets)."""
    from .config import make_backend
    from .evals import valid_time as VT

    be = make_backend(backend)
    res = [VT.run(be, s, log=lambda m: typer.echo(m, err=True)) for s in sets.split(",") if s]
    out.mkdir(parents=True, exist_ok=True)
    path = out / f"valid-time-{backend}.json"
    path.write_text(json.dumps({"backend": getattr(be, "name", backend), "results": res}, indent=1))
    typer.echo(VT.markdown(res))
    typer.echo(f"results: {path}")


@app.command("eval-active")
def eval_active(out: Path = Path("eval_results"), split: str = typer.Option("test", help="test (seeds 11 to 15) or dev (seeds 7 to 9, used for tuning)"),
                cache: Optional[Path] = typer.Option(None, help="Keep the extracted worlds here between runs."),
                strict: bool = typer.Option(False, help="Exit 1 unless every gate passes."),
                known_fail: str = typer.Option("", help="Comma-separated gate ids that are known to fail: reported, but not counted by --strict.")) -> None:
    """Active review order against the fixed queue, least-confident-first and random, with a simulated reviewer
    on synthetic gold. No model calls."""
    from .evals import active as EA
    from .text import seed_ids

    seed_ids(20261221)  # ties in the review order are broken by id: fixed ids make the gates reproducible
    os.environ.setdefault("ONTOSVC_LLM_WORKERS", "1")  # ids are drawn in the order work finishes: one worker keeps it fixed
    res = EA.run(EA.TEST_SEEDS if split == "test" else EA.DEV_SEEDS, cache)
    res["split"] = split
    out.mkdir(parents=True, exist_ok=True)
    path = out / f"active-{split}.json"
    path.write_text(json.dumps(res, indent=1))
    typer.echo(EA.markdown(res))
    typer.echo(f"results: {path}")
    allowed = {g.strip() for g in known_fail.split(",") if g.strip()}
    failing = [g for g in res["gates"] if not g["passed"]]
    if allowed:
        typer.echo(f"known failures (not counted): {sorted(g['id'] for g in failing if g['id'] in allowed)}")
    raise typer.Exit(1 if strict and any(g["id"] not in allowed for g in failing) else 0)


@app.command()
def report(results: Path = Path("eval_results"), out: Path = Path("docs/05-evaluation-report.md")) -> None:
    """Write the evaluation report (Markdown with charts) from every results file in a directory."""
    from .evals.report import write_report

    typer.echo(str(write_report(results, out)))


bench_app = typer.Typer(no_args_is_help=True, help="Public benchmarks (data is downloaded on first use, never committed)")
app.add_typer(bench_app, name="bench")


@bench_app.command("list")
def bench_list() -> None:
    """Benchmarks, their settings and data licences."""
    from .evals.bench.registry import BENCHMARKS

    for name, spec in BENCHMARKS.items():
        typer.echo(f"{name}: settings {', '.join(spec['settings'])}; licence {spec['license']}")


@bench_app.command("run")
def bench_run(name: str, split: str = typer.Option("dev", help="dev (tuning) | test (reported; run once per frozen configuration)"),
              setting: str = "", n: Optional[int] = typer.Option(None, help="Documents (per ontology or service where that applies); default per benchmark."),
              backend: str = "claude", out: Path = Path("eval_results/bench"), tag: str = "", seed: int = 13) -> None:
    """Run one public benchmark through the pipeline and write the scores."""
    from .evals.bench.run import run

    run(name, split, n, backend, setting, seed, out, lambda s: typer.echo(s, err=True), tag)


@bench_app.command("audit")
def bench_audit(results: Path, n: int = 25, out: Optional[Path] = None) -> None:
    """Ask the judge model about a sample of a run's false positives and of its cited evidence (dialogre, redocred)."""
    from .backends.claude import ClaudeBackend
    from .evals.bench.audit import audit
    from .evals.bench.common import dump, slim
    from .evals.bench.run import FULL

    res = audit(results, ClaudeBackend(), n)
    path = out or Path("eval_results/bench") / (results.stem.removesuffix("-claude") + "-audit.json")
    dump(FULL / path.name, res)  # with the cited text; runs/ is not committed
    dump(path, slim(res, 1000))
    typer.echo(f"false positives the source supports: {res['false_positives']['supported_by_source']}/{res['false_positives']['judged']}; "
               f"facts entailed by their cited evidence: {res['evidence']['entailed_by_cited_evidence']}/{res['evidence']['judged']} -> {path}")


@bench_app.command("report")
def bench_report(results: Path = Path("eval_results/bench"), out: Path = Path("docs/07-public-benchmarks.md")) -> None:
    """Write the public benchmark report (Markdown with charts) from the result files."""
    from .evals.bench.report import write_report

    typer.echo(str(write_report(results, out)))



# ---- search and the store -------------------------------------------------------------------------------------
@search_app.command("reindex")
def search_reindex(kinds: Optional[str] = typer.Option(None, help="Comma-separated: entities,facts,documents,chunks,schema. Default: all"),
                   db: Optional[str] = None) -> None:
    """Rebuild the search documents from the rows (after changing the embedder, or to start afresh)."""
    _svc(db, "heuristic").search.reindex(kinds.split(",") if kinds else None, log=typer.echo)


@search_app.command("status")
def search_status(db: Optional[str] = None) -> None:
    """Engine, documents per kind, and where the index is in the version log."""
    typer.echo(json.dumps(_svc(db, "heuristic").search.status(), indent=2, default=str))


@search_app.command("query")
def search_query(q: str, kinds: Optional[str] = None, mode: str = "hybrid", limit: int = 10, trace: bool = False, db: Optional[str] = None) -> None:
    """Run a hybrid search from the command line."""
    r = _svc(db, "heuristic").search.search(q, kinds.split(",") if kinds else None, mode, limit, trace=trace)
    for x in r["results"]:
        typer.echo(f"{x['score']:.4f}  {x['kind']:<9} {(x.get('label') or '')[:90]}" + (f"  {x['ranks']}" if trace else ""))
    if trace:
        typer.echo(json.dumps(r["trace"], indent=2))


@db_app.command("status")
def db_status(db: Optional[str] = None) -> None:
    """Which store answers, and how many rows, versions and log entries it holds."""
    from . import store as S

    st = _svc(db, "heuristic").store
    out = {**st.db.describe(), "rows": {t: st.count(S.md.tables[t]) for t in ("documents", "entities", "assertions", "evidence", "versions", "oplog")}}
    typer.echo(json.dumps(out, indent=2, default=str))


@db_app.command("copy")
def db_copy(source: str = typer.Argument(..., help="Store to read, e.g. sqlite:///ontosvc.db"),
            target: str = typer.Argument(..., help="Store to write, e.g. postgresql://argus@localhost:5432/argus (needs ontoplatform)")) -> None:
    """Copy every row, version and log entry from one store to another (an embedded SQLite file into Postgres). The target
    must be empty; history comes along unchanged, so time travel works on the copy."""
    from . import store as S
    from .db.backends import open_backend

    src, dst = open_backend(source), open_backend(target)
    dst.ensure(list(S.md.sorted_tables))
    with dst.read() as t:
        if t.count(S.versions):
            typer.echo("the target already holds data; copy into an empty store", err=True)
            raise typer.Exit(2)
    for table in S.md.sorted_tables:
        with src.read() as t:
            rows = t.select(table)
        for i in range(0, len(rows), 2000):
            with dst.tx() as t:
                t.insert(table, rows[i:i + 2000])
        typer.echo(f"{table.name}: {len(rows)}")


if __name__ == "__main__":
    app()
