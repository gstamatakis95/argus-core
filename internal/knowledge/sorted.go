// What the taxonomies domain writes: an entity stands for a subject, and follows it when it is called something else,
// moves in the tree or gets other documents. People's own changes stay.

package knowledge

import (
	"context"
	"slices"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
)

// Call gives an entity another name and other names beside it, unless a person decided about it.
func (k *Knowledge) Call(ctx context.Context, id, name string, others []string, author string) error {
	e, err := k.get(ctx, Entities, id)
	if err != nil || e == nil || store.Bool(e, "locked") {
		return err
	}
	if store.Str(e, "name") == name && slices.Equal(store.Strings(e, "aliases"), others) {
		return nil
	}
	aliases := make([]any, len(others))
	for i, o := range others {
		aliases[i] = o
	}
	ctx = k.acting(ctx, access.Agent, author, "subject renamed", true)
	return k.st.InTx(ctx, func(ctx context.Context) error {
		if _, err := k.update(ctx, Entities, expr.Eq("id", id), store.Row{"name": name,
			"norm": textutil.NormName(name), "aliases": aliases}); err != nil {
			return err
		}
		return k.logABox(ctx, map[string]any{"op": "rename_entity", "id": id, "from": e["name"], "to": name},
			access.Agent, author)
	})
}

// MentionOnly takes back the mentions of an entity in all but some documents.
func (k *Knowledge) MentionOnly(ctx context.Context, entity string, docs []string, author string) error {
	where := expr.Eq("entity_id", entity)
	if len(docs) > 0 {
		where = expr.And(where, expr.Not(expr.In("doc_id", docs...)))
	}
	n, err := k.st.Count(ctx, Mentions, where)
	if err != nil || n == 0 {
		return err
	}
	_, err = k.st.Delete(k.ctx(k.acting(ctx, access.Agent, author, "documents of a subject", true)), Mentions, where)
	return err
}

// LinkOnly takes back the links of an entity by a property to all but one other entity, those that argus wrote.
func (k *Knowledge) LinkOnly(ctx context.Context, entity, property, to, author string) error {
	o, err := k.onto(ctx)
	if err != nil {
		return err
	}
	ctx = k.acting(ctx, access.Agent, author, "subject moved", true)
	return k.st.InTx(ctx, func(ctx context.Context) error {
		facts, err := k.rows(ctx, Assertions, expr.And(expr.Eq("subject_id", entity), expr.Eq("property_id", property),
			expr.Ne("object_id", to), expr.In("status", "committed", "pending", "superseded")))
		if err != nil {
			return err
		}
		c := newCascade(k, o, "", access.Agent, author, &Removal{})
		c.why = "subject moved"
		for _, a := range facts {
			if store.Str(store.Map(a, "features"), ClusterFeature) == "" || store.Bool(a, "locked") ||
				store.Str(a, "origin") != access.Agent {
				continue
			}
			if err := c.retract(ctx, a); err != nil {
				return err
			}
		}
		c.ents = map[string]bool{}
		return c.finish(ctx)
	})
}
