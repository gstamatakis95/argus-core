// What the records domain writes: a record is an entity, the things that its fields name are entities linked to it, and
// some fields are facts. The quote of each fact is the line of its field. Writing the same record again brings the
// graph in line with it: what the record no longer says, or what its kind no longer puts into the graph, goes, unless
// another source or a person stands behind it.

package knowledge

import (
	"cmp"
	"context"
	"maps"
	"slices"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
)

// RecordFeature is the feature of a fact that was written from a field of a record. It holds the kind of the record.
const RecordFeature = "record"

// Itself stands for the record where a fact names one of its things.
const Itself = -1

// RecordThing is something that a field names.
type RecordThing struct {
	ClassID string
	Name    string
	At      Span   // of the name
	Entity  string // when it is a record itself, the entity of that
	Self    bool   // it is this record
}

// RecordFact is what a field says about the record or about one of its things.
type RecordFact struct {
	PropertyID string
	Subject    int // the place of a thing, or Itself
	Object     int // the place of the thing that a link leads to, or Itself when Value is what it says
	Value      string
	At         Span // of the whole line
}

// Recorded is what was written for a record, to be compared with the next time.
type Recorded struct {
	Entity string   `json:"entity,omitempty"`
	Things []string `json:"things,omitempty"`
	Facts  []string `json:"facts,omitempty"`
	// Mentioned are those of the entities that nothing else mentioned in the document before. Rows that were written
	// before this was noted have null here, which stands for all.
	Mentioned []string `json:"mentioned"`
}

// RecordIn is a record to write. Without a class nothing of it is to be in the graph.
type RecordIn struct {
	DocID     string
	Older     string // the document that the record was written from before, when that is another one
	SourceRef string
	Source    *Document // when the document has a period of its own
	Kind      string
	ClassID   string
	Names     []string // what to call the record, the first one that no other of its class has
	At        Span     // where its name stands
	From      string   // since when it holds
	Changed   string   // for a newer text of the record: since when what is new in it holds
	Things    []RecordThing
	Facts     []RecordFact
	Before    Recorded
	// Claimed tells whether an entity is another record. One that is none, such as an entity that a text named before
	// the record came, becomes the entity of this record.
	Claimed func(ctx context.Context, entity string) (bool, error)
}

// said is what tells a fact of a record from its others: whom it is about, the property and the line it is read from.
type said struct{ subject, property, quote string }

// recording is the writing of one record.
type recording struct {
	k      *Knowledge
	in     RecordIn
	c      *cascade
	out    Recorded
	had    map[said][]string // the facts that were there, in the order they were written
	same   []string          // for each fact to write, the one that says the same already
	facts  map[string]store.Row
	shared map[string]bool // the facts that other documents say too
	own    []any           // the documents that hold a text of the record, this one and older ones
	ending []string
}

// WriteRecord brings the graph in line with a record, in one transaction. A record that people rejected as an entity
// stays out.
func (k *Knowledge) WriteRecord(ctx context.Context, in RecordIn, author string) (Recorded, error) {
	ctx = k.readingOnce(k.acting(ctx, access.Agent, author, "fields of a record", true))
	w := &recording{k: k, in: in, had: map[said][]string{}, facts: map[string]store.Row{},
		shared: map[string]bool{}}
	err := k.st.InTx(ctx, func(ctx context.Context) error {
		o, err := k.onto(ctx)
		if err != nil {
			return err
		}
		w.c = newCascade(k, o, in.SourceRef, access.Agent, author, &Removal{})
		w.c.why = "the record no longer says it"
		wanted, err := w.entities(ctx, author)
		if err != nil {
			return err
		}
		if !wanted {
			w.in.Things, w.in.Facts = nil, nil
		}
		return w.write(ctx)
	})
	return w.out, err
}

// write does what is left once the entities are there.
func (w *recording) write(ctx context.Context) error {
	if err := w.prior(ctx); err != nil {
		return err
	}
	w.match()
	if err := w.leave(ctx); err != nil {
		return err
	}
	for i := range w.in.Facts {
		if err := w.fact(ctx, i); err != nil {
			return err
		}
	}
	for _, id := range w.ending {
		if err := w.end(ctx, id); err != nil {
			return err
		}
	}
	if err := w.mentions(ctx); err != nil {
		return err
	}
	return w.c.finish(ctx)
}

// entities finds or adds the entity of the record and those of its things. It is false when the record is not to be in
// the graph.
func (w *recording) entities(ctx context.Context, author string) (bool, error) {
	if w.in.ClassID == "" {
		return false, nil
	}
	id, err := w.itself(ctx, author)
	if err != nil || id == "" {
		return false, err
	}
	w.out.Entity = id
	for _, t := range w.in.Things {
		id, err := w.thing(ctx, t, author)
		if err != nil {
			return false, err
		}
		w.out.Things = append(w.out.Things, id)
	}
	return true, nil
}

// thing finds or adds the entity of a thing: that of the record that it is, else the one with its name.
func (w *recording) thing(ctx context.Context, t RecordThing, author string) (string, error) {
	if t.Self {
		return w.out.Entity, nil
	}
	if t.Entity != "" {
		e, err := w.k.Entity(ctx, t.Entity)
		if err != nil || store.Str(e, "status") == "active" {
			return store.Str(e, "id"), err
		}
	}
	id, _, err := w.k.ResolveEntity(ctx, NewEntity{ClassID: t.ClassID, Name: t.Name, Origin: access.Agent,
		Author: author})
	return id, err
}

// itself is the entity of the record. One that is there gets the class and the name that the record has now, unless a
// person settled them. It is empty when people rejected the entity.
func (w *recording) itself(ctx context.Context, author string) (string, error) {
	if w.in.Before.Entity != "" {
		e, err := w.k.Entity(ctx, w.in.Before.Entity)
		if err != nil {
			return "", err
		}
		if e != nil {
			return w.renewed(ctx, e)
		}
	}
	if id, err := w.adopted(ctx); err != nil || id != "" {
		return id, err
	}
	name, err := w.name(ctx, "")
	if err != nil {
		return "", err
	}
	return w.k.AddEntity(ctx, NewEntity{ClassID: w.in.ClassID, Name: name, Origin: access.Agent, Author: author})
}

// adopted is the entity with the best name of the record, when it is there and no other record is it.
func (w *recording) adopted(ctx context.Context) (string, error) {
	if len(w.in.Names) == 0 || w.in.Claimed == nil {
		return "", nil
	}
	same, err := w.sameName(ctx, w.in.Names[0])
	if err != nil || len(same) == 0 {
		return "", err
	}
	id := store.Str(same[0], "id")
	claimed, err := w.in.Claimed(ctx, id)
	if err != nil || claimed {
		return "", err
	}
	return id, nil
}

// sameName are the active entities of the class with a name.
func (w *recording) sameName(ctx context.Context, name string) ([]store.Row, error) {
	rows, err := w.k.rows(ctx, Entities, expr.And(expr.Eq("norm", textutil.NormName(name)),
		expr.Eq("class_id", w.in.ClassID), expr.Eq("status", "active")))
	return named(rows, name), err
}

// renewed brings the entity of a record up to date.
func (w *recording) renewed(ctx context.Context, e store.Row) (string, error) {
	id, status := store.Str(e, "id"), store.Str(e, "status")
	if status != "active" && status != "orphaned" {
		return "", nil
	}
	vals := store.Row{}
	if status == "orphaned" {
		vals["status"] = "active"
	}
	if !store.Bool(e, "locked") && id == w.in.Before.Entity {
		name, err := w.name(ctx, id)
		if err != nil {
			return "", err
		}
		if name != store.Str(e, "name") {
			vals["name"], vals["norm"] = name, textutil.NormName(name)
		}
		if w.in.ClassID != store.Str(e, "class_id") {
			vals["class_id"] = w.in.ClassID
		}
	}
	if len(vals) == 0 {
		return id, nil
	}
	_, err := w.k.update(ctx, Entities, expr.Eq("id", id), vals)
	return id, err
}

// name is the first name that no other active entity of the class has.
func (w *recording) name(ctx context.Context, self string) (string, error) {
	for _, n := range w.in.Names {
		same, err := w.sameName(ctx, n)
		if err != nil {
			return "", err
		}
		if !slices.ContainsFunc(same, func(r store.Row) bool { return store.Str(r, "id") != self }) {
			return n, nil
		}
	}
	return w.in.DocID, nil
}

// prior reads the facts that were written for the record before, by what they say.
func (w *recording) prior(ctx context.Context) error {
	if len(w.in.Before.Facts) == 0 {
		return nil
	}
	rows, err := w.k.rows(ctx, Assertions, expr.In("id", w.in.Before.Facts...))
	if err != nil {
		return err
	}
	evs, err := w.k.rows(ctx, Evidence, expr.In("target_id", w.in.Before.Facts...))
	if err != nil {
		return err
	}
	for _, r := range rows {
		w.facts[store.Str(r, "id")] = r
	}
	own, err := w.texts(ctx, evs)
	if err != nil {
		return err
	}
	quotes := map[string][]string{}
	for _, e := range evs {
		id, doc := store.Str(e, "target_id"), store.Str(e, "doc_id")
		if !own[doc] {
			w.shared[id] = true
		}
		if quote := store.Str(e, "quote"); !slices.Contains(quotes[id], quote) {
			quotes[id] = append(quotes[id], quote)
		}
	}
	for _, id := range w.in.Before.Facts {
		a := w.facts[id]
		for _, quote := range quotes[id] {
			key := said{store.Str(a, "subject_id"), store.Str(a, "property_id"), quote}
			w.had[key] = append(w.had[key], id)
		}
	}
	return nil
}

// texts are the documents among those of some evidence that hold a text of the record. Several older ones count when
// its text changed more than once before their evidence was moved to the newest.
func (w *recording) texts(ctx context.Context, evs []store.Row) (map[string]bool, error) {
	own := map[string]bool{w.in.DocID: true, w.in.Older: true}
	var ask []string
	for _, e := range evs {
		if doc := store.Str(e, "doc_id"); !own[doc] && !slices.Contains(ask, doc) {
			ask = append(ask, doc)
		}
	}
	if len(ask) > 0 && w.in.SourceRef != "" {
		docs, err := w.k.docs.Documents(ctx, ask)
		if err != nil {
			return nil, err
		}
		for id, d := range docs {
			if d.SourceRef == w.in.SourceRef {
				own[id] = true
			}
		}
	}
	w.own = nil
	for id := range own {
		w.own = append(w.own, id)
	}
	return own, nil
}

// match finds for each fact to write the one that says the same already. A line may say several of a kind, such as two
// addresses, which are told apart by their order. An item of a list that moved to another place has another line, and
// is found by the entity it leads to.
func (w *recording) match() {
	w.same = make([]string, len(w.in.Facts))
	for i, f := range w.in.Facts {
		if ids := w.had[w.said(f)]; len(ids) > 0 {
			w.same[i], w.had[w.said(f)] = ids[0], ids[1:]
		}
	}
	w.rematch()
}

// rematch gives the links that no line matched the ones of before that lead to the same entity.
func (w *recording) rematch() {
	type link struct{ subject, property, object string }
	left := map[link]string{}
	for id, a := range w.facts {
		if object := store.Str(a, "object_id"); object != "" {
			left[link{store.Str(a, "subject_id"), store.Str(a, "property_id"), object}] = id
		}
	}
	for i, f := range w.in.Facts {
		if f.Object == Itself {
			continue
		}
		key := link{w.entity(f.Subject), f.PropertyID, w.entity(f.Object)}
		if id := left[key]; id != "" && (w.same[i] == "" || w.moved(i)) {
			w.same[i] = id
		}
	}
}

// entity is the entity at a place of the things, or that of the record.
func (w *recording) entity(at int) string {
	if at == Itself {
		return w.out.Entity
	}
	return w.out.Things[at]
}

// said is what a fact to write says.
func (w *recording) said(f RecordFact) said {
	return said{w.entity(f.Subject), f.PropertyID, f.At.Quote}
}

// moved tells whether the link at a place that was written before leads to another entity now, because the record that
// it names came or went. A link that a person settled stays where it is.
func (w *recording) moved(i int) bool {
	f := w.in.Facts[i]
	if f.Object == Itself {
		return false
	}
	a := w.facts[w.same[i]]
	return a != nil && !store.Bool(a, "locked") && store.Str(a, "origin") == access.Agent &&
		store.Str(a, "object_id") != w.entity(f.Object)
}

// leave takes away the facts that are no longer to be there. What a newer text of the record no longer says did hold
// until that text came, so it ends then, once the values that follow it are written. What other documents say too
// stays.
func (w *recording) leave(ctx context.Context) error {
	still, moved := map[string]bool{}, map[string]bool{}
	for i, id := range w.same {
		still[id], moved[id] = !w.moved(i), w.moved(i)
	}
	for _, id := range w.in.Before.Facts {
		a := w.facts[id]
		if a == nil || still[id] || store.Bool(a, "locked") || store.Str(a, "origin") != access.Agent {
			continue
		}
		if vf := store.Str(a, "valid_from"); w.in.Changed != "" && !w.shared[id] && !moved[id] && vf != "" &&
			vf < w.in.Changed {
			w.ending = append(w.ending, id)
			continue
		}
		if _, err := w.k.st.Delete(w.k.ctx(ctx), Evidence, expr.And(expr.Eq("target_id", id),
			expr.In("doc_id", w.own...))); err != nil {
			return err
		}
		if err := w.c.fact(ctx, id); err != nil {
			return err
		}
	}
	return nil
}

// fact writes the fact at a place. One that is there already only gets its evidence back when that is missing.
func (w *recording) fact(ctx context.Context, i int) error {
	f, same, from := w.in.Facts[i], w.same[i], cmp.Or(w.in.Changed, w.in.From)
	switch {
	case f.Object != Itself && w.entity(f.Object) == w.entity(f.Subject):
		return nil
	case w.moved(i):
		from = store.Str(w.facts[same], "valid_from")
	case same != "":
		w.out.Facts = append(w.out.Facts, same)
		return w.k.addMissing(ctx, same, []Span{f.At})
	}
	in := FactIn{SubjectID: w.entity(f.Subject), PropertyID: f.PropertyID, ValidFrom: from, Confidence: 1,
		Features: map[string]any{RecordFeature: w.in.Kind}, Evidence: []Span{f.At}, Source: w.in.Source}
	if f.Object == Itself {
		in.Value = f.Value
	} else {
		in.ObjectID = w.entity(f.Object)
	}
	id, err := w.k.WriteFact(ctx, in, WriteStats{})
	if err == nil && id != "" {
		w.out.Facts = append(w.out.Facts, id)
	}
	return err
}

// end ends a fact that the record said until its newer text, unless a later value ended it already or the newer text
// says it in another place.
func (w *recording) end(ctx context.Context, id string) error {
	if slices.Contains(w.out.Facts, id) {
		return nil
	}
	a, err := w.k.get(ctx, Assertions, id)
	if err != nil || store.Str(a, "status") != "committed" {
		return err
	}
	_, err = w.k.closeAt(ctx, id, w.in.Changed, "the record no longer says it", "", "")
	return err
}

// mentions brings the places where the document names entities in line.
func (w *recording) mentions(ctx context.Context) error {
	want := map[string]Span{}
	for i, id := range w.out.Things {
		if _, ok := want[id]; !ok {
			want[id] = w.in.Things[i].At
		}
	}
	if w.out.Entity != "" {
		want[w.out.Entity] = w.in.At
	}
	if err := w.forget(ctx, want); err != nil {
		return err
	}
	have, err := w.k.st.Distinct(ctx, Mentions, expr.Eq("doc_id", w.in.DocID), "entity_id")
	if err != nil {
		return err
	}
	var rows []store.Row
	w.out.Mentioned = []string{}
	for _, id := range slices.Sorted(maps.Keys(want)) {
		if have[id] && !w.mentioned(id) {
			continue
		}
		w.out.Mentioned = append(w.out.Mentioned, id)
		if sp := want[id]; !have[id] {
			rows = append(rows, store.Row{"doc_id": w.in.DocID, "start": sp.Start, "end": sp.End, "text": sp.Quote,
				"entity_id": id, "class_id": w.classOf(id)})
		}
	}
	if len(rows) == 0 {
		return nil
	}
	return w.k.st.InsertMany(w.k.ctx(ctx), Mentions, rows)
}

// forget takes the mentions away that the older text had and that are not wanted any more.
func (w *recording) forget(ctx context.Context, want map[string]Span) error {
	var gone []string
	for _, id := range append(slices.Clone(w.in.Before.Things), w.in.Before.Entity) {
		if _, ok := want[id]; !ok && id != "" && w.mentioned(id) {
			gone = append(gone, id)
			w.c.ents[id] = true
		}
	}
	if len(gone) == 0 {
		return nil
	}
	_, err := w.k.st.Delete(w.k.ctx(ctx), Mentions, expr.And(expr.Eq("doc_id", w.in.DocID),
		expr.In("entity_id", gone...)))
	return err
}

// mentioned tells whether the document mentions an entity because of the record, and not because something else, such
// as the reading of its text, found it there first.
func (w *recording) mentioned(id string) bool {
	b := w.in.Before
	was := id == b.Entity || slices.Contains(b.Things, id)
	return was && (b.Mentioned == nil || slices.Contains(b.Mentioned, id))
}

// classOf is the class that an entity of the record was written with.
func (w *recording) classOf(id string) string {
	if i := slices.Index(w.out.Things, id); i >= 0 && id != w.out.Entity {
		return w.in.Things[i].ClassID
	}
	return w.in.ClassID
}
