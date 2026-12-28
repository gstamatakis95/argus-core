// Proposals: what every discovery algorithm shares once it has decided. It hands over a list of ops, and this code
// leaves out what a reviewer rejected, validates the rest on a copy of the ontology, asks a person about what is locked
// or planned, records the change set in the registry and, with auto-apply, applies it.

package extraction

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"sort"
	"strings"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/internal/registry"
)

// proposer records proposals. review may be nil: nothing was rejected then, and nobody is asked.
type proposer struct {
	reg       *registry.Store
	review    knowledge.Review
	autoApply bool
}

// proposed is one op with what backs it.
type proposed struct {
	op         registry.Op
	confidence float64
	support    int
	evidence   []evRow
	err        string
}

// dropRejected leaves out what a reviewer already rejected.
func (p *proposer) dropRejected(ctx context.Context, o *registry.Ontology, ops []proposed) ([]proposed, error) {
	if p.review == nil {
		return ops, nil
	}
	rs, err := p.review.ActiveRules(ctx, "rejected_op")
	if err != nil || len(rs) == 0 {
		return ops, err
	}
	rejected := strset{}
	for _, r := range rs {
		s, _ := r.Payload["signature"].(string)
		rejected[s] = true
	}
	preview := o.Copy()
	for _, it := range ops {
		_, _ = preview.Apply(store.Normalize(it.op).(map[string]any), "seed")
	}
	var out []proposed
	for _, it := range ops {
		if !rejected[opSignature(it.op, preview)] {
			out = append(out, it)
		}
	}
	return out, nil
}

// opSignature is the label-based identity of a proposal, stable across runs (ids of new elements are not).
func opSignature(op registry.Op, o *registry.Ontology) string {
	lab := func(x any) string { return sigLabel(o, x) }
	str := func(k string) string { s, _ := op[k].(string); return s }
	switch k := str("op"); k {
	case "add_class":
		return "add_class|" + textutil.NormLabel(str("label"))
	case "add_property":
		kind := str("kind")
		if kind == "" {
			kind = "object"
		}
		return "add_property|" + kind + "|" + textutil.NormLabel(str("label")) + "|" + lab(op["domain"])
	case "add_alias":
		return "add_alias|" + lab(op["target"]) + "|" + textutil.NormLabel(strings.TrimLeft(str("alias"), "~"))
	case "set_parent":
		return "set_parent|" + lab(op["target"]) + "|" + lab(op["parent"])
	case "set_disjoint":
		ab := []string{lab(op["a"]), lab(op["b"])}
		sort.Strings(ab)
		return "set_disjoint|" + strings.Join(ab, "|")
	default:
		var parts []string
		for _, f := range []string{"target", "source", "property"} {
			if v, ok := op[f]; ok && v != nil && v != "" {
				parts = append(parts, lab(v))
			}
		}
		return k + "|" + strings.Join(parts, "|")
	}
}

// sigLabel is the normalised label of the element an op field names, or of the field's own text.
func sigLabel(o *registry.Ontology, x any) string {
	s, _ := x.(string)
	if el := o.Get(s); el != nil && s != "" {
		if c, ok := el.(*registry.ClassDef); ok {
			return textutil.NormLabel(c.Label)
		}
		if p, ok := el.(*registry.PropertyDef); ok {
			return textutil.NormLabel(p.Label)
		}
	}
	if x == nil {
		return ""
	}
	return textutil.NormLabel(fmt.Sprint(x))
}

// proposal is what a discovery hands over to be recorded: the algorithm and the author that made it, over how many
// documents, and its figures.
type proposal struct {
	algorithm     string
	documents     int
	runID, author string
	stats         map[string]any
}

// propose leaves out what a reviewer already rejected, validates the other ops on a copy, records the change set and
// applies it when auto-apply is on.
func (p *proposer) propose(ctx context.Context, o *registry.Ontology, ops []proposed, by proposal) (*Result, error) {
	ops, err := p.dropRejected(ctx, o, ops)
	if err != nil {
		return nil, err
	}
	sim := o.Copy()
	var good, locks, invalid []proposed
	for _, it := range ops {
		op := store.Normalize(it.op).(map[string]any)
		_, err := sim.Apply(op, "agent")
		var oe *registry.OpError
		switch {
		case err == nil:
			good = append(good, proposed{op: op, confidence: it.confidence, support: it.support,
				evidence: it.evidence})
		case errors.As(err, &oe) && oe.Code == "locked":
			it.err = err.Error()
			locks = append(locks, it)
		case errors.As(err, &oe):
			it.err = err.Error()
			invalid = append(invalid, it)
		default:
			return nil, err
		}
	}
	if err := p.askAbout(ctx, "lock_conflict", locks); err != nil {
		return nil, err
	}
	stats := map[string]any{"algorithm": by.algorithm, "documents": by.documents, "ops": len(good),
		"lock_conflicts": len(locks), "invalid": len(invalid)}
	maps.Copy(stats, by.stats)
	if len(good) == 0 {
		return &Result{Stats: stats}, nil
	}
	cs, err := p.record(ctx, o, good, by, stats)
	if err != nil {
		return nil, err
	}
	if p.autoApply {
		applied, version, err := p.apply(ctx, cs, good, by.author)
		if err != nil {
			return nil, err
		}
		stats["applied"], stats["version"] = applied, version
	}
	return &Result{ChangesetID: cs, Stats: stats}, nil
}

// askAbout opens a review item for each refused op: a lock_conflict would change what a person locked, and a
// planned_conflict clashes with a change planned for a later day.
func (p *proposer) askAbout(ctx context.Context, kind string, refused []proposed) error {
	if p.review == nil {
		return nil
	}
	for _, lc := range refused {
		target, _ := lc.op["target"].(string)
		it := knowledge.Item{Kind: kind, TargetID: target, Status: "open", Priority: 0.9,
			Confidence: lc.confidence, Payload: map[string]any{"op": lc.op, "error": lc.err}}
		if _, err := p.review.AddItem(ctx, it); err != nil {
			return err
		}
	}
	return nil
}

// record writes the proposed change set and its ops.
func (p *proposer) record(ctx context.Context, o *registry.Ontology, good []proposed, by proposal,
	stats map[string]any) (string, error) {
	st := p.reg.St
	cs, err := st.Insert(ctx, registry.ChangeSets, store.Row{"status": "proposed", "kind": "discovery",
		"author": by.author, "base_version": o.VersionString(), "rationale": fmt.Sprintf("Discovery over %d documents",
			by.documents), "run_id": nullable(by.runID), "stats": stats})
	if err != nil {
		return "", err
	}
	rows := make([]store.Row, len(good))
	for i, it := range good {
		ev := make([]any, len(it.evidence))
		for j, e := range it.evidence {
			ev[j] = e
		}
		rows[i] = store.Row{"changeset_id": cs, "idx": i, "op": it.op, "status": "proposed",
			"confidence": basic.Round(it.confidence, 3), "support": it.support, "evidence": ev}
	}
	return cs, st.InsertMany(ctx, registry.ChangeOps, rows)
}

// apply applies a proposed agent change set at once. Its ops stay applied until a person looks at them.
func (p *proposer) apply(ctx context.Context, cs string, good []proposed, author string) (int, string, error) {
	st := p.reg.St
	ops := make([]registry.Op, len(good))
	for i, it := range good {
		ops[i] = it.op
	}
	applied, failed, version, err := p.reg.ApplyOps(ctx, ops, "agent", author, cs)
	if err != nil {
		return 0, "", err
	}
	bad := map[int]string{}
	var clashes []proposed
	for _, f := range failed {
		bad[f.Index] = f.Err
		if f.Code == "planned" {
			c := good[f.Index]
			c.err = f.Err
			clashes = append(clashes, c)
		}
	}
	if err := p.askAbout(ctx, "planned_conflict", clashes); err != nil {
		return 0, "", err
	}
	for i := range good {
		vals := store.Row{"status": "applied", "note": nil}
		if msg, ok := bad[i]; ok {
			vals = store.Row{"status": "skipped", "note": msg}
		}
		where := expr.And(expr.Eq("changeset_id", cs), expr.Eq("idx", i))
		if _, err := st.Update(ctx, registry.ChangeOps, where, "", vals); err != nil {
			return 0, "", err
		}
	}
	vals := store.Row{"status": "rejected", "decided_at": store.Now(), "version_after": nil}
	if len(applied) > 0 {
		vals = store.Row{"status": "applied", "decided_at": store.Now(), "version_after": version}
	}
	if _, err := st.Update(ctx, registry.ChangeSets, expr.Eq("id", cs), "", vals); err != nil {
		return 0, "", err
	}
	return len(applied), version, nil
}

// nullable maps the empty string to nil.
func nullable(s string) any {
	if s == "" {
		return nil
	}
	return s
}
