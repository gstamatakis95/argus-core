// The lookups one scan shares (ontology, entities, watches, preferences, tags, assignments, owners) and the
// pieces every alert is built from: a fact as an alert shows it, with the most recent quote that says it, and the
// event with its title.

package alerts

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/gstamatakis95/argus-core/internal/kit/expr"
	"github.com/gstamatakis95/argus-core/internal/kit/store"
	"github.com/gstamatakis95/argus-core/internal/knowledge"
)

// look is what one scan or one call reads once.
type look struct {
	o        knowledge.Ontology
	ents     map[string]store.Row
	tags     map[string]string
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
	l := &look{o: o, ents: map[string]store.Row{}, tags: tags, docs: map[string][2]string{}}
	for _, e := range rows {
		l.ents[store.Str(e, "id")] = e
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
	l.members = map[string]bool{}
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

// resolve follows merges to the entity an id stands for, nil when there is none.
func (l *look) resolve(id string) store.Row {
	seen := map[string]bool{}
	for id != "" && !seen[id] {
		e, ok := l.ents[id]
		if !ok {
			return nil
		}
		seen[id] = true
		if store.Str(e, "status") != "merged" || store.Str(e, "merged_into") == "" {
			return e
		}
		id = store.Str(e, "merged_into")
	}
	return nil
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

// entRef is an entity as a fact card shows it.
func (l *look) entRef(e store.Row) any {
	if e == nil {
		return nil
	}
	var cls any
	if c, ok := l.o.Class(store.Str(e, "class_id")); ok {
		cls = c.Label
	}
	return map[string]any{"id": e["id"], "name": e["name"], "class_id": e["class_id"], "class": cls}
}

// tagOf is the review tag of a fact: its tag, else REJECTED for a rejected one, REVIEWED for a person's.
func (l *look) tagOf(r store.Row) string {
	if t, ok := l.tags[store.Str(r, "id")]; ok {
		return t
	}
	if store.Str(r, "status") == "rejected" {
		return "REJECTED"
	}
	if store.Str(r, "origin") == "human" {
		return "REVIEWED"
	}
	return "UNREVIEWED"
}

// rawValue is a fact's value as read, else its normalised value.
func rawValue(a store.Row) any {
	if a["value"] != nil {
		return a["value"]
	}
	return a["value_norm"]
}

// card is one fact as an alert shows it: the triple and the words of the most recent source that says it.
func (a *Alerts) card(ctx context.Context, f store.Row, l *look) (map[string]any, error) {
	if f == nil {
		return nil, nil
	}
	p, ok := l.o.Property(store.Str(f, "property_id"))
	plabel := store.Str(f, "property_id")
	if ok {
		plabel = p.Label
	}
	subj := l.entRef(l.resolve(store.Str(f, "subject_id")))
	var obj any
	if store.Str(f, "object_id") != "" {
		obj = l.entRef(l.resolve(store.Str(f, "object_id")))
	}
	value := ""
	if m, ok := obj.(map[string]any); ok {
		value = fmt.Sprint(m["name"])
	} else if v := rawValue(f); v != nil {
		value = pyStr(v)
	}
	c := map[string]any{"id": f["id"], "subject": subj, "object": obj, "property": plabel, "value": value,
		"negated": store.Str(f, "assertion_status") == "negated", "valid_from": f["valid_from"],
		"valid_to": f["valid_to"], "state": f["status"], "review": l.tagOf(f)}
	return c, a.quote(ctx, c, store.Str(f, "id"), l)
}

// quote adds the most recent source's words that say a fact to its card.
func (a *Alerts) quote(ctx context.Context, c map[string]any, id string, l *look) error {
	evs, err := a.k.EvidenceFor(ctx, id)
	if err != nil {
		return err
	}
	for _, e := range evs {
		did := store.Str(e, "doc_id")
		if _, ok := l.docs[did]; !ok {
			if err := a.loadDoc(ctx, did, l); err != nil {
				return err
			}
		}
		d := l.docs[did]
		q, has := c["quote"].(map[string]any)
		if has && d[1] <= fmt.Sprint(q["doc_date"]) {
			continue
		}
		c["quote"] = map[string]any{"text": e["quote"], "speaker": e["speaker"], "doc_id": did, "start": e["start"],
			"end": e["end"], "doc_title": d[0], "doc_date": d[1]}
	}
	return nil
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

// pyStr formats a value the way Python's str() shows it.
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
		if x == float64(int64(x)) && x < 1e16 && x > -1e16 {
			return strconv.FormatInt(int64(x), 10)
		}
		return strconv.FormatFloat(x, 'g', -1, 64)
	}
	return fmt.Sprint(v)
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
