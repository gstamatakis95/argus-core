// Samples holds the sample datasets a person can load to look around, and loads them. A sample is a file with
// an ontology, a list of published documents with the facts written down for each, and a tour. Loading takes the
// documents in the order of their days, through the same steps as any other source and never with a model.

package core

import (
	"bytes"
	"cmp"
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	answertestsv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/answertests/v1"
	clustersv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/clusters/v1"
	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	livedocsv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/livedocs/v1"
	reasonerv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/reasoner/v1"
	recordsv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/records/v1"
	settingsv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/settings/v1"
	taxonomiesv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/taxonomies/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/answers/answertests"
	"github.com/gstamatakis95/argus-knowledge-base/internal/answers/livedocs"
	"github.com/gstamatakis95/argus-knowledge-base/internal/automation/alerts"
	"github.com/gstamatakis95/argus-knowledge-base/internal/automation/rules"
	"github.com/gstamatakis95/argus-knowledge-base/internal/documents/clusters"
	"github.com/gstamatakis95/argus-knowledge-base/internal/documents/ingest"
	"github.com/gstamatakis95/argus-knowledge-base/internal/documents/records"
	"github.com/gstamatakis95/argus-knowledge-base/internal/documents/taxonomies"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/docs"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/flow"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	kset "github.com/gstamatakis95/argus-knowledge-base/internal/kit/settings"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge/extraction"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge/review"
	"github.com/gstamatakis95/argus-knowledge-base/internal/namespaces"
	"github.com/gstamatakis95/argus-knowledge-base/internal/ontology/reasoner"
	"github.com/gstamatakis95/argus-knowledge-base/internal/ontology/registry"
	"github.com/gstamatakis95/argus-knowledge-base/internal/people"
	"github.com/gstamatakis95/argus-knowledge-base/ports/documents"
)

//go:embed data
var files embed.FS

// SampleClass is one class of a sample's ontology. Fixed are the names on its list, when agents may not add to it.
type SampleClass struct {
	ID         string   `yaml:"id"`
	Label      string   `yaml:"label"`
	Parent     string   `yaml:"parent"`
	Definition string   `yaml:"definition"`
	Aliases    []string `yaml:"aliases"`
	Fixed      []string `yaml:"fixed"`
}

// SampleProperty is one relation or attribute of a sample's ontology. A relation has a range, an attribute a datatype.
type SampleProperty struct {
	ID          string   `yaml:"id"`
	Label       string   `yaml:"label"`
	Domain      string   `yaml:"domain"`
	Range       string   `yaml:"range"`
	Datatype    string   `yaml:"datatype"`
	Cardinality string   `yaml:"cardinality"`
	Definition  string   `yaml:"definition"`
	Aliases     []string `yaml:"aliases"`
}

// SampleOntology is what a sample's facts are read against. Parents come before their children.
type SampleOntology struct {
	Classes    []SampleClass    `yaml:"classes"`
	Relations  []SampleProperty `yaml:"relations"`
	Attributes []SampleProperty `yaml:"attributes"`
	Disjoint   [][2]string      `yaml:"disjoint"`
	Later      []SampleChange   `yaml:"later"`
}

// SampleChange is a change that a person makes to the ontology once the documents are read.
type SampleChange struct {
	Why string         `yaml:"why"`
	Op  map[string]any `yaml:"op"`
}

// SampleFact is one thing that a document says. Says is the id of a property, What the thing or value it leads to,
// and Quote
// the words that say it. From and To are for a fact whose days the text gives. Any other holds from the day of the
// document.
type SampleFact struct {
	About string `yaml:"about"`
	Says  string `yaml:"says"`
	What  string `yaml:"what"`
	Quote string `yaml:"quote"`
	From  string `yaml:"from"`
	To    string `yaml:"to"`
}

// SampleSource is one published document. Its id starts with the day it came out, and names the file its text is
// in. Seen is
// the day its text became what it is here, for one that the publisher changed later.
type SampleSource struct {
	ID    string       `yaml:"id"`
	Seen  string       `yaml:"seen"`
	Title string       `yaml:"title"`
	URL   string       `yaml:"url"`
	Facts []SampleFact `yaml:"facts"`

	Text  string    `yaml:"-"`
	Day   time.Time `yaml:"-"`
	Known time.Time `yaml:"-"`
}

// SampleWatches are the things that whoever loads the sample watches, and since when.
type SampleWatches struct {
	Since string   `yaml:"since"`
	Names []string `yaml:"names"`

	Day time.Time `yaml:"-"`
}

// SampleTarget is a screen that a step opens, with what follows it in the address. Things are the names of what it is
// opened on, since their ids are new each time a sample is loaded. LookAt is the label of the part to scroll to.
type SampleTarget struct {
	View   string            `yaml:"view" json:"view"`
	Things []string          `yaml:"things" json:"things,omitempty"`
	Query  map[string]string `yaml:"query" json:"query,omitempty"`
	LookAt string            `yaml:"look_at" json:"look_at,omitempty"`
}

// SampleStep is one stop of the tour: a question to ask or a place to open. Part is the heading it is under, and
// Shows the features it shows, both as the guide to every feature calls them. The highlights are the short tour.
type SampleStep struct {
	Part      string        `yaml:"part" json:"part"`
	Title     string        `yaml:"title" json:"title"`
	Text      string        `yaml:"text" json:"text"`
	Ask       string        `yaml:"ask" json:"ask,omitempty"`
	Open      *SampleTarget `yaml:"open" json:"open,omitempty"`
	Highlight bool          `yaml:"highlight" json:"highlight,omitempty"`

	Shows []string `yaml:"shows" json:"-"`
}

// Sample is one dataset. Things are the names its documents use, by the class each is of. Elsewhere are the features
// that it cannot show, each with the reason.
type Sample struct {
	ID       string              `yaml:"id"`
	Edition  int                 `yaml:"edition"`
	Title    string              `yaml:"title"`
	Summary  string              `yaml:"summary"`
	About    string              `yaml:"about"`
	Ontology SampleOntology      `yaml:"ontology"`
	Things   map[string][]string `yaml:"things"`
	Sources  []SampleSource      `yaml:"sources"`
	Watches  SampleWatches       `yaml:"watches"`
	Tour     []SampleStep        `yaml:"tour"`
	Works    `yaml:",inline"`

	Elsewhere map[string]string `yaml:"elsewhere"`
}

// catalogue is every sample by id, read once when the process starts.
var catalogue = readAll()

// readAll reads the embedded files. They are part of the binary, so one that cannot be read is a mistake in the code.
func readAll() []*Sample {
	names, err := fs.Glob(files, "data/*.yaml")
	if err != nil {
		panic(err)
	}
	var out []*Sample
	for _, name := range names {
		s, err := read(name)
		if err != nil {
			panic(fmt.Errorf("sample %s: %w", name, err))
		}
		out = append(out, s)
	}
	return out
}

// read reads one file and the texts of its sources, which are in the folder of the sample's id.
func read(name string) (*Sample, error) {
	b, err := files.ReadFile(name)
	if err != nil {
		return nil, err
	}
	s := &Sample{}
	d := yaml.NewDecoder(bytes.NewReader(b))
	d.KnownFields(true)
	if err := d.Decode(s); err != nil {
		return nil, err
	}
	for i := range s.Sources {
		if err := s.Sources[i].open(s.ID); err != nil {
			return nil, err
		}
	}
	if err := s.open(s.ID); err != nil {
		return nil, err
	}
	s.Watches.Day, err = time.Parse(time.DateOnly, s.Watches.Since)
	return s, err
}

// open reads the text of a source and its days.
func (x *SampleSource) open(folder string) error {
	b, err := files.ReadFile("data/" + folder + "/" + x.ID + ".txt")
	if err != nil {
		return err
	}
	x.Text = string(b)
	if x.Day, err = time.Parse(time.DateOnly, x.ID[:min(len(x.ID), len(time.DateOnly))]); err != nil {
		return err
	}
	x.Known = x.Day
	if x.Seen != "" {
		x.Known, err = time.Parse(time.DateOnly, x.Seen)
	}
	return err
}

// Samples lists the samples.
func Samples() []*Sample {
	return slices.Clone(catalogue)
}

// FindSample finds a sample, nil when there is none of that id.
func FindSample(id string) *Sample {
	i := slices.IndexFunc(catalogue, func(s *Sample) bool { return s.ID == id })
	if i < 0 {
		return nil
	}
	return catalogue[i]
}

// Loading a sample: its documents are replayed day by day, each recorded as known from the morning after, so that the
// namespace has a past to go back to.

// SampleAuthor is who the replay writes as.
const SampleAuthor = "sample"

// SampleLoader fills a namespace with a sample through the domains.
type SampleLoader struct {
	Settings   *namespaces.Settings
	Registry   *store.Store
	Ingest     *ingest.Ingest
	Knowledge  *knowledge.Knowledge
	Extraction *extraction.Service
	Alerts     *alerts.Alerts
	Docs       docs.Reader
	Review     *review.Review
	Access     *people.Service
	Records    *records.Service
	Clusters   *clusters.Service
	Taxonomies *taxonomies.Service
	LiveDocs   *livedocs.Service
	Reasoner   *reasoner.Service
	Rules      *rules.Rules
	Tests      *answertests.Service
}

// replay is one loading: the domains bound to the namespace, and who asked.
type replay struct {
	*SampleLoader
	s    *Sample
	sc   scope.Scope
	docs map[string]string // the source of each document
	by   string
	last time.Time
	reg  *registry.Store
	in   *ingest.Ingest
	k    *knowledge.Knowledge
	al   *alerts.Alerts
}

// Load fills an empty scope with a sample. Models stay off in the namespace until a person turns them on in its
// settings. by gets the sample's alerts.
func (l *SampleLoader) Load(ctx context.Context, sc scope.Scope, id, by string) error {
	s := FindSample(id)
	if s == nil {
		return fmt.Errorf("there is no sample %q", id)
	}
	off := true
	quiet := &settingsv1.Settings{Llm: &settingsv1.LLM{Off: &off}, Guidance: s.Guidance.New()}
	if _, err := l.Settings.Store.Save(ctx, sc, quiet, true, &commonv1.Author{
		Kind: commonv1.AuthorKind_AUTHOR_KIND_IMPORT, Id: SampleAuthor}); err != nil {
		return err
	}
	l.Settings.Resolver.Forget(sc)
	ctx = kset.WithOverrides(scope.With(ctx, sc), quiet)
	r, err := l.bind(ctx, sc)
	if err != nil {
		return err
	}
	r.s, r.by = s, by
	if err := r.run(ctx); err != nil {
		return fmt.Errorf("sample %s: %w", id, err)
	}
	if err := r.setUp(ctx); err != nil {
		return fmt.Errorf("sample %s: %w", id, err)
	}
	return nil
}

// bind binds the domains to a scope.
func (l *SampleLoader) bind(ctx context.Context, sc scope.Scope) (*replay, error) {
	r := &replay{SampleLoader: l, sc: sc, docs: map[string]string{}}
	st, err := l.Registry.For(ctx, sc)
	if err != nil {
		return nil, err
	}
	r.reg = registry.NewStore(st)
	if r.in, err = l.Ingest.For(ctx, sc); err != nil {
		return nil, err
	}
	if r.k, err = l.Knowledge.For(ctx, sc); err != nil {
		return nil, err
	}
	r.al, err = l.Alerts.For(ctx, sc)
	return r, err
}

// event is something that happens on a day.
type event struct {
	day time.Time
	do  func(ctx context.Context) error
}

// run replays the sample.
func (r *replay) run(ctx context.Context) error {
	events := []event{{r.s.Watches.Day, r.watch}}
	for _, x := range r.s.Sources {
		events = append(events, event{x.Known, func(ctx context.Context) error { return r.read(ctx, x) }})
	}
	slices.SortStableFunc(events, func(a, b event) int { return a.day.Compare(b.day) })
	if err := r.ontology(r.known(ctx, events[0].day.AddDate(0, 0, -1))); err != nil {
		return err
	}
	for _, e := range events {
		if err := e.do(r.known(ctx, e.day)); err != nil {
			return err
		}
	}
	for _, c := range r.s.Ontology.Later {
		at := r.known(ctx, events[len(events)-1].day)
		o, err := r.reg.Ontology(at, "")
		if err != nil {
			return err
		}
		if err := r.change(at, []registry.Op{basic.Object(c.Op)}, o.VersionString(), c.Why); err != nil {
			return err
		}
	}
	return r.news(ctx)
}

// known is a context whose writes are recorded on the morning after a day, and later than any write before it.
func (r *replay) known(ctx context.Context, day time.Time) context.Context {
	at := day.AddDate(0, 0, 1).Add(9 * time.Hour)
	if !at.After(r.last) {
		at = r.last.Add(time.Minute)
	}
	r.last = at
	return store.Backdated(ctx, SampleAuthor, bitemporal.Micros(at))
}

// ontology writes the classes and properties.
func (r *replay) ontology(ctx context.Context) error {
	var ops []registry.Op
	for _, c := range r.s.Ontology.Classes {
		op := registry.Op{"op": "add_class", "id": c.ID, "label": c.Label, "definition": c.Definition,
			"aliases": basic.Anys(c.Aliases), "parent": nil}
		if c.Parent != "" {
			op["parent"] = c.Parent
		}
		ops = append(ops, op)
		if len(c.Fixed) > 0 {
			ops = append(ops, registry.Op{"op": "set_fixed", "target": c.ID, "value": true})
		}
	}
	for _, p := range r.s.Ontology.Relations {
		ops = append(ops, property(p, "object", p.Range, p.Cardinality))
	}
	for _, p := range r.s.Ontology.Attributes {
		ops = append(ops, property(p, "data", p.Datatype, "one"))
	}
	for _, d := range r.s.Ontology.Disjoint {
		ops = append(ops, registry.Op{"op": "set_disjoint", "a": d[0], "b": d[1], "value": true})
	}
	return cmp.Or(r.change(ctx, ops, "0.0.0", "The ontology of the sample"), r.lists(ctx))
}

// change applies ops to a version of the ontology as one change set.
func (r *replay) change(ctx context.Context, ops []registry.Op, base, why string) error {
	cs, err := r.reg.St.Insert(ctx, registry.ChangeSets, store.Row{"status": "accepted", "kind": "seed",
		"author": SampleAuthor, "base_version": base, "rationale": why})
	if err != nil {
		return err
	}
	_, failed, _, err := r.reg.ApplyOps(ctx, ops, "seed", SampleAuthor, cs)
	if err == nil && len(failed) > 0 {
		err = fmt.Errorf("the ontology did not apply: %v", failed)
	}
	return err
}

// lists fills the fixed lists, before any document is read.
func (r *replay) lists(ctx context.Context) error {
	for _, c := range r.s.Ontology.Classes {
		for _, name := range c.Fixed {
			if _, err := r.k.AddEntity(ctx, knowledge.NewEntity{ClassID: c.ID, Name: name, Origin: "human",
				Author: SampleAuthor}); err != nil {
				return err
			}
		}
	}
	return nil
}

// property is the op that adds a property.
func property(p SampleProperty, kind, over, cardinality string) registry.Op {
	return registry.Op{"op": "add_property", "id": p.ID, "kind": kind, "label": p.Label, "domain": p.Domain,
		"range": over, "cardinality": cardinality, "definition": p.Definition, "aliases": basic.Anys(p.Aliases)}
}

// read stores a source and the facts written down for it.
func (r *replay) read(ctx context.Context, x SampleSource) error {
	raw, err := ingest.Bytes(ctx, x.ID+".txt", []byte(x.Text), x.URL)
	if err != nil {
		return err
	}
	raw.Title, raw.Meta["date"] = x.Title, x.Day.Format(time.DateOnly)
	id, err := r.in.Ingest(ctx, raw)
	if err != nil {
		return err
	}
	got, err := r.Extraction.Run(ctx, nil, "population", []string{id}, &extraction.RunParams{Author: SampleAuthor,
		Kept: r.s.kept(x)})
	if err == nil && store.Str(got, "status") != "done" {
		err = errors.New(store.Str(got, "error"))
	}
	if err != nil {
		return fmt.Errorf("source %s: %w", x.ID, err)
	}
	r.docs[id] = x.ID
	return nil
}

// kept is what was written down about a source, in the words of the ontology.
func (s *Sample) kept(x SampleSource) *extraction.Kept {
	out := &extraction.Kept{Names: map[string]string{}}
	for _, c := range s.Ontology.Classes {
		for _, name := range s.Things[c.ID] {
			out.Names[name] = c.Label
		}
	}
	labels := map[string]string{}
	for _, p := range slices.Concat(s.Ontology.Relations, s.Ontology.Attributes) {
		labels[p.ID] = p.Label
	}
	for _, f := range x.Facts {
		raw := extraction.RawFact{Subject: f.About, SubjectType: out.Names[f.About], Predicate: labels[f.Says],
			Quote: f.Quote, Status: "asserted", Confidence: 0.99, TimeRead: "none", ValidFrom: f.From, ValidTo: f.To}
		if f.From != "" || f.To != "" {
			raw.TimeRead = "read"
		}
		if label := out.Names[f.What]; label != "" {
			raw.Object, raw.HasObject, raw.ObjectType = f.What, true, label
		} else {
			raw.Value, raw.HasValue, raw.Datatype = f.What, true, "string"
		}
		out.Facts = append(out.Facts, raw)
	}
	return out
}

// entity finds an active entity by name.
func (r *replay) entity(ctx context.Context, name string) (string, error) {
	rows, err := r.k.Store().Rows(ctx, knowledge.Entities, store.Query{Where: expr.Eq("status", "active")})
	if err != nil {
		return "", err
	}
	for _, e := range rows {
		if strings.EqualFold(store.Str(e, "name"), name) {
			return store.Str(e, "id"), nil
		}
	}
	return "", fmt.Errorf("nothing was read about %s", name)
}

// watch has the person who loads the sample watch some of it, long enough ago that its later changes became alerts.
func (r *replay) watch(ctx context.Context) error {
	if r.by == "" {
		return nil
	}
	for _, name := range r.s.Watches.Names {
		id, err := r.entity(ctx, name)
		if err != nil {
			return err
		}
		if _, err := r.al.WatchFor(ctx, r.by, alerts.WatchIn{Kind: "entity", ID: id, Scope: "all"}); err != nil {
			return err
		}
	}
	return nil
}

// news raises the alerts about what changed since the watches began, and leaves the bookmark of the next scan at now.
func (r *replay) news(ctx context.Context) error {
	since := bitemporal.Micros(r.s.Watches.Day)
	if _, err := r.al.Scan(ctx, alerts.ScanOptions{Since: since}); err != nil {
		return err
	}
	_, err := r.al.Scan(ctx, alerts.ScanOptions{})
	return err
}

// Setting up what a sample holds besides its documents. It comes last and counts from now, as if a team had begun to
// work with the documents today. Whatever takes long in a used namespace is done here at once, since a sample is small.

// writer is who sets the sample up.
var writer = &commonv1.Author{Kind: commonv1.AuthorKind_AUTHOR_KIND_HUMAN, Id: SampleAuthor}

// setUp does everything. The questions and pages come at the end, since jobs work them out from all the rest.
func (r *replay) setUp(ctx context.Context) error {
	for _, step := range []struct {
		what string
		do   func(ctx context.Context) error
	}{{"files", r.drop}, {"team", r.team}, {"agents", r.agents}, {"statements", r.assert}, {"taxonomy", r.file},
		{"cluster", r.pin}, {"automations", r.automate}, {"pages", r.describe},
		{"tests", r.test}} {
		if err := step.do(ctx); err != nil {
			return fmt.Errorf("%s: %w", step.what, err)
		}
	}
	return nil
}

// drop reads the files as if somebody had dropped them. The records are taken in as documents that nothing is read
// from but the names they say: their fields say the rest, and captions are no sentences for the rules.
func (r *replay) drop(ctx context.Context) error {
	for _, f := range r.s.Files {
		if f.Kind != nil {
			continue
		}
		up, err := r.dropOne(ctx, f)
		if err != nil {
			return err
		}
		if err := r.Extraction.Learn(ctx, *up.DocID); err != nil {
			return err
		}
	}
	for _, f := range r.s.Files {
		if f.Kind == nil {
			continue
		}
		if _, err := r.dropOne(ctx, f); err != nil {
			return err
		}
		if err := r.sort(ctx, f.Kind.New()); err != nil {
			return fmt.Errorf("%s: %w", f.Name, err)
		}
	}
	return nil
}

// dropOne stores one file.
func (r *replay) dropOne(ctx context.Context, f File) (ingest.UploadView, error) {
	up, err := r.in.Read(ctx, ingest.Drop{Name: f.Name, Data: f.Data, By: SampleAuthor})
	if err == nil && (up.Status != "done" || f.Kind == nil && up.DocID == nil) {
		why := "it holds nothing"
		if up.Error != nil {
			why = *up.Error
		}
		err = fmt.Errorf("%s was not read: %s", f.Name, why)
	}
	return up, err
}

// sort marks the records of the last file as read, and has their fields written to the graph.
func (r *replay) sort(ctx context.Context, want *recordsv1.Kind) error {
	docs, err := r.Docs.List(ctx, documents.Query{Current: true})
	if err != nil {
		return err
	}
	var ids []string
	for _, d := range docs {
		if r.docs[d.ID] == "" {
			ids = append(ids, d.ID)
		}
	}
	got, err := r.Extraction.Run(ctx, nil, "population", ids, &extraction.RunParams{Author: SampleAuthor,
		Kept: r.s.kept(SampleSource{})})
	if err != nil {
		return err
	}
	if store.Str(got, "status") != "done" {
		return fmt.Errorf("the records were not read: %s", store.Str(got, "error"))
	}
	return r.write(ctx, want)
}

// write sets the kind of the records, and writes their fields to the graph.
func (r *replay) write(ctx context.Context, want *recordsv1.Kind) error {
	if _, err := r.Records.CatchUp(ctx, r.sc, time.Time{}); err != nil {
		return err
	}
	have, err := r.Records.Kinds(ctx, r.sc)
	if err != nil {
		return err
	}
	at := slices.IndexFunc(have.Kinds, func(k *recordsv1.Kind) bool { return k.Author.GetId() != SampleAuthor })
	if at < 0 {
		return errors.New("its records are of no kind")
	}
	m := &recordsv1.Kind{Id: have.Kinds[at].Id, Name: want.Name, NameField: want.NameField, Rules: want.Rules,
		Active: true}
	if _, err := r.Records.Set(ctx, r.sc, &recordsv1.SetKindRequest{Kind: m}, writer); err != nil {
		return err
	}
	_, err = r.Records.CatchUp(ctx, r.sc, time.Time{})
	return err
}

// fact finds the fact that holds or waits and says something about a thing.
func (r *replay) fact(ctx context.Context, x On) (string, error) {
	about, err := r.entity(ctx, x.About)
	if err != nil {
		return "", err
	}
	rows, err := r.k.Store().Rows(ctx, knowledge.Assertions, store.Query{Where: expr.And(
		expr.Eq("subject_id", about), expr.Eq("property_id", x.Says), expr.In("status", "committed", "pending"))})
	if err != nil {
		return "", err
	}
	what, _ := r.entity(ctx, x.What)
	for _, f := range rows {
		if what != "" && store.Str(f, "object_id") == what || what == "" && basic.Show(f["value"]) == x.What {
			return store.Str(f, "id"), nil
		}
	}
	return "", fmt.Errorf("the graph does not say that %s %s %s", x.About, x.Says, x.What)
}

// assert gives the reasoner its statements.
func (r *replay) assert(ctx context.Context) error {
	m := &reasonerv1.AssertRequest{Author: writer}
	for i := range r.s.Statements {
		m.Statements = append(m.Statements, r.s.Statements[i].New())
	}
	if len(m.Statements) == 0 {
		return nil
	}
	got, err := r.Reasoner.Assert(ctx, m)
	if err == nil && !got.Committed {
		err = fmt.Errorf("they contradict: %v", got.Contradictions)
	}
	return err
}

// file makes the taxonomy and files the documents under it.
func (r *replay) file(ctx context.Context) error {
	t := r.s.Taxonomy
	if t.Name == "" {
		return nil
	}
	if _, err := r.Taxonomies.Create(ctx, r.sc, &taxonomiesv1.CreateTaxonomyRequest{Name: t.Name, Purpose: t.Purpose,
		Depth: t.Depth, Content: t.Tree, Format: taxonomiesv1.Format_FORMAT_CSV}, writer); err != nil {
		return err
	}
	_, err := r.Taxonomies.CatchUp(ctx, r.sc, time.Now().Add(time.Minute))
	return err
}

// pin has the documents grouped for the first time, and keeps the patterns that the named documents follow as one
// cluster in the graph.
func (r *replay) pin(ctx context.Context) error {
	p := r.s.Pinned
	if p.Name == "" {
		return nil
	}
	docs, err := r.Docs.List(ctx, documents.Query{Current: true})
	if err != nil {
		return err
	}
	var ids []string
	for _, d := range docs {
		if strings.Contains(d.Title, p.Titled) {
			ids = append(ids, d.ID)
		}
	}
	view := &clustersv1.View{By: clustersv1.By_BY_WORDS}
	if _, err := r.Clusters.All(ctx, r.sc, view); err != nil {
		return err
	}
	got, err := r.Clusters.Find(ctx, r.sc, &clustersv1.FindClustersRequest{DocumentIds: ids})
	if err != nil {
		return err
	}
	if len(got.Patterns) == 0 {
		return fmt.Errorf("no pattern for the %d documents about %s", len(ids), p.Titled)
	}
	m := &clustersv1.PinClusterRequest{View: view, Id: got.Patterns[0].Id, Name: p.Name, LinkClassId: p.LinkClass}
	for _, x := range got.Patterns[1:] {
		m.WithIds = append(m.WithIds, x.Id)
	}
	_, err = r.Clusters.Pin(ctx, r.sc, m, writer)
	return err
}

// automate writes the rules. A live one runs for what changes from now on.
func (r *replay) automate(ctx context.Context) error {
	x, err := r.Rules.For(ctx, r.sc)
	if err != nil {
		return err
	}
	for _, a := range r.s.Automations {
		f := a.Rule.New()
		if _, err := x.Save(ctx, SampleAuthor, "", *f, time.Time{}); err != nil {
			return err
		}
		if !a.Live {
			continue
		}
		if _, _, err := x.Publish(ctx, SampleAuthor, f.Name, rules.Publishing{Now: true}); err != nil {
			return err
		}
	}
	return nil
}

// describe describes the live documents, which a job writes.
func (r *replay) describe(ctx context.Context) error {
	for i := range r.s.Pages {
		if _, err := r.LiveDocs.Put(ctx, r.sc, "", r.s.Pages[i].New(), writer); err != nil {
			return err
		}
	}
	return nil
}

// test writes the questions with what is right, and has them asked by jobs.
func (r *replay) test(ctx context.Context) error {
	w := r.s.Tests
	if w.Name == "" {
		return nil
	}
	d, err := r.Tests.PutDataset(ctx, r.sc.Tenant, &answertestsv1.Dataset{Name: w.Name, Description: w.Description,
		OnlyIn: r.sc.Namespace, By: writer})
	if err != nil {
		return err
	}
	qs := make([]*answertestsv1.Question, len(w.Questions))
	for i := range w.Questions {
		qs[i] = w.Questions[i].New()
	}
	if _, err := r.Tests.PutQuestions(ctx, r.sc.Tenant, d.Id, qs, writer); err != nil {
		return err
	}
	_, err = r.Tests.StartRun(ctx, r.sc, &answertestsv1.StartRunRequest{DatasetId: d.Id, Author: writer})
	return err
}

// The made-up team of a sample and what an agent suggests to it. The people have names and roles in the namespace of
// the sample only, nobody can sign in as one, and they leave with it.

// team has the team do its work.
func (r *replay) team(ctx context.Context) error {
	t := r.s.Team
	var made []people.Invented
	for _, p := range t.People {
		made = append(made, people.Invented{Name: p.Name, Role: p.Role})
	}
	if err := r.Access.Invent(ctx, r.sc.Tenant, r.sc.Namespace, made); err != nil {
		return err
	}
	rv, err := r.Review.For(ctx, r.sc)
	if err != nil {
		return err
	}
	for class, who := range t.Owners {
		if err := rv.SetOwner(ctx, class, who, SampleAuthor); err != nil {
			return err
		}
	}
	for _, x := range t.Checked {
		id, err := r.fact(ctx, x.On)
		if err != nil {
			return err
		}
		if _, err := rv.Tag(ctx, "fact", id, "ACCEPTED", x.By); err != nil {
			return err
		}
	}
	if err := r.discuss(ctx, rv, t); err != nil {
		return err
	}
	if err := propose(ctx, rv, t.Proposal); err != nil {
		return err
	}
	if err := r.join(ctx, rv, t.Joined); err != nil {
		return err
	}
	for _, v := range t.Views {
		if _, err := rv.SaveView(ctx, v.Name, v.View, v.Query, true, v.By); err != nil {
			return err
		}
	}
	return nil
}

// join merges classes, and retires the properties of the one that goes when no fact uses them.
func (r *replay) join(ctx context.Context, rv *review.Review, all []Joined) error {
	for _, x := range all {
		o, err := r.reg.Ontology(ctx, "")
		if err != nil {
			return err
		}
		from, into := o.FindClass(x.From), o.FindClass(x.Into)
		if from == nil || into == nil {
			return fmt.Errorf("no class %s or %s to merge", x.From, x.Into)
		}
		ops := []registry.Op{{"op": "merge", "source": from.ID, "target": into.ID}}
		for _, p := range o.ActiveProperties("") {
			if p.Domain != from.ID {
				continue
			}
			n, err := r.k.Store().Count(ctx, knowledge.Assertions, expr.And(
				expr.Eq("property_id", p.ID), expr.In("status", "committed", "pending")))
			if err != nil {
				return err
			}
			if n == 0 {
				ops = append(ops, registry.Op{"op": "deprecate", "target": p.ID})
			}
		}
		if _, err := rv.Edit(ctx, ops, "human", x.By, x.Why); err != nil {
			return err
		}
	}
	return nil
}

// target is the kind and id of what something is about.
func (r *replay) target(ctx context.Context, x On) (kind, id string, err error) {
	switch {
	case x.Class != "":
		return "class", x.Class, nil
	case x.Thing != "":
		id, err = r.entity(ctx, x.Thing)
		return "entity", id, err
	}
	id, err = r.fact(ctx, x)
	return "fact", id, err
}

// discuss hands work over and holds the discussions.
func (r *replay) discuss(ctx context.Context, rv *review.Review, t Team) error {
	for _, x := range t.Assigned {
		kind, id, err := r.target(ctx, x.On)
		if err != nil {
			return err
		}
		if _, err := rv.Assign(ctx, []review.TagTarget{{Kind: kind, ID: id}}, x.To, x.Note, x.By); err != nil {
			return err
		}
	}
	for _, x := range t.Talks {
		kind, id, err := r.target(ctx, x.On)
		if err != nil {
			return err
		}
		if err := talk(ctx, rv, kind, id, x); err != nil {
			return err
		}
	}
	return nil
}

// talk holds one discussion.
func talk(ctx context.Context, rv *review.Review, kind, id string, x Talk) error {
	thread := ""
	for _, l := range x.Lines {
		c, err := rv.Comment(ctx, kind, id, l.Says, thread, l.By)
		if err != nil {
			return err
		}
		if thread == "" {
			thread = store.Str(c, "id")
		}
	}
	if x.Settled == "" {
		return nil
	}
	_, err := rv.Resolve(ctx, thread, true, x.Settled)
	return err
}

// propose puts a change to the vote.
func propose(ctx context.Context, rv *review.Review, x Proposal) error {
	if x.Title == "" {
		return nil
	}
	p, _, err := rv.Propose(ctx, x.Title, x.Why, slices.Clone(x.Ops), x.By)
	if err != nil {
		return err
	}
	id := store.Str(p, "id")
	for _, who := range x.Yes {
		if _, err := rv.Vote(ctx, id, "approve", who); err != nil {
			return err
		}
	}
	return talk(ctx, rv, "proposal", id, Talk{Lines: x.Lines})
}

// agents hands in what agents suggest.
func (r *replay) agents(ctx context.Context) error {
	rv, err := r.Review.For(ctx, r.sc)
	if err != nil {
		return err
	}
	for _, x := range r.s.Agents.Suggested {
		got, err := rv.SuggestFact(ctx, review.FactClaim{Claim: r.claim(x.Claim), Subject: x.Subject,
			Property: x.Property, Object: x.Object})
		if err := samplesWaiting(got, err); err != nil {
			return fmt.Errorf("%s: %w", x.Subject, err)
		}
	}
	for _, x := range r.s.Agents.Wrong {
		id, err := r.fact(ctx, x.On)
		if err != nil {
			return err
		}
		got, err := rv.ReportWrong(ctx, review.WrongClaim{Claim: r.claim(x.Claim), FactID: id, EndedOn: x.Ended})
		if err := samplesWaiting(got, err); err != nil {
			return fmt.Errorf("%s: %w", x.On.About, err)
		}
	}
	return nil
}

// samplesWaiting checks that a suggestion waits for a person.
func samplesWaiting(got *review.Received, err error) error {
	if err == nil && got.Status != "waiting" {
		err = fmt.Errorf("the suggestion is %s: %s", got.Status, got.Note)
	}
	return err
}

// claim is a claim in the words of the review, with the id that its document has here.
func (r *replay) claim(c Claim) review.Claim {
	out := review.Claim{Agent: c.Agent, Why: c.Why, Quote: c.Quote}
	for id, source := range r.docs {
		if source == c.Source {
			out.DocID = id
		}
	}
	return out
}

// What a sample holds besides its documents, so that no screen is empty: files that somebody dropped, a team at work,
// what an agent suggests, and whatever else people set up. Each is written in the words of the domain that takes it.

// asJSON is a value of a sample file that is read by its JSON names, such as a message of the API.
type asJSON[T any] struct{ raw []byte }

// UnmarshalYAML keeps the value. One that is not of the type is refused.
func (x *asJSON[T]) UnmarshalYAML(n *yaml.Node) error {
	var v any
	if err := n.Decode(&v); err != nil {
		return err
	}
	var err error
	if x.raw, err = json.Marshal(v); err != nil {
		return err
	}
	_, err = x.read()
	return err
}

// read reads the value.
func (x *asJSON[T]) read() (*T, error) {
	to := new(T)
	if m, ok := any(to).(proto.Message); ok {
		return to, protojson.Unmarshal(x.raw, m)
	}
	d := json.NewDecoder(bytes.NewReader(x.raw))
	d.DisallowUnknownFields()
	return to, d.Decode(to)
}

// New is a value of its own for whoever writes to it, nil when the sample has none.
func (x *asJSON[T]) New() *T {
	if x == nil || x.raw == nil {
		return nil
	}
	to, _ := x.read()
	return to
}

// Works is all of it.
type Works struct {
	Files       []File                          `yaml:"files"`
	Team        Team                            `yaml:"team"`
	Agents      Agents                          `yaml:"agents"`
	Guidance    asJSON[settingsv1.Guidance]     `yaml:"guidance"`
	Statements  []asJSON[reasonerv1.Statement]  `yaml:"statements"`
	Pages       []asJSON[livedocsv1.Definition] `yaml:"pages"`
	Taxonomy    Taxonomy                        `yaml:"taxonomy"`
	Pinned      Pinned                          `yaml:"pinned"`
	Automations []Automation                    `yaml:"automations"`
	Tests       Tests                           `yaml:"tests"`
}

// File is a file in the folder of the sample that is read as if somebody had dropped it. Kind says what its records
// are, for a file of records.
type File struct {
	Name string                  `yaml:"name"`
	URL  string                  `yaml:"url"`
	Kind *asJSON[recordsv1.Kind] `yaml:"kind"`

	Data []byte `yaml:"-"`
}

// On is what people do something about: a fact, a thing by its name, or a class by its id.
type On struct {
	About string `yaml:"about"`
	Says  string `yaml:"says"`
	What  string `yaml:"what"`
	Thing string `yaml:"thing"`
	Class string `yaml:"class"`
}

// Team is what made-up people have done with the sample.
type Team struct {
	People []struct {
		Name string `yaml:"name"`
		Role string `yaml:"role"`
	} `yaml:"people"`
	Owners  map[string]string `yaml:"owners"` // the person by the class
	Checked []struct {
		On `yaml:",inline"`
		By string `yaml:"by"`
	} `yaml:"checked"`
	Assigned []struct {
		On   On     `yaml:"on"`
		To   string `yaml:"to"`
		By   string `yaml:"by"`
		Note string `yaml:"note"`
	} `yaml:"assigned"`
	Talks    []Talk   `yaml:"talks"`
	Proposal Proposal `yaml:"proposal"`
	Joined   []Joined `yaml:"joined"`
	Views    []struct {
		Name  string         `yaml:"name"`
		View  string         `yaml:"view"`
		Query map[string]any `yaml:"query"`
		By    string         `yaml:"by"`
	} `yaml:"views"`
}

// Joined is a class that somebody merged into another one, both by their labels.
type Joined struct {
	From string `yaml:"from"`
	Into string `yaml:"into"`
	By   string `yaml:"by"`
	Why  string `yaml:"why"`
}

// Line is what somebody says in a discussion.
type Line struct {
	By   string `yaml:"by"`
	Says string `yaml:"says"`
}

// Talk is a discussion. Settled is who closed it, when somebody did.
type Talk struct {
	On      On     `yaml:"on"`
	Settled string `yaml:"settled"`
	Lines   []Line `yaml:"lines"`
}

// Proposal is a change to the ontology that people vote on.
type Proposal struct {
	Title string        `yaml:"title"`
	Why   string        `yaml:"why"`
	By    string        `yaml:"by"`
	Ops   []registry.Op `yaml:"ops"`
	Yes   []string      `yaml:"yes"`
	Lines []Line        `yaml:"lines"`
}

// Claim is what an agent has to say for itself. Source is the id of the document that has the quote.
type Claim struct {
	Agent  string `yaml:"agent"`
	Why    string `yaml:"why"`
	Quote  string `yaml:"quote"`
	Source string `yaml:"source"`
}

// Agents is what agents suggest, for a person to decide.
type Agents struct {
	Suggested []struct {
		Claim    `yaml:",inline"`
		Subject  string `yaml:"subject"`
		Property string `yaml:"property"`
		Object   string `yaml:"object"`
	} `yaml:"suggested"`
	Wrong []struct {
		Claim `yaml:",inline"`
		On    On     `yaml:"on"`
		Ended string `yaml:"ended"`
	} `yaml:"wrong"`
}

// Taxonomy is a tree of subjects, which is in a CSV file in the folder of the sample.
type Taxonomy struct {
	Name    string `yaml:"name"`
	Purpose string `yaml:"purpose"`
	Depth   int32  `yaml:"depth"`
	File    string `yaml:"file"`

	Tree string `yaml:"-"`
}

// Pinned is a cluster that is kept in the graph: the one that most documents with these words in their title are in.
type Pinned struct {
	Titled    string `yaml:"titled"`
	Name      string `yaml:"name"`
	LinkClass string `yaml:"link_class"`
}

// Automation is a rule on changes, a draft unless it is live.
type Automation struct {
	Live bool              `yaml:"live"`
	Rule asJSON[flow.Rule] `yaml:"rule"`
}

// Tests are questions with what is right.
type Tests struct {
	Name        string                           `yaml:"name"`
	Description string                           `yaml:"description"`
	Questions   []asJSON[answertestsv1.Question] `yaml:"questions"`
}

// open reads the files that the rest of the sample names, from its folder.
func (w *Works) open(folder string) error {
	for i := range w.Files {
		var err error
		if w.Files[i].Data, err = files.ReadFile("data/" + folder + "/" + w.Files[i].Name); err != nil {
			return err
		}
	}
	if w.Taxonomy.File == "" {
		return nil
	}
	b, err := files.ReadFile("data/" + folder + "/" + w.Taxonomy.File)
	w.Taxonomy.Tree = string(b)
	return err
}
