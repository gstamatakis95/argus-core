// The graph as rules see it: things with their class and the classes above, values as JSON has them, and the names
// rules use in place of ids.

package knowledge

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/flow"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/loose"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
)

// viewer shows facts and things to rules.
type viewer struct {
	k *Knowledge
	o Ontology
	n *names
}

// viewer makes one for the ontology as it is now.
func (k *Knowledge) viewer(ctx context.Context, o Ontology) (*viewer, error) {
	n, err := k.words(ctx, o)
	return &viewer{k: k, o: o, n: n}, err
}

// thing shows an entity.
func (v *viewer) thing(ctx context.Context, id string) (map[string]any, error) {
	e, err := v.k.Entity(ctx, id)
	if err != nil {
		return nil, err
	}
	if e == nil {
		return nil, fault.Missing(id)
	}
	class := store.Str(e, "class_id")
	return map[string]any{"id": e["id"], "name": store.Str(e, "name"), "class": v.n.call(class),
		"classes": basic.Anys(v.classes(class))}, nil
}

// classes lists a class and those above it.
func (v *viewer) classes(class string) []string {
	return v.n.all(family(class, v.o.Ancestors(class)))
}

// data is what a rule sees of a change.
func (v *viewer) data(ctx context.Context, c Change) (map[string]any, error) {
	subject, err := v.thing(ctx, c.Subject)
	if err != nil {
		return nil, err
	}
	out := map[string]any{"id": c.ID, "kind": c.Kind, "at": c.Due.Format(time.RFC3339), "subject": subject}
	if c.Kind == flow.EntityAdded {
		return out, nil
	}
	out["property"], out["before"], out["after"] = v.n.call(c.Property), nil, nil
	for side, r := range map[string]store.Row{"before": c.before, "after": c.after} {
		if r == nil {
			continue
		}
		x, err := v.value(ctx, r)
		if err != nil {
			return nil, err
		}
		out[side] = map[string]any{"id": r["id"], "value": x, "from": stamped(store.Str(r, "valid_from")),
			"until": stamped(store.Str(r, "valid_to"))}
	}
	return out, nil
}

// value shows the value of a fact: a thing, a number, a time, a text and so on.
func (v *viewer) value(ctx context.Context, r store.Row) (any, error) {
	if id := store.Str(r, "object_id"); id != "" {
		return v.thing(ctx, id)
	}
	p, _ := v.o.Property(store.Str(r, "property_id"))
	norm := store.Str(r, "value_norm")
	switch p.Range {
	case "integer", "number":
		if f, ok := parseNumber(norm); ok {
			return f, nil
		}
	case "boolean":
		return norm == "true", nil
	case "date":
		if t := stamped(norm); t != nil {
			return t, nil
		}
	case "money":
		amount, currency, _ := strings.Cut(norm, " ")
		if f, ok := parseNumber(amount); ok {
			return map[string]any{"amount": f, "currency": loose.NilIfBlank(currency)}, nil
		}
	case "enum":
		return norm, nil
	}
	if s, ok := r["value"].(string); ok {
		return s, nil
	}
	return norm, nil
}

// Known are the facts that hold about a thing now, a field per property of its class. Properties that can have
// several values are lists.
func (k *Knowledge) Known(ctx context.Context, id string) (map[string]any, error) {
	o, err := k.onto(ctx)
	if err != nil {
		return nil, err
	}
	v, err := k.viewer(ctx, o)
	if err != nil {
		return nil, err
	}
	e, err := k.Entity(ctx, id)
	if err != nil {
		return nil, err
	}
	if e == nil {
		return nil, fault.Missing(id)
	}
	class, out := store.Str(e, "class_id"), map[string]any{}
	for _, p := range o.Properties() {
		if !o.IsA(class, p.Domain) {
			continue
		}
		out[v.n.call(p.ID)] = nil
		if p.Cardinality != "one" {
			out[v.n.call(p.ID)] = []any{}
		}
	}
	rows, err := k.current(ctx, expr.Eq("subject_id", e["id"]))
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		x, err := v.value(ctx, r)
		if err != nil {
			return nil, err
		}
		name := v.n.call(store.Str(r, "property_id"))
		if list, many := out[name].([]any); many {
			out[name] = append(list, x)
		} else {
			out[name] = x
		}
	}
	return out, nil
}

// current lists the facts that hold today.
func (k *Knowledge) current(ctx context.Context, where expr.Expr) ([]store.Row, error) {
	rows, err := k.rows(ctx, Assertions, expr.And(where, expr.Eq("status", "committed")))
	if err != nil {
		return nil, err
	}
	today := bitemporal.Today()
	return slices.DeleteFunc(rows, func(r store.Row) bool {
		return !believed(r) || !bitemporal.Contains(store.Str(r, "valid_from"), store.Str(r, "valid_to"), today)
	}), nil
}

// Pointing lists the things whose facts lead to a thing now, by one property or by any.
func (k *Knowledge) Pointing(ctx context.Context, id, property string) ([]any, error) {
	o, err := k.onto(ctx)
	if err != nil {
		return nil, err
	}
	v, err := k.viewer(ctx, o)
	if err != nil {
		return nil, err
	}
	where := expr.Eq("object_id", id)
	if property != "" {
		where = expr.And(where, expr.Eq("property_id", v.n.find(property)))
	}
	rows, err := k.current(ctx, where)
	if err != nil {
		return nil, err
	}
	out, seen := []any{}, map[string]bool{}
	for _, r := range rows {
		sid := store.Str(r, "subject_id")
		if seen[sid] {
			continue
		}
		seen[sid] = true
		t, err := v.thing(ctx, sid)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, nil
}
