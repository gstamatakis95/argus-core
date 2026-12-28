// What a transaction changed, in the words of the rules: a fact was added, replaced, ended, disputed, corrected or
// withdrawn, or a thing was added. The rows of one transaction are read together, since one hand-over is two rows.

package knowledge

import (
	"cmp"
	"context"
	"slices"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/flow"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
)

// Change is one change of the graph. Before and After are the ids of the facts on its two sides, or of the thing
// that was added.
type Change struct {
	ID       string    `json:"id"`
	Kind     string    `json:"kind"`
	Subject  string    `json:"subject"`
	Property string    `json:"property,omitempty"`
	Before   string    `json:"before,omitempty"`
	After    string    `json:"after,omitempty"`
	Until    string    `json:"until,omitempty"`
	Due      time.Time `json:"due"`

	before, after store.Row
}

// reading works out the changes of one transaction.
type reading struct {
	k       *Knowledge
	o       Ontology
	changed []store.Changed
	lines   map[[2]string][]store.Row
	now     time.Time
	out     []Change
}

// reading starts to read what a transaction changed.
func (k *Knowledge) reading(o Ontology, changed []store.Changed) *reading {
	return &reading{k: k, o: o, changed: changed, lines: map[[2]string][]store.Row{}, now: time.Now().UTC()}
}

// believed tells whether a fact counts: stated, and not waiting, rejected or merged away.
func believed(r store.Row) bool {
	s := store.Str(r, "status")
	return r != nil && store.Str(r, "assertion_status") == "asserted" && (s == "committed" || s == "superseded")
}

// waiting tells whether a fact waits for a decision.
func waiting(r store.Row) bool {
	return r != nil && store.Str(r, "assertion_status") == "asserted" && store.Str(r, "status") == "pending"
}

// valueOfFact identifies what a fact says of its subject.
func valueOfFact(r store.Row) string {
	return cmp.Or(store.Str(r, "object_id"), store.Str(r, "value_norm"))
}

// over tells whether a time has passed.
func over(until string) bool {
	return until != "" && until <= bitemporal.Today()
}

// all reads the changes out of the rows.
func (r *reading) all(ctx context.Context) error {
	for _, c := range r.changed {
		if c.New == nil {
			continue
		}
		switch c.Kind {
		case Entities.Name:
			if c.Old == nil && store.Str(c.New, "status") == "active" {
				r.add(flow.EntityAdded, c.New, nil, c.New, store.Str(c.New, "valid_from"))
			}
		case Assertions.Name:
			if err := r.fact(ctx, c.Old, c.New); err != nil {
				return err
			}
		}
	}
	return nil
}

// add records a change. One that starts in the future is due then.
func (r *reading) add(kind string, of, before, after store.Row, from string) {
	c := Change{ID: textutil.NewID("chg"), Kind: kind, Subject: store.Str(of, "subject_id"),
		Property: store.Str(of, "property_id"), Before: store.Str(before, "id"), After: store.Str(after, "id"),
		Due: r.now, before: before, after: after}
	if kind == flow.EntityAdded {
		c.Subject = store.Str(of, "id")
	}
	if kind == flow.Ended {
		c.Until = store.Str(before, "valid_to")
	}
	if t, ok := momentOf(from); ok && t.After(c.Due) {
		c.Due = t
	}
	r.out = append(r.out, c)
}

// fact works out what one row of a fact means.
func (r *reading) fact(ctx context.Context, was, is store.Row) error {
	switch {
	case waiting(is) && !waiting(was):
		return r.disputed(ctx, is)
	case believed(is) && !believed(was):
		return r.appeared(ctx, is)
	case believed(is) && was["subject_id"] != is["subject_id"]:
		return r.taken(ctx, is)
	case believed(is):
		return r.ended(ctx, was, is)
	case believed(was):
		if st := store.Str(is, "status"); (st == "rejected" || st == "retracted") && r.correction(is) == nil {
			r.add(flow.Withdrawn, is, is, nil, "")
		}
	}
	return nil
}

// line lists the believed facts of a subject and property.
func (r *reading) line(ctx context.Context, of store.Row) ([]store.Row, error) {
	key := [2]string{store.Str(of, "subject_id"), store.Str(of, "property_id")}
	if got, ok := r.lines[key]; ok {
		return got, nil
	}
	rows, err := r.k.rows(ctx, Assertions, expr.And(expr.Eq("subject_id", key[0]), expr.Eq("property_id", key[1])))
	if err != nil {
		return nil, err
	}
	rows = slices.DeleteFunc(rows, func(x store.Row) bool { return !believed(x) })
	r.lines[key] = rows
	return rows, nil
}

// single tells whether a fact is of a property that has one value at a time.
func (r *reading) single(of store.Row) bool {
	p, ok := r.o.Property(store.Str(of, "property_id"))
	return ok && p.Cardinality == "one"
}

// disputed reports a statement that waits because another value holds.
func (r *reading) disputed(ctx context.Context, is store.Row) error {
	if !r.single(is) {
		return nil
	}
	x, err := r.rival(ctx, is)
	if err == nil && x != nil {
		r.add(flow.Disputed, is, x, is, "")
	}
	return err
}

// clash tells whether two facts say different things of the same time.
func clash(a, b store.Row) bool {
	return valueOfFact(a) != valueOfFact(b) && bitemporal.Overlaps(store.Str(a, "valid_from"), store.Str(a, "valid_to"),
		store.Str(b, "valid_from"), store.Str(b, "valid_to"))
}

// rival finds a believed fact that says something else.
func (r *reading) rival(ctx context.Context, is store.Row) (store.Row, error) {
	rows, err := r.line(ctx, is)
	i := slices.IndexFunc(rows, func(x store.Row) bool { return clash(x, is) })
	if err != nil || i < 0 {
		return nil, err
	}
	return rows[i], nil
}

// taken reports a fact that came to another thing, as when two things turn out to be one. It is new there, unless the
// thing has another value already. Then the two disagree.
func (r *reading) taken(ctx context.Context, is store.Row) error {
	if over(store.Str(is, "valid_to")) {
		return nil
	}
	if r.single(is) {
		x, err := r.rival(ctx, is)
		if err != nil {
			return err
		}
		if x != nil {
			r.add(flow.Disputed, is, x, is, "")
			return nil
		}
	}
	return r.appeared(ctx, is)
}

// appeared reports a fact that is believed from now on. A fact that was over before it was saved changes nothing
// about how things are, so no rule starts from it.
func (r *reading) appeared(ctx context.Context, is store.Row) error {
	from, until := store.Str(is, "valid_from"), store.Str(is, "valid_to")
	if over(until) {
		return nil
	}
	if wrong := r.corrected(is); wrong != nil {
		r.add(flow.Corrected, is, wrong, is, "")
		return nil
	}
	rows, err := r.line(ctx, is)
	if err != nil {
		return err
	}
	kind, before := flow.Added, store.Row(nil)
	followed := false
	for _, x := range rows {
		if !r.single(is) || x["id"] == is["id"] {
			continue
		}
		if from != "" && store.Str(x, "valid_to") == from && valueOfFact(x) != valueOfFact(is) {
			kind, before = flow.Replaced, x
		}
		followed = followed || until != "" && store.Str(x, "valid_from") == until
	}
	r.add(kind, is, before, is, from)
	if until != "" && !followed {
		r.add(flow.Ended, is, is, nil, until)
	}
	return nil
}

// ended reports a fact that got an end with nothing in its place.
func (r *reading) ended(ctx context.Context, was, is store.Row) error {
	until := store.Str(is, "valid_to")
	if until == "" || until == store.Str(was, "valid_to") {
		return nil
	}
	if r.single(is) {
		rows, err := r.line(ctx, is)
		if err != nil {
			return err
		}
		for _, x := range rows {
			if x["id"] != is["id"] && store.Str(x, "valid_from") == until {
				return nil
			}
		}
	}
	r.add(flow.Ended, is, is, nil, until)
	return nil
}

// corrected finds the fact that a person took back in the same transaction to put this one in its place.
func (r *reading) corrected(is store.Row) store.Row {
	if store.Str(is, "origin") != "human" {
		return nil
	}
	for _, c := range r.changed {
		if c.Kind == Assertions.Name && c.Old != nil && c.New != nil && store.Str(c.New, "status") == "rejected" &&
			store.Str(c.Old, "status") != "rejected" && c.New["subject_id"] == is["subject_id"] {
			return c.New
		}
	}
	return nil
}

// correction finds the fact that a person put in the place of one taken back in the same transaction.
func (r *reading) correction(was store.Row) store.Row {
	for _, c := range r.changed {
		if c.Kind == Assertions.Name && c.Old == nil && believed(c.New) && store.Str(c.New, "origin") == "human" &&
			c.New["subject_id"] == was["subject_id"] {
			return c.New
		}
	}
	return nil
}

// momentOf reads a valid time as an instant. A day begins at midnight UTC.
func momentOf(v string) (time.Time, bool) {
	for _, form := range []string{"2006-01-02", time.RFC3339Nano, "2006-01-02T15:04:05"} {
		if t, err := time.Parse(form, v); err == nil {
			return t.UTC(), true
		}
	}
	return time.Time{}, false
}

// stamped writes a valid time as rules read it, nil when there is none.
func stamped(v string) any {
	if t, ok := momentOf(v); ok {
		return t.Format(time.RFC3339)
	}
	return nil
}

// Stands tells whether a change is still how things are. A rule that waited asks before it goes on.
func (k *Knowledge) Stands(ctx context.Context, c Change) (bool, error) {
	if c.Kind == flow.EntityAdded {
		e, err := k.get(ctx, Entities, c.Subject)
		return err == nil && e != nil && store.Str(e, "status") == "active", err
	}
	before, err := k.factNow(ctx, c.Before)
	if err != nil {
		return false, err
	}
	after, err := k.factNow(ctx, c.After)
	if err != nil {
		return false, err
	}
	return stands(c, before, after), nil
}

// stands compares a change with its two facts as they are now.
func stands(c Change, before, after store.Row) bool {
	differs := c.Kind == flow.Corrected || unlike(before, after)
	switch c.Kind {
	case flow.Withdrawn:
		return before != nil && !believed(before)
	case flow.Ended:
		return believed(before) && store.Str(before, "valid_to") == c.Until
	case flow.Disputed:
		return believed(before) && differs && (waiting(after) || believed(after) && clash(before, after))
	}
	return differs && believed(after) && !over(store.Str(after, "valid_to"))
}

// unlike tells whether two facts say different things, or one of them is gone.
func unlike(a, b store.Row) bool {
	return a == nil || b == nil || valueOfFact(a) != valueOfFact(b)
}

// factNow reads a fact, following what it was merged into.
func (k *Knowledge) factNow(ctx context.Context, id string) (store.Row, error) {
	for range 10 {
		if id == "" {
			return nil, nil
		}
		r, err := k.get(ctx, Assertions, id)
		if err != nil || r == nil || store.Str(r, "status") != "merged" {
			return r, err
		}
		id = store.Str(r, "merged_into")
	}
	return nil, nil
}
