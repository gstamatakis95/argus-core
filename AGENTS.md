# AGENTS.md

How to change argus-core without breaking it. [README.md](README.md) says what it is; [docs/README.md](docs/README.md) indexes the design notes.

## Layout

| Path | What it holds |
| --- | --- |
| `src/ontosvc/` | The package: ingestion, discovery, population, review, the bitemporal store, search, exports, evaluations |
| `src/ontosvc/lab/http/` | The only place web routes live (FastAPI). `scoped.py` serves one app per namespace |
| `src/ontosvc/static/app/` | The workbench UI: plain ES modules, Preact with htm, vendored, no build step |
| `src/ontosvc/scope.py`, `src/ontosvc/db/scoped.py` | The tenant and namespace on every row, and the wall that keeps reads and writes inside one |
| `tests/` | pytest suite; `tests/ui/*.js` are the 11 browser suites (`tools/ui-suites.sh`) |
| `contracts/` | Snapshots of the UI's OpenAPI, the agent tools and the source event schema (`tests/test_contracts.py`); `conformance/<domain>/cases.json`, golden HTTP cases every implementation must pass (`tools/conformance.py`) |
| `data/`, `eval_results/`, `scripts/` | Gold sets and samples, committed evaluation results, benchmark helpers |
| `docs/` | Design notes; diagrams are D2 sources under `docs/diagrams/` with the rendered SVG committed next to each |

## Rules

- **Core never imports the platform.** `python tools/check_boundary.py` fails if `ontosvc` imports `ontoplatform`, or a domain module imports a web framework. argus-platform runs the same script on its own package to check it uses only the public modules listed in it.
- **Ports are entry points, not imports.** Store backends register under `ontosvc.backends` (by URL scheme), search indexes under `ontosvc.search_indexes`, telemetry sinks under `ontosvc.telemetry_sinks`. Core ships SQLite, in-memory and in-process search.
- **Every table carries `tenant` and `namespace`**, part of every primary key and unique constraint. Code goes through `Store.db` (a `ScopedBackend`), never `Store.backend`, unless it is listing scopes on purpose.
- **Every setting is documented.** A new `ONTOSVC_*` variable goes in [docs/configuration.md](docs/configuration.md) in the same change, or `tests/test_contracts.py` fails.
- **Contracts change on purpose.** `ONTOSVC_UPDATE_CONTRACTS=1 pytest tests/test_contracts.py` rewrites the snapshots; the diff is the review. argus-platform depends on them.
- **Diagrams are D2, never Mermaid.** `python tools/diagrams.py --write` renders with d2 0.9.0, `python tools/diagrams.py` checks.
- **No secrets, account ids or personal e-mail addresses in the repository.** Credentials come from the environment.
- **Releases are tags.** `vX.Y.Z` builds the wheel and sdist into a GitHub release (`.github/workflows/release.yml`). Bump `version` in `pyproject.toml` first; argus-platform moves its pin in its own change.

## Checks (what CI runs)

```bash
pip install -e ".[dev,claude,report]"
python tools/check_boundary.py
pytest
ontosvc eval --domain saas_support --split test --out /tmp/eval --baseline eval_results/saas_support-test-heuristic.json
ontosvc eval-knowledge && ontosvc eval-temporal --out /tmp/eval --strict
ontosvc eval-align --strict --known-fail ece                    # ECE is a known miss, docs/19
python tools/conformance.py                                     # golden HTTP cases (also in pytest); --base-url for other implementations
ontosvc eval-active --out /tmp/eval --strict --known-fail A4   # A4 is a known miss, docs/21
UI_PG_URL=postgres://... tools/ui-suites.sh                        # argus demo per suite: needs Go, psql, Node and Playwright (NODE_PATH)
python tools/diagrams.py
```
