# Conformance cases

Golden HTTP exchanges that the gateway must reproduce. They were first recorded from the Python version of core, which
the Go service had to match, and now they keep the API from changing by accident.

<picture><source media="(max-width: 1199px)" srcset="../../docs/diagrams/golden-phone.svg">
<img src="../../docs/diagrams/golden.svg" alt="Recorded cases are replayed against the real service, and every answer is compared."></picture>

## Format

`<domain>/cases.json` holds `steps`, run **in order against one fresh, empty instance**. Each step:

| Field | Meaning |
| --- | --- |
| `name` | unique within the domain |
| `method`, `path`, `query`, `json` | the request, `{{var}}` is replaced by a value captured earlier |
| `capture` | `{"var": "dotted.path"}` read from this step's JSON response (list indexes allowed) |
| `expect` | `status`, `media_type` (without parameters) and the normalised `json` or `text` body |

Normalisation, applied to the response before comparing:

- generated ids, `<3 lower-case letters>_<16 hex digits>` such as `cha_e12a52d233cc4564`, become `<id:N>`, numbered by
  first appearance over the whole run. Ids the client chose (`cls_customer`) are kept.
- RFC 3339 timestamps become `<ts>`, and the export day in `mapping_date: "…"` becomes `<date>`.

Everything else must match exactly. Key order in JSON objects does not matter (objects compare as maps). List
order does.

## Run

```bash
go test ./internal/rest -run TestConformance                            # in memory, or on ARGUS_TEST_DATABASE_URL
ARGUS_UPDATE_CONTRACTS=1 go test ./internal/rest -run TestConformance   # record again, the diff is the review
```

## Domains

| Domain | Routes | Steps |
| --- | --- | --- |
| `registry` | `/ontology`, `/ontology/ops`, `/ontology/versions`, `/ontology/diff`, `/ontology/export` (all nine formats), `/ontology/pin`, `/changesets`, `/changesets/{id}/revert`, `/validate` | 44, including rejected ops (duplicate id and label, cycle, unknown datatype or target, non-data key), an unknown version and export format, a revert refused for conflicts and one that succeeds |
