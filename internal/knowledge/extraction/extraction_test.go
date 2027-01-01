// Tests of swapping the algorithms of extraction: the service runs the discovery and population its settings name,
// with their parameters, notes them on the run, and refuses a parameter that does not exist.

package extraction

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/types/known/structpb"

	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	extractionv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/extraction/v1"
	gatewayv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/llmgateway/v1"
	settingsv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/settings/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/algo"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db/dbtest"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/docs"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rpc"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	kset "github.com/gstamatakis95/argus-knowledge-base/internal/kit/settings"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/internal/ontology/registry"
	"github.com/gstamatakis95/argus-knowledge-base/ports/documents"
	"github.com/gstamatakis95/argus-knowledge-base/ports/llmgateway"
	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
)

// stubParams are the parameters of the stub population.
type stubParams struct {
	Facts int `json:"facts"`
}

// Run reports facts without reading anything.
func (p stubParams) Run(context.Context, []string, string) (map[string]any, error) {
	return map[string]any{"facts": p.Facts}, nil
}

// Unmapped is empty.
func (stubParams) Unmapped() []store.Row { return nil }

// init registers the stub.
func init() {
	algo.Register(Populations, "test_stub", "", stubParams{Facts: 1},
		func(_ PopulationInput, p stubParams) (Populator, error) { return p, nil })
}

// When type words that name mostly the same things stay two classes.

// verdicts answers every question about two concepts alike and keeps what it was shown.
type verdicts struct {
	*Heuristic
	verdict string
	sure    float64
	shown   [][2]ConceptCard
}

// SameConcept gives the fixed verdict.
func (v *verdicts) SameConcept(_ context.Context, a, b ConceptCard) (string, float64, error) {
	v.shown = append(v.shown, [2]ConceptCard{a, b})
	return v.verdict, v.sure, nil
}

// bodyDocs reads documents from memory by their id. Nothing else of the port is used here.
type bodyDocs struct {
	Docs
	body map[string]string
}

// Document is the document of an id, nil when there is none.
func (m bodyDocs) Document(_ context.Context, id string) (*Document, error) {
	body, ok := m.body[id]
	if !ok {
		return nil, nil
	}
	return &Document{ID: id, Body: body}, nil
}

// byWord answers each question by the labels it shows.
type byWord struct {
	*Heuristic
	answers map[string]string
	sure    map[string]float64
}

// SameConcept gives the answer for the two labels, whichever comes first.
func (w byWord) SameConcept(_ context.Context, a, b ConceptCard) (string, float64, error) {
	k := min(a.Label, b.Label) + "/" + max(a.Label, b.Label)
	return w.answers[k], w.sure[k], nil
}

// handlers is a grouping where "adjuster" and "claims handler" are one already and "agent" names people that only the
// two together cover.
func handlers(be Backend) *wordGroups {
	d := &Discovery{backend: be, types: map[string]*typeObs{}, surface: map[string]*counter[string]{},
		p: DefaultParams()}
	for word, people := range map[string][]string{"adjuster": {"bruno", "farah", "stefan"},
		"claims handler": {"dana", "hannah"}, "agent": {"bruno", "dana", "hannah"},
		"claim": {"c1", "c2", "c3"}} {
		t := d.typesGet(word)
		t.labels.add(word, 1)
		for _, p := range people {
			t.inst[p] = true
			d.surf(p).add(p, 1)
		}
	}
	d.types["adjuster"].definition = "A person who assesses claims."
	d.docs = bodyDocs{body: map[string]string{
		"call": "Good morning.\nBruno is the adjuster on your file.\nHannah will call."}}
	d.types["adjuster"].docs["call"], d.types["adjuster"].docs["gone"] = true, true
	d.types["agent"].docs["call"] = true
	g := &wordGroups{groups: newGroups[string](), d: d, hinted: map[[2]string]bool{}}
	for _, k := range []string{"adjuster", "agent", "claim", "claims handler"} {
		g.add(k)
	}
	g.union("adjuster", "claims handler", false)
	return g
}

// TestOneWordDoesNotJoinTwoKinds has a label that fits adjusters and people alike. It joins the surer one, and the two
// that differ stay apart.
func TestOneWordDoesNotJoinTwoKinds(t *testing.T) {
	be := byWord{NewHeuristic(), map[string]string{"adjuster/agent": "same", "agent/person": "same",
		"adjuster/person": "narrower"}, map[string]float64{"adjuster/agent": 0.7, "agent/person": 0.6,
		"adjuster/person": 0.85}}
	g := handlers(be)
	person := g.d.typesGet("person")
	person.labels.add("person", 1)
	for _, p := range []string{"bruno", "farah", "stefan", "dana", "hannah", "ana", "leo"} {
		person.inst[p] = true
	}
	g.add("person")
	g.d.types["adjuster"].inst["zoe"], g.d.types["adjuster"].inst["max"] = true, true
	person.docs["call"] = true
	if g.joinSharing(context.Background()); !g.same("agent", "adjuster") || g.same("person", "adjuster") {
		t.Errorf("groups %v", g.roots())
	}
}

// TestMadeUpLabelNeedsMore joins no label that no document uses when it covers others as well, whatever the answer.
func TestMadeUpLabelNeedsMore(t *testing.T) {
	be := &verdicts{Heuristic: NewHeuristic(), verdict: "same", sure: 0.9}
	g := handlers(be)
	g.d.types["agent"].inst["policyholder"] = true
	if g.joinSharing(context.Background()); len(be.shown) != 1 || g.same("agent", "adjuster") {
		t.Errorf("groups %v after %d questions", g.roots(), len(be.shown))
	}
}

// Consensus over independent readings: alignment by shared pairs, majority vote,
// pooled label and direction, a subclass kept against a synonym, a stated class kept on one reading.

// tcls is a test class of one reading.
func tcls(label string, inst []string, members []string, stated bool) *cluster {
	if members == nil {
		members = []string{label}
	}
	c := &cluster{key: label, members: members, head: label, label: label, aliases: []string{}, inst: basic.SetOf(inst),
		docs: basic.SetOf([]string{"d1", "d2"}), stated: stated}
	if stated {
		c.definition = label + " def"
	}
	return c
}

// tprop is a test property of one reading.
func tprop(label, domain, rng string, pairs []pair, forms map[string]map[string]float64) *prop {
	p := &prop{kind: "object", label: label, flip: map[string]bool{}, labels: map[string]string{},
		pairs: map[pair]strset{}, docs: basic.SetOf([]string{"d1", "d2"}), sigS: newCounter[string](),
		sigO: newCounter[string](), dtypes: newCounter[string](), forms: map[string]*counter[string]{},
		domain: domain, rng: rng, cardinality: "many", aliases: []string{}}
	for _, m := range basic.SortedKeys(forms) {
		p.members = append(p.members, m)
		p.flip[m], p.labels[m] = false, label
		c := newCounter[string]()
		for _, w := range basic.SortedKeys(forms[m]) {
			c.add(w, forms[m][w])
		}
		p.forms[m] = c
	}
	for _, pr := range pairs {
		p.addPair(pr, strset{"d1": true})
	}
	p.sigS.add(domain, float64(len(pairs)))
	p.sigO.add(rng, float64(len(pairs)))
	p.dtypes.add("string", float64(len(pairs)))
	return p
}

var tpairs = []pair{{"acme", "t1"}, {"acme", "t2"}, {"bolt", "t3"}, {"core", "t4"}}

// reading is one test reading of the corpus.
func reading(word string, nWord float64, other string, nOther float64, reverse bool, extra *prop,
	split bool) *Discovery {
	d := &Discovery{cl: map[string]*cluster{}, parent: map[string]string{}, surface: map[string]*counter[string]{}}
	d.cl["account"] = tcls("account", []string{"acme", "bolt", "core"}, nil, false)
	d.cl["ticket"] = tcls("ticket", []string{"t1", "t2", "t3", "t4"}, nil, false)
	var im []string
	if !split {
		im = []string{"issue", "outage"}
	}
	d.cl["issue"] = tcls("issue", []string{"i1", "i2"}, im, false)
	if split {
		d.cl["outage"] = tcls("outage", []string{"o1", "o2"}, nil, false)
		d.parent["outage"] = "issue"
	}
	if reverse {
		var rp []pair
		for _, p := range tpairs {
			rp = append(rp, pair{p[1], p[0]})
		}
		d.props = []*prop{tprop("opened by", "ticket", "account", rp,
			map[string]map[string]float64{"open by#ticket>account": {"opened by": 6}})}
	} else {
		d.props = []*prop{tprop(word, "account", "ticket", tpairs, map[string]map[string]float64{
			word + "#account>ticket": {word: nWord}, other + "#account>ticket": {other: nOther}})}
	}
	if extra != nil {
		d.props = append(d.props, extra)
	}
	d.clOrder = basic.SortedKeys(d.cl)
	return d
}

// TestMajorityAlignmentLabelAndDirection aligns three wordings in two directions into one property.
func TestMajorityAlignmentLabelAndDirection(t *testing.T) {
	junk := tprop("is a", "account", "ticket", []pair{{"acme", "x1"}, {"bolt", "x2"}, {"core", "x3"}},
		map[string]map[string]float64{"a#account>ticket": {"is a": 3}})
	views := []*Discovery{reading("opened", 9, "raised", 6, false, nil, true),
		reading("raised", 8, "opened", 7, false, junk, true), reading("opened", 5, "raised", 5, true, nil, true)}
	m := mergeViews(views, 0)
	if len(m.props) != 1 {
		t.Fatalf("want one property, got %d", len(m.props))
	}
	p := m.props[0]
	if p.domain != "account" || p.label != "opened" || p.rng != "ticket" || p.readings != 3 {
		t.Fatalf("got %s %s %s %d", p.domain, p.label, p.rng, p.readings)
	}
	if !slices.Contains(p.aliases, "~opened by") || !slices.Contains(p.aliases, "raised") {
		t.Fatalf("aliases %v", p.aliases)
	}
	found := false
	for _, d := range m.report["properties_dropped"].([]any) {
		l, _ := d.(map[string]any)["labels"].([]string)
		found = found || slices.Equal(l, []string{"is a"})
	}
	if !found {
		t.Fatalf("junk not dropped: %v", m.report["properties_dropped"])
	}
}

// TestSubclassBeatsSynonymAndStatedClassNeedsOneReading keeps a distinction one reading makes and a class the
// sources define.
func TestSubclassBeatsSynonymAndStatedClassNeedsOneReading(t *testing.T) {
	views := []*Discovery{reading("opened", 9, "raised", 1, false, nil, true),
		reading("opened", 9, "raised", 1, false, nil, false), reading("opened", 9, "raised", 1, false, nil, false)}
	views[2].cl["party"] = tcls("party", nil, nil, true)
	views[2].clOrder = basic.SortedKeys(views[2].cl)
	m := mergeViews(views, 0)
	if m.parent["outage"] != "issue" {
		t.Fatalf("outage parent %q", m.parent["outage"])
	}
	if c := m.cl["party"]; c == nil || c.readings != 1 {
		t.Fatalf("party %v", c)
	}
	o := SchemaOfViews(views, DefaultParams())
	byLabel := map[string]string{}
	for _, c := range o.ActiveClasses() {
		byLabel[c.Label] = c.ID
	}
	for _, l := range []string{"account", "ticket", "issue", "outage", "party"} {
		if byLabel[l] == "" {
			t.Fatalf("class %s missing: %v", l, byLabel)
		}
	}
	if c := o.Classes[byLabel["outage"]]; c.Parent == nil || *c.Parent != byLabel["issue"] {
		t.Fatal("outage is not under issue")
	}
	ok := false
	for _, p := range o.ActiveProperties("object") {
		ok = ok || (knowledge.PredKey(p.Label) == "open" && p.Domain == byLabel["account"] &&
			p.Range == byLabel["ticket"])
	}
	if !ok {
		t.Fatal("no account open ticket property")
	}
}

// TestLinkNamedColumn makes a relation of a column that holds the names of a class, and leaves plain text alone.
func TestLinkNamedColumn(t *testing.T) {
	column := func(label string, values ...string) *prop {
		p := tprop(label, "agent", "", nil, map[string]map[string]float64{label + "#agent": {label: 6}})
		p.kind = "data"
		for i, v := range values {
			p.addPair(pair{[]string{"ann", "bob", "cid"}[i], v}, strset{"d1": true})
		}
		p.sigS.add("agent", 3)
		p.dtypes.add("string", 3)
		return p
	}
	view := func() *Discovery {
		return &Discovery{surface: map[string]*counter[string]{}, parent: map[string]string{},
			cl: map[string]*cluster{"agent": tcls("agent", []string{"ann", "bob", "cid"}, nil, false),
				"office": tcls("office", []string{"porto", "graz", "leeds"}, nil, false)},
			props: []*prop{column("office", "Porto", "Graz", "Porto"), column("shift", "early", "late", "early")}}
	}
	got := map[string]string{}
	for _, p := range mergeViews([]*Discovery{view(), view(), view()}, 0).props {
		got[p.label] = p.kind + " " + p.rng
	}
	if got["office"] != "object office" || got["shift"] != "data " {
		t.Errorf("got %q", got)
	}
}

// TestFoldKeepsAKind folds a vague class into the parent of the roles that cover it, unless its definition says that it
// is a kind of that parent.
func TestFoldKeepsAKind(t *testing.T) {
	for definition, kept := range map[string]bool{"Somebody we talk to.": false, "A person that we talk to.": true} {
		all := strset{"ann": true, "bob": true, "eve": true, "joe": true}
		m := &merger{report: map[string]any{}, parent: map[string]string{"agent": "person", "customer": "person"},
			cl: map[string]*cluster{
				"person":   {label: "person", inst: strset{}, docs: strset{}},
				"agent":    {label: "agent", inst: strset{"ann": true, "bob": true}, docs: strset{}},
				"customer": {label: "customer", inst: strset{"eve": true, "joe": true}, docs: strset{}},
				"contact":  {label: "contact", inst: all, docs: strset{}, definition: definition}}}
		m.foldGeneric()
		if (m.cl["contact"] != nil) != kept {
			t.Errorf("%q: kept %v, want %v", definition, !kept, kept)
		}
	}
}

// Grounding and citing: the cited context of a table row and a transcript turn, the canonical
// wording of a predicate, and objects referred to without their name.

// TestANumberIsGroundedHoweverItsThousandsAreWritten keeps a value whose quote groups the digits with points or commas,
// and drops one that the quote does not give.
func TestANumberIsGroundedHoweverItsThousandsAreWritten(t *testing.T) {
	for _, c := range []struct {
		quote, value string
		dropped      int
	}{{"Acme zahlt 1.500.000 Euro.", "1500000", 0}, {"Acme pays 1,500,000 euros.", "1500000", 0},
		{"Acme pays 1500000 euros.", "1.500.000", 0}, {"Acme pays 1.5 euros.", "15", 1}} {
		_, dropped := ground(Chunk{Text: c.quote}, &Extraction{Facts: []*RawFact{{Subject: "Acme", Predicate: "pays",
			Value: c.value, Quote: c.quote, End: utf8.RuneCountInString(c.quote)}}})
		if dropped != c.dropped {
			t.Errorf("%s from %q: %d dropped", c.value, c.quote, dropped)
		}
	}
}

// Consolidating more predicates than one request holds.

// fixedCanon consolidates by rule and records how many rows each request had.
type fixedCanon struct {
	Consolidator
	mu    sync.Mutex
	sizes []int
	drop  string
}

// CanonPredicates puts "owns", "has" and the turned "belongs to" together. It says nothing about the wording to drop.
func (c *fixedCanon) CanonPredicates(_ context.Context, ps []PredWording, _ int) (map[string]PredCanon, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.sizes = append(c.sizes, len(ps))
	out := map[string]PredCanon{}
	for _, p := range ps {
		switch p.Label {
		case c.drop:
		case "owns", "has":
			out[p.Key] = PredCanon{Canonical: "owns"}
		case "belongs to":
			out[p.Key] = PredCanon{Canonical: "owns", Inverse: true}
		default:
			out[p.Key] = PredCanon{Canonical: p.Label, SingleValued: true}
		}
	}
	return out, nil
}

// wordings makes n predicates of their own, and three that mean the same but connect types far apart in the list.
func wordings(n int) []PredWording {
	out := []PredWording{{Key: "owns", Label: "owns", N: 5, SubjectType: "account", ObjectType: "plan"},
		{Key: "has", Label: "has", N: 2, SubjectType: "team", ObjectType: "plan"},
		{Key: "belongs", Label: "belongs to", N: 9, SubjectType: "zone", ObjectType: "account"}}
	for i := range n {
		w := fmt.Sprintf("w%03d", i)
		out = append(out, PredWording{Key: w, Label: w, N: 1, SubjectType: "person", ObjectType: "text"})
	}
	return out
}

// TestLongListsAreComparedInTwoRounds joins wordings that were asked about in different batches.
func TestLongListsAreComparedInTwoRounds(t *testing.T) {
	c := &fixedCanon{}
	got := (&Discovery{}).canonLong(context.Background(), c, wordings(2*canonBatch), 0)
	if len(got) != 2*canonBatch+3 {
		t.Fatalf("%d wordings have an answer", len(got))
	}
	for _, n := range c.sizes {
		if n > canonBatch {
			t.Errorf("a request had %d rows", n)
		}
	}
	if got["owns"].Canonical == got["w000"].Canonical || !got["w000"].SingleValued || got["owns"].SingleValued {
		t.Errorf("owns %+v, w000 %+v", got["owns"], got["w000"])
	}
	seen := map[string]bool{}
	for k, pc := range got {
		if strings.HasPrefix(k, "w") && seen[pc.Canonical] {
			t.Fatalf("%s was joined with another wording", k)
		}
		seen[pc.Canonical] = true
	}
}

// TestShortListsAreAskedOnce leaves a list that fits in one request as it is.
func TestShortListsAreAskedOnce(t *testing.T) {
	c := &fixedCanon{drop: "has"}
	got := (&Discovery{}).canonLong(context.Background(), c, wordings(3), 0)
	if _, ok := got["has"]; ok || len(c.sizes) != 1 || c.sizes[0] != 6 || got["owns"].Canonical != "owns" {
		t.Errorf("requests %v, answers %v", c.sizes, got)
	}
}

// Discovery against the first version and on small cases.

// TestAnEditThatClashesWithAPlanGoesToReview proposes a class whose label a planned rename will take.
func TestAnEditThatClashesWithAPlanGoesToReview(t *testing.T) {
	reg, ctx := openRegistry(t), context.Background()
	if _, err := reg.Change(ctx, []registry.Op{{"op": "add_class", "id": "c1", "label": "customer"},
		{"op": "rename", "target": "c1", "label": "patron", "effective": "2099-01-01"}}, "human", "t", ""); err != nil {
		t.Fatal(err)
	}
	o, err := reg.Ontology(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	rv := knowledge.NewMemReview()
	ops := []proposed{{op: registry.Op{"op": "add_class", "id": "c2", "label": "patron"}, confidence: 0.9},
		{op: registry.Op{"op": "add_class", "id": "c3", "label": "harbour"}, confidence: 0.9}}
	res, err := (&proposer{reg: reg, review: rv, autoApply: true}).propose(ctx, o, ops, proposal{author: "agent"})
	if err != nil || fmt.Sprint(res.Stats["applied"]) != "1" {
		t.Fatalf("applied %v: %v", res, err)
	}
	items, err := rv.Items(ctx, "planned_conflict")
	if err != nil || len(items) != 1 {
		t.Fatalf("items %v: %v", items, err)
	}
}

// Tests of which corrections go into the extraction prompt.

// Tests of the seam between the layers: the knowledge layer follows a document store it knows only by its interface.
// Every test runs on a store that can do everything and on one that keeps no feed, revisions or offsets.

// layers is the knowledge layer above a document store in memory.
type layers struct {
	t   *testing.T
	ctx context.Context
	fx  *fixture
	mem *documents.Memory
	s   *Service
	ids map[string]string // the fixture's document ids to the store's
}

// onStores runs a test over both kinds of store.
func onStores(t *testing.T, fn func(*layers)) {
	for name, mem := range map[string]*documents.Memory{"full": documents.NewMemory(),
		"least": documents.NewMemoryWith(documents.Capabilities{})} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, fx := openService(t)
			s.Docs, s.Read = nil, docs.Reader{Store: mem}
			fn(&layers{t: t, ctx: scope.With(context.Background(), scope.Default), fx: fx, mem: mem, s: s,
				ids: map[string]string{}})
		})
	}
}

// input is a fixture document as a dropped file.
func (l *layers) input(id string) documents.Input {
	for _, d := range l.fx.Docs {
		if d.ID != id {
			continue
		}
		date, _ := d.Meta["date"].(string)
		in := documents.Input{SourceRef: d.SourceRef, SourceType: d.SourceType, Title: d.Title, Date: date,
			Body: d.Body, Meta: map[string]any{"date": date, "upload": map[string]any{"name": d.Title}}}
		for _, c := range d.Chunks {
			for _, s := range c.Segments {
				in.Segments = append(in.Segments, documents.Segment{Start: c.Start + s.Start, End: c.Start + s.End,
					Kind: s.Kind, Speaker: deref(s.Speaker), Role: deref(s.Role), Heading: deref(s.Heading)})
			}
		}
		return in
	}
	l.t.Fatalf("no document %s", id)
	return documents.Input{}
}

// put stores fixture documents.
func (l *layers) put(ids ...string) {
	for _, id := range ids {
		l.ids[id] = l.mem.Put(scope.Default, l.input(id))
	}
}

// follow follows the store and returns what waits.
func (l *layers) follow() []string {
	l.t.Helper()
	waiting, err := l.s.Follow(l.ctx)
	if err != nil {
		l.t.Fatal(err)
	}
	return waiting
}

// learn learns from a stored document and returns how it went.
func (l *layers) learn(id string) Progress {
	l.t.Helper()
	if err := l.s.Learn(l.ctx, id); err != nil {
		l.t.Fatal(err)
	}
	return l.progress(id)
}

// progress is how far the reading of a stored document got.
func (l *layers) progress(id string) Progress {
	l.t.Helper()
	ps, err := l.s.Progress(l.ctx, []string{id})
	if err != nil {
		l.t.Fatal(err)
	}
	return ps[id]
}

// seed gives the namespace an ontology, by discovery over the training documents.
func (l *layers) seed() {
	l.t.Helper()
	l.put(l.fx.Train...)
	r, err := l.s.Run(l.ctx, nil, "discovery", l.stored(l.fx.Train), &RunParams{})
	if err != nil || store.Str(r, "status") != "done" {
		l.t.Fatalf("discovery %v %v", r, err)
	}
}

// stored are the store's ids of fixture documents.
func (l *layers) stored(ids []string) []string {
	out := make([]string, len(ids))
	for i, id := range ids {
		out[i] = l.ids[id]
	}
	return out
}

// evidence lists what rests on a stored document.
func (l *layers) evidence(id string) []store.Row {
	l.t.Helper()
	rows, err := l.s.K.Store().Rows(l.ctx, knowledge.Evidence, store.Query{Where: expr.Eq("doc_id", id)})
	if err != nil {
		l.t.Fatal(err)
	}
	return rows
}

// checkQuotes fails unless a document has evidence and every quote stands where the evidence says.
func (l *layers) checkQuotes(id string) {
	l.t.Helper()
	d, err := l.s.Read.Get(l.ctx, id)
	if err != nil {
		l.t.Fatal(err)
	}
	evs := l.evidence(id)
	if len(evs) == 0 {
		l.t.Fatalf("nothing was read from %s", id)
	}
	for _, ev := range evs {
		got := documents.Quote(d.Body, int(store.Int(ev, "start")), int(store.Int(ev, "end")))
		if got != store.Str(ev, "quote") {
			l.t.Fatalf("the evidence points at %q and quotes %q", got, store.Str(ev, "quote"))
		}
	}
}

// TestADroppedDocumentIsFollowedAndLearnedFromOnce follows one new document, reads it and finds nothing to do twice.
func TestADroppedDocumentIsFollowedAndLearnedFromOnce(t *testing.T) {
	onStores(t, func(l *layers) {
		l.seed()
		if n := len(l.follow()); n != len(l.fx.Train) {
			t.Fatalf("%d documents wait, want %d", n, len(l.fx.Train))
		}
		id := l.ids[l.fx.Train[0]]
		if p := l.progress(id); !p.Waiting() {
			t.Fatalf("before %+v", p)
		}
		p := l.learn(id)
		if p.State != "done" || p.Facts == 0 || p.Entities == 0 || p.Unread() {
			t.Fatalf("after %+v", p)
		}
		l.checkQuotes(id)
		checkReading(t, l.s, id)
		other := l.progress(l.ids[l.fx.Train[1]])
		if other.State != "done" || other.Facts == 0 {
			t.Fatalf("a run reads everything that waits: %+v", other)
		}
		runs := l.runs()
		l.put(l.fx.Train[0])
		if waiting := l.follow(); len(waiting) != 0 {
			t.Fatalf("the same text waits again: %v", waiting)
		}
		if l.learn(id); l.runs() != runs {
			t.Fatal("the same text was read twice")
		}
	})
}

// runs counts the runs so far.
func (l *layers) runs() int {
	l.t.Helper()
	n, err := l.s.St.Count(l.ctx, Runs, nil)
	if err != nil {
		l.t.Fatal(err)
	}
	return n
}

// TestADocumentThatWasReadBeforeIsNotReadAgain forgets what is known of a document whose facts are there.
func TestADocumentThatWasReadBeforeIsNotReadAgain(t *testing.T) {
	onStores(t, func(l *layers) {
		l.seed()
		l.follow()
		id := l.ids[l.fx.Train[0]]
		had := l.learn(id)
		if _, err := l.s.St.Delete(l.ctx, docReads, expr.Eq("id", id)); err != nil {
			t.Fatal(err)
		}
		if err := l.s.St.KVSet(l.ctx, cursorKey+l.mem.Name(), nil); err != nil {
			t.Fatal(err)
		}
		if waiting := l.follow(); len(waiting) != 0 {
			t.Fatalf("waiting %v", waiting)
		}
		if p := l.progress(id); p.State != "done" || p.Facts != had.Facts || p.Entities != had.Entities {
			t.Fatalf("%+v, was %+v", p, had)
		}
	})
}

// TestOthersHearOfDeletedAndReturnedDocuments covers who keeps the words of documents elsewhere.
func TestOthersHearOfDeletedAndReturnedDocuments(t *testing.T) {
	onStores(t, func(l *layers) {
		var heard []string
		hear := func(what string) func(context.Context, []string) error {
			return func(_ context.Context, ids []string) error {
				heard = append(heard, what+" "+strings.Join(ids, ","))
				return nil
			}
		}
		l.s.Returned = hear("returned")
		l.s.Gone = func(ctx context.Context, ids []string, purged bool) error {
			if purged {
				t.Error("nothing was purged")
			}
			return hear("gone")(ctx, ids)
		}
		first := l.fx.Train[0]
		l.put(first)
		l.follow()
		id := l.ids[first]
		d, err := l.s.Read.Get(l.ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if err := l.mem.Delete(scope.Default, id, false); err != nil {
			t.Fatal(err)
		}
		l.follow()
		l.mem.Load(scope.Default, []documents.Document{*d}, nil)
		l.follow()
		l.follow()
		if want := []string{"gone " + id, "returned " + id}; !slices.Equal(heard, want) {
			t.Fatalf("heard %v, want %v", heard, want)
		}
	})
}

// TestADeletedDocumentTakesItsFactsWithIt deletes one source of many, and purges another.
func TestADeletedDocumentTakesItsFactsWithIt(t *testing.T) {
	onStores(t, func(l *layers) {
		l.seed()
		l.follow()
		id := l.ids[l.fx.Train[0]]
		l.learn(id)
		had := len(l.evidence(id))
		if err := l.mem.Delete(scope.Default, id, true); err != nil {
			t.Fatal(err)
		}
		if waiting := l.follow(); len(waiting) != 0 || len(l.evidence(id)) != 0 {
			t.Fatalf("waiting %v, %d quotes left", waiting, len(l.evidence(id)))
		}
		got, err := l.s.Settled(l.ctx, id)
		if err != nil || got.Evidence != had || got.FactsRetracted+got.FactsKept == 0 {
			t.Fatalf("settled %+v %v, had %d", got, err, had)
		}
		if l.mem.Capabilities().Feed != (got.PurgedVersions > 0) {
			t.Fatalf("a feed says that the words must go: %+v", got)
		}
		l.follow()
		if again, _ := l.s.Settled(l.ctx, id); again != got {
			t.Fatalf("settled twice: %+v", again)
		}
	})
}

// Tests of the parent that a definition names.

// Test helpers: a registry over a fresh schema, and ops written with labels in place of the ids drawn for them.

// openRegistry makes a registry over a fresh schema.
func openRegistry(t *testing.T) *registry.Store {
	t.Helper()
	d := dbtest.Schema(t, registry.Migrations()...)
	st, err := store.Open(context.Background(), d, scope.Default, registry.Tables()...)
	if err != nil {
		t.Fatal(err)
	}
	return registry.NewStore(st)
}

// labelled writes ops as JSON with every id of an element the ops add replaced by its label.
func labelled(ops []map[string]any) []string {
	names := map[string]string{}
	for _, op := range ops {
		if id, ok := op["id"].(string); ok {
			names[id], _ = op["label"].(string)
		}
	}
	out := make([]string, len(ops))
	for i, op := range ops {
		c := map[string]any{}
		for k, v := range op {
			if s, ok := v.(string); ok && names[s] != "" {
				v = "<" + names[s] + ">"
			}
			c[k] = v
		}
		b, _ := json.Marshal(store.Normalize(c))
		out[i] = string(b)
	}
	return out
}

// Tests of what population does while a document is held: it writes, and never asks a model, because deletions and
// every other writer wait for it.

// heldDocs are documents that say when one is held, and that refuse to be held once for some.
type heldDocs struct {
	*memDocs
	held    atomic.Bool
	refuses map[string]bool
}

// Hold runs write with the flag up, unless the document is one that changed since.
func (d *heldDocs) Hold(ctx context.Context, id, stamp string, write func(ctx context.Context) error) (bool, error) {
	if d.refuses[id] {
		return false, nil
	}
	d.held.Store(true)
	defer d.held.Store(false)
	return d.memDocs.Hold(ctx, id, stamp, write)
}

// watchedBackend is the rule backend that notes each question asked while a document is held.
type watchedBackend struct {
	*Heuristic
	docs             *heldDocs
	verified, groups int
	inside           []string
}

// asked notes a question.
func (b *watchedBackend) asked(what string) {
	if b.docs.held.Load() {
		b.inside = append(b.inside, what)
	}
}

// Extract reads a chunk.
func (b *watchedBackend) Extract(ctx context.Context, ch Chunk, s *SchemaView, about map[string]any) (*Extraction,
	error) {
	b.asked("extract")
	return b.Heuristic.Extract(ctx, ch, s, about)
}

// Verify checks a fact against its quote.
func (b *watchedBackend) Verify(ctx context.Context, f *RawFact, text string) (bool, float64, error) {
	b.asked("verify " + f.Quote)
	b.verified++
	return b.Heuristic.Verify(ctx, f, text)
}

// ClusterEntities takes every name for the same thing.
func (b *watchedBackend) ClusterEntities(_ context.Context, names []string) ([][]int, error) {
	b.asked(fmt.Sprint("cluster ", names))
	b.groups++
	all := make([]int, len(names))
	for i := range all {
		all[i] = i
	}
	return [][]int{all}, nil
}

// pages puts pages of one sentence, and returns their ids: d0, d1 and so on.
func (d *heldDocs) pages(texts ...string) []string {
	ids := make([]string, len(texts))
	for i, text := range texts {
		ids[i] = fmt.Sprint("d", i)
		d.Put(&Document{ID: ids[i], SourceType: "page", Body: text, Date: "2026-05-01", Revision: 1}, []Chunk{{
			ID: ids[i] + "-0", DocID: ids[i], End: utf8.RuneCountInString(text), Text: text, SourceType: "page",
			DocMeta:  map[string]any{"date": "2026-05-01"},
			Segments: []Segment{{End: utf8.RuneCountInString(text), Kind: "section"}}}})
	}
	return ids
}

// TestNoModelIsAskedWhileADocumentIsHeld reads documents of which one needs near names told apart and one changes
// before it is written. That one leaves nothing behind, not in the run either.
func TestNoModelIsAskedWhileADocumentIsHeld(t *testing.T) {
	w := newJobWorld(t)
	docs := &heldDocs{memDocs: newMemDocs(), refuses: map[string]bool{"d0": true}}
	be := &watchedBackend{Heuristic: NewHeuristic(), docs: docs}
	ids := docs.pages("Alice works for Northwind.", "Alice works for Northwind.", "Bob works for Nortwind.")
	stats, err := newPopulation(docs, w.reg, w.k, be, DefaultPopParams()).Run(w.ctx, ids, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(be.inside) > 0 || be.verified != 3 || be.groups != 1 {
		t.Errorf("asked while held: %v, %d facts verified, %d groups", be.inside, be.verified, be.groups)
	}
	if stats["documents_changed_since"] != 1 || stats["entities_created"] != 3 || stats["committed"] != 2 ||
		docs.Marked["d0"] || !docs.Marked["d2"] {
		t.Errorf("stats %v, marked %v", stats, docs.Marked)
	}
	rows, err := w.k.Store().Rows(w.ctx, knowledge.Entities, store.Query{})
	if err != nil || len(rows) != 3 {
		t.Fatalf("%d entities, %v", len(rows), err)
	}
	if i := slices.IndexFunc(rows, func(r store.Row) bool { return store.Str(r, "name") == "Northwind" }); i < 0 ||
		!slices.Equal(store.Strings(rows[i], "aliases"), []string{"Nortwind"}) {
		t.Errorf("entities %v", rows)
	}
}

// Tests of the reader that hands out what was written down before.

// Tests of what happens next to a run that reads: deletions, changes, cancelling, answers that fail, and a second run.

// modelled is a context that reads with a model, one request at a time so that each document is asked about after its
// text was fetched.
func modelled(ctx context.Context, t *testing.T) context.Context {
	t.Helper()
	ctx, err := kset.WithAlgorithms(kset.WithOverrides(ctx, &settingsv1.Settings{Extraction: &settingsv1.Extraction{
		Backend: new("model"), DiscoveryOnUpload: new(false)}}),
		algo.Choices{"reader": {Name: "model", Params: map[string]any{"workers": 1}}})
	if err != nil {
		t.Fatal(err)
	}
	return ctx
}

// withModel has the service read with a model. Its answers name an account, and during is called before the first.
func (l *layers) withModel(during func(), stop func(user string) string) {
	var once sync.Once
	l.ctx = modelled(l.ctx, l.t)
	l.s.Gen = answerFunc(func(req *gatewayv1.GenerateRequest) (map[string]any, string, error) {
		if req.GetContext().GetStep() != "extract" {
			return map[string]any{"supported": true, "confidence": 0.9}, "end_turn", nil
		}
		once.Do(during)
		user := userText(req)
		if stop != nil && stop(user) != "" {
			return nil, stop(user), nil
		}
		_, text, _ := strings.Cut(user, "<<<\n")
		name, _, _ := strings.Cut(text, " ")
		return map[string]any{"mentions": []any{map[string]any{"text": name, "type": "account"}}, "facts": []any{},
			"hints": []any{}}, "end_turn", nil
	})
}

// mentions lists where a stored document names something.
func (l *layers) mentions(id string) []store.Row {
	l.t.Helper()
	rows, err := l.s.K.Store().Rows(l.ctx, knowledge.Mentions, store.Query{Where: expr.Eq("doc_id", id)})
	if err != nil {
		l.t.Fatal(err)
	}
	return rows
}

// ready seeds the ontology, follows one document and returns its id.
func (l *layers) ready() string {
	l.t.Helper()
	l.seed()
	l.follow()
	return l.ids[l.fx.Train[0]]
}

// TestADocumentDeletedWhileItIsReadStaysGone deletes and follows between the model's answer and the writing.
func TestADocumentDeletedWhileItIsReadStaysGone(t *testing.T) {
	onStores(t, func(l *layers) {
		id := l.ready()
		l.withModel(func() {
			if err := l.mem.Delete(scope.Default, id, false); err != nil {
				t.Error(err)
			}
			if _, err := l.s.Follow(l.ctx); err != nil {
				t.Error(err)
			}
		}, nil)
		if err := l.s.Learn(l.ctx, id); err != nil {
			t.Fatal(err)
		}
		r, err := l.s.St.Get(l.ctx, docReads, id)
		if err != nil || store.Str(r, "state") != stateGone || store.Str(r, "extracted") != "" {
			t.Errorf("the row of the deleted document says %v %v", r, err)
		}
		if n := len(l.evidence(id)) + len(l.mentions(id)); n != 0 {
			t.Errorf("%d rows rest on a deleted document", n)
		}
	})
}

// TestATextThatChangesWhileItIsReadIsReadAgain stores another text under the same id in a store without revisions.
func TestATextThatChangesWhileItIsReadIsReadAgain(t *testing.T) {
	onStores(t, func(l *layers) {
		if l.mem.Capabilities().Revisions {
			return
		}
		id := l.ready()
		l.withModel(func() {
			in := l.input(l.fx.Train[0])
			in.Body += "\nOne more line."
			if got := l.mem.Put(scope.Default, in); got != id {
				t.Errorf("the new text is %s", got)
			}
		}, nil)
		l.learn(id)
		if n := len(l.mentions(id)); n != 0 {
			t.Errorf("%d mentions of the old text were stored", n)
		}
		if waiting := l.follow(); !slices.Equal(waiting, []string{id}) {
			t.Fatalf("waiting %v", waiting)
		}
		if p := l.learn(id); p.State != stateDone || len(l.mentions(id)) == 0 {
			t.Errorf("the new text: %+v", p)
		}
	})
}

// TestADocumentWithAFailedPartIsReadAgain refuses to answer about one document, and answers the next time.
func TestADocumentWithAFailedPartIsReadAgain(t *testing.T) {
	onStores(t, func(l *layers) {
		id := l.ready()
		d, err := l.s.Read.Get(l.ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		refusing := true
		l.withModel(func() {}, func(user string) string {
			if refusing && strings.Contains(user, "Document: "+d.Title+" (") {
				return "refusal"
			}
			return ""
		})
		if p := l.learn(id); p.State != stateFailed || p.Error != unreadNote || !p.Unread() {
			t.Errorf("a refused document shows as %+v", p)
		}
		if p := l.progress(l.ids[l.fx.Train[1]]); p.State != stateDone {
			t.Errorf("the others were read: %+v", p)
		}
		rows, err := l.s.St.Rows(l.ctx, Runs, store.Query{Where: expr.Eq("kind", "population")})
		if err != nil || len(rows) != 1 {
			t.Fatalf("runs %v %v", rows, err)
		}
		stats := store.Map(rows[0], "stats")
		refused := basic.Number(store.Map(stats, "model_failures"), "extract: refusal", 0)
		if basic.Number(stats, "chunks_failed", 0) == 0 || refused == 0 {
			t.Errorf("the run does not say what failed: %v", stats)
		}
		refusing = false
		if p := l.learn(id); p.State != stateDone || p.Error != "" {
			t.Errorf("read again %+v", p)
		}
	})
}

// TestChangedMentions keeps what is the same and tells the rest apart.
func TestChangedMentions(t *testing.T) {
	row := func(id string, start int, eid string) store.Row {
		return store.Row{"id": id, "start": start, "end": start + 4, "text": "Acme", "entity_id": eid, "class_id": "c"}
	}
	fresh, stale := changedMentions([]store.Row{row("m1", 0, "e1"), row("m2", 9, "e1"), row("m3", 0, "e1")},
		[]store.Row{row("", 0, "e1"), row("", 9, "e2")})
	if len(fresh) != 1 || store.Str(fresh[0], "entity_id") != "e2" || !slices.Equal(stale, []string{"m3", "m2"}) {
		t.Errorf("fresh %v, stale %v", fresh, stale)
	}
}

// TestACancelledRunStopsAndStaysCancelled cancels a run from inside its first answer.
func TestACancelledRunStopsAndStaysCancelled(t *testing.T) {
	onStores(t, func(l *layers) {
		id := l.ready()
		l.withModel(func() {
			rows, err := l.s.St.Rows(l.ctx, Runs, store.Query{Where: expr.Eq("status", "running")})
			if err != nil || len(rows) != 1 {
				t.Errorf("running %v %v", rows, err)
				return
			}
			if _, err := l.s.CancelRun(l.ctx, &extractionv1.GetRunRequest{
				Id: store.Str(rows[0], "id")}); err != nil {
				t.Error(err)
			}
		}, nil)
		r, err := l.s.Run(l.ctx, nil, "population", []string{id}, &RunParams{})
		if err != nil || store.Str(r, "status") != "cancelled" || len(l.mentions(id)) != 0 {
			t.Errorf("run %v %v, %d mentions", r, err, len(l.mentions(id)))
		}
	})
}

// TestARunWhoseCallerLeavesIsClosed ends the context in the middle of learning.
func TestARunWhoseCallerLeavesIsClosed(t *testing.T) {
	onStores(t, func(l *layers) {
		id := l.ready()
		ctx, leave := context.WithCancel(l.ctx)
		l.withModel(leave, nil)
		ctx = modelled(ctx, t)
		if err := l.s.Learn(ctx, id); !errors.Is(err, context.Canceled) {
			t.Errorf("learning ended with %v", err)
		}
		if p := l.progress(id); p.State != stateFailed {
			t.Errorf("the document is %+v", p)
		}
		if n, err := l.s.St.Count(l.ctx, Runs, expr.Eq("status", "running")); err != nil || n != 0 {
			t.Errorf("%d runs are left running, %v", n, err)
		}
	})
}

// TestPreviewReadsInTheScopeOfTheRequest previews a document of another namespace than the caller's.
func TestPreviewReadsInTheScopeOfTheRequest(t *testing.T) {
	onStores(t, func(l *layers) {
		id := l.mem.Put(scope.Scope{Tenant: "default", Namespace: "other"}, l.input(l.fx.Train[0]))
		got, err := l.s.Preview(l.ctx, &extractionv1.PreviewRequest{DocumentId: id,
			Scope: &commonv1.Scope{Tenant: "default", Namespace: "other"}})
		if err != nil || len(got.GetTriples()) == 0 {
			t.Errorf("preview %v %v", got, err)
		}
	})
}

// TestADocumentWaitsForReadableSettings runs the job of a document while the settings cannot be read: it fails before
// it follows or reads anything, and the next try reads the document.
func TestADocumentWaitsForReadableSettings(t *testing.T) {
	prev := kset.Current()
	defer kset.Install(prev)
	s, fx := openService(t)
	mem := documents.NewMemory()
	s.Docs, s.Read = nil, docs.Reader{Store: mem}
	l := &layers{t: t, ctx: context.Background(), fx: fx, mem: mem, s: s, ids: map[string]string{}}
	id := l.ready()
	down := errors.New("the database is away")
	kset.Install(&kset.Resolver{Namespace: func(context.Context, scope.Scope) (*settingsv1.Settings, error) {
		return nil, down
	}})
	job := LearnJob(id, "one")
	job.Scope = scope.Default
	if _, err := s.Handle(l.ctx, job); !errors.Is(err, kset.ErrUnreadable) {
		t.Errorf("the job ended with %v", err)
	}
	if p := l.progress(id); !p.Unread() {
		t.Errorf("the document was read without settings: %+v", p)
	}
	down = nil
	if _, err := s.Handle(l.ctx, job); err != nil {
		t.Fatal(err)
	}
	if p := l.progress(id); p.State != stateDone {
		t.Errorf("the next try: %+v", p)
	}
}

// TestFilesDroppedOneByOneAreCompared learns from documents one at a time, then from three at once, and reads how many
// discovery looked at each time.
func TestFilesDroppedOneByOneAreCompared(t *testing.T) {
	onStores(t, func(l *layers) {
		if _, err := l.s.Reg.Change(l.ctx, []registry.Op{{"op": "add_class", "id": "c1", "label": "customer"}},
			"human", "t", ""); err != nil {
			t.Fatal(err)
		}
		var seen []int
		for i := 0; i < 14; i++ {
			names := l.fx.Train[i : i+1]
			if i == 11 {
				names = l.fx.Train[i:14]
				i = 14
			}
			l.put(names...)
			l.follow()
			l.learn(l.ids[names[0]])
			rows, err := l.s.St.Rows(l.ctx, Runs, store.Query{Where: expr.Eq("kind", "discovery"),
				Order: []expr.Order{expr.Desc("started_at"), expr.Desc("id")}, Limit: 1})
			if err != nil {
				t.Fatal(err)
			}
			seen = append(seen, len(store.Strings(store.Map(rows[0], "params"), "doc_ids")))
		}
		if want := []int{1, 1, 1, 1, 5, 1, 1, 1, 1, 10, 1, 3}; !slices.Equal(seen, want) {
			t.Errorf("discovery looked at %v documents, want %v", seen, want)
		}
	})
}

// How a fact finds its property: what was said is kept when its ends are of other kinds than the property was made for,
// and no property takes a fact that means something else.

// mapper is a population over people, events and two relations, with a backend that gives one verdict on wordings.
func mapper(t *testing.T, be Backend) *population {
	t.Helper()
	reg, ctx := openRegistry(t), context.Background()
	if _, err := reg.Change(ctx, []registry.Op{{"op": "add_class", "id": "artist", "label": "artist"},
		{"op": "add_class", "id": "mother", "label": "mother"}, {"op": "add_class", "id": "event", "label": "event"},
		{"op": "add_class", "id": "career", "label": "career option"},
		{"op": "add_property", "id": "looks", "label": "is researching", "domain": "artist", "range": "career"},
		{"op": "add_property", "id": "upset", "label": "upset", "domain": "event", "range": "artist"},
		{"op": "add_property", "id": "age", "label": "age", "kind": "data", "domain": "artist", "range": "integer"},
	}, "human", "t", ""); err != nil {
		t.Fatal(err)
	}
	o, err := reg.Ontology(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	pp := newPopulation(nil, reg, nil, be, DefaultPopParams())
	pp.index(o)
	return pp
}

// TestTheOnlyLinkMustMeanIt gives a fact to the only relation between two kinds unless a model says it means another.
func TestTheOnlyLinkMustMeanIt(t *testing.T) {
	attend := &RawFact{Predicate: "attend", Quote: "We had a great time"}
	for verdict, want := range map[string]bool{"different": false, "narrower": true} {
		pp := mapper(t, asked{lineReader{NewHeuristic()}, verdict})
		if _, _, ok := pp.mapObjectProp(context.Background(), attend, "artist", "event"); ok != want {
			t.Errorf("%s: taken %v, want %v", verdict, ok, want)
		}
	}
	if _, how, ok := mapper(t, lineReader{NewHeuristic()}).mapObjectProp(context.Background(), attend, "artist",
		"event"); !ok || how != "signature" {
		t.Errorf("rules: %s %v", how, ok)
	}
}

// The model backend against a fake generator: request shape, model per step,
// one request per prompt, refusal handling, gleaning, targeted extraction and valid time.

// fakeGen answers by the first key found in the system prompt.
type fakeGen struct {
	mu      sync.Mutex
	answers map[string]any
	stop    string
	calls   []*gatewayv1.GenerateRequest
}

// Generate records the request and answers it.
func (g *fakeGen) Generate(_ context.Context, req *gatewayv1.GenerateRequest) (*gatewayv1.GenerateResponse, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.calls = append(g.calls, req)
	for k, v := range g.answers {
		if strings.Contains(req.GetSystem(), k) {
			b, _ := json.Marshal(v)
			var m map[string]any
			_ = json.Unmarshal(b, &m)
			st, _ := structpb.NewStruct(m)
			return &gatewayv1.GenerateResponse{Structured: st, StopReason: g.stop,
				Usage: &gatewayv1.Usage{InputTokens: 1000, OutputTokens: 200}}, nil
		}
	}
	return &gatewayv1.GenerateResponse{StopReason: "end_turn"}, nil
}

// userText is the user message of a request.
func userText(r *gatewayv1.GenerateRequest) string {
	return r.GetMessages()[0].GetContent()[0].GetText()
}

const modelText = "Dana: We are on the Summit plan. Sam: Acme Corp is not on the Apex plan."

// modelAnswers are the canned answers per step.
func modelAnswers() map[string]any {
	return map[string]any{
		"You extract knowledge": map[string]any{
			"mentions": []any{map[string]any{"text": "Acme Corp", "type": "account"},
				map[string]any{"text": "Summit", "type": "plan"}},
			"facts": []any{
				map[string]any{"subject": "Acme Corp", "subject_type": "account", "predicate": "subscribes to",
					"object": "Summit", "object_type": "plan", "value": "", "datatype": "", "status": "asserted",
					"quote": "We are on the Summit plan.", "speaker": "Dana", "confidence": 0.9},
				map[string]any{"subject": "Acme Corp", "subject_type": "account", "predicate": "subscribes to",
					"object": "Zenith", "object_type": "plan", "value": "", "datatype": "", "status": "asserted",
					"quote": "This sentence is not in the text.", "speaker": "", "confidence": 0.9}},
			"hints": []any{}},
		"Two candidate ontology elements": map[string]any{"verdict": "same", "confidence": 0.93},
		"Check one extracted fact":        map[string]any{"supported": true, "confidence": 0.88},
	}
}

// modelChunk is the test chunk.
func modelChunk(text string) Chunk {
	return Chunk{ID: "c1", DocID: "d1", End: utf8.RuneCountInString(text), Text: text, SourceType: "transcript"}
}

// TestModelRefusalDegradesToTheConservativeAnswer treats a refusal as no answer.
func TestModelRefusalDegradesToTheConservativeAnswer(t *testing.T) {
	g := &fakeGen{answers: modelAnswers(), stop: "refusal"}
	b := newModel(g, defaultModelConfig())
	ok, c, err := b.Verify(context.Background(), &RawFact{Subject: "a", Predicate: "p", Object: "b", HasObject: true},
		"text")
	if err != nil || ok || c != 0 {
		t.Fatalf("%v %v %v", ok, c, err)
	}
	if f := b.Failures(); len(f) != 1 || f[0]["stop_reason"] != "refusal" {
		t.Fatalf("failures %v", f)
	}
}

// TestModelTargetedExtractionListsThePairs puts the pairs of interest in the prompt.
func TestModelTargetedExtractionListsThePairs(t *testing.T) {
	g := &fakeGen{answers: modelAnswers()}
	b := newModel(g, defaultModelConfig())
	_, err := b.Extract(context.Background(), modelChunk(modelText), &SchemaView{},
		map[string]any{"focus_pairs": []any{[]any{"Acme Corp", "Summit"}}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(userText(g.calls[0]), `"Acme Corp" -> "Summit"`) {
		t.Fatal(userText(g.calls[0]))
	}
}

// TestAgainSharesAnswersUntilSalted counts usage apart, reuses the answers, and asks again for a new salt.
func TestAgainSharesAnswersUntilSalted(t *testing.T) {
	g := &fakeGen{answers: modelAnswers()}
	b := newModel(g, defaultModelConfig())
	ctx, x, y := context.Background(), ConceptCard{Label: "client"}, ConceptCard{Label: "customer"}
	ask := func(be Backend) Usage {
		if _, _, err := be.SameConcept(ctx, x, y); err != nil {
			t.Fatal(err)
		}
		return be.Usage()
	}
	ask(b)
	if u := ask(b.Again("")); u.Calls != 0 || u.CacheHits != 1 || len(g.calls) != 1 {
		t.Errorf("the answer was not shared: %+v", u)
	}
	if u := ask(b.Again("seed1")); u.Calls != 1 || len(g.calls) != 2 || b.Usage().Calls != 1 {
		t.Errorf("a new salt did not ask again: %+v", u)
	}
}

// TestAReaderIsNamedByItsModel names the model that reads for whoever asks, not the one that everybody else has. The
// settings come through the context, so they are also read inside the write that is open when a document is marked.
func TestAReaderIsNamedByItsModel(t *testing.T) {
	kset.InstallLLM(nil)
	defer llmgateway.SetScopeModels(nil, nil)
	ctx := kset.WithOverrides(t.Context(), &settingsv1.Settings{Llm: &settingsv1.LLM{Models: &commonv1.Models{
		Steps: map[string]*commonv1.ModelSpec{"extract": {Model: "own"}}}}})
	b := newModel(&fakeGen{}, defaultModelConfig())
	if got := b.Name(ctx); !strings.HasPrefix(got, "model:own+") {
		t.Errorf("the reader is named %s", got)
	}
}

// TestJudgeEntailment asks the judge's own model with the evidence and the fact.
func TestJudgeEntailment(t *testing.T) {
	g := &fakeGen{answers: map[string]any{"You are grading": map[string]any{"entailed": true, "reason": "stated"}}}
	b := newModel(g, defaultModelConfig())
	f := &RawFact{Subject: "Acme", Predicate: "uses", Object: "Summit", Status: "asserted"}
	ok, why, err := b.JudgeEntailment(context.Background(), f, "Acme uses Summit.")
	if err != nil || !ok || why != "stated" {
		t.Fatalf("%v %q %v", ok, why, err)
	}
	if c := g.calls[0]; c.GetModel().GetModel() != b.JudgeModel() || c.GetContext().GetStep() != "judge" ||
		!strings.Contains(userText(c), "Evidence:\nAcme uses Summit.\nFact: ") {
		t.Errorf("request %v", c)
	}
	g.answers = nil
	ok, why, err = b.JudgeEntailment(context.Background(), f, "other")
	if ok || why != "judge unavailable" || err != nil {
		t.Errorf("no answer: %v %q %v", ok, why, err)
	}
}

// Tests of what a prompt shows for one text: the confirmed sentences and the properties that are closest to it.

// flaky is an embedding model that knows two directions, and fails when down.
type flaky struct {
	down bool
	n    int
}

// Name names it.
func (f *flaky) Name() string { return "flaky" }

// Dims is the length of its vectors.
func (f *flaky) Dims() int { return 2 }

// Embed puts texts about water in one direction and all others in the other, in vectors of any length.
func (f *flaky) Embed(_ context.Context, texts []string) ([][]float32, error) {
	f.n++
	if f.down {
		return nil, errors.New("down")
	}
	out := make([][]float32, len(texts))
	for i, t := range texts {
		out[i] = []float32{1, 9}
		if strings.Contains(t, "river") || strings.Contains(t, "lake") {
			out[i] = []float32{70, 3}
		}
	}
	return out, nil
}

// TestTheNearestTextsComeFirst ranks by words and by meaning, and keeps an order once it was given.
func TestTheNearestTextsComeFirst(t *testing.T) {
	texts, ctx := []string{"the bridge is located in Rome", "the river is long", "the bridge was built"},
		context.Background()
	if got := NewNearest(ctx, nil, texts).Order(ctx, "location of the bridge"); !slices.Equal(got, []int{0, 2, 1}) {
		t.Errorf("by words %v", got)
	}
	if got := NewNearest(ctx, nil, texts).Order(ctx, "Καλημέρα"); len(got) != 0 {
		t.Errorf("nothing in common gave %v", got)
	}
	m := &flaky{}
	near := NewNearest(ctx, m, texts)
	if got := near.Order(ctx, "a lake"); len(got) != 3 || got[0] != 1 {
		t.Errorf("by meaning %v", got)
	}
	m.down = true
	if got := near.Order(ctx, "a lake"); got[0] != 1 || m.n != 2 {
		t.Errorf("the order changed to %v after %d calls", got, m.n)
	}
	if got := near.Order(ctx, "who built it"); !slices.Equal(got, []int{2}) {
		t.Errorf("without the model %v", got)
	}
	if got := NewNearest(ctx, nil, nil).Order(ctx, "x"); len(got) != 0 {
		t.Errorf("no texts gave %v", got)
	}
}

// examples are the solved examples of the world as they are now.
func (w *jobWorld) examples() []Solved {
	w.t.Helper()
	o, err := w.reg.Ontology(w.ctx, "")
	if err != nil {
		w.t.Fatal(err)
	}
	out, err := approvedExamples(w.ctx, w.k, o)
	if err != nil {
		w.t.Fatal(err)
	}
	return out
}

// TestACorrectedFactTeachesTheCorrection shows what a person made of a fact, not what was read.
func TestACorrectedFactTeachesTheCorrection(t *testing.T) {
	w, text := newJobWorld(t), "Alice works for Acme."
	fact := w.read(answers(text, nil), text, "2026-05-01")[0]
	bolt, err := w.k.AddEntity(w.ctx, knowledge.NewEntity{ClassID: "c_company", Name: "Bolt"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.k.EditFact(w.ctx, store.Str(fact, "id"), knowledge.FactEdit{ObjectID: bolt}, "ann", ""); err != nil {
		t.Fatal(err)
	}
	if got := w.examples(); len(got) != 1 || len(got[0].Facts) != 1 || got[0].Facts[0].Object != "Bolt" {
		t.Errorf("examples %+v", got)
	}
}

// TestSimilarExamplesReachThePrompt shows the closest examples of other documents before the text, the closest last,
// and nothing when the reader shows none.
func TestSimilarExamplesReachThePrompt(t *testing.T) {
	fact := []SolvedFact{{Subject: "x", Predicate: "p", Value: "1", Status: "asserted"}}
	v := &SchemaView{Solved: []Solved{{Doc: "a", Text: "The bridge is in Rome.", Facts: fact},
		{Doc: "b", Text: "The bridge in Paris opened.", Facts: fact}, {Doc: "c", Text: "Sheep eat grass.", Facts: fact},
		{Doc: "mine", Text: "The bridge in Paris is old.", Facts: fact}}}
	cfg := defaultModelConfig()
	b, ch := newModel(nil, cfg), Chunk{DocID: "mine", Text: "A bridge in Paris."}
	_, plain := b.extractPrompts(context.Background(), ch, v, map[string]any{})
	if strings.Contains(plain, "Solved examples") {
		t.Error("examples are shown without being asked for")
	}
	cfg.Examples = 5
	cfg.RunID, cfg.BudgetUSD = "run_1", 2.5
	cfg.Meaning = func(_ context.Context, run string, most float64) (docs.Embedder, error) {
		if run != "run_1" || most != 2.5 {
			t.Errorf("the run %q pays up to %v", run, most)
		}
		return nil, errors.New("no model")
	}
	be, stats := newModel(nil, cfg), map[string]any{}
	_, user := be.extractPrompts(context.Background(), ch, v, map[string]any{})
	rome, paris := strings.Index(user, "in Rome."), strings.Index(user, "Paris opened.")
	if rome < 0 || paris < rome || !strings.HasSuffix(user, plain) || strings.Contains(user, "Sheep") ||
		strings.Contains(user, "is old") {
		t.Errorf("the message is %s", user)
	}
	if be.tell(stats); stats["ranked_by_words"] != 1 {
		t.Errorf("the run does not say that words stood in for the model: %v", stats)
	}
}

// TestExamplesFromTheReviewAreShown reads a second document with the first one's confirmed sentence in the prompt.
func TestExamplesFromTheReviewAreShown(t *testing.T) {
	w, text := newJobWorld(t), "Alice works for Acme."
	fact := w.read(answers(text, nil), text, "2026-05-01")[0]
	if err := w.k.AcceptFact(w.ctx, store.Str(fact, "id"), "ann", ""); err != nil {
		t.Fatal(err)
	}
	next := "Bob works for Bolt."
	be, asks := watched(answers(next, map[string]any{"subject": "Bob", "object": "Bolt"}))
	be.cfg.Examples = 3
	w.read(be, next, "2026-05-02")
	has(t, (*asks)["extract"][0], text, `"predicate":"works for"`)
}

// TestTheShortlistNamesEveryProperty describes the closest properties in full with the text, and names all of them.
func TestTheShortlistNamesEveryProperty(t *testing.T) {
	v := &SchemaView{Closed: true, Properties: []SchemaProperty{
		{Label: "located in", Domain: "bridge", Range: "city", Definition: "Where it stands."},
		{Label: "eats", Domain: "animal", Range: "plant", Definition: "What it feeds on."}}}
	cfg := defaultModelConfig()
	ctx, ch := context.Background(), Chunk{Text: "The bridge is in the city of Rome."}
	cfg.Relations = 2
	if s, u := newModel(nil, cfg).extractPrompts(ctx, ch, v, nil); strings.Contains(u, "Where it stands.") ||
		!strings.Contains(s, "What it feeds on.") {
		t.Error("a short ontology was cut")
	}
	cfg.Relations = 1
	system, user := newModel(nil, cfg).extractPrompts(ctx, ch, v, nil)
	has(t, system, "- located in (bridge -> city)\n- eats (animal -> plant)")
	has(t, user, "- located in (bridge -> city): Where it stands.")
	if strings.Contains(system+user, "What it feeds on.") {
		t.Errorf("a far property is described: %s", user)
	}
}

// TestAnExampleWaitsForEveryFactOfItsSentence reads two facts whose quotes take more and less of one sentence. It is no
// example while a person confirmed only one of them, and shows both once the other one is confirmed.
func TestAnExampleWaitsForEveryFactOfItsSentence(t *testing.T) {
	w, text := newJobWorld(t), "Alice works for Acme and for Bolt."
	got := w.read(readsAs(0, saying("Alice", "person", "works for", "Acme", "company", "Alice works for Acme"),
		saying("Alice", "person", "works for", "Bolt", "company", text)), text, "2026-05-01")
	if len(got) != 2 {
		t.Fatalf("read %d facts", len(got))
	}
	accept := func(quote string) {
		for _, f := range got {
			evs, err := w.k.Store().Rows(w.ctx, knowledge.Evidence, store.Query{Where: expr.Eq("target_id", f["id"])})
			if err != nil {
				t.Fatal(err)
			}
			if store.Str(evs[0], "quote") != quote {
				continue
			}
			if err := w.k.AcceptFact(w.ctx, store.Str(f, "id"), "ann", ""); err != nil {
				t.Fatal(err)
			}
		}
	}
	accept(text)
	if all := w.examples(); len(all) != 0 {
		t.Errorf("an open fact is left out of %+v", all)
	}
	accept("Alice works for Acme")
	for _, ex := range w.examples() {
		if want := map[bool]int{true: 2, false: 1}[ex.Text == text]; len(ex.Facts) != want {
			t.Errorf("%q shows %d facts, want %d", ex.Text, len(ex.Facts), want)
		}
	}
}

// Relations that the documents state rarely: taken in when they are the only link between two kinds of things.

// linksRead is linksBetween with a given reader.
func linksRead(t *testing.T, be Backend, lines []string, from, to string) map[string][]string {
	t.Helper()
	ctx, docs, reg := context.Background(), lineDocs(lines), openRegistry(t)
	if _, err := newDiscovery(docs, reg, nil, be, DefaultParams()).
		Run(ctx, docs.Order, "", ""); err != nil {
		t.Fatal(err)
	}
	o, err := reg.Ontology(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	out := map[string][]string{}
	for _, p := range o.ActiveProperties("object") {
		if o.Classes[p.Domain].Label == from && o.Classes[p.Range].Label == to {
			out[p.Label] = p.Aliases
		}
	}
	return out
}

// asked reads lines like lineReader and answers whether two relations mean the same, as a model would.
type asked struct {
	lineReader
	verdict string
}

// CanonTypes leaves every type word as it is.
func (asked) CanonTypes(context.Context, []TypeWord, int) (map[string]TypeCanon, error) {
	return nil, nil
}

// CanonPredicates leaves every wording as it is.
func (asked) CanonPredicates(context.Context, []PredWording, int) (map[string]PredCanon, error) {
	return nil, nil
}

// ConsensusSamples is one answer per question.
func (asked) ConsensusSamples() int { return 1 }

// SameConcept gives the fixed verdict on relations and leaves classes to the rules.
func (a asked) SameConcept(ctx context.Context, x, y ConceptCard) (string, float64, error) {
	if x.kind() == "class" {
		return a.lineReader.SameConcept(ctx, x, y)
	}
	return a.verdict, 0.9, nil
}

// TestRareWordingIsAsked puts a rare relation under the only known one unless the model says they differ.
func TestRareWordingIsAsked(t *testing.T) {
	var lines []string
	for i := range 6 {
		lines = append(lines, fmt.Sprintf("Person %d:person | wears | Dress %d:dress", i, i%3))
	}
	lines = append(lines, "Person 0:person | seeks | Dress 1:dress")
	for verdict, want := range map[string]bool{"different": false, "narrower": true} {
		got := linksRead(t, asked{lineReader{NewHeuristic()}, verdict}, lines, "person", "dress")
		if len(got) != 1 || slices.Contains(got["wears"], "seeks") != want {
			t.Errorf("%s: %v, want seeks under wears: %v", verdict, got, want)
		}
	}
}

// Parity with the first version: testdata/parity.json.gz holds what its heuristic pipeline did on
// the saas_support gold corpus. These tests replay the same documents through the Go code
// and compare what each step produced.

// recordedMention is a mention as the first version dumped it.
type recordedMention struct {
	Text      string  `json:"text"`
	Start     int     `json:"start"`
	End       int     `json:"end"`
	TypeLabel *string `json:"type_label"`
	Pronoun   bool    `json:"pronoun"`
	RefersTo  *string `json:"refers_to"`
}

// recordedFact is a fact as the first version dumped it.
type recordedFact struct {
	Subject      string  `json:"subject"`
	SubjectType  *string `json:"subject_type"`
	Predicate    string  `json:"predicate"`
	Object       *string `json:"object"`
	ObjectType   *string `json:"object_type"`
	Value        *string `json:"value"`
	Datatype     *string `json:"datatype"`
	Status       string  `json:"status"`
	Quote        string  `json:"quote"`
	Start        int     `json:"start"`
	End          int     `json:"end"`
	Speaker      *string `json:"speaker"`
	Confidence   float64 `json:"confidence"`
	Context      string  `json:"context"`
	CitedContext string  `json:"cited_context"`
}

// recordedReading is one document's extraction as the first version dumped it.
type recordedReading struct {
	DocID    string            `json:"doc_id"`
	Dropped  int               `json:"dropped"`
	Mentions []recordedMention `json:"mentions"`
	Facts    []recordedFact    `json:"facts"`
	Hints    []TypeHint        `json:"hints"`
}

// recordedSegment is a segment as the first version dumped it.
type recordedSegment struct {
	Start   int     `json:"start"`
	End     int     `json:"end"`
	Kind    string  `json:"kind"`
	Speaker *string `json:"speaker"`
	Role    *string `json:"role"`
	Heading *string `json:"heading"`
}

// recordedDoc is a document with its chunks.
type recordedDoc struct {
	ID         string         `json:"id"`
	Title      string         `json:"title"`
	SourceType string         `json:"source_type"`
	SourceRef  string         `json:"source_ref"`
	Revision   int            `json:"revision"`
	Body       string         `json:"body"`
	Meta       map[string]any `json:"meta"`
	Chunks     []struct {
		ID       string            `json:"id"`
		Idx      int               `json:"idx"`
		Start    int               `json:"start"`
		End      int               `json:"end"`
		Text     string            `json:"text"`
		Segments []recordedSegment `json:"segments"`
	} `json:"chunks"`
}

// fixture is the whole parity file.
type fixture struct {
	Docs   []recordedDoc `json:"docs"`
	Train  []string      `json:"train"`
	Test   []string      `json:"test"`
	Passes []struct {
		Lexicon []string          `json:"lexicon"`
		Docs    []recordedReading `json:"docs"`
	} `json:"passes"`
	Discovery  map[string]any            `json:"discovery"`
	Ops        []map[string]any          `json:"ops"`
	OpMeta     []map[string]any          `json:"op_meta"`
	Population map[string]map[string]any `json:"population"`
	Facts      []map[string]any          `json:"facts"`
	Entities   []map[string]any          `json:"entities"`
}

// deref is a dumped optional string, empty for None.
func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// loadFixture reads the parity file and the documents it holds.
func loadFixture(t *testing.T) (*fixture, *memDocs) {
	t.Helper()
	fh, err := os.Open("testdata/parity.json.gz")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = fh.Close() }()
	zr, err := gzip.NewReader(fh)
	if err != nil {
		t.Fatal(err)
	}
	var fx fixture
	if err := json.NewDecoder(zr).Decode(&fx); err != nil {
		t.Fatal(err)
	}
	docs := newMemDocs()
	for _, d := range fx.Docs {
		date, _ := d.Meta["date"].(string)
		var chunks []Chunk
		for _, c := range d.Chunks {
			ch := Chunk{ID: c.ID, DocID: d.ID, Idx: c.Idx, Start: c.Start, End: c.End, Text: c.Text,
				SourceType: d.SourceType, DocMeta: d.Meta}
			for _, s := range c.Segments {
				ch.Segments = append(ch.Segments, Segment{Start: s.Start, End: s.End, Kind: s.Kind,
					Speaker: deref(s.Speaker), Role: deref(s.Role), Heading: deref(s.Heading)})
			}
			chunks = append(chunks, ch)
		}
		docs.Put(&Document{ID: d.ID, Title: d.Title, SourceType: d.SourceType, Body: d.Body, Date: date,
			Revision: d.Revision}, chunks)
	}
	return &fx, docs
}

// diff reports the first difference between two lists.
func diff(t *testing.T, where string, want, got []string) {
	t.Helper()
	for i := 0; i < max(len(want), len(got)); i++ {
		w, g := "<none>", "<none>"
		if i < len(want) {
			w = want[i]
		}
		if i < len(got) {
			g = got[i]
		}
		if w != g {
			t.Errorf("%s [%d] (want %d, got %d)\n want %s\n got  %s", where, i, len(want), len(got), w, g)
			return
		}
	}
}

// Tests of the polarity of a wording: a denied or ended sentence never becomes a fact that holds now, whoever reads it
// and whatever a person taught about the plain wording.

// answerFunc is a generator that answers with a function.
type answerFunc func(req *gatewayv1.GenerateRequest) (answer map[string]any, stop string, err error)

// Generate answers a request.
func (f answerFunc) Generate(_ context.Context, req *gatewayv1.GenerateRequest) (*gatewayv1.GenerateResponse, error) {
	out, stop, err := f(req)
	if err != nil {
		return nil, err
	}
	if out == nil {
		return &gatewayv1.GenerateResponse{StopReason: stop}, nil
	}
	st, err := structpb.NewStruct(out)
	return &gatewayv1.GenerateResponse{Structured: st, StopReason: stop}, err
}

// jobWorld is a knowledge base of people and the companies they work for.
type jobWorld struct {
	t   *testing.T
	ctx context.Context
	reg *registry.Store
	k   *knowledge.Knowledge
	n   int
}

// newJobWorld makes one with an ontology and no facts.
func newJobWorld(t *testing.T) *jobWorld {
	t.Helper()
	w := &jobWorld{t: t, ctx: context.Background(), reg: openRegistry(t)}
	if _, err := w.reg.Change(w.ctx, []registry.Op{{"op": "add_class", "id": "c_person", "label": "person"},
		{"op": "add_class", "id": "c_company", "label": "company"},
		{"op": "add_property", "id": "p_works", "label": "works for", "kind": "object", "domain": "c_person",
			"range": "c_company"}}, "human", "test", ""); err != nil {
		t.Fatal(err)
	}
	w.k = openKnowledge(t, w.reg, knowledge.NewMemReview())
	return w
}

// read populates from one text of a day and returns the facts it holds, newest reading only.
func (w *jobWorld) read(be Backend, text, day string) []store.Row {
	w.t.Helper()
	return w.readWith(be, text, day, DefaultPopParams())
}

// readWith is read with other parameters.
func (w *jobWorld) readWith(be Backend, text, day string, p PopParams) []store.Row {
	w.t.Helper()
	w.n++
	id := fmt.Sprintf("d%d", w.n)
	docs := newMemDocs()
	docs.Put(&Document{ID: id, SourceType: "page", Body: text, Date: day, Revision: 1}, []Chunk{{ID: id + "-0",
		DocID: id, End: utf8.RuneCountInString(text), Text: text, SourceType: "page",
		DocMeta:  map[string]any{"date": day},
		Segments: []Segment{{End: utf8.RuneCountInString(text), Kind: "section"}}}})
	if _, err := newPopulation(docs, w.reg, w.k, be, p).Run(w.ctx, []string{id}, ""); err != nil {
		w.t.Fatal(err)
	}
	evs, err := w.k.Store().Rows(w.ctx, knowledge.Evidence, store.Query{Where: expr.Eq("doc_id", id)})
	if err != nil {
		w.t.Fatal(err)
	}
	var out []store.Row
	for _, ev := range evs {
		a, err := w.k.Store().Get(w.ctx, knowledge.Assertions, store.Str(ev, "target_id"))
		if err != nil {
			w.t.Fatal(err)
		}
		out = append(out, a)
	}
	return out
}

// current tells whether any of the facts is asserted and has no end.
func current(facts []store.Row) bool {
	return slices.ContainsFunc(facts, func(a store.Row) bool {
		return store.Str(a, "assertion_status") == "asserted" && store.Str(a, "valid_to") == ""
	})
}

// answers is a model that reads one fact between a person and a company out of any text.
func answers(quote string, kw map[string]any) *Model {
	cfg := defaultModelConfig()
	cfg.Gleanings, cfg.Workers = 0, 1
	f := map[string]any{"subject": "Alice", "subject_type": "person", "predicate": "works for", "object": "Acme",
		"object_type": "company", "value": "", "datatype": "", "status": "asserted", "quote": quote, "speaker": "",
		"confidence": 0.95, "valid_from": "", "valid_to": "", "time_phrase": ""}
	maps.Copy(f, kw)
	return newModel(answerFunc(func(req *gatewayv1.GenerateRequest) (map[string]any, string, error) {
		if req.GetContext().GetStep() == "extract" {
			return map[string]any{"mentions": []any{}, "facts": []any{f}, "hints": []any{}}, "end_turn", nil
		}
		return map[string]any{"supported": true, "confidence": 0.9}, "end_turn", nil
	}), cfg)
}

// TestNoEndedOrDeniedSentenceIsCurrent populates from such sentences with the rules, and with a model that gives no
// dates, leaves the denial in the predicate or calls the end a start.
func TestNoEndedOrDeniedSentenceIsCurrent(t *testing.T) {
	none := map[string]any{}
	for _, c := range []struct {
		text string
		kw   map[string]any
	}{
		{"Alice no longer works for Acme.", none},
		{"As of today, Alice no longer works for Acme.", none},
		{"Alice used to work for Acme.", none},
		{"Alice stopped working for Acme.", none},
		{"Alice doesn't work for Acme.", none},
		{"Alice doesn’t work for Acme.", none},
		{"Alice isn't working for Acme.", none},
		{"Alice cannot work for Acme.", none},
		{"Alice doesn't work for Acme.", map[string]any{"predicate": "doesn't work for"}},
		{"Alice doesn't work for Acme.", map[string]any{"status": " Negated"}},
		{"Alice no longer works for Acme.", map[string]any{"valid_from": "2026-05-01", "time_phrase": "no longer"}},
		{"Alice stopped working for Acme in April.", map[string]any{"valid_from": "2026-04-01",
			"time_phrase": "in April"}},
	} {
		for _, day := range []string{"2026-05-01", ""} {
			w := newJobWorld(t)
			facts := w.read(NewHeuristic(), c.text, day)
			if current(facts) {
				t.Errorf("rules, day %q: %q is current: %v", day, c.text, facts)
			}
			w = newJobWorld(t)
			if facts = w.read(answers(c.text, c.kw), c.text, day); len(facts) != 1 || current(facts) {
				t.Errorf("model %v, day %q: %q gives %v", c.kw, day, c.text, facts)
			}
		}
	}
}

// TestWhatTheCueIsNotAboutHolds keeps what a model read as asserted when the words for an end or a denial are about
// something else or in a question, whoever reads the time: the model that found none, the rules because the model did
// not say, or the rules because the settings say so.
func TestWhatTheCueIsNotAboutHolds(t *testing.T) {
	wrong := `Bob said "Alice no longer works for Acme", which is wrong: Alice works for Acme.`
	for _, text := range []string{"Alice works for Acme.", "Alice no longer works for Globex but works for Acme.",
		"Alice stopped working for Globex and now works for Acme.", "Alice moved away from Globex to Acme.",
		"Alice, formerly of Globex, works for Acme.", "Globex cancelled the offer and Alice works for Acme.",
		"Alice previously said she works for Acme.", "Alice was at the summit and works for Acme.",
		"Alice was with Bob when she said she works for Acme.", "Does Alice work for Acme anymore?", wrong,
		"Alice stopped by the office because she works for Acme.",
		"Alice no longer works for Globex and works for Acme.",
		"Alice no longer works for Globex, she works for Acme.", "Alice doesn't just work for Acme, she owns it.",
		"Alice can't wait to tell you she works for Acme.", "Alice works for Acme and never complains.",
		"Globex cancelled Alice's contract and Acme bought Globex, so Alice works for Acme."} {
		for name, time := range map[string]struct {
			kw     map[string]any
			source string
		}{"none": {nil, "backend"}, "unsaid": {map[string]any{"valid_from": "some day"}, "backend"},
			"rules": {nil, "rules"}, "both": {nil, "both"}} {
			p := DefaultPopParams()
			p.TimeSource = time.source
			if facts := newJobWorld(t).readWith(answers(text, time.kw), text, "2026-05-01", p); !current(facts) {
				t.Errorf("time %s: %q gives %v", name, text, facts)
			}
		}
	}
}

// TestAStatusThatDoesNotExistIsDropped counts it as an answer that could not be used.
func TestAStatusThatDoesNotExistIsDropped(t *testing.T) {
	text := "Alice works for Acme."
	b := answers(text, map[string]any{"status": "maybe"})
	if facts := newJobWorld(t).read(b, text, "2026-05-01"); len(facts) != 0 {
		t.Errorf("stored %v", facts)
	}
	stats := map[string]any{}
	if b.tell(stats); basic.Number(stats["model_failures"].(map[string]any), "extract: unknown_status", 0) == 0 {
		t.Errorf("stats %v", stats)
	}
}

// TestACorrectedWordingKeepsItsPolarity corrects the reading of one wording and reads the opposite one.
func TestACorrectedWordingKeepsItsPolarity(t *testing.T) {
	day := "2026-05-01"
	plain, denied, ended := "Alice works for Acme.", "Alice doesn't work for Acme.", "Alice no longer works for Acme."
	for _, c := range []struct {
		name, learned, read, status, next, want string
	}{
		{"plain, taught as asserted", plain, "negated", "asserted", denied, "negated"},
		{"plain, taught as asserted, then ended", plain, "negated", "asserted", ended, "negated"},
		{"plain, taught as asserted, then plain", plain, "negated", "asserted", plain, "asserted"},
		{"denied, taught as negated", denied, "hypothetical", "negated", plain, "asserted"},
		{"denied, taught as asserted, then ended", denied, "negated", "asserted", ended, "negated"},
	} {
		w := newJobWorld(t)
		got := w.read(answers(c.learned, map[string]any{"status": c.read}), c.learned, day)
		if len(got) != 1 {
			t.Fatalf("%s: %v", c.name, got)
		}
		if _, err := w.k.EditFact(w.ctx, store.Str(got[0], "id"), knowledge.FactEdit{AssertionStatus: c.status}, "ann",
			""); err != nil {
			t.Fatal(err)
		}
		status := "asserted"
		if c.next != plain || c.want == "asserted" && c.learned == plain {
			status = "negated"
		}
		next := w.read(answers(c.next, map[string]any{"status": status, "subject": "Bob", "object": "Acme",
			"quote": "Bob" + c.next[len("Alice"):]}), "Bob"+c.next[len("Alice"):], day)
		if len(next) != 1 || store.Str(next[0], "assertion_status") != c.want {
			t.Errorf("%s: %v, want %s", c.name, next, c.want)
		}
	}
}

// TestAnEndTaughtAsAssertedStillEnds teaches that "no longer works for" states a fact, and reads a denial with a start.
func TestAnEndTaughtAsAssertedStillEnds(t *testing.T) {
	f := &RawFact{Predicate: "works for", Object: "Acme", HasObject: true, Status: "negated", ValidFrom: "2026-04-01",
		TimeRead: "read", TimePhrase: "since April", Quote: "Alice no longer works for Acme since April."}
	if got := relearned(f, "asserted"); got.ValidFrom != "" || got.ValidTo != "2026-04-01" || f.ValidTo != "" {
		t.Errorf("%+v", got)
	}
}

// TestCountedFrom dates "last week" by rules, whatever day the model gave, and leaves other wordings to the model.
func TestCountedFrom(t *testing.T) {
	for _, c := range []struct{ from, to, phrase, wantFrom, wantTo string }{
		{"2023-05-01", "", "last week", "2023-04-24", ""},
		{"", "2023-05-01", "last week", "", "2023-04-24"},
		{"2023-04-01", "2023-05-01", "last week", "2023-04-01", "2023-05-01"},
		{"2023-04-12", "", "around Easter", "2023-04-12", ""},
		{"", "", "last week", "", ""},
	} {
		got := countedFrom(&RawFact{ValidFrom: c.from, ValidTo: c.to, TimePhrase: c.phrase}, "2023-05-03")
		if got.ValidFrom != c.wantFrom || got.ValidTo != c.wantTo {
			t.Errorf("%+v: %s to %s", c, got.ValidFrom, got.ValidTo)
		}
	}
}

// TestAWaiterAsksAgainWhenTheFirstRequestFailed asks one prompt twice at once, and fails the first request.
func TestAWaiterAsksAgainWhenTheFirstRequestFailed(t *testing.T) {
	var mu sync.Mutex
	calls, asked, fail := 0, make(chan struct{}), make(chan struct{})
	b := newModel(answerFunc(func(*gatewayv1.GenerateRequest) (map[string]any, string, error) {
		mu.Lock()
		calls++
		first := calls == 1
		mu.Unlock()
		if first {
			close(asked)
			<-fail
			return nil, "", context.DeadlineExceeded
		}
		return map[string]any{"verdict": "same", "confidence": 1.0}, "end_turn", nil
	}), defaultModelConfig())
	ask := func() (string, error) {
		v, _, err := b.SameConcept(context.Background(), ConceptCard{Label: "client"}, ConceptCard{Label: "customer"})
		return v, err
	}
	var wg sync.WaitGroup
	wg.Go(func() {
		if _, err := ask(); err == nil {
			t.Error("the failed request gave no error")
		}
	})
	<-asked
	wg.Go(func() {
		if v, err := ask(); v != "same" || err != nil {
			t.Errorf("the waiter got %q %v", v, err)
		}
	})
	close(fail)
	wg.Wait()
}

// Names that are none, and type words around a name.

// TestTypeWordsTellNamesApart keeps things apart that share a name only once their type words are gone, and still finds
// a thing by its name without the type word.
func TestTypeWordsTellNamesApart(t *testing.T) {
	o := &registry.Ontology{Classes: map[string]*registry.ClassDef{
		"rights": {ID: "rights", Label: "rights", Status: "active"},
		"group":  {ID: "group", Label: "support group", Status: "active"},
		"plan":   {ID: "plan", Label: "plan", Status: "active"}}}
	pp := &population{o: o, clsIx: map[string]string{"right": "rights", "support group": "group", "plan": "plan"},
		stats: map[string]int{}, ents: map[string]*pent{}, entIx: map[string][]*pent{}, refIx: map[string][]*pent{}}
	ids := map[string]string{}
	for _, c := range []struct {
		name, cls, shown string
		created          bool
	}{
		{"LGBTQ rights", "rights", "LGBTQ rights", true},
		{"LGBTQ support group", "group", "LGBTQ support group", true},
		{"the Apex plan", "plan", "Apex plan", true},
		{"Apex", "plan", "Apex plan", false},
		{"our Apex plan", "plan", "Apex plan", false},
		{"Basic", "plan", "Basic", true},
		{"Basic plan", "plan", "Basic", false},
		{"T-20417 plan", "plan", "T-20417", true},
		{"tasty and easy plan", "plan", "tasty and easy plan", true},
		{"This plan", "plan", "This plan", true},
		{"Ann's family plan", "plan", "Ann's family plan", true},
	} {
		id, created, err := pp.resolve(context.Background(), c.name, c.cls, true)
		if err != nil || created != c.created || id == "" {
			t.Fatalf("%s: %q created %v, %v", c.name, id, created, err)
		}
		if got := pp.ents[id].name; got != c.shown {
			t.Errorf("%s is called %q, want %q", c.name, got, c.shown)
		}
		ids[c.name] = id
	}
	for name, others := range map[string]int{"the Apex plan": 1, "tasty and easy plan": 0, "This plan": 0,
		"Ann's family plan": 0, "LGBTQ support group": 0} {
		if e := pp.ents[ids[name]]; len(e.aliases) != others {
			t.Errorf("%s is also called %q", name, e.aliases)
		}
	}
	if ids["LGBTQ rights"] == ids["LGBTQ support group"] || ids["Apex"] != ids["the Apex plan"] {
		t.Errorf("wrong things are one: %v", ids)
	}
}

// population against the first version: discovery over the training split, then population of the training
// and the test split, compared by stats, facts and entities.

// openKnowledge makes a knowledge domain over a fresh schema that reads the registry's ontology.
func openKnowledge(t *testing.T, reg *registry.Store, review knowledge.Review) *knowledge.Knowledge {
	t.Helper()
	d := dbtest.Schema(t, knowledge.Migrations()...)
	modes := knowledge.Modes{Resolution: "off", Contradiction: "off", Summaries: "off"}
	opts := knowledge.Options{Registry: knowledge.OntologySource{Reg: reg}, Review: review, Modes: &modes}
	k, err := knowledge.Open(context.Background(), d, scope.Default, opts)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

// lineReader reads facts written one a line, as "Acme:client | bought | Gold:plan", where a side may lack its type. It
// judges as the rules do.
type lineReader struct{ *Heuristic }

// NeedsLexiconPasses is false: the lines say it all.
func (lineReader) NeedsLexiconPasses() bool { return false }

// Extract reads the lines of a chunk.
func (lineReader) Extract(_ context.Context, ch Chunk, _ *SchemaView, _ map[string]any) (*Extraction, error) {
	out := &Extraction{}
	at := 0
	for line := range strings.Lines(ch.Text) {
		quote := strings.TrimSpace(line)
		parts := strings.Split(quote, " | ")
		s, st, _ := strings.Cut(parts[0], ":")
		o, ot, _ := strings.Cut(parts[2], ":")
		out.Facts = append(out.Facts, &RawFact{Subject: s, SubjectType: st, Predicate: parts[1], Object: o,
			HasObject: true, ObjectType: ot, Status: "asserted", Quote: quote, Start: at, End: at + len(quote)})
		for i, side := range []string{s, o} {
			from := at + len(quote) - len(parts[2])
			if i == 0 {
				from = at
			}
			out.Mentions = append(out.Mentions, Mention{Text: side, Start: from, End: from + len(side),
				TypeLabel: []string{st, ot}[i]})
		}
		at += len(line)
	}
	return out, nil
}

// lineDocs spreads lines over three documents.
func lineDocs(lines []string) *memDocs {
	docs, texts := newMemDocs(), make([]string, 3)
	for i, l := range lines {
		texts[i%3] += l + "\n"
	}
	for i, t := range texts {
		id := fmt.Sprintf("d%d", i)
		docs.Put(&Document{ID: id, Body: t, SourceType: "page"}, []Chunk{{ID: id, DocID: id, End: len(t), Text: t}})
	}
	return docs
}

// Tests of the questions that are read before the facts, of facts that are looked at again.

// watched is a model whose messages are kept by step.
func watched(b *Model) (*Model, *map[string][]string) {
	asks, gen := map[string][]string{}, b.gen
	var mu sync.Mutex
	return newModel(answerFunc(func(req *gatewayv1.GenerateRequest) (map[string]any, string, error) {
		mu.Lock()
		step := req.GetContext().GetStep()
		asks[step] = append(asks[step], userText(req))
		mu.Unlock()
		resp, err := gen.Generate(context.Background(), req)
		return resp.GetStructured().AsMap(), resp.GetStopReason(), err
	}), b.cfg), &asks
}

// stepGen answers each step with one answer, none for the steps that are not listed.
func stepGen(by map[string]map[string]any) answerFunc {
	return func(req *gatewayv1.GenerateRequest) (map[string]any, string, error) {
		return by[req.GetContext().GetStep()], "end_turn", nil
	}
}

// TestQuestionsComeBeforeTheFacts shows the answered questions to the reading of the facts, and reads as ever when the
// step is off or gives nothing.
func TestQuestionsComeBeforeTheFacts(t *testing.T) {
	asked := map[string]any{"questions": []any{map[string]any{"question": "Who works for Acme?", "answer": "Alice."},
		map[string]any{"question": "Why?", "answer": ""}}}
	none := map[string]any{"facts": []any{}, "mentions": []any{}, "hints": []any{}}
	on, text := context.Background(), "Alice works for Acme."
	off := kset.WithOverrides(on, &settingsv1.Settings{Llm: &settingsv1.LLM{
		DisabledSteps: []string{"questions"}}})
	for name, c := range map[string]struct {
		ctx    context.Context
		on     bool
		answer map[string]any
		calls  int
		want   bool
	}{"asked": {on, true, asked, 1, true}, "not wanted": {on, false, asked, 0, false},
		"step off": {off, true, asked, 0, false}, "no answer": {on, true, nil, 1, false}} {
		cfg := defaultModelConfig()
		cfg.Gleanings, cfg.Questions = 0, c.on
		b, asks := watched(newModel(stepGen(map[string]map[string]any{"questions": c.answer, "extract": none}), cfg))
		if _, err := b.Extract(c.ctx, Chunk{Text: text}, &SchemaView{}, map[string]any{}); err != nil {
			t.Fatal(err)
		}
		user := (*asks)["extract"][0]
		if len((*asks)["questions"]) != c.calls || strings.Contains(user, "- Who works for Acme? Alice.") != c.want ||
			strings.Contains(user, "Why?") {
			t.Errorf("%s: %v", name, *asks)
		}
	}
}

// repairing are the parameters of a population that looks at facts again.
func repairing() PopParams {
	p := DefaultPopParams()
	p.Repair = true
	return p
}

// saying is one fact of a model's answer, read from a quote.
func saying(subject, stype, predicate, object, otype, quote string) map[string]any {
	return map[string]any{"subject": subject, "subject_type": stype, "predicate": predicate, "object": object,
		"object_type": otype, "value": "", "datatype": "", "status": "asserted", "quote": quote, "speaker": "",
		"confidence": 0.95, "valid_from": "", "valid_to": "", "time_phrase": ""}
}

// readsAs is a model that reads some facts, picks an option in a repair and says yes to every check of a fact.
func readsAs(option int, facts ...any) *Model {
	cfg := defaultModelConfig()
	cfg.Gleanings, cfg.Workers = 0, 1
	return newModel(stepGen(map[string]map[string]any{
		"extract": {"mentions": []any{}, "facts": facts, "hints": []any{}}, "repair": {"index": option},
		"verify": {"supported": true, "confidence": 0.9}}), cfg)
}

// TestATurnedFactDoubtsTheMissingName keeps the doubt about the name that the document never has, whichever end it is
// at after the repair.
func TestATurnedFactDoubtsTheMissingName(t *testing.T) {
	w, text := newJobWorld(t), "They employ Alice."
	got := w.readWith(readsAs(0, saying("Zorblax", "company", "works for", "Alice", "person", text)), text,
		"2026-05-01", repairing())
	if len(got) != 1 || store.Str(got[0], "status") != "pending" {
		t.Fatalf("read %v", got)
	}
	why := strings.Join(store.Strings(store.Map(got[0], "features"), "violations"), " ")
	if !strings.Contains(why, "never names Zorblax") {
		t.Errorf("it waits because of %q", why)
	}
}

// picking is a population over the ontology of mapper whose model answers every repair with one option.
func picking(t *testing.T, option int) (*population, *map[string][]string) {
	t.Helper()
	b, asks := watched(newModel(stepGen(map[string]map[string]any{"repair": {"index": option}}),
		defaultModelConfig()))
	pp := mapper(t, b)
	pp.p.Repair = true
	return pp, asks
}

// TestAModelPicksThePropertyThatFits offers the properties that fit the two ends and takes the answer, also when it
// turns the fact around, and keeps the words that were read.
func TestAModelPicksThePropertyThatFits(t *testing.T) {
	f := &RawFact{Subject: "Mel", Object: "the parade", HasObject: true, Predicate: "was angry at", Quote: "Mel fumed."}
	pp, asks := picking(t, 0)
	m := pp.repairRelation(context.Background(), f, propRef{}, false, "artist", "event")
	if m == nil || m.ref.id != "upset" || m.how != "repaired" || f.Predicate != "was angry at" {
		t.Fatalf("repaired %+v", m)
	}
	if m.f.Subject != "the parade" || m.f.Predicate != "upset" || m.f.asRead().Predicate != "was angry at" {
		t.Errorf("the fact is now %+v", m.f)
	}
	has(t, (*asks)["repair"][0], "0. (the parade) -[upset]-> (Mel)")
	years := &RawFact{Subject: "Mel", Value: "41", HasValue: true, Predicate: "years old", Quote: "Mel is 41."}
	if m := pp.repairAttribute(context.Background(), years, "", "artist", "integer"); m == nil || m.ref.id != "age" {
		t.Errorf("attribute %+v", m)
	}
}

// treeOver is a backend that proposes a hierarchy and otherwise works by rules.
type treeOver struct {
	Backend
	parents map[string][]string
}

// ProposeParents gives the hierarchy.
func (b treeOver) ProposeParents(context.Context, []string, int) (map[string][]string, error) {
	return b.parents, nil
}

// TestAProposedTreeGivesCandidates adds the parents of a proposed hierarchy to what the documents say, when asked.
func TestAProposedTreeGivesCandidates(t *testing.T) {
	for _, whole := range []bool{false, true} {
		p := DefaultParams()
		p.WholeTree = whole
		d := newDiscovery(nil, nil, nil, treeOver{NewHeuristic(), map[string][]string{"gas station": {"building"},
			"building": {"building", "nowhere"}}}, p)
		d.cl = map[string]*cluster{"g": {label: "gas station"}, "b": {label: "building"}, "x": {label: "car"}}
		got := map[string]*counter[string]{}
		d.proposedTree(context.Background(), func(k string) *counter[string] {
			if got[k] == nil {
				got[k] = newCounter[string]()
			}
			return got[k]
		})
		ks := slices.Collect(maps.Keys(got))
		if whole != slices.Equal(ks, []string{"g"}) || (whole && got["g"].get("b") == 0) {
			t.Errorf("asked %v: candidates for %v", whole, ks)
		}
	}
}

// TestTheReaderRefusesOddNumbers checks the parameters of the new parts.
func TestTheReaderRefusesOddNumbers(t *testing.T) {
	for _, p := range []readerParams{{Examples: -1}, {Relations: -1}} {
		if p.Check() == nil {
			t.Errorf("%+v was taken", p)
		}
	}
	if err := (readerParams{Examples: 6, Relations: 20}).Check(); err != nil {
		t.Error(err)
	}
}

// Quotes that differ from their text, and the later parts of a long table.

const saidText = "Sam: Thanks.\nDana: Acme Corp’s on the Summit plan —\n" +
	"we moved in March. Is Beta unable to pay $1,500?\n"

// TestAQuoteMayDifferInCaseSpacingAndPunctuationOnly finds a quote and gives back the words of the text, and finds none
// that changes, adds or leaves out a word.
func TestAQuoteMayDifferInCaseSpacingAndPunctuationOnly(t *testing.T) {
	for _, c := range []struct{ text, quote, want string }{
		{saidText, "Acme Corp’s on the Summit plan", "Acme Corp’s on the Summit plan"},
		{saidText, "acme corp's on the Summit plan", "Acme Corp’s on the Summit plan"},
		{saidText, "Acme Corp’s on the Summit plan - we moved in March.",
			"Acme Corp’s on the Summit plan —\nwe moved in March."},
		{saidText, "is Beta unable to pay $1500", ""},
		{saidText, "is  Beta unable to pay $1,500.", "Is Beta unable to pay $1,500?"},
		{saidText, "Able to pay $1,500", ""},
		{saidText, "Acme Corp's not on the Summit plan", ""},
		{saidText, "Acme Corp's on the Apex plan", ""},
		{saidText, "Acme Corp's on the plan", ""},
		{saidText, "...", ""},
		{saidText, "", ""},
		{"| A | B |\n| Acme  | Summit |\n| Beta | Apex |", "| acme | Summit |", "| Acme  | Summit |"},
	} {
		start, end, ok := findQuote(c.text, c.quote)
		if got := sl(c.text, start, end); got != c.want || ok != (c.want != "") {
			t.Errorf("%q: %q %v, want %q", c.quote, got, ok, c.want)
		}
	}
}

// Tests of the references: which kind they are of, and what is no thing at all.

// dxOf is a document that says one thing about each pair of names.
func dxOf(id string, facts ...RawFact) *DocExtraction {
	dx := &DocExtraction{DocID: id}
	for _, f := range facts {
		f.HasObject = f.Object != ""
		dx.Facts = append(dx.Facts, &f)
		dx.Mentions = append(dx.Mentions, Mention{Text: f.Subject, TypeLabel: f.SubjectType})
	}
	return dx
}

// TestIdleCodesAreValues keeps a coded thing that something is said about, and makes text of a code that only stands
// at the end of a fact.
func TestIdleCodesAreValues(t *testing.T) {
	const trace, device = "4bf92f3577b34da6a3ce929d0e0e4736", "550e8400-e29b-41d4-a716-446655440000"
	dx := dxOf("d", RawFact{Subject: "#incident-1", SubjectType: "incident", Predicate: "has trace", Object: trace,
		ObjectType: "trace id"}, RawFact{Subject: device, SubjectType: "device", Predicate: "runs", Object: "Edge"},
		RawFact{Subject: "#incident-1", SubjectType: "incident", Predicate: "hit", Object: device,
			ObjectType: "device"})
	tidyRefs([]*DocExtraction{dx}, func(string) bool { return false })
	if f := dx.Facts[0]; f.HasObject || f.Value != trace {
		t.Errorf("the trace is still a thing: %+v", f)
	}
	if f := dx.Facts[2]; !f.HasObject || f.ObjectType != "device" {
		t.Errorf("the device is no thing any more: %+v", f)
	}
}

// TestShortFor compares words with their short forms.
func TestShortFor(t *testing.T) {
	for _, c := range []struct {
		short, long string
		ok          bool
	}{{"inc", "incident", true}, {"tck", "ticket", true}, {"", "order", true}, {"pay", "chk", false},
		{"cident", "incident", false}, {"incident", "inc", false}} {
		if shortFor(c.short, c.long) != c.ok {
			t.Errorf("%q for %q", c.short, c.long)
		}
	}
}

// TestRulesReadReferences finds the numbered names in a chat without a model, and leaves amounts alone.
func TestRulesReadReferences(t *testing.T) {
	text := "#incident-123 affects Checkout. The order 1002 costs 1002 euros. We lost 50 orders in checkout-7f9c4-x2k."
	ch := Chunk{Text: text, SourceType: "page",
		Segments: []Segment{{End: utf8.RuneCountInString(text), Kind: "section"}}}
	ex, err := NewHeuristic().Extract(context.Background(), ch, &SchemaView{TypeLexicon: []string{"order"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, m := range ex.Mentions {
		got[m.Text] = true
	}
	for name, want := range map[string]bool{"#incident-123": true, "order 1002": true, "checkout-7f9c4-x2k": true,
		"lost 50": false, "costs 1002": false} {
		if got[name] != want {
			t.Errorf("%s found: %v, in %v", name, got[name], got)
		}
	}
}

// ExtractionService end to end over the registry, knowledge and extraction schemas: discovery then population as
// runs, the run list, cancel, preview, and the backend the settings pick.

// openService makes the service over fresh schemas and the fixture's documents.
func openService(t *testing.T) (*Service, *fixture) {
	t.Helper()
	fx, docs := loadFixture(t)
	reg := openRegistry(t)
	d := dbtest.Schema(t, Migrations()...)
	st, err := store.Open(context.Background(), d, scope.Default, Tables...)
	if err != nil {
		t.Fatal(err)
	}
	k := openKnowledge(t, reg, knowledge.NewMemReview())
	return &Service{St: st, Reg: reg, K: k, Docs: docs, Gen: &fakeGen{}}, fx
}

// hasOntology tells whether there is an active class.
func hasOntology(t *testing.T, s *Service) bool {
	t.Helper()
	o, err := s.Reg.Ontology(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	return len(o.ActiveClasses()) > 0
}

// checkRunMetrics expects one discovery that worked and the facts of a population among what was sent.
func checkRunMetrics(t *testing.T, mem *telemetry.Memory) {
	t.Helper()
	if n := mem.Total("argus.runs", map[string]string{"kind": "discovery", "algorithm": "evidence",
		"outcome": "done"}); n != 1 {
		t.Errorf("%v discovery runs were counted, want 1", n)
	}
	for _, m := range []string{"argus.run.documents", "argus.run.duration", "argus.discovery.ops"} {
		if mem.Total(m, nil) == 0 {
			t.Errorf("%s was not sent", m)
		}
	}
	if mem.Total("argus.extraction.facts", map[string]string{"outcome": "committed"}) == 0 {
		t.Error("no committed facts were counted")
	}
}

// TestServiceRunsDiscoveryThenPopulation runs both kinds and reads them back.
func TestServiceRunsDiscoveryThenPopulation(t *testing.T) {
	mem := &telemetry.Memory{}
	telemetry.Use(mem)
	defer telemetry.Use(telemetry.Null{})
	s, fx := openService(t)
	ctx := context.Background()
	if hasOntology(t, s) {
		t.Fatal("there is an ontology before discovery")
	}
	if _, err := s.StartPopulation(ctx, &extractionv1.StartPopulationRequest{
		DocumentIds: fx.Train[:1]}); err != nil {
		t.Fatal(err)
	}
	dID := discover(t, s, fx)
	pID := populate(t, s, fx)
	checkRuns(t, s)
	checkRunMetrics(t, mem)
	_, err := s.CancelRun(ctx, &extractionv1.GetRunRequest{Id: pID})
	if rpc.CodeOf(err) != connect.CodeFailedPrecondition {
		t.Fatalf("cancel a finished run: %v", err)
	}
	g, err := s.GetRun(ctx, &extractionv1.GetRunRequest{Id: dID})
	if err != nil || g.GetKind() != "discovery" {
		t.Fatalf("get %v %v", g, err)
	}
	pr, err := s.Preview(ctx, &extractionv1.PreviewRequest{DocumentId: fx.Test[0]})
	if err != nil || len(pr.GetTriples()) == 0 {
		t.Fatalf("preview %v %v", pr, err)
	}
}

// TestPreviewReadsAText previews a text that is not stored, as a page and as a conversation.
func TestPreviewReadsAText(t *testing.T) {
	s, fx := openService(t)
	discover(t, s, fx)
	s.Unstored = func(_ context.Context, id, text, format string) (*documents.Document, []documents.Passage, error) {
		if format == "docx" {
			return nil, nil, fault.Invalid("no text")
		}
		return &documents.Document{ID: id, SourceType: "page", Body: text}, []documents.Passage{{ID: id + "-0",
			DocID: id, End: utf8.RuneCountInString(text), Text: text}}, nil
	}
	got, err := s.Preview(t.Context(), &extractionv1.PreviewRequest{
		Text: "Acme Corp uses Slack. Acme Corp does not use Jira."})
	if err != nil {
		t.Fatal(err)
	}
	stances := map[string]bool{}
	for _, x := range got.GetTriples() {
		stances[x.GetAssertionStatus()] = true
	}
	if !stances["asserted"] {
		t.Errorf("read %v", got)
	}
	_, err = s.Preview(t.Context(), &extractionv1.PreviewRequest{Text: "x", Format: "docx"})
	if rpc.CodeOf(err) != connect.CodeInvalidArgument {
		t.Errorf("a format that is no text: %v", err)
	}
}

// discover runs discovery over the training documents, checks it and returns its run id.
func discover(t *testing.T, s *Service, fx *fixture) string {
	t.Helper()
	ctx := context.Background()
	d, err := s.StartDiscovery(ctx, &extractionv1.StartDiscoveryRequest{DocumentIds: fx.Train})
	if err != nil {
		t.Fatal(err)
	}
	if d.GetState() != "done" || d.GetStatementsProposed() != 38 || d.GetRegistryChangesetId() == "" {
		t.Fatalf("discovery %v", d)
	}
	if !hasOntology(t, s) {
		t.Fatal("no ontology after discovery")
	}
	return d.GetId()
}

// populate runs population over the training documents, checks it and returns its run id.
func populate(t *testing.T, s *Service, fx *fixture) string {
	t.Helper()
	p, err := s.StartPopulation(context.Background(),
		&extractionv1.StartPopulationRequest{DocumentIds: fx.Train})
	if err != nil {
		t.Fatal(err)
	}
	if p.GetState() != "done" || p.GetFactsWritten() != 318 || p.GetDocuments() != int32(len(fx.Train)) {
		t.Fatalf("population %v", p)
	}
	return p.GetId()
}

// checkReading fails unless what is kept about the reading of a document adds up, and one that was never read has none.
func checkReading(t *testing.T, s *Service, id string) {
	t.Helper()
	r, err := s.GetReading(context.Background(), &extractionv1.GetReadingRequest{DocumentId: id})
	if err != nil {
		t.Fatal(err)
	}
	if left := r.GetRead() - r.GetNotInText() - r.GetNoPlace(); r.GetPieces() == 0 || r.GetAt() == "" || left <= 0 ||
		r.GetUsable()+r.GetWaiting()+r.GetRefused()+r.GetKnown() > left {
		t.Errorf("reading %v", r)
	}
	var steps []string
	for _, x := range r.GetSteps() {
		steps = append(steps, x.GetStep())
	}
	if !slices.Equal(steps, []string{"read", "verify", "map", "write"}) {
		t.Errorf("steps %v", steps)
	}
	_, err = s.GetReading(context.Background(), &extractionv1.GetReadingRequest{DocumentId: "doc_none"})
	if rpc.CodeOf(err) != connect.CodeNotFound {
		t.Errorf("a document that was never read: %v", err)
	}
}

// checkRuns fails unless the three runs are listed and only the population before discovery failed.
func checkRuns(t *testing.T, s *Service) {
	t.Helper()
	l, err := s.ListRuns(context.Background(), &extractionv1.ListRunsRequest{})
	if err != nil || len(l.GetRuns()) != 3 {
		t.Fatalf("runs %v %v", l, err)
	}
	failed := 0
	for _, r := range l.GetRuns() {
		if r.GetState() == "failed" {
			failed++
			if r.GetError() != ErrNoOntology.Error() {
				t.Fatalf("error %q", r.GetError())
			}
		}
	}
	if failed != 1 {
		t.Fatalf("%d failed runs", failed)
	}
}

// Tests of what the class of a thing rests on: the text itself before the label of a speaker, and more documents
// before fewer.

// Tests of what the rules read from tables: which kind of thing a row is about, that one sheet is enough to learn a new
// kind, and that a row finds its header without a look at the rest of a long document.

// TestRowType names the kind of thing the rows of a table are about.
func TestRowType(t *testing.T) {
	for _, c := range [][3]string{{"Customer", "", "customer"}, {"Customer name", "Accounts", "customer"},
		{"Name", "Export > Suppliers", "supplier"}, {"Name", "Notes of the last call this week", "name"},
		{"Name", "Overview", "name"}, {"Title", "Books", "book"}, {"Name", "", "name"}} {
		if got := rowType(c[0], c[1]); got != c[2] {
			t.Errorf("%q under %q is %q, want %q", c[0], c[1], got, c[2])
		}
	}
}

// Tests that what people corrected reaches the extraction prompt in words, and never by an id.

// taught is the schema part of the extraction prompt as the ontology and the corrections are now.
func (w *jobWorld) taught() string {
	w.t.Helper()
	o, err := w.reg.Ontology(w.ctx, "")
	if err != nil {
		w.t.Fatal(err)
	}
	v, err := SchemaViewOf(w.ctx, o, w.k.Review(), true, nil)
	if err != nil {
		w.t.Fatal(err)
	}
	return schemaText(v, false)
}

// rule keeps one more rule.
func (w *jobWorld) rule(kind string, payload map[string]any) {
	w.t.Helper()
	if _, err := w.k.Review().AddRule(w.ctx, kind, payload, "ann", "review"); err != nil {
		w.t.Fatal(err)
	}
}

// has checks that the prompt holds each text.
func has(t *testing.T, prompt string, want ...string) {
	t.Helper()
	for _, s := range want {
		if !strings.Contains(prompt, s) {
			t.Errorf("the prompt lacks %s:\n%s", s, prompt)
		}
	}
}

// TestOldAndOutdatedCorrections reads corrections kept with ids only, and those about a class or property that is gone.
func TestOldAndOutdatedCorrections(t *testing.T) {
	w := newJobWorld(t)
	for _, o := range []string{"ent_123", "<nil>"} {
		w.rule("fact_example", map[string]any{"property": "p_works", "object": o, "quote": "q " + o,
			"verdict": "corrected"})
	}
	w.rule("fact_example", map[string]any{"property": "prp_gone", "quote": "Lost.", "verdict": "reject"})
	w.rule("type_example", map[string]any{"class": "cls_gone", "name": "Nobody"})
	p := w.taught()
	has(t, p, `{"property": "works for", "quote": "q ent_123", "verdict": "corrected"}`)
	if strings.Contains(p, "Lost.") || strings.Contains(p, "Nobody") || strings.Contains(p, `"object"`) {
		t.Errorf("the prompt teaches what is gone:\n%s", p)
	}
}

// TestRejectedNames keeps rejected classes and properties apart, and drops a name that is in use again.
func TestRejectedNames(t *testing.T) {
	w := newJobWorld(t)
	w.rule("forbid_type", map[string]any{"label": "team"})
	w.rule("forbid_type", map[string]any{"label": "person"})
	w.rule("forbid_property", map[string]any{"label": "has thing"})
	w.rule("forbid_property", map[string]any{"label": "works for"})
	has(t, w.taught(), "never use them as a type: team\n", "never use them as a predicate: has thing")
}

// Tests of facts whose subject the document never names.

// stranger reads like the rules, and says of the first fact of every chunk that it is about somebody else.
type stranger struct {
	*Heuristic
}

// Extract reads a chunk.
func (s stranger) Extract(ctx context.Context, ch Chunk, v *SchemaView, dc map[string]any) (*Extraction, error) {
	ex, err := s.Heuristic.Extract(ctx, ch, v, dc)
	if err == nil && len(ex.Facts) > 0 {
		ex.Facts[0].Subject = "Zzyzx Holdings"
	}
	return ex, err
}

// TestAFactAboutAStrangerWaits populates with a reader that names a subject which is in no document. Those facts are
// kept and wait for a person, and the others count.
func TestAFactAboutAStrangerWaits(t *testing.T) {
	fx, docs := loadFixture(t)
	reg, review, ctx := openRegistry(t), knowledge.NewMemReview(), context.Background()
	disc := newDiscovery(docs, reg, review, NewHeuristic(), DefaultParams())
	if _, err := disc.Run(ctx, fx.Train, "", ""); err != nil {
		t.Fatal(err)
	}
	k := openKnowledge(t, reg, review)
	stats, err := newPopulation(docs, reg, k, stranger{NewHeuristic()}, DefaultPopParams()).Run(ctx, fx.Test, "")
	if err != nil {
		t.Fatal(err)
	}
	facts, err := k.AllFacts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	waiting, counting := 0, 0
	for _, a := range facts {
		doubt := slices.Contains(store.Strings(store.Map(a, "features"), "violations"),
			knowledge.NeverNamed("Zzyzx Holdings"))
		switch st := store.Str(a, "status"); {
		case doubt && st == "pending":
			waiting++
		case doubt:
			t.Errorf("%v is %s", a["id"], st)
		case st == "committed":
			counting++
		}
	}
	if waiting == 0 || counting == 0 || stats["subject_unnamed"].(int) < waiting {
		t.Errorf("%d wait and %d count, stats %v", waiting, counting, stats)
	}
}

// Steps that ask a model do not wait for each other, and decide the same as one after the other.

// slow answers like the rules, takes a moment for it, and counts how many questions of a step are open at once.
type slow struct {
	*Heuristic
	seen *peaks
	at   int // questions at once, 0 for one after the other
}

// peaks is the most questions of a step that were open at the same time.
type peaks struct {
	mu        sync.Mutex
	now, most map[string]int
}

// open counts a question in, and out again when the function it returns is called.
func (p *peaks) open(step string) func() {
	p.mu.Lock()
	p.now[step]++
	p.most[step] = max(p.most[step], p.now[step])
	p.mu.Unlock()
	time.Sleep(2 * time.Millisecond)
	return func() {
		p.mu.Lock()
		p.now[step]--
		p.mu.Unlock()
	}
}

// Workers is how many questions may be open at once.
func (s slow) Workers() int { return s.at }

// DiscoveryViews is how many readings discovery compares.
func (s slow) DiscoveryViews() int { return 3 }

// ForView is the same for every reading.
func (s slow) ForView(int) Backend { return s }

// Extract reads a chunk.
func (s slow) Extract(ctx context.Context, ch Chunk, v *SchemaView, dc map[string]any) (*Extraction, error) {
	defer s.seen.open("extract")()
	return s.Heuristic.Extract(ctx, ch, v, dc)
}

// Define writes a definition that does not begin with what the class is, so that its parent has to be asked for.
func (s slow) Define(ctx context.Context, c ConceptCard, usages []string) (string, error) {
	defer s.seen.open("define")()
	text, err := s.Heuristic.Define(ctx, c, usages)
	return "In these texts: " + text, err
}

// ChooseParent picks a parent. There are few to ask about, so each takes long enough to meet the next one.
func (s slow) ChooseParent(ctx context.Context, c ConceptCard, among []ConceptCard) (int, float64, error) {
	defer s.seen.open("parent")()
	time.Sleep(100 * time.Millisecond)
	return s.Heuristic.ChooseParent(ctx, c, among)
}

// Verify checks a fact.
func (s slow) Verify(ctx context.Context, f *RawFact, span string) (bool, float64, error) {
	defer s.seen.open("verify")()
	return s.Heuristic.Verify(ctx, f, span)
}

// TestQuestionsDoNotWaitForEachOther runs discovery with one question at a time and with six.
func TestQuestionsDoNotWaitForEachOther(t *testing.T) {
	fx, docs := loadFixture(t)
	propose := func(at int) ([]string, *peaks) {
		reg, ctx := openRegistry(t), context.Background()
		be := slow{NewHeuristic(), &peaks{now: map[string]int{}, most: map[string]int{}}, at}
		res, err := newDiscovery(docs, reg, nil, be, DefaultParams()).Run(ctx, fx.Train, "", "")
		if err != nil {
			t.Fatal(err)
		}
		rows, err := reg.St.Rows(ctx, registry.ChangeOps, store.Query{
			Where: expr.Eq("changeset_id", res.ChangesetID), Order: []expr.Order{expr.Asc("idx")}})
		if err != nil {
			t.Fatal(err)
		}
		var ops []map[string]any
		for _, r := range rows {
			ops = append(ops, store.Map(r, "op"))
		}
		return labelled(ops), be.seen
	}
	one, _ := propose(0)
	six, seen := propose(6)
	if len(one) < 30 {
		t.Fatalf("only %d ops", len(one))
	}
	diff(t, "ops", one, six)
	for step, least := range map[string]int{"extract": 7, "define": 4, "parent": 2} {
		if seen.most[step] < least {
			t.Errorf("%s: at most %d at once, want at least %d", step, seen.most[step], least)
		}
	}
}

// stuck reads every chunk but the first at once, and the first only when a fact of another one was checked.
type stuck struct {
	slow
	first   string
	checked chan struct{}
	once    *sync.Once
}

// Extract holds the first chunk back.
func (s stuck) Extract(ctx context.Context, ch Chunk, v *SchemaView, dc map[string]any) (*Extraction, error) {
	if ch.Text == s.first {
		select {
		case <-s.checked:
		case <-time.After(10 * time.Second):
			return nil, context.DeadlineExceeded
		}
	}
	return s.Heuristic.Extract(ctx, ch, v, dc)
}

// Verify tells that a fact was checked.
func (s stuck) Verify(ctx context.Context, f *RawFact, span string) (bool, float64, error) {
	s.once.Do(func() { close(s.checked) })
	return s.Heuristic.Verify(ctx, f, span)
}

// TestFactsAreCheckedWhileOthersAreRead has a chunk that is not read before a fact of another one was checked.
func TestFactsAreCheckedWhileOthersAreRead(t *testing.T) {
	fx, docs := loadFixture(t)
	ctx := context.Background()
	chunks, err := docs.Chunks(ctx, fx.Train[0])
	if err != nil {
		t.Fatal(err)
	}
	be := stuck{slow: slow{NewHeuristic(), &peaks{now: map[string]int{}, most: map[string]int{}}, 4},
		first: chunks[0].Text, checked: make(chan struct{}), once: &sync.Once{}}
	start := time.Now()
	prefetch(ctx, docs, be, fx.Train, &SchemaView{}, true, nil)
	if took := time.Since(start); took > 9*time.Second {
		t.Errorf("facts wait until everything is read: %v", took)
	}
}

// slowGen counts the requests that are under way.
type slowGen struct {
	fakeGen
	seen *peaks
}

// Generate takes a moment to answer.
func (g *slowGen) Generate(ctx context.Context, r *gatewayv1.GenerateRequest) (*gatewayv1.GenerateResponse, error) {
	defer g.seen.open("request")()
	return g.fakeGen.Generate(ctx, r)
}

// TestWorkersIsTheMostRequestsAtOnce reads facts and discovers with a model that takes four requests at once.
func TestWorkersIsTheMostRequestsAtOnce(t *testing.T) {
	fx, docs := loadFixture(t)
	cfg := defaultModelConfig()
	cfg.Workers = 4
	for name, work := range map[string]func(be Backend) error{
		"reading": func(be Backend) error {
			prefetch(context.Background(), docs, be, fx.Train, &SchemaView{}, true, nil)
			return nil
		},
		"discovery": func(be Backend) error {
			_, err := newDiscovery(docs, openRegistry(t), nil, be, DefaultParams()).Run(context.Background(), fx.Train,
				"", "")
			return err
		},
	} {
		g := &slowGen{fakeGen{answers: modelAnswers()}, &peaks{now: map[string]int{}, most: map[string]int{}}}
		if err := work(newModel(g, cfg)); err != nil {
			t.Fatal(err)
		}
		if most := g.seen.most["request"]; most != 4 {
			t.Errorf("%s: %d requests at once, want 4", name, most)
		}
	}
}

// oneFails is a backend whose second reading fails while the others wait to be ended.
type oneFails struct {
	slow
	view int
}

// ForView is one reading.
func (s oneFails) ForView(i int) Backend { return oneFails{s.slow, i} }

// Extract fails in the second reading and waits in the others.
func (s oneFails) Extract(ctx context.Context, _ Chunk, _ *SchemaView, _ map[string]any) (*Extraction, error) {
	if s.view == 1 {
		return nil, errors.New("the model is away")
	}
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-time.After(10 * time.Second):
		return &Extraction{}, nil
	}
}

// TestTheFirstFailedReadingEndsTheOthers checks that discovery does not wait for readings that nobody will use.
func TestTheFirstFailedReadingEndsTheOthers(t *testing.T) {
	fx, docs := loadFixture(t)
	be := oneFails{slow: slow{NewHeuristic(), &peaks{now: map[string]int{}, most: map[string]int{}}, 4}}
	start := time.Now()
	_, err := newDiscovery(docs, openRegistry(t), nil, be, DefaultParams()).Run(context.Background(), fx.Train, "", "")
	if err == nil || !strings.Contains(err.Error(), "the model is away") || time.Since(start) > 9*time.Second {
		t.Errorf("%v after %v", err, time.Since(start))
	}
}

// TestManyWordingsAreComparedInTime checks that wordings that connect the same things are found, also said the other
// way round, and that a file with tens of thousands of wordings does not take minutes.
func TestManyWordingsAreComparedInTime(t *testing.T) {
	obs := map[string]*predObs{}
	say := func(wording string, pairs ...pair) {
		obs[wording] = newPredObs()
		for _, p := range pairs {
			obs[wording].pairs[p] = strset{"doc": true}
		}
	}
	say("a owns", pair{"x", "1"}, pair{"y", "2"})
	say("b holds", pair{"x", "1"}, pair{"y", "2"}, pair{"z", "3"})
	say("c owned by", pair{"1", "x"}, pair{"2", "y"})
	say("d once", pair{"x", "1"})
	const many = 60000
	for i := range many {
		say(fmt.Sprintf("n%d relies on", i), pair{fmt.Sprintf("s%d", i), "one"}, pair{fmt.Sprintf("s%d", i), "two"})
	}
	keys := slices.Sorted(maps.Keys(obs))
	start := time.Now()
	if got := alike(obs, keys, false); !slices.Equal(got, [][2]string{{"a owns", "b holds"}}) {
		t.Fatalf("alike without inverses: %v", got)
	}
	want := [][2]string{{"a owns", "b holds"}, {"a owns", "c owned by"}, {"b holds", "c owned by"}}
	if got := alike(obs, keys, true); !slices.Equal(got, want) {
		t.Fatalf("alike with inverses: %v", got)
	}
	if took := time.Since(start); took > 20*time.Second {
		t.Fatalf("%d wordings took %s", many, took)
	}
}

// How much has to speak for a class or property.

// limitsOf gives a context whose settings ask for this evidence.
func limitsOf(e *settingsv1.Evidence) context.Context {
	return kset.WithOverrides(context.Background(), &settingsv1.Settings{Evidence: e})
}

// TestEvidenceStandard keeps the settings and the parameters of discovery at the same standard.
func TestEvidenceStandard(t *testing.T) {
	got, byAlgorithm := needed(context.Background())
	d := DefaultParams()
	want := Params{MinInstances: d.MinInstances, MinDocs: d.MinDocs, MinPairs: d.MinPairs, LinkPairs: d.LinkPairs,
		MinShare: d.MinShare}
	if got != want || byAlgorithm {
		t.Errorf("the settings ask for %+v, discovery for %+v", got, want)
	}
	if n := Window(context.Background()); n != compareWith {
		t.Errorf("%d documents are compared, want %d", n, compareWith)
	}
}

// TestDocumentsNeeded counts the documents that a share asks for, and how many have to be looked at for it.
func TestDocumentsNeeded(t *testing.T) {
	for _, c := range []struct {
		least         int
		share         float64
		docs          int
		needs, window int
	}{{2, 0, 1000, 2, 10}, {8, 0, 1000, 8, 16}, {2, 0.05, 10, 2, 80}, {2, 0.05, 40, 2, 80}, {2, 0.05, 41, 3, 80},
		{2, 0.05, 1000, 50, 80}, {2, 0.1, 30, 3, 40}, {2, 0.001, 100, 2, mostCompared}} {
		p := DefaultParams()
		p.MinDocs, p.MinShare = c.least, c.share
		if n, w := p.docsOf(c.docs), p.window(); n != c.needs || w != c.window {
			t.Errorf("%+v: needs %d, window %d", c, n, w)
		}
	}
}

// TestEvidenceRefused refuses support that everything or nothing has, as parameters of the algorithm.
func TestEvidenceRefused(t *testing.T) {
	for _, change := range []func(*Params){func(p *Params) { p.MinDocs = 0 }, func(p *Params) { p.LinkPairs = -1 },
		func(p *Params) { p.MinShare = 0.6 }, func(p *Params) { p.MinShare = math.NaN() }} {
		p := DefaultParams()
		if change(&p); p.Check() == nil {
			t.Errorf("%+v passed", p)
		}
	}
	if err := DefaultParams().Check(); err != nil {
		t.Error(err)
	}
}

// TestEvidenceSettings finds less with higher limits in the settings, and lets the algorithm's own parameters win. The
// texts define their classes, which is enough for those, so mostly properties go.
func TestEvidenceSettings(t *testing.T) {
	found := func(set *settingsv1.Settings) int {
		s, fx := openService(t)
		ctx := kset.WithOverrides(context.Background(), set)
		if _, err := s.StartDiscovery(ctx, &extractionv1.StartDiscoveryRequest{DocumentIds: fx.Train}); err != nil {
			t.Fatal(err)
		}
		o, err := s.Reg.Ontology(ctx, "")
		if err != nil {
			t.Fatal(err)
		}
		return len(o.ActiveClasses()) + len(o.ActiveProperties(""))
	}
	standard := found(nil)
	for name, e := range map[string]*settingsv1.Evidence{"documents": {Documents: new(int32(40))},
		"share": {DocumentShare: new(0.5)}, "pairs": {Pairs: new(int32(30))}} {
		if n := found(&settingsv1.Settings{Evidence: e}); n >= standard {
			t.Errorf("%s: %d found, the standard finds %d", name, n, standard)
		}
	}
	own, err := structpb.NewStruct(map[string]any{"min_docs": 2})
	if err != nil {
		t.Fatal(err)
	}
	set := &settingsv1.Settings{Evidence: &settingsv1.Evidence{Documents: new(int32(40))},
		Algorithms: map[string]*settingsv1.Algorithm{"discovery": {Params: own}}}
	if n := found(set); n != standard {
		t.Errorf("with the algorithm's own parameter %d were found, want %d", n, standard)
	}
	if p, by := needed(kset.WithOverrides(context.Background(), set)); p.MinDocs != 2 || !by {
		t.Errorf("needed %+v, by the algorithm %v", p, by)
	}
}

// TestPreviewEvidence says what other limits mean for what was read, and changes nothing.
func TestPreviewEvidence(t *testing.T) {
	s, fx := openService(t)
	discover(t, s, fx)
	populate(t, s, fx)
	ask := func(ctx context.Context, e *settingsv1.Evidence) *extractionv1.PreviewEvidenceResponse {
		t.Helper()
		out, err := s.PreviewEvidence(ctx, &extractionv1.PreviewEvidenceRequest{Evidence: e})
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	ctx := context.Background()
	now, more := ask(ctx, nil), ask(ctx, &settingsv1.Evidence{DocumentShare: new(0.5)})
	if now.GetPresentTotal() == 0 || now.GetPresentEnough() == 0 || now.GetDocumentsNeeded() != 2 {
		t.Errorf("as it is: %v", now)
	}
	if more.GetPresentTotal() != now.GetPresentTotal() || more.GetPresentEnough() >= now.GetPresentEnough() ||
		more.GetDocumentsNeeded() != (now.GetDocuments()+1)/2 {
		t.Errorf("with half of the documents: %d of %d have enough, %d of %d documents needed",
			more.GetPresentEnough(), more.GetPresentTotal(), more.GetDocumentsNeeded(), more.GetDocuments())
	}
	if first := more.GetPresent()[0]; first.GetEnough() || first.GetId() == "" {
		t.Errorf("the least supported is not first: %v", first)
	}
	saved := ask(limitsOf(&settingsv1.Evidence{Examples: new(int32(9))}), nil)
	if saved.GetEvidence().GetExamples() != 9 {
		t.Errorf("the saved limits are not used: %v", saved.GetEvidence())
	}
	if _, err := s.PreviewEvidence(ctx, &extractionv1.PreviewEvidenceRequest{
		Evidence: &settingsv1.Evidence{Documents: new(int32(0))}}); rpc.CodeOf(err) != connect.CodeInvalidArgument {
		t.Errorf("no documents at all: %v", err)
	}
}

// TestMissingWords counts a word without a place once for each thing it was said about, and leaves out what is known.
func TestMissingWords(t *testing.T) {
	s, fx := openService(t)
	discover(t, s, fx)
	ctx := context.Background()
	o, err := s.Reg.Ontology(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	for i, r := range [][3]string{{"Warehouse", "Lyon", "d1"}, {"warehouse", "Lyon", "d2"}, {"warehouse", "Gent", "d3"},
		{o.ActiveClasses()[0].Label, "Lyon", "d1"}} {
		if _, err := s.St.Insert(ctx, Unmapped, store.Row{"id": fmt.Sprint(i), "kind": "class", "label": r[0],
			"context": r[1], "doc_id": r[2]}); err != nil {
			t.Fatal(err)
		}
	}
	out, err := s.PreviewEvidence(ctx, &extractionv1.PreviewEvidenceRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if m := out.GetMissing(); len(m) != 1 || m[0].GetLabel() != "warehouse" || m[0].GetExamples() != 2 ||
		m[0].GetDocuments() != 3 || !m[0].GetEnough() {
		t.Errorf("missing words: %v", m)
	}
}
