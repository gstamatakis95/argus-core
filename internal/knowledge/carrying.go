// carrying.go packs entities and facts with their evidence out of one namespace, and unpacks them in another.

package knowledge

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
)

// Carrying entities and facts from one scope into another, with what proves them. They are packed where they are,
// renamed on the way as the ontologies were matched, and unpacked into a graph that may hold some of them already.

// Parcel holds entities and facts on their way, with their evidence and the places that name the entities.
type Parcel struct {
	Entities, Facts, Evidence, Mentions []store.Row
}

// Pack reads the entities that a name can mean and the facts about them that count, wait or were replaced by a newer
// value.
func (k *Knowledge) Pack(ctx context.Context) (*Parcel, error) {
	p := &Parcel{}
	for _, x := range []struct {
		t     *store.Table
		where expr.Expr
		into  *[]store.Row
	}{{Entities, Present, &p.Entities}, {Assertions, expr.In("status", "committed", "pending", "superseded"), &p.Facts},
		{Evidence, nil, &p.Evidence}, {Mentions, expr.NotNull("entity_id"), &p.Mentions}} {
		rows, err := k.rows(ctx, x.t, x.where)
		if err != nil {
			return nil, err
		}
		*x.into = rows
	}
	ents := basic.SetOf(idsOf(p.Entities))
	p.Keep(ents, func(f store.Row) bool {
		return ents[store.Str(f, "subject_id")] && (f["object_id"] == nil || ents[store.Str(f, "object_id")])
	})
	return p, nil
}

// Keep leaves the entities with some ids in a parcel and the facts that a test lets pass, with what belongs to them.
func (p *Parcel) Keep(ents map[string]bool, fact func(store.Row) bool) {
	kept := func(rows []store.Row, keep func(store.Row) bool) []store.Row {
		return slices.DeleteFunc(rows, func(r store.Row) bool { return !keep(r) })
	}
	p.Entities = kept(p.Entities, func(e store.Row) bool { return ents[store.Str(e, "id")] })
	p.Facts = kept(p.Facts, fact)
	facts := basic.SetOf(idsOf(p.Facts))
	p.Evidence = kept(p.Evidence, func(e store.Row) bool {
		id := store.Str(e, "target_id")
		return facts[id] || ents[id]
	})
	p.Mentions = kept(p.Mentions, func(m store.Row) bool { return ents[store.Str(m, "entity_id")] })
}

// Documents are the ids of the documents that the parcel rests on, in order.
func (p *Parcel) Documents() []string {
	ids := map[string]bool{}
	for _, r := range slices.Concat(p.Evidence, p.Mentions) {
		ids[store.Str(r, "doc_id")] = true
	}
	delete(ids, "")
	return slices.Sorted(maps.Keys(ids))
}

// Renamed says what the classes, properties and documents of a parcel are called where it is unpacked. Class and
// Property answer with nothing for one that stays out.
type Renamed struct {
	Class, Property func(id string) string
	Document        func(id string) string
}

// Unpacked says what became of a parcel: the id that each entity and fact has now, those that are new, and how many
// there are of each sort.
type Unpacked struct {
	Entity map[string]string `json:"-"`
	Fact   map[string]string `json:"-"`
	New    map[string]bool   `json:"-"`
	// Entities and Facts are new here, Joined and Repeated were here already, LeftOut has no class or property here.
	Entities int `json:"entities"`
	Joined   int `json:"joined"`
	Facts    int `json:"facts"`
	Repeated int `json:"repeated"`
	Evidence int `json:"evidence"`
	LeftOut  int `json:"left_out"`
}

// readDocs answers for documents that were read at once, so that dating many passages asks for each of them only once.
type readDocs struct {
	Docs
	have map[string]Document
}

// Documents returns the documents with some ids.
func (d readDocs) Documents(ctx context.Context, ids []string) (map[string]Document, error) {
	out := map[string]Document{}
	for _, id := range ids {
		doc, ok := d.have[id]
		if !ok {
			return d.Docs.Documents(ctx, ids)
		}
		out[id] = doc
	}
	return out, nil
}

// unpacker unpacks one parcel.
type unpacker struct {
	k    *Knowledge
	p    *Parcel
	as   Renamed
	from string
	out  *Unpacked
}

// Unpack adds a parcel to the graph. An entity of the same name and class, or with the same id, is the one that is
// here, and learns the other names. A fact that says the same as one here adds its evidence to it. What was split off
// from here before, or taken back, counts again. from says where the parcel comes from.
func (k *Knowledge) Unpack(ctx context.Context, p *Parcel, as Renamed, from, by string) (_ *Unpacked, err error) {
	ctx, done := telemetry.Work(ctx, "knowledge", "unpack")
	defer func() { done(err) }()
	u := &unpacker{k: k, p: p, as: as, from: from, out: &Unpacked{Entity: map[string]string{},
		Fact: map[string]string{}, New: map[string]bool{}}}
	ctx = k.ctx(k.acting(ctx, "human", by, "merged in from "+from, false))
	if err := u.entities(ctx); err != nil {
		return nil, err
	}
	if err := u.facts(ctx); err != nil {
		return nil, err
	}
	if k.docs != nil {
		ids := p.Documents()
		for i, id := range ids {
			ids[i] = as.Document(id)
		}
		have, err := k.docs.Documents(ctx, ids)
		if err != nil {
			return nil, err
		}
		ctx = withDocs(ctx, readDocs{Docs: k.docs, have: have})
	}
	return u.out, u.proof(ctx)
}

// entities adds the entities, or finds the ones that are here.
func (u *unpacker) entities(ctx context.Context) error {
	here, err := u.k.rows(ctx, Entities, nil)
	if err != nil {
		return err
	}
	byID, byName := knownEntities(here)
	var fresh []store.Row
	for _, e := range u.p.Entities {
		id, class := store.Str(e, "id"), u.as.Class(store.Str(e, "class_id"))
		if class == "" {
			u.out.LeftOut++
			continue
		}
		name := [2]string{class, textutil.EntityKey(store.Str(e, "name"))}
		old := byID[id]
		same := byName[name]
		if old != nil && IsPresent(old) {
			same = old
		}
		e = store.Copy(e)
		e["class_id"] = class
		switch {
		case same != nil:
			u.out.Entity[id] = store.Str(same, "id")
			if err := u.join(ctx, same, e); err != nil {
				return err
			}
			continue
		case old != nil && store.Str(old, "status") == Orphaned:
			if err := u.revive(ctx, Entities, id, e); err != nil {
				return err
			}
		default:
			if old != nil {
				e["id"] = textutil.NewIDIn(ctx, Entities.IDPrefix)
			}
			fresh = append(fresh, e)
		}
		u.out.Entity[id] = store.Str(e, "id")
		u.out.New[store.Str(e, "id")] = true
		u.out.Entities++
		byName[name] = e
	}
	return u.k.st.InsertMany(ctx, Entities, fresh)
}

// join gives an entity that is here the names of the same one there.
func (u *unpacker) join(ctx context.Context, here, there store.Row) error {
	u.out.Joined++
	names := store.Strings(here, "aliases")
	known := map[string]bool{textutil.NormName(store.Str(here, "name")): true}
	for _, n := range names {
		known[textutil.NormName(n)] = true
	}
	before := len(names)
	for _, n := range append([]string{store.Str(there, "name")}, store.Strings(there, "aliases")...) {
		if key := textutil.NormName(n); !known[key] {
			known[key] = true
			names = append(names, n)
		}
	}
	if len(names) == before {
		return nil
	}
	here["aliases"] = basic.Anys(names)
	if u.out.New[store.Str(here, "id")] {
		return nil
	}
	_, err := u.k.update(ctx, Entities, expr.Eq("id", store.Str(here, "id")), store.Row{"aliases": here["aliases"]})
	return err
}

// says is what a fact says and when, the same for two facts that say the same.
func says(f store.Row) string {
	return fmt.Sprint(f["subject_id"], "\x1f", f["property_id"], "\x1f", f["object_id"], "\x1f",
		cmp.Or(store.Str(f, "value_norm"), basic.Show(f["value"])), "\x1f", f["assertion_status"], "\x1f",
		store.Str(f, "valid_from"), "\x1f", store.Str(f, "valid_to"), "\x1f", f["status"])
}

// facts adds the facts, or finds the ones that are here.
func (u *unpacker) facts(ctx context.Context) error {
	here, err := u.k.rows(ctx, Assertions, nil)
	if err != nil {
		return err
	}
	byID, bySaying := knownFacts(here)
	var fresh []store.Row
	for _, f := range u.p.Facts {
		id := store.Str(f, "id")
		if f = u.translated(f); f == nil {
			u.out.LeftOut++
			continue
		}
		old, said := byID[id], bySaying[says(f)]
		if old != nil && slices.Contains([]string{"committed", "pending", "superseded", "rejected"},
			store.Str(old, "status")) {
			said = id
		}
		switch {
		case said != "":
			u.out.Fact[id] = said
			u.out.Repeated++
			continue
		case old != nil && store.Str(old, "status") == "retracted":
			if err := u.revive(ctx, Assertions, id, f); err != nil {
				return err
			}
		default:
			if old != nil {
				f["id"] = textutil.NewIDIn(ctx, Assertions.IDPrefix)
			}
			fresh = append(fresh, f)
		}
		u.out.Fact[id] = store.Str(f, "id")
		u.out.New[store.Str(f, "id")] = true
		u.out.Facts++
		bySaying[says(f)] = store.Str(f, "id")
	}
	return u.k.st.InsertMany(ctx, Assertions, fresh)
}

// knownEntities lists the entities of a graph by id, and those in use by class and name.
func knownEntities(here []store.Row) (map[string]store.Row, map[[2]string]store.Row) {
	byID, byName := map[string]store.Row{}, map[[2]string]store.Row{}
	for _, e := range here {
		byID[store.Str(e, "id")] = e
		if IsPresent(e) {
			byName[[2]string{store.Str(e, "class_id"), textutil.EntityKey(store.Str(e, "name"))}] = e
		}
	}
	return byID, byName
}

// knownFacts lists the facts of a graph by id, and the ids of those that stand by what they say.
func knownFacts(here []store.Row) (map[string]store.Row, map[string]string) {
	byID, bySaying := map[string]store.Row{}, map[string]string{}
	for _, f := range here {
		byID[store.Str(f, "id")] = f
		if s := store.Str(f, "status"); s == "committed" || s == "pending" || s == "superseded" {
			bySaying[says(f)] = store.Str(f, "id")
		}
	}
	return byID, bySaying
}

// translated is a copy of a fact in the ids of this graph, nil when something it needs was left out.
func (u *unpacker) translated(f store.Row) store.Row {
	subject, object := u.out.Entity[store.Str(f, "subject_id")], u.out.Entity[store.Str(f, "object_id")]
	property := u.as.Property(store.Str(f, "property_id"))
	if property == "" || subject == "" || f["object_id"] != nil && object == "" {
		return nil
	}
	f = store.Copy(f)
	f["subject_id"], f["object_id"], f["property_id"] = subject, basic.NilIfBlank(object), property
	f["run_id"], f["merged_into"] = nil, nil
	return f
}

// revive writes a row over one with its id that is no longer in use.
func (u *unpacker) revive(ctx context.Context, t *store.Table, id string, row store.Row) error {
	delete(row, "id")
	_, err := u.k.update(ctx, t, expr.Eq("id", id), row)
	row["id"] = id
	return err
}

// proof adds the evidence and the places that name an entity, each passage once.
func (u *unpacker) proof(ctx context.Context) error {
	for _, x := range []struct {
		t    *store.Table
		rows []store.Row
		of   string
	}{{Evidence, u.p.Evidence, "target_id"}, {Mentions, u.p.Mentions, "entity_id"}} {
		here, err := u.k.rows(ctx, x.t, nil)
		if err != nil {
			return err
		}
		place := func(r store.Row) string {
			return fmt.Sprint(r[x.of], "\x1f", r["doc_id"], "\x1f", store.Int(r, "start"), "\x1f", store.Int(r, "end"))
		}
		have, ids := map[string]bool{}, basic.SetOf(idsOf(here))
		for _, r := range here {
			have[place(r)] = true
		}
		var fresh []store.Row
		for _, r := range x.rows {
			of := cmp.Or(u.out.Fact[store.Str(r, x.of)], u.out.Entity[store.Str(r, x.of)])
			if of == "" {
				continue
			}
			r = store.Copy(r)
			r[x.of], r["doc_id"] = of, basic.NilIfBlank(u.as.Document(store.Str(r, "doc_id")))
			if x.t == Mentions {
				r["class_id"] = basic.NilIfBlank(u.as.Class(store.Str(r, "class_id")))
			}
			if have[place(r)] {
				continue
			}
			if ids[store.Str(r, "id")] {
				delete(r, "id")
			}
			have[place(r)] = true
			fresh = append(fresh, r)
		}
		if x.t == Evidence {
			u.out.Evidence = len(fresh)
		}
		if err := u.k.st.InsertMany(ctx, x.t, fresh); err != nil {
			return err
		}
	}
	return nil
}
