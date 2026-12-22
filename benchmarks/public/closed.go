// The closed-schema runner: every document goes through the service's own population loop in a namespace of its
// own, seeded with the benchmark schema, and its facts are read back in the benchmark's terms.

package public

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"strings"
	"sync"

	"github.com/gstamatakis95/argus-core/benchmarks/evals/pipeline"
	"github.com/gstamatakis95/argus-core/internal/extraction"
	"github.com/gstamatakis95/argus-core/internal/kit/expr"
	"github.com/gstamatakis95/argus-core/internal/kit/store"
	"github.com/gstamatakis95/argus-core/internal/knowledge"
	"github.com/gstamatakis95/argus-core/internal/registry"
)

// strs turns strings into a JSON list.
func strs(xs []string) []any {
	out := make([]any, len(xs))
	for i, x := range xs {
		out[i] = x
	}
	return out
}

// orRoot is a domain or range, the schema's root when empty.
func orRoot(s, root string) string {
	if s == "" {
		return root
	}
	return s
}

// schemaOps are the seed operations of a benchmark schema, with property id -> benchmark relation id. A relation
// whose object may be a literal gets a data property as well as an object property, so the extractor may report
// it either way.
func schemaOps(s *Schema) ([]registry.Op, map[string]string) {
	var ops []registry.Op
	back := map[string]string{}
	for _, c := range s.Classes {
		var parent any
		if c.Parent != "" {
			parent = c.Parent
		}
		ops = append(ops, registry.Op{"op": "add_class", "id": c.ID, "label": c.Label, "definition": c.Definition,
			"aliases": strs(c.Aliases), "parent": parent})
	}
	for i, r := range s.Relations {
		pid := fmt.Sprintf("p%d", i)
		back[pid] = r.ID
		ops = append(ops, registry.Op{"op": "add_property", "id": pid, "kind": "object", "label": r.Label,
			"domain": orRoot(r.Domain, s.Root), "range": orRoot(r.Range, s.Root), "cardinality": "many",
			"definition": r.Definition, "aliases": strs(r.Aliases)})
		if r.Literal {
			back[pid+"d"] = r.ID
			ops = append(ops, registry.Op{"op": "add_property", "id": pid + "d", "kind": "data", "label": r.Label,
				"domain": orRoot(r.Domain, s.Root), "range": "string", "cardinality": "many",
				"definition": r.Definition, "aliases": strs(r.Aliases)})
		}
	}
	return ops, back
}

// seedSchema seeds the benchmark ontology into a world.
func seedSchema(w *pipeline.World, s *Schema) (map[string]string, error) {
	ops, back := schemaOps(s)
	cs, err := w.Reg.St.Insert(w.Ctx, registry.ChangeSets, store.Row{"status": "accepted", "kind": "seed",
		"author": "benchmark", "base_version": "0.0.0", "rationale": "benchmark schema"})
	if err != nil {
		return nil, err
	}
	_, failed, _, err := w.Reg.ApplyOps(w.Ctx, ops, "seed", "benchmark", cs)
	if err == nil && len(failed) > 0 {
		err = fmt.Errorf("benchmark schema did not apply: %v", failed[:min(3, len(failed))])
	}
	return back, err
}

// ingestDoc ingests one benchmark document: a transcript as transcript JSON, a page as Confluence storage.
func ingestDoc(w *pipeline.World, d *Doc) (string, error) {
	meta := M{}
	if len(d.Focus) > 0 {
		meta["focus_entities"] = strs(d.Focus)
	}
	if len(d.FocusPairs) > 0 {
		pairs := make([]any, len(d.FocusPairs))
		for i, p := range d.FocusPairs {
			pairs[i] = []any{p[0], p[1]}
		}
		meta["focus_pairs"] = pairs
	}
	title := d.Title
	if title == "" {
		title = d.ID
	}
	if d.Kind == "transcript" {
		obj := M{"id": d.ID, "title": title, "turns": d.Turns}
		for k, v := range meta {
			obj[k] = v
		}
		b, err := json.Marshal(obj)
		if err != nil {
			return "", err
		}
		return w.Ing.Content(w.Ctx, string(b), "transcript_json", d.ID, "", nil)
	}
	var paras strings.Builder
	for _, p := range strings.Split(d.Text, "\n") {
		if strings.TrimSpace(p) != "" {
			paras.WriteString("<p>" + html.EscapeString(p) + "</p>")
		}
	}
	return w.Ing.Content(w.Ctx, paras.String(), "confluence_storage", d.ID, title, meta)
}

// strList reads a JSON list of strings.
func strList(v any) []string {
	xs, _ := v.([]any)
	out := make([]string, 0, len(xs))
	for _, x := range xs {
		if s, ok := x.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

// pyStr is Python's str of a scalar JSON value.
func pyStr(v any) string {
	switch x := v.(type) {
	case nil:
		return "None"
	case string:
		return x
	case bool:
		if x {
			return "True"
		}
		return "False"
	case float64:
		if x == float64(int64(x)) {
			return fmt.Sprintf("%d", int64(x))
		}
		return fmt.Sprint(x)
	}
	b, _ := json.Marshal(v)
	return string(b)
}

// filled is a value that is neither None nor empty.
func filled(v any) bool {
	return v != nil && v != ""
}

// literalArgs is a literal object as the benchmark reads it: the raw value and its normal form.
func literalArgs(a store.Row) []string {
	raw := a["value"]
	if m, ok := raw.(map[string]any); ok {
		raw = m["raw"]
	}
	var out []string
	for _, x := range []any{raw, a["value_norm"]} {
		if filled(x) {
			out = append(out, pyStr(x))
		}
	}
	return out
}

// names is an entity's name and aliases.
func names(e store.Row) []string {
	return append([]string{store.Str(e, "name")}, strList(e["aliases"])...)
}

// firstEvidence is the first piece of evidence of a fact.
func firstEvidence(w *pipeline.World, id string) (string, string, error) {
	ev, err := w.K.Store().Rows(w.Ctx, knowledge.Evidence, store.Query{Where: expr.And(
		expr.Eq("target_kind", "assertion"), expr.Eq("target_id", id)), Order: []expr.Order{expr.Asc("id")}})
	if err != nil || len(ev) == 0 {
		return "", "", err
	}
	return store.Str(ev[0], "quote"), store.Str(ev[0], "context"), nil
}

// entityMap is every entity by id.
func entityMap(w *pipeline.World) (map[string]store.Row, error) {
	rows, err := w.K.Store().Rows(w.Ctx, knowledge.Entities, store.Query{})
	if err != nil {
		return nil, err
	}
	out := map[string]store.Row{}
	for _, r := range rows {
		out[store.Str(r, "id")] = r
	}
	return out, nil
}

// readPreds reads a world's live facts on benchmark properties.
func readPreds(w *pipeline.World, back map[string]string) ([]Pred, error) {
	rows, err := w.Assertions()
	if err != nil {
		return nil, err
	}
	ents, err := entityMap(w)
	if err != nil {
		return nil, err
	}
	var out []Pred
	for _, a := range rows {
		st, rel := store.Str(a, "status"), back[store.Str(a, "property_id")]
		s, ok := ents[store.Str(a, "subject_id")]
		if st == "rejected" || st == "retracted" || rel == "" || !ok {
			continue
		}
		obj := literalArgs(a)
		if oid := store.Str(a, "object_id"); oid != "" {
			o, ok := ents[oid]
			if !ok {
				continue
			}
			obj = names(o)
		}
		q, c, err := firstEvidence(w, store.Str(a, "id"))
		if err != nil {
			return nil, err
		}
		out = append(out, Pred{S: names(s), P: rel, O: obj, Status: store.Str(a, "assertion_status"),
			Confidence: store.Float(a, "confidence"), State: st, Quote: q, Context: c})
	}
	return out, nil
}

// closedOne reads one document in a world of its own.
func closedOne(ctx context.Context, env *pipeline.Env, s *Schema, d *Doc, be extraction.Backend) ([]Pred, error) {
	w, err := env.NewServiceWorld(ctx)
	if err != nil {
		return nil, err
	}
	back, err := seedSchema(w, s)
	if err != nil {
		return nil, err
	}
	id, err := ingestDoc(w, d)
	if err != nil {
		return nil, err
	}
	p := extraction.DefaultPopParams()
	p.AuditRate, p.AuditRateCold = 0, 0
	if _, err := w.Populate(be, p, []string{id}); err != nil {
		return nil, err
	}
	return readPreds(w, back)
}

// Workers is how many documents are read at once.
const Workers = 4

// RunClosed reads every document through the population loop with the benchmark schema, each with a backend of
// its own. Documents are
// independent in these benchmarks, so nothing is shared between them.
func RunClosed(ctx context.Context, env *pipeline.Env, s *Schema, docs []*Doc, be pipeline.BackendFactory,
	log func(string)) (Preds, error) {
	res := make([][]Pred, len(docs))
	errs := make([]error, len(docs))
	sem := make(chan struct{}, Workers)
	var wg sync.WaitGroup
	for i, d := range docs {
		wg.Add(1)
		sem <- struct{}{}
		go func(i int, d *Doc) {
			defer func() { <-sem; wg.Done() }()
			res[i], errs[i] = closedOne(ctx, env, s, d, be())
		}(i, d)
		if (i+1)%25 == 0 && log != nil {
			log(fmt.Sprintf("    %d/%d documents", i+1, len(docs)))
		}
	}
	wg.Wait()
	out := Preds{}
	for i, d := range docs {
		if errs[i] != nil {
			return nil, fmt.Errorf("%s: %w", d.ID, errs[i])
		}
		out[d.ID] = res[i]
	}
	return out, nil
}
