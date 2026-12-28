// The lookups one scan shares (ontology, entities, watches, preferences, tags, assignments, owners) and the
// pieces every alert is built from: a fact as an alert shows it, with the most recent quote that says it, and the
// event with its title.

package alerts

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge/factview"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/loose"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
)

// look is what one scan or one call reads once.
type look struct {
	factview.Graph
	o        knowledge.Ontology
	docs     map[string][2]string
	members  map[string]bool
	watches  []store.Row
	prefs    map[string]store.Row
	tagged   map[string]Tag
	assigned map[string][]string
	owners   map[string]string
	due      string
}

// base reads the ontology, the entities and the review tags.
func (a *Alerts) base(ctx context.Context) (*look, error) {
	o, err := a.k.Ontology(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := a.k.Store().Rows(ctx, knowledge.Entities, store.Query{})
	if err != nil {
		return nil, err
	}
	tags, err := a.k.Review().Tags(ctx)
	if err != nil {
		return nil, err
	}
	l := &look{Graph: factview.Graph{Words: o, Entities: map[string]store.Row{}, Tags: tags}, o: o,
		docs: map[string][2]string{}}
	for _, e := range rows {
		l.Entities[store.Str(e, "id")] = e
	}
	return l, nil
}

// lookups reads everything a scan needs.
func (a *Alerts) lookups(ctx context.Context) (*look, error) {
	l, err := a.base(ctx)
	if err != nil {
		return nil, err
	}
	ms, err := a.team.Members(ctx)
	if err != nil {
		return nil, err
	}
	l.members = map[string]bool{nobody: true}
	for _, m := range ms {
		l.members[m.Name] = true
	}
	if l.watches, err = a.st.Rows(ctx, Watches, store.Query{Order: []expr.Order{expr.Asc("created_at"),
		expr.Asc("id")}}); err != nil {
		return nil, err
	}
	prefs, err := a.st.Rows(ctx, Prefs, store.Query{})
	if err != nil {
		return nil, err
	}
	l.prefs = map[string]store.Row{}
	for _, p := range prefs {
		l.prefs[store.Str(p, "member")] = p
	}
	if l.tagged, err = a.team.Tagged(ctx); err != nil {
		return nil, err
	}
	if l.assigned, err = a.team.Assigned(ctx); err != nil {
		return nil, err
	}
	l.owners, err = a.team.Owners(ctx)
	return l, err
}

// label is the label of a class or property, and whether there is one.
func (l *look) label(id string) (string, bool) {
	if c, ok := l.o.Class(id); ok {
		return c.Label, true
	}
	if p, ok := l.o.Property(id); ok {
		return p.Label, true
	}
	return "", false
}

// classPath is a class followed by its parents, nearest first, among the classes that exist.
func (l *look) classPath(cid string) []string {
	var out []string
	for cid != "" && !slices.Contains(out, cid) {
		c, ok := l.o.Class(cid)
		if !ok {
			break
		}
		out = append(out, cid)
		cid = c.Parent
	}
	return out
}

// isKey tells whether a property is single-valued (a key detail).
func (l *look) isKey(pid string) bool {
	p, ok := l.o.Property(pid)
	return ok && p.Cardinality == "one"
}

// Card is one fact as an alert shows it, with the words of the most recent source that says it.
type Card struct {
	ID        string           `json:"id"`
	Subject   *factview.Entity `json:"subject"`
	Object    *factview.Entity `json:"object"`
	Property  string           `json:"property"`
	Value     string           `json:"value"`
	Negated   bool             `json:"negated"`
	ValidFrom loose.Text       `json:"valid_from"`
	ValidTo   loose.Text       `json:"valid_to"`
	State     string           `json:"state"`
	Review    string           `json:"review"`
	Quote     *Quote           `json:"quote,omitempty"`
}

// Quote is the words of a source that say a fact, with where they stand.
type Quote struct {
	Text     string     `json:"text"`
	Speaker  loose.Text `json:"speaker"`
	DocID    string     `json:"doc_id"`
	Start    int        `json:"start"`
	End      int        `json:"end"`
	DocTitle string     `json:"doc_title"`
	DocDate  string     `json:"doc_date"`
}

// card shows one fact, nil for none.
func (a *Alerts) card(ctx context.Context, row store.Row, l *look) (*Card, error) {
	if row == nil {
		return nil, nil
	}
	f := l.Fact(row)
	c := &Card{ID: f.ID, Subject: f.Subject, Object: f.Object, Property: f.Property.Label,
		Negated: f.AssertionStatus == "negated", ValidFrom: f.ValidFrom, ValidTo: f.ValidTo, State: f.State,
		Review: f.Review}
	if says := f.Says(); says != nil {
		c.Value = loose.Show(says)
	}
	var err error
	c.Quote, err = a.quote(ctx, f.ID, l)
	return c, err
}

// quote is the most recent source's words that say a fact, nil when no source does.
func (a *Alerts) quote(ctx context.Context, id string, l *look) (*Quote, error) {
	rows, err := a.k.EvidenceFor(ctx, id)
	if err != nil {
		return nil, err
	}
	var out *Quote
	for _, row := range rows {
		e := factview.EvidenceOf(row)
		if _, ok := l.docs[e.DocID]; !ok {
			if err := a.loadDoc(ctx, e.DocID, l); err != nil {
				return nil, err
			}
		}
		d := l.docs[e.DocID]
		if out == nil || d[1] > out.DocDate {
			out = &Quote{Text: e.Quote, Speaker: e.Speaker, DocID: e.DocID, Start: e.Start, End: e.End,
				DocTitle: d[0], DocDate: d[1]}
		}
	}
	return out, nil
}

// loadDoc remembers a document's title and date.
func (a *Alerts) loadDoc(ctx context.Context, did string, l *look) error {
	l.docs[did] = [2]string{"a source", ""}
	if a.k.Docs() == nil {
		return nil
	}
	docs, err := a.k.Docs().Documents(ctx, []string{did})
	if err != nil {
		return err
	}
	if d, ok := docs[did]; ok {
		title := d.Title
		if title == "" {
			title = d.SourceRef
		}
		date := d.Date
		if date == "" {
			date = d.CreatedAt
		}
		l.docs[did] = [2]string{title, date}
	}
	return nil
}

// sayDay writes a day as "5 Jan 2027", empty for none.
func sayDay(v string) string {
	if len(v) < 10 {
		return ""
	}
	d, err := time.Parse("2006-01-02", v[:10])
	if err != nil {
		return ""
	}
	return fmt.Sprintf("%d %s", d.Day(), d.Format("Jan 2006"))
}

// dayOf reads the day of a date or instant.
func dayOf(v string) time.Time {
	if len(v) < 10 {
		return time.Time{}
	}
	d, _ := time.Parse("2006-01-02", v[:10])
	return d
}
