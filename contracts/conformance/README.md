# Conformance cases

Golden HTTP exchanges that every implementation of a domain must reproduce: the Python lab today, the Go gateway
and its gRPC domains as they land. The Python lab is the reference; its evaluations, `data/` and `eval_results/`
stay the ground truth that the other implementations must match.

[![Diagram: one set of golden cases, checked against every implementation](../../docs/diagrams/conformance/01-harness.svg)](../../docs/diagrams/conformance/01-harness.d2)

## Format

`<domain>/cases.json` holds `steps`, run **in order against one fresh, empty instance**. Each step:

| Field | Meaning |
| --- | --- |
| `name` | unique within the domain |
| `method`, `path`, `query`, `json` | the request; `{{var}}` is replaced by a value captured earlier |
| `capture` | `{"var": "dotted.path"}` read from this step's JSON response (list indexes allowed) |
| `expect` | `status`, `media_type` (without parameters) and the normalised `json` or `text` body |

Normalisation, applied to the response before comparing:

- generated ids, `<3 lower-case letters>_<16 hex digits>` such as `cha_e12a52d233cc4564`, become `<id:N>`, numbered by
  first appearance over the whole run. Ids the client chose (`cls_customer`) are kept;
- RFC 3339 timestamps become `<ts>`, and the export day in `mapping_date: "…"` becomes `<date>`.

Everything else must match exactly. Key order in JSON objects does not matter (objects compare as maps); list
order does.

## Run

```bash
python tools/conformance.py                              # every domain against the in-process Python lab (also in pytest)
python tools/conformance.py --base-url http://127.0.0.1:8080 --domain registry   # any running implementation
python tools/conformance.py --record                     # re-record from the Python lab; review the diff
```

## Domains

| Domain | Routes | Steps |
| --- | --- | --- |
| `registry` | `/ontology`, `/ontology/ops`, `/ontology/versions`, `/ontology/diff`, `/ontology/export` (all nine formats), `/ontology/pin`, `/changesets`, `/changesets/{id}/revert`, `/validate` | 44, including rejected ops (duplicate id and label, cycle, unknown datatype or target, non-data key), an unknown version and export format, a revert refused for conflicts and one that succeeds |

Next: golden gRPC cases for `RegistryService` (`proto/argus/registry/v1/registry.proto`) once that domain lands.
