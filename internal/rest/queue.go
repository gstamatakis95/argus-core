// The review queue of the workbench: the open review items, each with what it is about.

package rest

import (
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge/review"
)

// queueItem is one open item. Which of its last fields is set depends on its kind: the fact it is about, the entity
// and the class suggested for it, the text of an operation that was refused, or the two sides of a pair.
type queueItem struct {
	ID         string                `json:"id"`
	Kind       string                `json:"kind"`
	Confidence any                   `json:"confidence"`
	CreatedAt  string                `json:"created_at"`
	Payload    map[string]any        `json:"payload"`
	Fact       *knowledge.Cited      `json:"fact,omitempty"`
	Entity     *knowledge.EntityView `json:"entity,omitempty"`
	Suggested  *labelled             `json:"suggested,omitempty"`
	Text       string                `json:"text,omitempty"`
	Detail     any                   `json:"detail,omitempty"`
}

// duplicatePair is what a duplicate item is about. It is resolved when both names already stand for one entity.
type duplicatePair struct {
	Pair     []duplicateSide `json:"pair"`
	Evidence any             `json:"evidence"`
	Resolved bool            `json:"resolved"`
}

// duplicateSide is one entity of a possible duplicate.
type duplicateSide struct {
	knowledge.EntityView
	Aliases []string `json:"aliases"`
}

// contradictionPair is what a contradiction item is about. A side is nil when its fact is gone.
type contradictionPair struct {
	Newer   *contradictionSide `json:"newer"`
	Older   *contradictionSide `json:"older"`
	Reason  any                `json:"reason"`
	Detail  any                `json:"detail"`
	Note    any                `json:"note"`
	ValidTo any                `json:"valid_to"`
}

// contradictionSide is one fact of a contradiction with its first quotes.
type contradictionSide struct {
	ID              string     `json:"id"`
	Subject         basic.Text `json:"subject"`
	Property        string     `json:"property"`
	Object          any        `json:"object"`
	AssertionStatus string     `json:"assertion_status"`
	ValidFrom       basic.Text `json:"valid_from"`
	ValidTo         basic.Text `json:"valid_to"`
	Locked          bool       `json:"locked"`
	Quotes          []string   `json:"quotes"`
}

// asks lists the first open items that need more than a yes or no about one fact, the most useful first.
func (w *wb) asks(limit int) ([]*queueItem, error) {
	rows, err := w.r.Store().Rows(w.ctx, review.Items, store.Query{Where: review.Asks(),
		Order: []expr.Order{expr.Desc("priority"), expr.Asc("created_at"), expr.Asc("id")}, Limit: limit})
	if err != nil {
		return nil, err
	}
	facts, err := w.queueFacts(rows)
	if err != nil {
		return nil, err
	}
	out := make([]*queueItem, len(rows))
	for i, row := range rows {
		if out[i], err = w.queueItem(row, facts); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// queueFacts reads the facts that items are about.
func (w *wb) queueFacts(items []store.Row) (map[string]*knowledge.Cited, error) {
	ids := make([]string, len(items))
	for i, it := range items {
		ids[i] = store.Str(it, "target_id")
	}
	rows, err := w.factRows(ids)
	if err != nil {
		return nil, err
	}
	cited, err := w.cited(rows)
	if err != nil {
		return nil, err
	}
	out := make(map[string]*knowledge.Cited, len(cited))
	for i, f := range cited {
		out[f.ID] = &cited[i]
	}
	return out, nil
}

// queueItem is one open item with what it is about.
func (w *wb) queueItem(i store.Row, facts map[string]*knowledge.Cited) (*queueItem, error) {
	p := store.MapCopy(i, "payload")
	out := &queueItem{ID: store.Str(i, "id"), Kind: store.Str(i, "kind"), Confidence: i["confidence"],
		CreatedAt: store.Str(i, "created_at"), Payload: p}
	target := store.Str(i, "target_id")
	var err error
	switch out.Kind {
	case "retype":
		out.Entity = w.c.Entity(w.c.Resolve(target))
		if c, ok := w.o.Classes[store.Str(p, "suggested")]; ok {
			out.Suggested = &labelled{ID: c.ID, Label: c.Label}
		}
	case "lock_conflict", "planned_conflict":
		out.Text = describeOp(store.Map(p, "op"), w.label)
	case "duplicate":
		out.Detail = w.duplicatePair(p)
	case "contradiction":
		out.Detail, err = w.contradictionPair(p)
	default:
		out.Fact = facts[target]
	}
	return out, err
}

// duplicatePair shows the two entities of a duplicate item.
func (w *wb) duplicatePair(p map[string]any) *duplicatePair {
	out := &duplicatePair{Pair: []duplicateSide{}, Evidence: store.MapCopy(p, "evidence")}
	ids := map[string]bool{}
	for _, id := range store.Strings(p, "pair") {
		if e := w.c.Resolve(id); e != nil {
			ids[store.Str(e, "id")] = true
			out.Pair = append(out.Pair, duplicateSide{EntityView: *w.c.Entity(e), Aliases: aliases(e)})
		}
	}
	out.Resolved = len(ids) < 2
	return out
}

// contradictionPair shows the two facts of a contradiction item.
func (w *wb) contradictionPair(p map[string]any) (*contradictionPair, error) {
	out := &contradictionPair{Reason: p["reason"], Detail: p["detail"], Note: p["note"], ValidTo: p["valid_to"]}
	var err error
	pair := append(store.Strings(p, "pair"), "", "")
	if out.Newer, err = w.contradictionSide(pair[0]); err != nil {
		return nil, err
	}
	out.Older, err = w.contradictionSide(pair[1])
	return out, err
}

// contradictionSide is one fact of a contradiction, nil when it is gone.
func (w *wb) contradictionSide(id string) (*contradictionSide, error) {
	rows, err := w.factRows([]string{id})
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	cited, err := w.cited(rows)
	if err != nil {
		return nil, err
	}
	f := cited[0]
	out := &contradictionSide{ID: f.ID, Subject: basic.Text(f.SubjectName()), Property: f.Property.Label,
		Object: f.Says(), AssertionStatus: f.AssertionStatus, ValidFrom: f.ValidFrom, ValidTo: f.ValidTo,
		Locked: f.Locked, Quotes: []string{}}
	for _, e := range page(f.Evidence, 0, 2) {
		out.Quotes = append(out.Quotes, e.Quote)
	}
	return out, nil
}
