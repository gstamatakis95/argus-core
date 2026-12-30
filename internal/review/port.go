// Review items, review tags and rules: the port the knowledge domain writes through (knowledge.Review), and what the
// registry reads for its exports. A tag is set under the person who set it.

package review

import (
	"context"
	"errors"
	"maps"
	"reflect"
	"slices"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/internal/registry"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
)

var _ knowledge.Review = (*Review)(nil)

// bind returns the domain for the scope the context carries (the knowledge domain calls in under its own scope).
func (r *Review) bind(ctx context.Context) (*Review, error) {
	if s, ok := scope.From(ctx); ok {
		return r.For(ctx, s)
	}
	return r, nil
}

// itemOf reads a review item row into the knowledge port's shape.
func itemOf(row store.Row) knowledge.Item {
	return knowledge.Item{ID: store.Str(row, "id"), Kind: store.Str(row, "kind"),
		TargetID: store.Str(row, "target_id"), Payload: store.Map(row, "payload"), Status: store.Str(row, "status"),
		Priority: store.Float(row, "priority"), Confidence: store.Float(row, "confidence")}
}

// AddItem stores a review item, open unless it says otherwise.
func (r *Review) AddItem(ctx context.Context, it knowledge.Item) (string, error) {
	r, err := r.bind(ctx)
	if err != nil {
		return "", err
	}
	if it.Status == "" {
		it.Status = "open"
	}
	row := store.Row{"kind": it.Kind, "target_id": it.TargetID, "payload": it.Payload, "status": it.Status,
		"priority": it.Priority, "confidence": it.Confidence}
	if it.ID != "" {
		row["id"] = it.ID
	}
	return r.st.Insert(ctx, Items, row)
}

// Items lists the review items of a kind (every kind when empty), oldest first.
func (r *Review) Items(ctx context.Context, kind string) ([]knowledge.Item, error) {
	r, err := r.bind(ctx)
	if err != nil {
		return nil, err
	}
	var where expr.Expr
	if kind != "" {
		where = expr.Eq("kind", kind)
	}
	rows, err := r.rows(ctx, Items, where)
	if err != nil {
		return nil, err
	}
	out := make([]knowledge.Item, 0, len(rows))
	for _, row := range rows {
		out = append(out, itemOf(row))
	}
	return out, nil
}

// SupersedeOpen marks the open items about a target as superseded.
func (r *Review) SupersedeOpen(ctx context.Context, targetID string) error {
	return r.SupersedeOpenKind(ctx, targetID, "")
}

// SupersedeOpenKind marks the open items of one kind (every kind when empty) about a target as superseded.
func (r *Review) SupersedeOpenKind(ctx context.Context, targetID, kind string) error {
	r, err := r.bind(ctx)
	if err != nil {
		return err
	}
	where := expr.And(expr.Eq("target_id", targetID), expr.Eq("status", "open"))
	if kind != "" {
		where = expr.And(where, expr.Eq("kind", kind))
	}
	_, err = r.update(ctx, Items, where, store.Row{"status": "superseded"})
	return err
}

// Tags returns the review tag of every tagged target.
func (r *Review) Tags(ctx context.Context) (map[string]string, error) {
	rows, err := r.tagRows(ctx, "")
	if err != nil {
		return nil, err
	}
	out := make(map[string]string, len(rows))
	for id, t := range rows {
		out[id] = store.Str(t, "tag")
	}
	return out, nil
}

// tagRows reads the tag rows of a kind of target (every kind when empty) by target id.
func (r *Review) tagRows(ctx context.Context, kind string) (map[string]store.Row, error) {
	r, err := r.bind(ctx)
	if err != nil {
		return nil, err
	}
	var where expr.Expr
	if kind != "" {
		where = expr.Eq("target_kind", kind)
	}
	rows, err := r.st.Rows(ctx, ReviewTags, store.Query{Where: where})
	if err != nil {
		return nil, err
	}
	out := make(map[string]store.Row, len(rows))
	for _, t := range rows {
		out[store.Str(t, "target_id")] = t
	}
	return out, nil
}

// SetTag tags a target. UNREVIEWED: nobody looked. ACCEPTED: a person confirmed it unchanged. REVIEWED: a person
// changed or made it. REJECTED: a person rejected it (kept for audit, out of the live view). Work by an agent gets no
// tag, so that it stays unreviewed.
func (r *Review) SetTag(ctx context.Context, kind, targetID, tag, by string) error {
	if !slices.Contains(TagNames, tag) {
		return fault.Invalid("unknown review tag '%s'", tag)
	}
	if tag != "UNREVIEWED" && access.ByAgent(ctx) {
		return nil
	}
	r, err := r.bind(ctx)
	if err != nil {
		return err
	}
	ctx = r.st.Acting(ctx, "human", by, "review: "+tag, false)
	return r.upsert(ctx, ReviewTags, targetID, store.Row{"tag": tag, "by": by, "at": store.NowOf(ctx),
		"target_kind": kind})
}

// upsert sets values on the row with a key, making the row when there is none. The first writers of a key take
// turns, so that the later one finds the row of the earlier.
func (r *Review) upsert(ctx context.Context, t *store.Table, key string, vals store.Row) error {
	where := expr.Eq(t.KeyCol(), key)
	n, err := r.update(ctx, t, where, vals)
	if err != nil || n > 0 {
		return err
	}
	return r.st.Exclusive(ctx, "first:"+t.Name+":"+key, func(ctx context.Context) error {
		n, err := r.update(ctx, t, where, vals)
		if err != nil || n > 0 {
			return err
		}
		row := store.Copy(vals)
		row[t.KeyCol()] = key
		_, err = r.st.Insert(ctx, t, row)
		return err
	})
}

// teaching are the rules that a correction leaves behind for extraction. Only a person's correction does.
var teaching = []string{"block_fact", "fact_example", "type_example", "predicate_status", "force_parent",
	"forbid_type", "forbid_property", "forbid_entity", "rejected_op", "cannot_merge"}

// AddRule adds an active rule unless the same one is active already, and returns its id. What an agent corrects teaches
// nothing: the id is empty then, unless the agent asked for the rule itself (source api).
func (r *Review) AddRule(ctx context.Context, kind string, payload map[string]any, by, source string) (string,
	error) {
	if source != "api" && slices.Contains(teaching, kind) && access.ByAgent(ctx) {
		return "", nil
	}
	r, err := r.bind(ctx)
	if err != nil {
		return "", err
	}
	norm := store.Normalize(payload)
	rows, err := r.st.Rows(ctx, Rules, store.Query{Where: expr.And(expr.Eq("kind", kind), expr.Eq("active", true))})
	if err != nil {
		return "", err
	}
	for _, row := range rows {
		if reflect.DeepEqual(store.Normalize(row["payload"]), norm) {
			return store.Str(row, "id"), nil
		}
	}
	if by == "" {
		by = "human"
	}
	return r.st.Insert(ctx, Rules, store.Row{"kind": kind, "payload": payload, "active": true, "created_by": by,
		"source": source})
}

// ActiveRules lists the active rules of a kind (every kind when empty), oldest first.
func (r *Review) ActiveRules(ctx context.Context, kind string) ([]knowledge.Rule, error) {
	rows, err := r.activeRuleRows(ctx, kind)
	if err != nil {
		return nil, err
	}
	out := make([]knowledge.Rule, 0, len(rows))
	for _, row := range rows {
		out = append(out, knowledge.Rule{ID: store.Str(row, "id"), Kind: store.Str(row, "kind"),
			Payload: store.Map(row, "payload")})
	}
	return out, nil
}

// activeRuleRows reads the active rule rows of a kind, oldest first.
func (r *Review) activeRuleRows(ctx context.Context, kind string) ([]store.Row, error) {
	r, err := r.bind(ctx)
	if err != nil {
		return nil, err
	}
	where := expr.Eq("active", true)
	if kind != "" {
		where = expr.And(where, expr.Eq("kind", kind))
	}
	return r.rows(ctx, Rules, where)
}

// DeactivateRule turns a rule off.
func (r *Review) DeactivateRule(ctx context.Context, id string) error {
	r, err := r.bind(ctx)
	if err != nil {
		return err
	}
	_, err = r.update(ctx, Rules, expr.Eq("id", id), store.Row{"active": false})
	return err
}

// PurgeQuotes erases what items, suggestions and examples quote from documents that were purged, and the wording in
// questions that a fact read from them raised. An example without its quote teaches nothing, so it is turned off.
func (r *Review) PurgeQuotes(ctx context.Context, docIDs, facts, quotes []string) error {
	r, err := r.bind(ctx)
	if err != nil {
		return err
	}
	asked, err := r.rows(ctx, Items, expr.Eq("kind", "contradiction"))
	if err != nil {
		return err
	}
	var raised []string
	for _, row := range asked {
		if knowledge.RaisedBy(store.Map(row, "payload"), facts) {
			raised = append(raised, store.Str(row, "id"))
		}
	}
	of := expr.InField("payload", "doc_id", docIDs...)
	if err := errors.Join(r.purgeQuotes(ctx, Items, expr.Or(of, expr.In("id", raised...)), nil),
		r.purgeQuotes(ctx, Suggestions, of, nil)); err != nil {
		return err
	}
	return r.purgeQuotes(ctx, Rules, expr.And(expr.Eq("kind", "fact_example"),
		expr.InField("payload", "quote", quotes...)), store.Row{"active": false})
}

// purgeQuotes takes the words of a source out of the payload of some rows and of every version of them, and sets vals.
func (r *Review) purgeQuotes(ctx context.Context, t *store.Table, where expr.Expr, vals store.Row) error {
	rows, err := r.rows(ctx, t, where)
	if err != nil || len(rows) == 0 {
		return err
	}
	ids := make([]string, len(rows))
	for i, row := range rows {
		ids[i] = store.Str(row, "id")
		set := store.Row{"payload": knowledge.Unquoted(store.Map(row, "payload"))}
		maps.Copy(set, vals)
		if _, err := r.update(ctx, t, expr.Eq("id", ids[i]), set); err != nil {
			return err
		}
	}
	_, err = r.st.Redact(ctx, expr.And(expr.Eq("kind", t.Name), expr.In("id", ids...)),
		func(_ string, data map[string]any) (map[string]any, []string) {
			data["payload"] = knowledge.Unquoted(store.Map(data, "payload"))
			return data, nil
		})
	return err
}

// SchemaTags returns the review rows of classes and properties by id, for the registry's exports.
func (r *Review) SchemaTags(ctx context.Context) (map[string]registry.ReviewTag, error) {
	rows, err := r.tagRows(ctx, "")
	if err != nil {
		return nil, err
	}
	out := map[string]registry.ReviewTag{}
	for id, t := range rows {
		if k := store.Str(t, "target_kind"); k == "class" || k == "property" {
			out[id] = registry.ReviewTag{Tag: store.Str(t, "tag"), By: store.Str(t, "by"), At: store.Str(t, "at")}
		}
	}
	return out, nil
}
