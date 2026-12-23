// The knowledge graph after a schema change (review.migrate): a merge rewrites entities and facts in place, a split
// or deprecation re-types what it can and queues the rest for a person, and a retired property retracts its facts.

package rest

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/gstamatakis95/argus-core/internal/kit/basic"
	"github.com/gstamatakis95/argus-core/internal/kit/expr"
	"github.com/gstamatakis95/argus-core/internal/kit/loose"
	"github.com/gstamatakis95/argus-core/internal/kit/store"
	"github.com/gstamatakis95/argus-core/internal/kit/textutil"
	"github.com/gstamatakis95/argus-core/internal/knowledge"
	"github.com/gstamatakis95/argus-core/internal/registry"
)

// migration counts what one migration changed.
type migration struct {
	Retyped   int `json:"retyped"`
	Repointed int `json:"repointed"`
	Queued    int `json:"queued"`
	Retracted int `json:"retracted"`
}

// migrate brings the knowledge graph in line with applied schema ops.
func (g *API) migrate(ctx context.Context, ops []registry.Op, reviewer string) (*migration, error) {
	out := &migration{}
	if len(ops) == 0 {
		return out, nil
	}
	reg, err := g.D.Reg(ctx)
	if err != nil {
		return nil, err
	}
	o, err := reg.Ontology(ctx, "")
	if err != nil {
		return nil, err
	}
	k, err := g.D.K(ctx)
	if err != nil {
		return nil, err
	}
	ctx = k.Store().Acting(ctx, "human", reviewer, "schema migration", false)
	for _, op := range ops {
		if err := migrateOne(ctx, k, o, op, out); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// migrateOne migrates after one op.
func migrateOne(ctx context.Context, k *knowledge.Knowledge, o *registry.Ontology, op registry.Op,
	out *migration) error {
	st := k.Store()
	switch registry.Kind(op) {
	case "merge":
		src, dst := loose.String(op["source"]), loose.String(op["target"])
		if _, ok := o.Get(src).(*registry.ClassDef); ok {
			n, err := st.Update(ctx, knowledge.Entities, expr.Eq("class_id", src), "", store.Row{"class_id": dst})
			out.Retyped += n
			return err
		}
		n, err := st.Update(ctx, knowledge.Assertions, expr.Eq("property_id", src), "", store.Row{"property_id": dst})
		out.Repointed += n
		return err
	case "split", "deprecate":
		return retire(ctx, k, o, op, out)
	}
	return nil
}

// retire re-types or queues the entities of a retired class, or retracts the facts of a retired property.
func retire(ctx context.Context, k *knowledge.Knowledge, o *registry.Ontology, op registry.Op,
	out *migration) error {
	src := loose.String(op["source"])
	if src == "" {
		src = loose.String(op["target"])
	}
	if p, ok := o.Get(src).(*registry.PropertyDef); ok && p != nil {
		if p.Status == "accepted" {
			return nil
		}
		n, err := k.Store().Update(ctx, knowledge.Assertions, expr.And(expr.Eq("property_id", src),
			expr.In("status", "committed", "pending")), "", store.Row{"status": "retracted"})
		out.Retracted += n
		return err
	}
	c, ok := o.Get(src).(*registry.ClassDef)
	if !ok || c == nil || c.Status == "accepted" {
		return nil
	}
	var parts []string
	if into, ok := op["into"].([]any); ok {
		for _, p := range into {
			if m, ok := p.(map[string]any); ok {
				parts = append(parts, loose.String(m["id"]))
			}
		}
	}
	ents, err := k.Store().Rows(ctx, knowledge.Entities, store.Query{Where: expr.And(expr.Eq("class_id", src),
		expr.Eq("status", "active"))})
	if err != nil {
		return err
	}
	for _, e := range ents {
		if err := retypeOne(ctx, k, o, c, e, parts, out); err != nil {
			return err
		}
	}
	return nil
}

// retypeOne moves one entity of a retired class to its guess, or queues it for a person.
func retypeOne(ctx context.Context, k *knowledge.Knowledge, o *registry.Ontology, c *registry.ClassDef, e store.Row,
	parts []string, out *migration) error {
	st := k.Store()
	guess := basic.Deref(c.Parent)
	if len(parts) > 0 {
		g, err := guessPart(ctx, k, o, e, parts)
		if err != nil {
			return err
		}
		guess = g
	}
	id := store.Str(e, "id")
	if guess != "" && len(parts) <= 1 {
		_, err := st.Update(ctx, knowledge.Entities, expr.Eq("id", id), "", store.Row{"class_id": guess})
		out.Retyped++
		return err
	}
	if len(parts) == 0 {
		vals := store.Row{"status": "untyped"}
		if _, err := st.Update(ctx, knowledge.Entities, expr.Eq("id", id), "", vals); err != nil {
			return err
		}
	}
	cands := make([]any, len(parts))
	for i, p := range parts {
		cands[i] = p
	}
	var sug any
	if guess != "" {
		sug = guess
	}
	_, err := k.Review().AddItem(ctx, knowledge.Item{Kind: "retype", TargetID: id, Status: "open", Priority: 0.8,
		Payload: map[string]any{"candidates": cands, "suggested": sug, "from": c.ID}})
	out.Queued++
	return err
}

// guessPart suggests the part of a split from the evidence quotes about the entity: the one part they name.
func guessPart(ctx context.Context, k *knowledge.Knowledge, o *registry.Ontology, e store.Row,
	parts []string) (string, error) {
	st := k.Store()
	facts, err := st.Rows(ctx, knowledge.Assertions, store.Query{Where: expr.Eq("subject_id", store.Str(e, "id")),
		Limit: 20})
	if err != nil {
		return "", err
	}
	ids := []string{""}
	for _, f := range facts {
		ids = append(ids, store.Str(f, "id"))
	}
	evs, err := st.Rows(ctx, knowledge.Evidence, store.Query{Where: expr.In("target_id", ids...)})
	if err != nil {
		return "", err
	}
	var quotes []string
	for _, ev := range evs {
		quotes = append(quotes, strings.ToLower(store.Str(ev, "quote")))
	}
	text := textutil.NormLabel(strings.Join(quotes, " "))
	var hits []string
	for _, p := range parts {
		pc, ok := o.Get(p).(*registry.ClassDef)
		if !ok || pc == nil {
			continue
		}
		for _, l := range append([]string{pc.Label}, pc.Aliases...) {
			if strings.Contains(text, textutil.NormLabel(l)) {
				hits = append(hits, p)
				break
			}
		}
	}
	if len(hits) == 1 {
		return hits[0], nil
	}
	return "", nil
}

// str reads a string value.
func str(v any) string {
	s, _ := v.(string)
	return s
}

// toMap round-trips a value through JSON into plain maps and lists.
func toMap(v any) map[string]any {
	b, _ := json.Marshal(v)
	var m map[string]any
	_ = json.Unmarshal(b, &m)
	return m
}
