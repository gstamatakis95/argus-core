// moving.go carries a whole ontology with its entities, facts and documents between namespaces: it merges one in, and
// splits a part off into a namespace of its own.

package core

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	testsv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/answertests/v1"
	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	reasonerv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/reasoner/v1"
	recordsv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/records/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/automation/alerts"
	"github.com/gstamatakis95/argus-knowledge-base/internal/documents/ingest"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/internal/namespaces"
	"github.com/gstamatakis95/argus-knowledge-base/internal/ontology/registry"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
)

// Merging a whole ontology into another one, and splitting a part of one off into a namespace of its own. Both carry
// the same thing: an ontology, and with it the entities, the facts, what proves them, the documents they were read from
// and what people decided about them. A merge brings it into a namespace that has an ontology already, a split into a
// new and empty one.

// Source is where an ontology that is merged in comes from: a namespace of the same workspace, or the text of a file,
// which has classes and properties and nothing else.
type Source struct {
	Namespace string
	File      string
	Name      string
}

// Merging is one merge: what comes from where, what somebody chose for single classes and properties, and whether only
// the classes and properties come.
type Merging struct {
	From       Source
	Choices    map[string]string
	SchemaOnly bool
	By         string
}

// Merged says what a merge did, or would do.
type Merged struct {
	From         string              `json:"from"`
	Matches      []*registry.Match   `json:"matches"`
	ChangesetID  string              `json:"changeset_id"`
	Version      string              `json:"version"`
	Knowledge    *knowledge.Unpacked `json:"knowledge"`
	Documents    int                 `json:"documents"`
	Revalidation map[string]int      `json:"revalidation"`
	Notes        []string            `json:"notes"`
}

// load is what is carried from one namespace to another.
type load struct {
	name        string
	o           *registry.Ontology
	notes       []string
	parcel      *knowledge.Parcel
	docs        *ingest.Bundle
	reads       []store.Row
	tags, items []store.Row
}

// CompareOntologies says what a merge would do and changes nothing: the merge runs and all of it is taken back.
func (d *Domains) CompareOntologies(ctx context.Context, m Merging) (*Merged, error) {
	return d.mergeOntology(ctx, m, (*store.Store).Try)
}

// MergeOntology brings another ontology into the namespace of the context, all of it or nothing.
func (d *Domains) MergeOntology(ctx context.Context, m Merging) (*Merged, error) {
	out, err := d.mergeOntology(ctx, m, (*store.Store).InTx)
	if err == nil {
		d.DocumentsChanged(ctx, scope.Of(ctx))
	}
	return out, err
}

// mergeOntology merges in transactions that open opens.
func (d *Domains) mergeOntology(ctx context.Context, m Merging, open func(*store.Store, context.Context,
	func(context.Context) error) error) (out *Merged, err error) {
	ctx, done := telemetry.Work(ctx, "core", "merge_ontology")
	defer func() { done(err) }()
	l, err := d.fetch(ctx, m)
	if err != nil {
		return nil, err
	}
	sts, err := d.movable(ctx, scope.Of(ctx))
	if err != nil {
		return nil, err
	}
	if err := within(ctx, sts, open, func(ctx context.Context) error {
		out, err = d.unload(FollowLater(ctx), l, m.Choices, m.By)
		return err
	}); err != nil {
		return nil, err
	}
	return out, nil
}

// movable are the stores of a scope that a merge or a split writes to, the documents among them.
func (d *Domains) movable(ctx context.Context, sc scope.Scope) ([]*store.Store, error) {
	sts, err := d.changeable(ctx, sc)
	if err != nil {
		return nil, err
	}
	in, err := d.Ingest.For(ctx, sc)
	if err != nil {
		return nil, err
	}
	return append([]*store.Store{in.Store()}, sts...), nil
}

// dropAdded deletes the documents that a change which was undone had brought in. The feed tells whoever follows it.
func (d *Domains) dropAdded(ctx context.Context, c *AgentChange, by string) error {
	in, err := d.IngestIn(ctx)
	if err != nil {
		return err
	}
	for _, k := range c.kept() {
		if k.Schema != in.Store().DB().Schema() || k.Kind != "documents" || len(k.Was) > 0 || k.Gone {
			continue
		}
		_, err := in.DeleteDocument(ctx, k.ID, by, "human", false)
		if err != nil && !errors.Is(err, fault.ErrNotFound) {
			return err
		}
	}
	return nil
}

// fetch reads what a merge brings in.
func (d *Domains) fetch(ctx context.Context, m Merging) (*load, error) {
	name := strings.TrimSpace(m.From.Namespace)
	if (name == "") == (m.From.File == "") {
		return nil, fault.Invalid("say where the other ontology is: a namespace or a file")
	}
	if name == "" {
		o, notes, err := registry.ReadFile(m.From.File)
		if err != nil {
			return nil, err
		}
		return &load{name: cmp.Or(m.From.Name, "file"), o: o, notes: notes}, nil
	}
	here := scope.Of(ctx)
	if name == here.Namespace {
		return nil, fault.Invalid("%s cannot be merged into itself", name)
	}
	from := scope.Scope{Tenant: here.Tenant, Namespace: name}
	ok, _, err := access.May(ctx, access.OntologyRead, access.Resource{Tenant: from.Tenant, Namespace: name})
	if err != nil {
		return nil, err
	}
	all, err := d.Namespaces.List(ctx, from.Tenant)
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(all, func(n namespaces.Namespace) bool { return n.Name == name })
	if i < 0 || !ok {
		return nil, fault.NotFound("there is no namespace %q that you may read", name)
	}
	if all[i].State != namespaces.Ready {
		return nil, fault.Conflict("%s is not ready yet", name)
	}
	return d.packed(scope.With(store.Live(db.Looking(ctx)), from), name, m.SchemaOnly)
}

// packed reads everything of the namespace of the context.
func (d *Domains) packed(ctx context.Context, name string, schemaOnly bool) (*load, error) {
	reg, err := d.RegistryIn(ctx)
	if err != nil {
		return nil, err
	}
	l := &load{name: name}
	if l.o, err = reg.Ontology(ctx, ""); err != nil {
		return nil, err
	}
	r, err := d.ReviewIn(ctx)
	if err != nil {
		return nil, err
	}
	if l.tags, l.items, err = r.Pack(ctx); err != nil || schemaOnly {
		return l, err
	}
	k, err := d.KnowledgeIn(ctx)
	if err != nil {
		return nil, err
	}
	if l.parcel, err = k.Pack(ctx); err != nil {
		return nil, err
	}
	return l, d.packDocuments(ctx, l, true)
}

// packDocuments reads the documents that a load rests on, or all of them. A document store that is not ours is shared
// by every namespace, so its documents stay where they are.
func (d *Domains) packDocuments(ctx context.Context, l *load, all bool) error {
	in, err := d.IngestIn(ctx)
	if err != nil || !d.ownDocuments() {
		return err
	}
	if l.docs, err = in.Pack(ctx, l.parcel.Documents(), all); err != nil {
		return err
	}
	l.reads, err = d.Extraction.Reads(ctx)
	return err
}

// ownDocuments tells whether the documents are in the store of the ingest domain.
func (d *Domains) ownDocuments() bool { return d.Docs.Store.Name() == ingest.Library{}.Name() }

// unload brings a load into the namespace of the context: the documents first, then the classes and properties, then
// the entities and facts, and what people decided about them last.
func (d *Domains) unload(ctx context.Context, l *load, choices map[string]string, by string) (*Merged, error) {
	reg, err := d.RegistryIn(ctx)
	if err != nil {
		return nil, err
	}
	here, err := reg.Ontology(ctx, "")
	if err != nil {
		return nil, err
	}
	m, err := here.MatchWith(l.o, choices, l.name)
	if err != nil {
		return nil, err
	}
	out := &Merged{From: l.name, Matches: m.Items, Version: here.VersionString(), Notes: basic.OrEmpty(l.notes),
		Knowledge: &knowledge.Unpacked{}, Revalidation: map[string]int{}}
	l.count(m.Items)
	documents, err := d.unloadDocuments(ctx, l, by, out)
	if err != nil {
		return nil, err
	}
	r, err := d.ReviewIn(ctx)
	if err != nil {
		return nil, err
	}
	out.Revalidation, err = r.Refit(ctx, knowledge.Part{}, func(ctx context.Context) error {
		if err := d.bringElements(ctx, m, by, out); err != nil || l.parcel == nil {
			return err
		}
		k, err := d.KnowledgeIn(ctx)
		if err != nil {
			return err
		}
		out.Knowledge, err = k.Unpack(ctx, l.parcel, knowledge.Renamed{Class: m.To, Property: m.To,
			Document: documents}, l.name, by)
		return err
	})
	if err != nil {
		return nil, err
	}
	return out, d.bringDecisions(ctx, l, m, by, out)
}

// count says how many entities each class of a load has, and how many facts each property.
func (l *load) count(items []*registry.Match) {
	if l.parcel == nil {
		return
	}
	entities, facts := map[string]int{}, map[string]int{}
	for _, e := range l.parcel.Entities {
		entities[store.Str(e, "class_id")]++
	}
	for _, f := range l.parcel.Facts {
		facts[store.Str(f, "property_id")]++
	}
	for _, x := range items {
		x.Entities, x.Facts = entities[x.ID], facts[x.ID]
	}
}

// unloadDocuments stores the documents of a load, and returns the function that says which id each has here.
func (d *Domains) unloadDocuments(ctx context.Context, l *load, by string, out *Merged) (func(string) string,
	error) {
	if l.docs == nil {
		return func(id string) string { return id }, nil
	}
	in, err := d.IngestIn(ctx)
	if err != nil {
		return nil, err
	}
	ids, added, err := in.Unpack(in.Acting(ctx, "human", by, "merged in from "+l.name, false), l.docs, l.name)
	if err != nil {
		return nil, err
	}
	out.Documents = len(added)
	return func(id string) string { return ids[id] }, d.Extraction.TakeOver(ctx, l.reads, ids, added)
}

// bringElements adds the classes and properties that are new here as one change set.
func (d *Domains) bringElements(ctx context.Context, m *registry.Matching, by string, out *Merged) error {
	ops := m.Ops(ctx)
	if len(ops) == 0 {
		return nil
	}
	r, err := d.ReviewIn(ctx)
	if err != nil {
		return err
	}
	edited, err := r.Edit(ctx, ops, "seed", by, "Merged the ontology "+out.From+" into this one")
	if err != nil {
		return err
	}
	for _, f := range edited.Result.Failed {
		if k := registry.Kind(f.Op); k == "add_class" || k == "add_property" {
			return fault.Conflict("“%s” cannot be added: %s", store.Str(f.Op, "label"), f.Err)
		}
		out.Notes = append(out.Notes, f.Err)
	}
	if edited.ChangesetID != "" && edited.Applied > 0 {
		out.ChangesetID, out.Version = edited.ChangesetID, edited.Version
	}
	var labels []string
	for _, x := range m.Items {
		if x.Do == registry.Added {
			labels = append(labels, x.Label)
		}
	}
	return r.Allow(ctx, labels)
}

// bringDecisions takes over the review marks of what is new here, and the questions about facts that wait. A class or
// property that nobody looked at there is one that nobody looked at here.
func (d *Domains) bringDecisions(ctx context.Context, l *load, m *registry.Matching, by string, out *Merged) error {
	r, err := d.ReviewIn(ctx)
	if err != nil {
		return err
	}
	ids := map[string]string{}
	tagged := map[string]bool{}
	for _, t := range l.tags {
		tagged[store.Str(t, "target_id")] = true
	}
	for _, x := range m.Items {
		if x.Do != registry.Added {
			continue
		}
		ids[x.ID] = x.Here
		if o := registry.OriginOf(l.o.Get(x.ID)); o != "human" && o != "seed" && !tagged[x.ID] {
			l.tags = append(l.tags, store.Row{"target_id": x.ID, "target_kind": x.Kind, "tag": "UNREVIEWED", "by": by,
				"at": store.NowOf(ctx)})
		}
	}
	for _, of := range []map[string]string{out.Knowledge.Entity, out.Knowledge.Fact} {
		for was, now := range of {
			if out.Knowledge.New[now] {
				ids[was] = now
			}
		}
	}
	items := slices.DeleteFunc(slices.Clone(l.items), func(it store.Row) bool {
		return !out.Knowledge.New[ids[store.Str(it, "target_id")]]
	})
	return r.TakeOver(ctx, l.tags, items, ids, by, l.name)
}

// Splitting is one split of an ontology: the classes that go, with everything below them, and the namespace they go to.
// With Keep the namespace here stays as it is, and the new one is a copy of the part.
type Splitting struct {
	Classes []string
	Into    string
	Title   string
	Keep    bool
	By      string
}

// Stays is a class or a property that is on both sides after a split, and why.
type Stays struct {
	ID    string `json:"id"`
	Kind  string `json:"kind"`
	Label string `json:"label"`
	Why   string `json:"why"`
}

// Portion is a class or a property that a split moves, with how many entities or facts it has.
type Portion struct {
	ID    string `json:"id"`
	Kind  string `json:"kind"`
	Label string `json:"label"`
	Of    string `json:"of"`
	Count int    `json:"count"`
}

// SplitPlan says what a split moves and what is on both sides after it.
type SplitPlan struct {
	Goes      []Portion `json:"goes"`
	Both      []Stays   `json:"both"`
	Entities  int       `json:"entities"`
	Facts     int       `json:"facts"`
	Documents int       `json:"documents"`
	cut       *registry.Cut
	keeps     map[string]string
	load      *load
	whole     *registry.Ontology
}

// PlanOntologySplit says what a split of the classes would do.
func (d *Domains) PlanOntologySplit(ctx context.Context, classes []string) (_ *SplitPlan, err error) {
	ctx, done := telemetry.Work(ctx, "core", "plan_split")
	defer func() { done(err) }()
	if len(classes) == 0 {
		return nil, fault.Invalid("name the classes that go")
	}
	l, err := d.packed(ctx, scope.Of(ctx).Namespace, false)
	if err != nil {
		return nil, err
	}
	first, err := l.o.CutOut(classes, nil)
	if err != nil {
		return nil, err
	}
	class := map[string]string{}
	for _, e := range l.parcel.Entities {
		class[store.Str(e, "id")] = store.Str(e, "class_id")
	}
	going := func(f store.Row) bool {
		return first.Goes[class[store.Str(f, "subject_id")]] || first.Goes[store.Str(f, "property_id")]
	}
	p := &SplitPlan{Goes: []Portion{}, Both: []Stays{}, load: l, whole: l.o,
		keeps: needed(l, first.Goes, class, going)}
	ents, extra := map[string]bool{}, map[string]bool{}
	for id, c := range class {
		ents[id] = first.Goes[c]
	}
	for _, f := range l.parcel.Facts {
		if going(f) {
			extra[store.Str(f, "property_id")] = true
			for _, end := range []string{"subject_id", "object_id"} {
				if id := store.Str(f, end); id != "" {
					ents[id], extra[class[id]] = true, true
				}
			}
		}
	}
	if p.cut, err = l.o.CutOut(classes, basic.SortedKeys(extra)); err != nil {
		return nil, err
	}
	l.o = p.cut.Part
	l.parcel.Keep(ents, going)
	if err := d.packDocuments(ctx, l, false); err != nil {
		return nil, err
	}
	p.count(class)
	return p, nil
}

// needed says which of the classes that go have to stay here as well: those that a property which stays points to, and
// those with an entity that a fact which stays points to. The value is the property that needs the class.
func needed(l *load, goes map[string]bool, class map[string]string, going func(store.Row) bool) map[string]string {
	out := map[string]string{}
	for _, p := range l.o.ActiveProperties("object") {
		if !goes[p.ID] && goes[p.Range] {
			out[p.Range] = p.ID
		}
	}
	for _, f := range l.parcel.Facts {
		if c := class[store.Str(f, "object_id")]; goes[c] && !going(f) && out[c] == "" {
			out[c] = store.Str(f, "property_id")
		}
	}
	return out
}

// count fills the lists and numbers of a plan.
func (p *SplitPlan) count(class map[string]string) {
	o, n := p.load.o, map[string]int{}
	for _, e := range p.load.parcel.Entities {
		c := class[store.Str(e, "id")]
		n[c]++
		if p.cut.Goes[c] {
			p.Entities++
		}
	}
	for _, f := range p.load.parcel.Facts {
		n[store.Str(f, "property_id")]++
	}
	p.Facts = len(p.load.parcel.Facts)
	if p.load.docs != nil {
		p.Documents = p.load.docs.Len()
	}
	add := func(id, kind, label, of string) {
		if by, stays := p.keeps[id]; stays {
			p.Both = append(p.Both, Stays{ID: id, Kind: kind, Label: label,
				Why: "“" + p.whole.LabelOf(by) + "” still points to it here."})
		}
		if p.cut.Goes[id] {
			p.Goes = append(p.Goes, Portion{ID: id, Kind: kind, Label: label, Of: of, Count: n[id]})
		} else {
			p.Both = append(p.Both, Stays{ID: id, Kind: kind, Label: label, Why: "The part refers to it."})
		}
	}
	for _, c := range o.ActiveClasses() {
		add(c.ID, "class", c.Label, o.LabelOf(basic.Deref(c.Parent)))
	}
	for _, x := range o.ActiveProperties("") {
		add(x.ID, "property", x.Label, o.LabelOf(x.Domain)+" → "+o.LabelOf(x.Range))
	}
}

// same tells whether two plans move the same things.
func (p *SplitPlan) same(q *SplitPlan) bool {
	a, b := p.load.parcel, q.load.parcel
	return p.whole.VersionString() == q.whole.VersionString() && len(a.Entities) == len(b.Entities) &&
		len(a.Facts) == len(b.Facts) && len(a.Evidence) == len(b.Evidence)
}

// SplitDone says what a split did.
type SplitDone struct {
	Namespace namespaces.Namespace `json:"namespace"`
	Copied    *Merged              `json:"copied"`
	Plan      *SplitPlan           `json:"plan"`
	// ChangesetID is the change here that took the part away, empty when it stayed.
	ChangesetID string `json:"changeset_id"`
	Version     string `json:"version"`
}

// SplitOntology moves some classes, everything below them and all that is known about their entities into a new
// namespace. The new one gets the settings and the roles of this one. It is filled first, and only then does the part
// leave here, so that nothing is ever in neither.
func (d *Domains) SplitOntology(ctx context.Context, s Splitting) (_ *SplitDone, err error) {
	ctx, done := telemetry.Work(ctx, "core", "split_ontology")
	defer func() { done(err) }()
	p, err := d.PlanOntologySplit(ctx, s.Classes)
	if err != nil {
		return nil, err
	}
	from := scope.Of(ctx)
	to := scope.Scope{Tenant: from.Tenant, Namespace: strings.ToLower(strings.TrimSpace(s.Into))}
	if err := mayMake(ctx, to); err != nil {
		return nil, err
	}
	out := &SplitDone{Plan: p}
	out.Namespace, err = d.Namespaces.Make(ctx, to, s.Title, s.By, func(ctx context.Context) error {
		if err := d.likeBefore(ctx, from, to); err != nil {
			return err
		}
		sts, err := d.movable(ctx, to)
		if err != nil {
			return err
		}
		if err := within(ctx, sts, (*store.Store).InTx, func(ctx context.Context) error {
			out.Copied, err = d.unload(FollowLater(ctx), p.load, nil, s.By)
			return err
		}); err != nil || s.Keep {
			return err
		}
		return d.leave(scope.With(ctx, from), p, to.Namespace, s, out)
	})
	if err != nil {
		return nil, err
	}
	d.DocumentsChanged(ctx, to)
	return out, d.filled(ctx, to)
}

// likeBefore gives a new namespace the settings and the roles of another one.
func (d *Domains) likeBefore(ctx context.Context, from, to scope.Scope) error {
	if _, err := d.Settings.Store.Clone(ctx, from, to, time.Now()); err != nil {
		return err
	}
	_, err := d.Access.CopyNamespace(ctx, from.Tenant, from.Namespace, to.Namespace)
	return err
}

// leave takes the part away from here, now that another namespace has it: its facts are taken back, its entities set
// aside, and its classes and properties retired, but for the classes that something here still points to. When
// somebody added to the part since it was copied, it stays.
func (d *Domains) leave(ctx context.Context, p *SplitPlan, to string, s Splitting, out *SplitDone) error {
	var ops, classes []registry.Op
	for _, x := range p.Goes {
		op := registry.Op{"op": "deprecate", "target": x.ID, "moved_to": to}
		if _, stays := p.keeps[x.ID]; x.Kind == "property" {
			ops = append(ops, op)
		} else if !stays {
			classes = append(classes, op)
		}
	}
	return d.Together(ctx, func(ctx context.Context) error {
		now, err := d.PlanOntologySplit(ctx, s.Classes)
		if err != nil {
			return err
		}
		if !now.same(p) {
			return fault.Conflict("the part changed while it was copied, so nothing was moved. Try again")
		}
		r, err := d.ReviewIn(ctx)
		if err != nil {
			return err
		}
		edited, err := r.HumanOps(ctx, append(ops, classes...), s.By, "Split off into the namespace "+to)
		if err != nil {
			return err
		}
		if len(edited.Failed) > 0 {
			return fault.Conflict("the part cannot leave: %s", edited.Failed[0].Error)
		}
		out.ChangesetID, out.Version = edited.ChangesetID, edited.Version
		return nil
	})
}

// What hangs on a class or property outside the graph. Whoever is about to retire, merge or split one sees it first.

// Use is something outside the graph that names a class or property. Count is how many there are, for what is counted
// and not named.
type Use struct {
	Kind  string `json:"kind"` // automation, records, statement, watch, test or leaving
	ID    string `json:"id"`
	Label string `json:"label"`
	Count int    `json:"count"`
}

// UsesOf lists what names a class or property: the automations, the kinds of records, the statements of the reasoner,
// the answer tests, how many people watch it, and what is phased out in favor of it.
func (d *Domains) UsesOf(ctx context.Context, o *registry.Ontology, id string) ([]Use, error) {
	out := []Use{}
	for _, c := range o.ClassList() {
		if l := o.Leaving(c.ID); l != nil && o.Resolve(l.Use) == id {
			out = append(out, Use{Kind: "leaving", ID: c.ID, Label: c.Label, Count: 1})
		}
	}
	for _, p := range o.PropertyList() {
		if l := o.Leaving(p.ID); l != nil && o.Resolve(l.Use) == id {
			out = append(out, Use{Kind: "leaving", ID: p.ID, Label: p.Label, Count: 1})
		}
	}
	for _, find := range []func(context.Context, *registry.Ontology, string) ([]Use, error){d.automationsOn,
		d.kindsOn, d.statementsOn, d.testsOn, d.watchesOn} {
		us, err := find(ctx, o, id)
		if err != nil {
			return nil, err
		}
		out = append(out, us...)
	}
	return out, nil
}

// automationsOn are the automations that wait for a class or property, or read one in a step.
func (d *Domains) automationsOn(ctx context.Context, _ *registry.Ontology, id string) ([]Use, error) {
	r, err := d.Rules.For(ctx, scope.Of(ctx))
	if err != nil {
		return nil, err
	}
	rows, err := r.List(ctx)
	if err != nil {
		return nil, err
	}
	var out []Use
	for _, x := range rows {
		if names(basic.Object(x.Form), id) || names(basic.Object(x.Draft), id) {
			out = append(out, Use{Kind: "automation", ID: x.ID, Label: x.Title, Count: 1})
		}
	}
	return out, nil
}

// names tells whether a JSON value holds an id, alone or as a step of a path such as facts.ownedBy.
func names(v any, id string) bool {
	switch x := v.(type) {
	case string:
		return x == id || !strings.Contains(x, " ") && slices.Contains(strings.FieldsFunc(x, func(r rune) bool {
			return strings.ContainsRune(".{}", r)
		}), id)
	case []any:
		return slices.ContainsFunc(x, func(e any) bool { return names(e, id) })
	case map[string]any:
		for _, e := range x {
			if names(e, id) {
				return true
			}
		}
	}
	return false
}

// kindsOn are the kinds of records that become things of a class or facts of a property. They name both in words.
func (d *Domains) kindsOn(ctx context.Context, o *registry.Ontology, id string) ([]Use, error) {
	got, err := d.Records.Kinds(ctx, scope.Of(ctx))
	if err != nil {
		return nil, err
	}
	_, isClass := o.Classes[id]
	is := func(name string) bool {
		if isClass {
			c := o.FindClass(name)
			return c != nil && c.ID == id
		}
		p := o.FindProperty(name, "")
		return p != nil && p.ID == id
	}
	var out []Use
	for _, k := range got.GetKinds() {
		uses := isClass && is(k.GetName())
		for _, r := range k.GetRules() {
			fact := r.GetGoes() == recordsv1.Goes_GOES_FACT
			uses = uses || r.GetName() != "" && fact != isClass && is(r.GetName())
		}
		if k.GetActive() && uses {
			out = append(out, Use{Kind: "records", ID: k.GetId(), Label: k.GetName(), Count: int(k.GetRecords())})
		}
	}
	return out, nil
}

// statementsOn are the statements that somebody added to the reasoner about a class or property.
func (d *Domains) statementsOn(ctx context.Context, _ *registry.Ontology, id string) ([]Use, error) {
	got, err := d.Reasoner.ListStatements(ctx, &reasonerv1.ListStatementsRequest{About: id,
		Scope: &commonv1.Scope{Tenant: scope.Of(ctx).Tenant, Namespace: scope.Of(ctx).Namespace}})
	if err != nil {
		return nil, err
	}
	var out []Use
	for _, st := range got.GetStatements() {
		out = append(out, Use{Kind: "statement", ID: st.GetId(), Label: st.GetText(), Count: 1})
	}
	return out, nil
}

// testsOn are the sets of answer tests with a question whose answer has to cite a fact of a property. They name it in
// words.
func (d *Domains) testsOn(ctx context.Context, o *registry.Ontology, id string) ([]Use, error) {
	p := o.Properties[id]
	if p == nil {
		return nil, nil
	}
	sets, err := d.Tests.Datasets(ctx, scope.Of(ctx))
	if err != nil {
		return nil, err
	}
	var out []Use
	for _, s := range sets {
		qs, _, err := d.Tests.Questions(ctx, scope.Of(ctx).Tenant, s.GetId())
		if err != nil {
			return nil, err
		}
		n := 0
		for _, q := range qs {
			if slices.ContainsFunc(q.GetChecks().GetFacts(), func(f *testsv1.Fact) bool {
				return textutil.NormLabel(f.GetProperty()) == textutil.NormLabel(p.Label)
			}) {
				n++
			}
		}
		if n > 0 {
			out = append(out, Use{Kind: "test", ID: s.GetId(), Label: s.GetName(), Count: n})
		}
	}
	return out, nil
}

// watchesOn counts who watches a class or property. It does not say who.
func (d *Domains) watchesOn(ctx context.Context, _ *registry.Ontology, id string) ([]Use, error) {
	a, err := d.Alerts.For(ctx, scope.Of(ctx))
	if err != nil {
		return nil, err
	}
	rows, err := a.Store().Rows(ctx, alerts.Watches, store.Query{Cols: []string{"target_id", "properties"}})
	if err != nil {
		return nil, err
	}
	n := 0
	for _, w := range rows {
		if store.Str(w, "target_id") == id || slices.Contains(store.Strings(w, "properties"), id) {
			n++
		}
	}
	if n == 0 {
		return nil, nil
	}
	return []Use{{Kind: "watch", ID: id, Count: n}}, nil
}
