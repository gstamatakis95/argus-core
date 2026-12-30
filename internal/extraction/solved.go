// Solved examples: sentences whose facts people confirmed, shown to a model next to a new text that is like them. Every
// decision a person takes in the review so also teaches how the next text is read.

package extraction

import (
	"context"
	"maps"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/loose"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/internal/registry"
	"github.com/gstamatakis95/argus-knowledge-base/prompts"
)

const (
	// mostApproved is how many of the newest confirmed facts are looked at for examples.
	mostApproved = 2000
	// solvedChars is how much room the examples of one prompt take at most.
	solvedChars = 12000
)

// Solved is a text with every fact that is right to read from it. Doc is where it is from, so that a document is never
// shown its own facts.
type Solved struct {
	Doc   string
	Text  string
	Facts []SolvedFact
}

// SolvedFact is one fact of an example, in the words that a reader answers with.
type SolvedFact struct {
	Subject     string `json:"subject"`
	SubjectType string `json:"subject_type,omitempty"`
	Predicate   string `json:"predicate"`
	Object      string `json:"object,omitempty"`
	ObjectType  string `json:"object_type,omitempty"`
	Value       string `json:"value,omitempty"`
	Datatype    string `json:"datatype,omitempty"`
	Status      string `json:"status"`
}

// line writes the fact as the prompt shows it.
func (f SolvedFact) line() string {
	return "- " + promptJSON(f)
}

// place is where a quote stands.
type place struct {
	doc        string
	revision   int64
	start, end int64
}

// placeOf is the place of an evidence row.
func placeOf(ev store.Row) place {
	return place{store.Str(ev, "doc_id"), store.Int(ev, "revision"), store.Int(ev, "start"), store.Int(ev, "end")}
}

// approvedExamples are the sentences of the newest facts that people confirmed. A sentence counts only when a person
// looked at all of the facts that are read from it: one with a fact missing would teach a model to leave facts out.
func approvedExamples(ctx context.Context, k *knowledge.Knowledge, o *registry.Ontology) ([]Solved, error) {
	facts, err := approvedFacts(ctx, k)
	if err != nil || len(facts) == 0 {
		return nil, err
	}
	places, quotes, err := confirmedPlaces(ctx, k, facts)
	if err != nil {
		return nil, err
	}
	ents, err := entitiesOf(ctx, k, facts)
	if err != nil {
		return nil, err
	}
	var out []Solved
	for _, p := range places {
		ex := Solved{Doc: p.doc, Text: quotes[p].text}
		for _, id := range quotes[p].facts {
			f, ok := solvedFact(o, ents, facts[id], ex.Text)
			if !ok {
				ex.Facts = nil
				break
			}
			ex.Facts = append(ex.Facts, f)
		}
		if len(ex.Facts) > 0 {
			out = append(out, ex)
		}
	}
	return out, nil
}

// believed are the states of a fact that is, or was, taken for true.
var believed = []string{"committed", "superseded"}

// approvedFacts reads the newest facts that a person accepted or corrected, by id.
func approvedFacts(ctx context.Context, k *knowledge.Knowledge) (map[string]store.Row, error) {
	tags, err := k.Review().Tags(ctx)
	if err != nil {
		return nil, err
	}
	var ids []string
	for id, tag := range tags {
		if tag == "ACCEPTED" || tag == "REVIEWED" {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	var rows []store.Row
	for some := range slices.Chunk(ids, mostNamed) {
		got, err := k.Store().Rows(ctx, knowledge.Assertions, store.Query{Where: expr.And(expr.In("id", some...),
			expr.In("status", believed...))})
		if err != nil {
			return nil, err
		}
		rows = append(rows, got...)
	}
	slices.SortStableFunc(rows, func(a, b store.Row) int {
		return strings.Compare(store.Str(b, "created_at"), store.Str(a, "created_at"))
	})
	out := map[string]store.Row{}
	for _, r := range rows[:min(mostApproved, len(rows))] {
		out[store.Str(r, "id")] = r
	}
	return out, nil
}

// quoted is a sentence with the ids of the facts read from it.
type quoted struct {
	text  string
	facts []string
}

// within tells whether a place lies in another one of the same text.
func (p place) within(q place) bool { return p.start >= q.start && p.end <= q.end }

// overlaps tells whether two places of one text share a part.
func (p place) overlaps(q place) bool { return p.start < q.end && q.start < p.end }

// shows tells whether a quote can be an example. A row of a table says little without its header, and one of several
// lines could read like a part of the prompt.
func shows(quote string) bool {
	return quote != "" && !strings.HasPrefix(quote, "|") && !strings.ContainsAny(quote, "\n\r")
}

// confirmedPlaces are the sentences of the facts whose every fact is among them, in a fixed order. Two facts of one
// sentence may quote more or less of it, so a fact counts for every sentence that its quote is a part of.
func confirmedPlaces(ctx context.Context, k *knowledge.Knowledge, facts map[string]store.Row) ([]place,
	map[place]*quoted, error) {
	evs, err := evidenceBy(ctx, k, "target_id", keysOf(facts))
	if err != nil {
		return nil, nil, err
	}
	quotes, docs := map[place]*quoted{}, strset{}
	for _, ev := range evs {
		if q := strings.TrimSpace(store.Str(ev, "quote")); shows(q) {
			quotes[placeOf(ev)] = &quoted{text: q}
			docs[store.Str(ev, "doc_id")] = true
		}
	}
	if evs, err = evidenceBy(ctx, k, "doc_id", docs.sorted()); err != nil {
		return nil, nil, err
	}
	open := sharing(quotes, facts, evs)
	live, err := stillLive(ctx, k, slices.Sorted(maps.Keys(open)))
	if err != nil {
		return nil, nil, err
	}
	for _, id := range live {
		for _, p := range open[id] {
			delete(quotes, p)
		}
	}
	return inOrder(quotes), quotes, nil
}

// sharing gives every sentence the confirmed facts that quote it or a part of it, and lists the sentences that each
// other fact shares words with.
func sharing(quotes map[place]*quoted, facts map[string]store.Row, evs []store.Row) map[string][]place {
	texts := map[place][]place{}
	for p := range quotes {
		text := place{doc: p.doc, revision: p.revision}
		texts[text] = append(texts[text], p)
	}
	open := map[string][]place{}
	for _, ev := range evs {
		at, id := placeOf(ev), store.Str(ev, "target_id")
		for _, p := range texts[place{doc: at.doc, revision: at.revision}] {
			switch {
			case facts[id] == nil && at.overlaps(p):
				open[id] = append(open[id], p)
			case facts[id] != nil && at.within(p) && !slices.Contains(quotes[p].facts, id):
				quotes[p].facts = append(quotes[p].facts, id)
			}
		}
	}
	return open
}

// inOrder lists places by document and position.
func inOrder(quotes map[place]*quoted) []place {
	out := make([]place, 0, len(quotes))
	for p := range quotes {
		out = append(out, p)
	}
	slices.SortFunc(out, func(a, b place) int {
		if c := strings.Compare(a.doc, b.doc); c != 0 {
			return c
		}
		for _, d := range []int64{a.revision - b.revision, a.start - b.start, a.end - b.end} {
			if d != 0 {
				return int(d)
			}
		}
		return 0
	})
	return out
}

// keysOf lists the ids of rows in order.
func keysOf(rows map[string]store.Row) []string {
	ids := strset{}
	for id := range rows {
		ids[id] = true
	}
	return ids.sorted()
}

// evidenceBy reads the evidence of facts by one column.
func evidenceBy(ctx context.Context, k *knowledge.Knowledge, col string, vals []string) ([]store.Row, error) {
	var out []store.Row
	for some := range slices.Chunk(vals, mostNamed) {
		rows, err := k.Store().Rows(ctx, knowledge.Evidence, store.Query{Where: expr.And(
			expr.Eq("target_kind", "assertion"), expr.In(col, some...)), Order: []expr.Order{expr.Asc("id")}})
		if err != nil {
			return nil, err
		}
		out = append(out, rows...)
	}
	return out, nil
}

// stillLive are the facts of a list that nobody rejected or took back.
func stillLive(ctx context.Context, k *knowledge.Knowledge, ids []string) ([]string, error) {
	var out []string
	for some := range slices.Chunk(ids, mostNamed) {
		rows, err := k.Store().Rows(ctx, knowledge.Assertions, store.Query{Where: expr.And(expr.In("id", some...),
			expr.In("status", append([]string{"pending"}, believed...)...))})
		if err != nil {
			return nil, err
		}
		for _, r := range rows {
			out = append(out, store.Str(r, "id"))
		}
	}
	return out, nil
}

// entitiesOf reads the entities that facts name, by id.
func entitiesOf(ctx context.Context, k *knowledge.Knowledge, facts map[string]store.Row) (map[string]store.Row,
	error) {
	ids := strset{}
	for _, f := range facts {
		for _, col := range []string{"subject_id", "object_id"} {
			if id := store.Str(f, col); id != "" {
				ids[id] = true
			}
		}
	}
	out := map[string]store.Row{}
	for some := range slices.Chunk(ids.sorted(), mostNamed) {
		rows, err := k.Store().Rows(ctx, knowledge.Entities, store.Query{Where: expr.In("id", some...)})
		if err != nil {
			return nil, err
		}
		for _, r := range rows {
			out[store.Str(r, "id")] = r
		}
	}
	return out, nil
}

// solvedFact writes a stored fact in the words of the ontology and of its sentence, false when its property or one of
// its ends is gone.
func solvedFact(o *registry.Ontology, ents map[string]store.Row, a store.Row, text string) (SolvedFact, bool) {
	p, ok := o.Properties[o.Resolve(store.Str(a, "property_id"))]
	s := ents[store.Str(a, "subject_id")]
	if !ok || p.Status != "accepted" || s == nil {
		return SolvedFact{}, false
	}
	class := func(e store.Row) string {
		if c, ok := o.Classes[o.Resolve(store.Str(e, "class_id"))]; ok {
			return c.Label
		}
		return ""
	}
	out := SolvedFact{Subject: calledIn(s, text), SubjectType: class(s), Predicate: p.Label,
		Status: store.Str(a, "assertion_status")}
	if p.Kind == "object" {
		e := ents[store.Str(a, "object_id")]
		if e == nil {
			return SolvedFact{}, false
		}
		out.Object, out.ObjectType = calledIn(e, text), class(e)
		return out, true
	}
	v := a["value"]
	if m, ok := v.(map[string]any); ok {
		v = m["raw"]
	}
	if v == nil {
		return SolvedFact{}, false
	}
	out.Value = loose.Show(v)
	if p.Range != "enum" {
		out.Datatype = p.Range
	}
	return out, true
}

// calledIn is the longest name of an entity that a text has, its main name when it has none.
func calledIn(e store.Row, text string) string {
	best := ""
	for _, n := range append([]string{store.Str(e, "name")}, store.Strings(e, "aliases")...) {
		if utf8.RuneCountInString(n) > utf8.RuneCountInString(best) && strings.Contains(text, n) {
			best = n
		}
	}
	if best == "" {
		return store.Str(e, "name")
	}
	return best
}

// Similar are at most n of the examples that are closest to a passage, the closest last, where a model heeds it most.
// Examples from the same document are left out.
func Similar(ctx context.Context, near *Nearest, all []Solved, doc, text string, n int) []Solved {
	var out []Solved
	room := solvedChars
	for _, i := range near.Order(ctx, text) {
		if len(out) == n {
			break
		}
		ex := all[i]
		size, same := utf8.RuneCountInString(ex.show()), strings.TrimSpace(ex.Text) == strings.TrimSpace(text)
		if same || (doc != "" && ex.Doc == doc) || size > room {
			continue
		}
		room -= size
		out = append(out, ex)
	}
	slices.Reverse(out)
	return out
}

// show writes the example for a prompt.
func (s Solved) show() string {
	lines := []string{"Text: " + s.Text, "Facts:"}
	for _, f := range s.Facts {
		lines = append(lines, f.line())
	}
	return strings.Join(lines, "\n")
}

// textsOf are the texts of examples.
func textsOf(all []Solved) []string {
	out := make([]string, len(all))
	for i, s := range all {
		out[i] = s.Text
	}
	return out
}

// solvedPart is what the message starts with: the examples closest to a chunk, empty without any.
func (b *Model) solvedPart(ctx context.Context, ch Chunk, s *SchemaView) string {
	if b.cfg.Examples <= 0 || len(s.Solved) == 0 {
		return ""
	}
	near := s.near.solved.get(func() *Nearest { return b.nearest(ctx, textsOf(s.Solved)) })
	var shown []string
	for _, ex := range Similar(ctx, near, s.Solved, ch.DocID, ch.Text, b.cfg.Examples) {
		shown = append(shown, ex.show())
	}
	if len(shown) == 0 {
		return ""
	}
	return prompts.Fill("extraction/solved", "examples", strings.Join(shown, "\n\n")) + "\n\n"
}

// showsExamples tells whether a backend puts solved examples into its prompts, so that they are only read when used.
func showsExamples(be Backend) bool {
	x, ok := be.(interface{ examples() int })
	return ok && x.examples() > 0
}

// examples is how many solved examples a prompt shows.
func (b *Model) examples() int { return b.cfg.Examples }
