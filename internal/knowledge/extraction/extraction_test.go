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
	"os"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"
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
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/internal/ontology/registry"
	"github.com/gstamatakis95/argus-knowledge-base/ports/documents"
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

// TestServiceRunsTheChosenAlgorithms runs a stricter discovery and a population of the test's own.
func TestServiceRunsTheChosenAlgorithms(t *testing.T) {
	s, fx := openService(t)
	ctx, err := kset.WithAlgorithms(context.Background(), algo.Choices{
		"discovery":  {Params: map[string]any{"min_docs": 9, "min_instances": 9}},
		"population": {Name: "test_stub", Params: map[string]any{"facts": 7}}})
	if err != nil {
		t.Fatal(err)
	}
	d, err := s.StartDiscovery(ctx, connect.NewRequest(&extractionv1.StartDiscoveryRequest{DocumentIds: fx.Train}))
	if err != nil {
		t.Fatal(err)
	}
	if n := d.Msg.GetStatementsProposed(); d.Msg.GetState() != "done" || n >= 38 {
		t.Fatalf("the stricter discovery proposed %d changes, the standard one 38: %v", n, d.Msg)
	}
	r, err := s.Run(ctx, nil, "population", fx.Train[:1], &RunParams{})
	if err != nil {
		t.Fatal(err)
	}
	if got := store.Float(store.Map(r, "stats"), "facts"); got != 7 {
		t.Fatalf("the stub reported %v facts: %v", got, r)
	}
	const want = "discovery=:min_docs=9,min_instances=9,population=test_stub:facts=7"
	if got := store.Str(store.Map(r, "params"), "algorithms"); got != want {
		t.Fatalf("the run noted %q", got)
	}
}

// TestUnknownParameterFailsTheRun checks that stored settings with a parameter that is gone fail the run and say so.
func TestUnknownParameterFailsTheRun(t *testing.T) {
	s, fx := openService(t)
	ctx, err := kset.WithAlgorithms(context.Background(), algo.Choices{
		"discovery": {Params: map[string]any{"gone": 1}}})
	if err != nil {
		t.Fatal(err)
	}
	r, err := s.Run(ctx, nil, "discovery", fx.Train[:1], &RunParams{})
	if err != nil {
		t.Fatal(err)
	}
	if store.Str(r, "status") != "failed" || store.Str(r, "error") == "" {
		t.Fatalf("run %v", r)
	}
}

// TestServiceRunsTheProfileDiscovery runs the profile discovery the way a person picks it, without a model.
func TestServiceRunsTheProfileDiscovery(t *testing.T) {
	s, fx := openService(t)
	ctx, err := kset.WithAlgorithms(context.Background(), algo.Choices{"discovery": {Name: "profile"}})
	if err != nil {
		t.Fatal(err)
	}
	d, err := s.StartDiscovery(ctx, connect.NewRequest(&extractionv1.StartDiscoveryRequest{DocumentIds: fx.Train}))
	if err != nil {
		t.Fatal(err)
	}
	if d.Msg.GetState() != "done" || d.Msg.GetStatementsProposed() < 30 {
		t.Fatalf("discovery %v", d.Msg)
	}
}

// When type words that name mostly the same things stay two classes.

// TestKeepsApart lets an unsure answer not split one group of people into two classes.
func TestKeepsApart(t *testing.T) {
	for _, c := range []struct {
		verdict string
		sure    float64
		want    bool
	}{{"broader", 0.45, false}, {"broader", 0.6, true}, {"narrower", 0.9, true}, {"different", 0.45, false},
		{"different", 0.9, true}, {"same", 0.9, false}} {
		if got := keepsApart(c.verdict, c.sure); got != c.want {
			t.Errorf("%s %.2f: %v", c.verdict, c.sure, got)
		}
	}
}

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

// TestGroupsThatShareInstances asks about two groups for the same people, with what the sources say and the names both
// have, and joins them only on a clear yes. Groups that share nothing, or that a rule keeps apart, are not asked about.
func TestGroupsThatShareInstances(t *testing.T) {
	for _, c := range []struct {
		verdict string
		sure    float64
		want    bool
	}{{"same", 0.9, true}, {"same", 0.5, false}, {"broader", 0.4, false}, {"different", 0.9, false}} {
		be := &verdicts{Heuristic: NewHeuristic(), verdict: c.verdict, sure: c.sure}
		g := handlers(be)
		g.joinSharing(context.Background())
		if g.same("agent", "claims handler") != c.want || g.same("agent", "claim") {
			t.Errorf("%s %.1f: groups %v", c.verdict, c.sure, g.roots())
		}
		if len(be.shown) != 1 {
			t.Fatalf("%s: %d questions, want one", c.verdict, len(be.shown))
		}
		if q := be.shown[0]; q[1].Definition == "" || len(q[0].Examples) != 3 || q[0].Examples[0] != "bruno" {
			t.Errorf("the question shows %+v", q)
		} else if a, b := cardText(q[0]), cardText(q[1]); !strings.Contains(a, "documents: "+madeUp) ||
			!strings.Contains(b, "also called: claims handler") ||
			!strings.Contains(b, "documents: Bruno is the adjuster on your file.") {
			t.Errorf("the model reads\n%s\n%s", a, b)
		}
	}
	be := &verdicts{Heuristic: NewHeuristic(), verdict: "same", sure: 0.9}
	g := handlers(be)
	g.hinted[[2]string{"agent", "adjuster"}] = true
	if g.joinSharing(context.Background()); len(be.shown) != 0 || g.same("agent", "adjuster") {
		t.Errorf("a source says one is a kind of the other, and they were joined: %v", g.roots())
	}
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

// TestWordAt finds whole words and their plurals.
func TestWordAt(t *testing.T) {
	for text, want := range map[string]int{"my agent called": 3, "two agents": 4, "reagent": -1, "agent": 0,
		"agentless, an agent": 14, "": -1} {
		if got := wordAt(text, "agent"); got != want {
			t.Errorf("%q: %d, want %d", text, got, want)
		}
	}
}

// Consensus over independent readings (tests/test_consensus.py): alignment by shared pairs, majority vote,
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

// TestCovering takes the common parent of most observations, however a stray one is typed.
func TestCovering(t *testing.T) {
	parent := map[string]string{"outage": "issue", "bug": "issue", "request": "issue"}
	chain := func(c string) []string {
		if parent[c] == "" {
			return []string{c}
		}
		return []string{c, parent[c]}
	}
	for _, c := range []struct {
		seen []string
		n    []float64
		want string
	}{
		{[]string{"outage", "bug", "request", "integration"}, []float64{10, 5, 4, 4}, "issue"},
		{[]string{"outage", "issue"}, []float64{4, 0}, "outage"},
		{[]string{"plan", "account"}, []float64{3, 2}, "plan"},
	} {
		counts := newCounter[string]()
		for i, x := range c.seen {
			counts.add(x, c.n[i])
		}
		if got := covering(c.seen, counts, chain); got != c.want {
			t.Errorf("%v: %q, want %q", c.seen, got, c.want)
		}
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

// TestSignatureClass keeps the common kind beside a vaguer word for it, and takes the shared parent beside other kinds.
func TestSignatureClass(t *testing.T) {
	m := &merger{parent: map[string]string{"home policy": "policy", "auto policy": "policy"}}
	for _, c := range []struct {
		other string
		want  string
	}{{"policy", "home policy"}, {"auto policy", "policy"}} {
		counts := newCounter[string]()
		counts.add("home policy", 65)
		counts.add(c.other, 35)
		if got := m.lca(counts, true); got != c.want {
			t.Errorf("beside %s: %q, want %q", c.other, got, c.want)
		}
	}
}

// TestSignatureOfAFamily takes the shared parent when a fair part is kin of the common kind, and keeps the common kind
// beside as many strangers, a single slip, or kinds of its own. An attribute stays with the common kind.
func TestSignatureOfAFamily(t *testing.T) {
	m := &merger{parent: map[string]string{"outage": "issue", "bug": "issue", "request": "issue",
		"data loss": "outage"}}
	for want, cases := range map[string][]map[string]float64{
		"issue": {{"outage": 12, "issue": 3, "request": 2, "bug": 1}},
		"outage": {{"outage": 12, "issue": 3, "team": 3}, {"outage": 12, "issue": 3, "bug": 1},
			{"outage": 12, "issue": 1, "data loss": 5}},
	} {
		for _, c := range cases {
			counts := newCounter[string]()
			for _, k := range slices.Sorted(maps.Keys(c)) {
				counts.add(k, c[k])
			}
			if got := m.lca(counts, true); got != want {
				t.Errorf("%v: %q, want %q", c, got, want)
			}
			if got := m.lca(counts, false); got != "outage" {
				t.Errorf("an attribute of %v went to %q", c, got)
			}
		}
	}
}

// TestWiderEnd takes the class above when several pairs end at things that only it has, and not for one slip, for
// pairs of a single reading or for things that another reading puts into the narrower class.
func TestWiderEnd(t *testing.T) {
	m := &merger{parent: map[string]string{"integration": "feature"}, cl: map[string]*cluster{
		"integration": {inst: strset{"jira": true, "slack": true}},
		"feature":     {inst: strset{"routing": true, "jira": true}}}}
	for _, c := range []struct {
		ends []string
		by   map[int]bool
		want string
	}{{[]string{"jira", "slack", "routing", "routing"}, map[int]bool{0: true, 1: true}, "feature"},
		{[]string{"jira", "slack", "routing", "routing"}, map[int]bool{0: true}, "integration"},
		{[]string{"jira", "slack", "routing"}, map[int]bool{0: true, 1: true}, "integration"},
		{[]string{"jira", "jira", "slack"}, map[int]bool{0: true, 1: true}, "integration"}} {
		said := map[pair]map[int]bool{}
		for i, x := range c.ends {
			said[pair{fmt.Sprint("incident ", i), x}] = c.by
		}
		if got := m.wider("integration", said, 1); got != c.want {
			t.Errorf("%v: %q, want %q", c.ends, got, c.want)
		}
	}
	if got := m.wider("", nil, 0); got != "" {
		t.Errorf("without a class: %q", got)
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

// TestRatherName does not make another name of a class out of the name of a thing.
func TestRatherName(t *testing.T) {
	word := func(n float64) *typeObs {
		o := &typeObs{labels: newCounter[string]()}
		o.labels.add("w", n)
		return o
	}
	d := &Discovery{types: map[string]*typeObs{"integration": word(9), "slackline": word(1), "connector": word(4)},
		surface: map[string]*counter[string]{}}
	d.surf("slackline").add("Slackline", 17)
	d.surf("connector").add("Connector", 2)
	c := &cluster{head: "integration"}
	d.nameCluster(c, []string{"connector", "integration", "slackline"})
	if len(c.aliases) != 1 || c.aliases[0] != "w" || d.ratherName("connector") || !d.ratherName("slackline") {
		t.Errorf("aliases %v", c.aliases)
	}
}

// Grounding and citing (tests/test_core.py): the cited context of a table row and a transcript turn, the canonical
// wording of a predicate, and objects referred to without their name.

// TestCitedContextCarriesTableHeaderSpeakerAndAntecedent cites a table's header and a turn's speaker and antecedent.
func TestCitedContextCarriesTableHeaderSpeakerAndAntecedent(t *testing.T) {
	page := "Plans\n| Account | Plan | Seats |\n| Acme Corp | Summit | 55 |\n"
	f := &RawFact{Subject: "Acme Corp", Predicate: "seat count", Value: "55", HasValue: true,
		Quote: "| Acme Corp | Summit | 55 |", Start: strings.Index(page, "| Acme"),
		End: utf8.RuneCountInString(page) - 1}
	if got := citeContext(page, Chunk{Text: page}, f, false); got != "table header: | Account | Plan | Seats |" {
		t.Fatalf("table context %q", got)
	}
	call := "Dana: Hi, this is Dana from Juniper Logistics.\nSam: Thanks for calling.\n" +
		"Dana: So we pay $64,000 a year.\n"
	q := "So we pay $64,000 a year."
	g := &RawFact{Subject: "Juniper Logistics", Predicate: "annual contract value", Value: "$64,000", HasValue: true,
		Quote: q, Start: strings.Index(call, q), End: strings.Index(call, q) + len(q)}
	if sp := speakerAt(call, g.Start); sp != "Dana" {
		t.Fatalf("speaker %q", sp)
	}
	ctx := citeContext(call, Chunk{Text: call}, g, true)
	if want := []string{"speaker: Dana", "earlier: Dana: Hi, this is Dana from Juniper Logistics."}; !slices.Equal(
		strings.Split(ctx, "\n"), want) {
		t.Fatalf("turn context %q", ctx)
	}
	if !strings.HasSuffix(EvidenceText(q, ctx), "quote: "+q) {
		t.Fatal(EvidenceText(q, ctx))
	}
}

// TestCanonicalWordingDoesNotDependOnSampling picks the same wording whichever form was sampled most.
func TestCanonicalWordingDoesNotDependOnSampling(t *testing.T) {
	a, b := newCounter[string](), newCounter[string]()
	a.add("is evaluating", 5)
	a.add("evaluating", 4)
	b.add("is evaluating", 4)
	b.add("evaluating", 5)
	if canonicalWording(a) != "evaluating" || canonicalWording(b) != "evaluating" {
		t.Fatalf("%s %s", canonicalWording(a), canonicalWording(b))
	}
}

// TestObjectReferredToWithoutItsNameIsGrounded keeps a participant or pronoun object the chunk names.
func TestObjectReferredToWithoutItsNameIsGrounded(t *testing.T) {
	text := "Speaker 1: Hi, Mom. This is my friend.\nSpeaker 2: Hello, dear. Ross called about it."
	mk := func(pred, obj, quote string, a, b int) *RawFact {
		return &RawFact{Subject: "Speaker 1", Predicate: pred, Object: obj, HasObject: true, Quote: quote, Start: a,
			End: b}
	}
	kept, dropped := ground(Chunk{Text: text}, &Extraction{Facts: []*RawFact{
		mk("parent is", "Speaker 2", "Hi, Mom.", 11, 19), mk("parent is", "Speaker 9", "Hi, Mom.", 11, 19),
		mk("friend of", "Ross", "Hi, Mom.", 11, 19),
		mk("friend of", "Ross", "This is my friend.", 20, 38)}})
	var got []string
	for _, f := range kept.Facts {
		got = append(got, f.Object+"|"+f.Quote)
	}
	if !slices.Equal(got, []string{"Speaker 2|Hi, Mom.", "Ross|This is my friend."}) || dropped != 2 {
		t.Fatalf("%v %d", got, dropped)
	}
}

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

// TestRoundsKeepTheDirection joins two groups whose rows were turned in either round.
func TestRoundsKeepTheDirection(t *testing.T) {
	first := map[string]PredCanon{"owns": {Canonical: "owns#0"}, "held by": {Canonical: "owns#0", Inverse: true},
		"belongs to": {Canonical: "in#1"}, "contains": {Canonical: "in#1", Inverse: true},
		"lost": {Canonical: "lost#1"}}
	rows := []PredWording{{Key: "owns", N: 1}, {Key: "held by", N: 7}, {Key: "belongs to", N: 1},
		{Key: "contains", N: 3}, {Key: "lost", N: 1}}
	heads := groupHeads(rows, first)
	if len(heads) != 3 || heads[0].Key != "belongs to" || heads[0].N != 4 || heads[2].Key != "owns" || heads[2].N != 8 {
		t.Fatalf("heads %+v", heads)
	}
	got := throughHeads(first, map[string]PredCanon{"owns": {Canonical: "owns"},
		"belongs to": {Canonical: "owns", Inverse: true}})
	want := map[string]bool{"owns": false, "held by": true, "belongs to": true, "contains": false}
	for k, inv := range want {
		if got[k].Canonical != got["owns"].Canonical || got[k].Inverse != inv {
			t.Errorf("%s: %+v, want turned %v", k, got[k], inv)
		}
	}
	if got["lost"] != first["lost"] {
		t.Errorf("a group without an answer became %+v", got["lost"])
	}
}

// Discovery against the first version and on small cases.

// TestHeuristicDiscoveryMatchesTheRecording runs discovery over the training split and compares the change set.
func TestHeuristicDiscoveryMatchesTheRecording(t *testing.T) {
	fx, docs := loadFixture(t)
	reg := openRegistry(t)
	ctx := context.Background()
	res, err := newDiscovery(docs, reg, nil, NewHeuristic(), DefaultParams()).Run(ctx, fx.Train, "", "")
	if err != nil {
		t.Fatal(err)
	}
	rows, err := reg.St.Rows(ctx, registry.ChangeOps, store.Query{Where: expr.Eq("changeset_id", res.ChangesetID),
		Order: []expr.Order{expr.Asc("idx")}})
	if err != nil {
		t.Fatal(err)
	}
	var got []map[string]any
	var meta []string
	for _, r := range rows {
		got = append(got, store.Map(r, "op"))
		meta = append(meta, metaStr(r["confidence"], r["support"], r["evidence"]))
	}
	if len(got) < 30 {
		t.Fatalf("only %d ops", len(got))
	}
	diff(t, "ops", labelled(fx.Ops), labelled(got))
	var want []string
	for _, m := range fx.OpMeta {
		want = append(want, metaStr(m["confidence"], m["support"], m["evidence"]))
	}
	diff(t, "op meta", want, meta)
	for _, k := range []string{"documents", "ops", "applied", "lock_conflicts", "invalid", "facts_seen",
		"dropped_ungrounded", "version"} {
		if fmt.Sprint(fx.Discovery[k]) != fmt.Sprint(res.Stats[k]) {
			t.Errorf("stat %s: want %v got %v", k, fx.Discovery[k], res.Stats[k])
		}
	}
}

// metaStr renders an op's confidence, support and evidence for comparison.
func metaStr(conf, support, ev any) string {
	b, _ := json.Marshal(store.Normalize(ev))
	return fmt.Sprintf("%.3f %v %s", toF(conf), support, b)
}

// toF reads a number.
func toF(v any) float64 {
	switch x := v.(type) {
	case float64:
		return x
	case int:
		return float64(x)
	case int64:
		return float64(x)
	}
	return -1
}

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

// TestAnAliasNeverNamesAnotherClass binds a cluster to a class while one of its words is the label of another.
func TestAnAliasNeverNamesAnotherClass(t *testing.T) {
	reg, ctx := openRegistry(t), context.Background()
	if _, err := reg.Change(ctx, []registry.Op{{"op": "add_class", "id": "c1", "label": "person"},
		{"op": "add_class", "id": "c2", "label": "topic"}}, "human", "t", ""); err != nil {
		t.Fatal(err)
	}
	o, err := reg.Ontology(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	d := &Discovery{cl: map[string]*cluster{
		"a": {label: "person", aliases: []string{"Topics", "friend", "hobby"}, bound: "c1"},
		"b": {label: "hobby", aliases: []string{"topic", "pastime"}}}}
	if got := d.freeAliases(o, "a"); !slices.Equal(got, []string{"person", "friend"}) {
		t.Errorf("person may also be called %v", got)
	}
	if got := d.freeAliases(o, "b"); !slices.Equal(got, []string{"pastime"}) {
		t.Errorf("hobby may also be called %v", got)
	}
}

// TestALabelWinsOverAnAlias looks a word up that is an alias of the first class and the label of the second.
func TestALabelWinsOverAnAlias(t *testing.T) {
	reg, ctx := openRegistry(t), context.Background()
	if _, err := reg.Change(ctx, []registry.Op{{"op": "add_class", "id": "c1", "label": "person",
		"aliases": []any{"topic", "friend"}}, {"op": "add_class", "id": "c2", "label": "topic"}},
		"human", "t", ""); err != nil {
		t.Fatal(err)
	}
	o, err := reg.Ontology(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	if names := classNames(o); names["topic"] != "c2" || names["friend"] != "c1" {
		t.Errorf("names %v", names)
	}
}

// Tests of which corrections go into the extraction prompt.

// TestExamplesAreSpreadOverProperties checks that a prompt of a few examples covers every property.
func TestExamplesAreSpreadOverProperties(t *testing.T) {
	var payloads []map[string]any
	for i := range 10 {
		payloads = append(payloads, map[string]any{"property": "a", "quote": fmt.Sprintf("a%d", i)})
	}
	payloads = append(payloads, map[string]any{"property": "b", "quote": "b0"},
		map[string]any{"property": "c", "quote": "c0"})
	picked := pickExamples(payloads, 6)
	props := map[any]bool{}
	for _, p := range picked {
		props[p["property"]] = true
	}
	if len(picked) != 6 || len(props) != 3 || picked[0]["quote"] != "a9" {
		t.Fatalf("picked %v", picked)
	}
}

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

// TestWithNoOntologyADocumentIsHeldUntilThereIsEnough holds the first file, then reads it with the rest.
func TestWithNoOntologyADocumentIsHeldUntilThereIsEnough(t *testing.T) {
	onStores(t, func(l *layers) {
		l.put(l.fx.Train[0])
		first := l.follow()[0]
		p := l.learn(first)
		if p.State != "held" || !strings.Contains(p.Note, "no ontology") || !p.Unread() || p.Waiting() {
			t.Fatalf("held %+v", p)
		}
		l.put(l.fx.Train[1:]...)
		waiting := l.follow()
		if p = l.learn(waiting[0]); p.State != "done" {
			t.Fatalf("the next one %+v", p)
		}
		if p = l.progress(first); p.State != "done" || p.Note != "" || p.Facts == 0 {
			t.Fatalf("read since %+v", p)
		}
	})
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

// TestAFailedRunLeavesItsReason fails population for want of an ontology that discovery is not allowed to make.
func TestAFailedRunLeavesItsReason(t *testing.T) {
	onStores(t, func(l *layers) {
		l.seed()
		l.follow()
		id := l.ids[l.fx.Train[0]]
		marks := marks{st: l.s.St}
		if err := marks.put(l.ctx, id, store.Row{"state": stateFailed, "error": "backend unavailable"}); err != nil {
			t.Fatal(err)
		}
		if p := l.progress(id); p.Error != "backend unavailable" || !p.Unread() || p.Waiting() {
			t.Fatalf("failed %+v", p)
		}
		if p := l.learn(id); p.State != "done" || p.Error != "" {
			t.Fatalf("tried again %+v", p)
		}
	})
}

// TestARevisionMovesTheQuotes stores a longer text for a source that was read.
func TestARevisionMovesTheQuotes(t *testing.T) {
	onStores(t, func(l *layers) {
		l.seed()
		l.follow()
		id := l.ids[l.fx.Train[0]]
		l.learn(id)
		before := len(l.evidence(id))
		in := l.input(l.fx.Train[0])
		lead := "Archived copy.\n\n"
		in.Body = lead + in.Body
		for i := range in.Segments {
			in.Segments[i].Start += len(lead)
			in.Segments[i].End += len(lead)
		}
		next := l.mem.Put(scope.Default, in)
		if waiting := l.follow(); len(waiting) != 1 || waiting[0] != next {
			t.Fatalf("waiting %v, want %s", waiting, next)
		}
		if got := len(l.evidence(next)); got != before {
			t.Fatalf("%d of %d quotes moved", got, before)
		}
		l.checkQuotes(next)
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

// TestWhatCouldNotBeMappedGoesWithItsDocument deletes a document of which a quote was kept.
func TestWhatCouldNotBeMappedGoesWithItsDocument(t *testing.T) {
	onStores(t, func(l *layers) {
		id := l.ready()
		if _, err := l.s.St.Insert(l.ctx, Unmapped, store.Row{"doc_id": id, "kind": "property", "label": "owes",
			"context": "Acme owes us"}); err != nil {
			t.Fatal(err)
		}
		if err := l.mem.Delete(scope.Default, id, true); err != nil {
			t.Fatal(err)
		}
		l.follow()
		if rows, err := l.s.St.Rows(l.ctx, Unmapped, store.Query{Where: expr.Eq("doc_id", id)}); err != nil ||
			len(rows) > 0 {
			t.Fatalf("still there: %v %v", rows, err)
		}
	})
}

// TestADocumentThatIsNotOpenToEveryoneIsNotRead closes a document that was read, and never reads one that is closed.
func TestADocumentThatIsNotOpenToEveryoneIsNotRead(t *testing.T) {
	onStores(t, func(l *layers) {
		l.seed()
		l.follow()
		id := l.ids[l.fx.Train[0]]
		l.learn(id)
		in := l.input(l.fx.Test[0])
		in.Readers = []string{"team:legal"}
		closed := l.mem.Put(scope.Default, in)
		if waiting := l.follow(); len(waiting) != 0 || l.learn(closed).Facts != 0 {
			t.Fatalf("a closed document was read: %v", waiting)
		}
	})
}

// TestReadNewDecidesWhatIsReadUnasked follows a plain document under each value of the setting.
func TestReadNewDecidesWhatIsReadUnasked(t *testing.T) {
	onStores(t, func(l *layers) {
		for i, c := range []struct {
			mode   string
			upload bool
			want   int
		}{{"uploads", false, 0}, {"uploads", true, 1}, {"all", false, 1}, {"none", true, 0}} {
			in := l.input(l.fx.Train[i])
			if !c.upload {
				delete(in.Meta, "upload")
			}
			id := l.mem.Put(scope.Default, in)
			l.ctx = kset.WithOverrides(l.ctx, &settingsv1.Settings{
				Extraction: &settingsv1.Extraction{ReadNew: new(c.mode)}})
			if got := slices.Contains(l.follow(), id); got != (c.want == 1) {
				t.Errorf("%s, upload %v: waits %v", c.mode, c.upload, got)
			}
			if c.want == 0 && l.progress(id).State != "done" {
				t.Errorf("%s: a document nobody asked for shows as %+v", c.mode, l.progress(id))
			}
		}
	})
}

// Tests of the parent that a definition names.

// TestGenus finds the kind a definition starts with, and nothing where the phrase only mentions a candidate.
func TestGenus(t *testing.T) {
	cands := []ConceptCard{{Label: "organization"}, {Label: "vendor"}, {Label: "policy"}, {Label: "home policy"}}
	for def, want := range map[string]int{
		"A vendor that repairs vehicles":                       1,
		"An approved vendor who builds roofs":                  1,
		"A type of policy for cars":                            2,
		"A home policy with flood cover":                       3,
		"A policy document that lists what is covered":         -1,
		"Repairs vehicles for a vendor that has no shop":       -1,
		"A person who handles claims for a vendor or a policy": -1,
		"": -1,
	} {
		if got := genus(def, cands); got != want {
			t.Errorf("%q: %d, want %d", def, got, want)
		}
	}
}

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

// TestKeptReader hands out only the facts that a chunk says, and reads the longest name at each place.
func TestKeptReader(t *testing.T) {
	r := &keptReader{Heuristic: NewHeuristic(), kept: Kept{
		Names: map[string]string{"Artemis I": "mission", "Artemis II": "mission"},
		Facts: []RawFact{{Subject: "Artemis II", Quote: "flies in 2023"}, {Subject: "Artemis I", Quote: "not in here"}},
	}}
	got, err := r.Extract(context.Background(), Chunk{Text: "Près de Artemis II, which flies in 2023."}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Facts) != 1 || got.Facts[0].Start != 26 || got.Facts[0].End != 39 {
		t.Errorf("facts: %+v", got.Facts)
	}
	if len(got.Mentions) != 1 || got.Mentions[0].Text != "Artemis II" {
		t.Errorf("mentions: %+v", got.Mentions)
	}
}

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

// TestFollowReturnsWhatAnotherCallFound follows twice before anything is read.
func TestFollowReturnsWhatAnotherCallFound(t *testing.T) {
	onStores(t, func(l *layers) {
		l.put(l.fx.Train[:2]...)
		first := l.follow()
		if again := l.follow(); len(first) != 2 || !slices.Equal(first, again) {
			t.Errorf("first %v, then %v", first, again)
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

// TestReadingADocumentTwiceKeepsItsMentions populates twice from the same documents.
func TestReadingADocumentTwiceKeepsItsMentions(t *testing.T) {
	s, fx := openService(t)
	ctx := context.Background()
	discover(t, s, fx)
	count := func() [2]int {
		r, err := s.Run(ctx, nil, "population", fx.Train, &RunParams{})
		if err != nil || store.Str(r, "status") != "done" {
			t.Fatalf("%v %v", r, err)
		}
		m, err := s.K.Store().Count(ctx, knowledge.Mentions, nil)
		if err != nil {
			t.Fatal(err)
		}
		u, err := s.St.Count(ctx, Unmapped, nil)
		if err != nil {
			t.Fatal(err)
		}
		return [2]int{m, u}
	}
	if first, again := count(), count(); first != again || first[0] == 0 || first[1] == 0 {
		t.Errorf("mentions and unmapped rows: %v, then %v", first, again)
	}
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
			if _, err := l.s.CancelRun(l.ctx, connect.NewRequest(&extractionv1.GetRunRequest{
				Id: store.Str(rows[0], "id")})); err != nil {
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
		got, err := l.s.Preview(l.ctx, connect.NewRequest(&extractionv1.PreviewRequest{DocumentId: id,
			Scope: &commonv1.Scope{Tenant: "default", Namespace: "other"}}))
		if err != nil || len(got.Msg.GetTriples()) == 0 {
			t.Errorf("preview %v %v", got, err)
		}
	})
}

// TestTheDateOfADocumentReachesTheReader stores a date that the source's own words do not repeat.
func TestTheDateOfADocumentReachesTheReader(t *testing.T) {
	onStores(t, func(l *layers) {
		id := l.mem.Put(scope.Default, documents.Input{SourceRef: "x", SourceType: "page", Date: "2026-05-01",
			Body: "Alice no longer works for Acme."})
		chunks, err := StoredDocs{R: l.s.Read, Marks: NewMemMarks()}.Chunks(l.ctx, id)
		if err != nil || len(chunks) == 0 {
			t.Fatalf("%v %v", chunks, err)
		}
		if got := newModel(nil, defaultModelConfig()).Prepare(l.ctx, chunks)["date"]; got != "2026-05-01" {
			t.Errorf("the reader is told %q", got)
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
			r, err := l.s.LastRun(l.ctx, "discovery")
			if err != nil {
				t.Fatal(err)
			}
			seen = append(seen, len(store.Strings(store.Map(r, "params"), "doc_ids")))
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

// TestAPropertyTakesOtherKinds keeps a fact whose property exists for other kinds of things, by its own name only.
func TestAPropertyTakesOtherKinds(t *testing.T) {
	pp := mapper(t, asked{lineReader{NewHeuristic()}, "different"})
	ctx := context.Background()
	for _, ends := range [][2]string{{"artist", "career"}, {"artist", "event"}, {"mother", "career"},
		{"mother", "event"}} {
		ref, how, ok := pp.mapObjectProp(ctx, &RawFact{Predicate: "is researching"}, ends[0], ends[1])
		if !ok || ref.id != "looks" || how != "label" {
			t.Errorf("%v: %v %s %v", ends, ref, how, ok)
		}
	}
	if id, _, ok := pp.mapDataProp(ctx, &RawFact{Predicate: "age"}, "mother", "integer"); !ok || id != "age" {
		t.Errorf("an attribute of another kind: %q", id)
	}
	rules := mapper(t, lineReader{NewHeuristic()})
	if id, _, ok := rules.mapDataProp(ctx, &RawFact{Predicate: "age"}, "mother", "integer"); ok {
		t.Errorf("rules took %q for another kind", id)
	}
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

// TestPredicatesInAnotherAlphabet maps two Greek predicates between the same kinds of things to their own properties,
// and has discovery observe them.
func TestPredicatesInAnotherAlphabet(t *testing.T) {
	o := registry.New()
	for _, op := range []registry.Op{{"op": "add_class", "id": "p", "label": "πρόσωπο"},
		{"op": "add_class", "id": "c", "label": "εταιρεία"},
		{"op": "add_property", "id": "works", "kind": "object", "label": "εργάζεται σε", "domain": "p", "range": "c"},
		{"op": "add_property", "id": "sued", "kind": "object", "label": "μήνυσε", "domain": "p", "range": "c"},
		{"op": "add_property", "id": "is", "kind": "object", "label": "is", "domain": "p", "range": "c"}} {
		if _, err := o.Apply(op, "human"); err != nil {
			t.Fatal(err)
		}
	}
	pp := newPopulation(nil, nil, nil, NewHeuristic(), DefaultPopParams())
	pp.index(o)
	d := newDiscovery(nil, nil, nil, NewHeuristic(), DefaultParams())
	for pred, want := range map[string]string{"εργάζεται σε": "works", "ΜΗΝΥΣΕ": "sued", "has": ""} {
		f := &RawFact{Predicate: pred}
		if ref, _, _ := pp.mapObjectProp(context.Background(), f, "p", "c"); ref.id != want {
			t.Errorf("%s was taken for %q", pred, ref.id)
		}
		if want != "" && d.pkey(f) == "" {
			t.Errorf("discovery does not see %s", pred)
		}
	}
}

// The model backend against a fake generator (tests/test_claude_backend.py): request shape, model per step,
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

// TestModelExtractKeepsOnlyVerbatimQuotes drops a fact with an invented quote and locates the rest.
func TestModelExtractKeepsOnlyVerbatimQuotes(t *testing.T) {
	g := &fakeGen{answers: modelAnswers()}
	b := newModel(g, defaultModelConfig())
	ex, err := b.Extract(context.Background(), modelChunk(modelText), &SchemaView{}, map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	if len(ex.Facts) != 1 || ex.Facts[0].Object != "Summit" {
		t.Fatalf("facts %+v", ex.Facts)
	}
	f := ex.Facts[0]
	if sl(modelText, f.Start, f.End) != "We are on the Summit plan." {
		t.Fatalf("span %d..%d", f.Start, f.End)
	}
	checkMentions(t, ex, "Acme Corp", "Summit")
	checkExtractCalls(t, g)
	if _, err := b.Extract(context.Background(), modelChunk(modelText), &SchemaView{}, map[string]any{}); err != nil {
		t.Fatal(err)
	}
	if len(g.calls) != 2 || b.Usage().CacheHits != 2 {
		t.Fatalf("the same prompts were asked again: %d calls, %d hits", len(g.calls), b.Usage().CacheHits)
	}
}

// TestGuidanceReachesItsSteps tells the steps that read documents and build the ontology what people say, and nothing
// of it to the check of a fact.
func TestGuidanceReachesItsSteps(t *testing.T) {
	g := &fakeGen{answers: modelAnswers()}
	b := newModel(g, defaultModelConfig())
	ctx := kset.WithOverrides(context.Background(), &settingsv1.Settings{Guidance: &settingsv1.Guidance{
		Facts:    &settingsv1.Guide{Text: new("Note prices."), Replace: new(true)},
		Ontology: &settingsv1.Guide{Text: new("Keep it small.")}}})
	if _, err := b.Extract(ctx, modelChunk(modelText), &SchemaView{}, map[string]any{}); err != nil {
		t.Fatal(err)
	}
	if s := g.calls[0].GetSystem(); !strings.Contains(s, "Note prices.") || strings.Contains(s, "Keep it small.") ||
		strings.Contains(s, "unnamed case of the business") || !strings.Contains(s, "- Name an entity by its name") {
		t.Errorf("reading was told %s", s)
	}
	n := len(g.calls)
	if _, _, err := b.SameConcept(ctx, ConceptCard{Label: "a"}, ConceptCard{Label: "b"}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := b.Verify(ctx, &RawFact{Subject: "a"}, "a"); err != nil {
		t.Fatal(err)
	}
	if s := g.calls[n].GetSystem(); !strings.Contains(s, "Keep it small.") {
		t.Errorf("comparing was told %s", s)
	}
	if s := g.calls[n+1].GetSystem(); strings.Contains(s, "Note prices.") || strings.Contains(s, "Keep it small.") {
		t.Errorf("checking was told %s", s)
	}
}

// checkMentions fails unless an extraction mentions exactly the given names.
func checkMentions(t *testing.T, ex *Extraction, want ...string) {
	t.Helper()
	names := map[string]bool{}
	for _, m := range ex.Mentions {
		names[m.Text] = true
	}
	ok := len(names) == len(want)
	for _, w := range want {
		ok = ok && names[w]
	}
	if !ok {
		t.Fatalf("mentions %v", names)
	}
}

// checkExtractCalls fails unless the extract step asked the fast model with a schema, then gleaned once.
func checkExtractCalls(t *testing.T, g *fakeGen) {
	t.Helper()
	c := g.calls[0]
	if c.GetModel().GetModel() != "claude-haiku-5-5" || c.GetContext().GetStep() != "extract" ||
		c.GetOutputSchema() == nil {
		t.Fatalf("request %v", c)
	}
	if len(g.calls) != 2 || !strings.Contains(userText(g.calls[1]), "A first pass over this text already reported") {
		t.Fatalf("no gleaning pass: %d calls", len(g.calls))
	}
}

// TestModelSchemaStepsUseTheStrongModel resolves the judgement steps to their own default model.
func TestModelSchemaStepsUseTheStrongModel(t *testing.T) {
	g := &fakeGen{answers: modelAnswers()}
	b := newModel(g, defaultModelConfig())
	v, c, err := b.SameConcept(context.Background(), ConceptCard{Label: "client"}, ConceptCard{Label: "customer"})
	if err != nil || v != "same" || c != 0.93 {
		t.Fatalf("%s %v %v", v, c, err)
	}
	if m := g.calls[len(g.calls)-1].GetModel().GetModel(); m != "claude-opus-5-5" {
		t.Fatalf("model %s", m)
	}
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

const timedText = "Sam: When did you move? Dana: We moved to the Summit plan. That was on the 14th of April. " +
	"Renewal is 3 March 2027."

// timedFact is a fact answer with valid-time fields.
func timedFact(kw map[string]any) map[string]any {
	f := map[string]any{"subject": "Acme Corp", "subject_type": "account", "predicate": "subscribes to",
		"object": "Summit", "object_type": "plan", "value": "", "datatype": "", "status": "asserted",
		"quote": "We moved to the Summit plan.", "speaker": "Dana", "confidence": 0.9, "valid_from": "",
		"valid_to": "", "time_phrase": ""}
	maps.Copy(f, kw)
	return f
}

// extractTimed extracts the timed text with one canned fact.
func extractTimed(t *testing.T, fact map[string]any, validTime bool) (*Model, *fakeGen, *RawFact) {
	t.Helper()
	g := &fakeGen{answers: map[string]any{"You extract knowledge": map[string]any{"mentions": []any{},
		"facts": []any{fact}, "hints": []any{}}}}
	cfg := defaultModelConfig()
	cfg.Gleanings, cfg.ValidTime = 0, validTime
	b := newModel(g, cfg)
	ex, err := b.Extract(context.Background(), modelChunk(timedText), &SchemaView{},
		map[string]any{"date": "2026-06-09"})
	if err != nil || len(ex.Facts) != 1 {
		t.Fatalf("%v %v", ex, err)
	}
	return b, g, ex.Facts[0]
}

// TestModelKeepsAGroundedValidTime asks for valid time and keeps one said in the next sentence.
func TestModelKeepsAGroundedValidTime(t *testing.T) {
	b, g, f := extractTimed(t, timedFact(map[string]any{"valid_from": "2026-04-14",
		"time_phrase": "on the 14th of April"}), true)
	c := g.calls[0]
	if !strings.Contains(c.GetSystem(), "Valid time.") || !strings.Contains(userText(c), "dated 2026-06-09") {
		t.Fatal("no valid-time rule or date in the request")
	}
	fact := factSchema(c)
	if _, ok := fact["properties"].(map[string]any)["valid_from"]; !ok {
		t.Fatal("no valid_from in the schema")
	}
	if f.ValidFrom != "2026-04-14" || f.ValidTo != "" || f.TimePhrase != "on the 14th of April" {
		t.Fatalf("%+v", f)
	}
	if s := b.TimeStats(); len(s) != 1 || s["kept"] != 1 {
		t.Fatalf("time stats %v", s)
	}
}

// TestModelDropsAnUngroundedOrMalformedValidTime counts why each bad interval was dropped.
func TestModelDropsAnUngroundedOrMalformedValidTime(t *testing.T) {
	for _, c := range []struct {
		fields map[string]any
		why    string
	}{
		{map[string]any{"valid_from": "2026-04-14", "time_phrase": "in mid April"}, "no_phrase"},
		{map[string]any{"valid_from": "2026-04-14"}, "no_phrase"},
		{map[string]any{"valid_from": "April 14", "time_phrase": "on the 14th of April"}, "bad_date"},
		{map[string]any{"valid_from": "2026-04-14", "valid_to": "2026-04-01", "time_phrase": "on the 14th of April"},
			"empty_interval"},
		{map[string]any{"predicate": "renewal date", "object": "", "value": "3 March 2027", "datatype": "date",
			"quote": "Renewal is 3 March 2027.", "valid_from": "2027-03-03", "time_phrase": "3 March 2027"},
			"phrase_is_value"},
	} {
		b, _, f := extractTimed(t, timedFact(c.fields), true)
		if f.ValidFrom != "" || f.ValidTo != "" || f.TimePhrase != "" {
			t.Errorf("%s: kept %+v", c.why, f)
		}
		if s := b.TimeStats(); len(s) != 1 || s[c.why] != 1 {
			t.Errorf("%s: time stats %v", c.why, s)
		}
	}
}

// TestModelWithValidTimeOff leaves the valid-time rule and fields out of the request.
func TestModelWithValidTimeOff(t *testing.T) {
	_, g, f := extractTimed(t, timedFact(map[string]any{"valid_from": "2026-04-14",
		"time_phrase": "on the 14th of April"}), false)
	c := g.calls[0]
	if strings.Contains(c.GetSystem(), "Valid time.") || strings.Contains(c.GetSystem(), "{time}") {
		t.Fatal("valid-time rule in the request")
	}
	fact := factSchema(c)
	if _, ok := fact["properties"].(map[string]any)["valid_from"]; ok {
		t.Fatal("valid_from in the schema")
	}
	if f.ValidFrom != "" {
		t.Fatalf("%+v", f)
	}
}

// factSchema is the schema of one fact in a request's answer schema.
func factSchema(c *gatewayv1.GenerateRequest) map[string]any {
	props := c.GetOutputSchema().AsMap()["properties"].(map[string]any)
	return props["facts"].(map[string]any)["items"].(map[string]any)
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

// wordyGen cuts off every answer that may have fewer tokens than it needs.
type wordyGen struct {
	fakeGen
	needs int32
}

// Generate answers as fakeGen does, cut off when there is too little room.
func (g *wordyGen) Generate(ctx context.Context, req *gatewayv1.GenerateRequest) (*gatewayv1.GenerateResponse, error) {
	out, err := g.fakeGen.Generate(ctx, req)
	if req.GetMaxTokens() < g.needs {
		out.StopReason = "max_tokens"
	}
	return out, err
}

// TestCutOffAnswerGetsMoreRoom asks once more with four times the room, and gives up when that is not enough.
func TestCutOffAnswerGetsMoreRoom(t *testing.T) {
	for needs, failures := range map[int32]int{20000: 0, 100000: 1} {
		g := &wordyGen{fakeGen: fakeGen{answers: modelAnswers()}, needs: needs}
		b := newModel(g, defaultModelConfig())
		ex, err := b.Extract(context.Background(), modelChunk(modelText), &SchemaView{}, map[string]any{})
		if err != nil {
			t.Fatal(err)
		}
		if len(g.calls) < 2 || g.calls[1].GetMaxTokens() != 64000 || len(b.Failures()) != failures {
			t.Errorf("needs %d: %d calls, failures %v", needs, len(g.calls), b.Failures())
		}
		if failures == 0 && len(ex.Facts) != 1 {
			t.Errorf("facts %+v", ex.Facts)
		}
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

// TestConfirmedSentencesBecomeExamples takes a sentence once a person confirmed every fact of it, in the words that the
// ontology has now, and drops it when a fact of it is open or its property is gone.
func TestConfirmedSentencesBecomeExamples(t *testing.T) {
	w, text := newJobWorld(t), "Alice works for Acme."
	fact := w.read(answers(text, nil), text, "2026-05-01")[0]
	if got := w.examples(); len(got) != 0 {
		t.Fatalf("nobody confirmed %+v", got)
	}
	if err := w.k.AcceptFact(w.ctx, store.Str(fact, "id"), "ann", ""); err != nil {
		t.Fatal(err)
	}
	w.change(registry.Op{"op": "rename", "target": "p_works", "label": "is employed by"})
	got := w.examples()
	want := SolvedFact{Subject: "Alice", SubjectType: "person", Predicate: "is employed by", Object: "Acme",
		ObjectType: "company", Status: "asserted"}
	if len(got) != 1 || got[0].Text != text || got[0].Doc != "d1" || len(got[0].Facts) != 1 || got[0].Facts[0] != want {
		t.Fatalf("examples %+v", got)
	}
	bolt, err := w.k.AddEntity(w.ctx, knowledge.NewEntity{ClassID: "c_company", Name: "Bolt"})
	if err != nil {
		t.Fatal(err)
	}
	in := knowledge.FactIn{SubjectID: store.Str(fact, "subject_id"), PropertyID: "p_works", ObjectID: bolt,
		AssertionStatus: "asserted", Confidence: 0.9, Origin: "agent",
		Evidence: []knowledge.Span{{DocID: "d1", Revision: 1, Start: 0, End: utf8.RuneCountInString(text),
			Quote: text}}}
	open, err := w.k.WriteFact(w.ctx, in, knowledge.WriteStats{})
	if err != nil {
		t.Fatal(err)
	}
	if got := w.examples(); len(got) != 0 {
		t.Errorf("a sentence with an open fact teaches %+v", got)
	}
	if err := w.k.RejectFact(w.ctx, open, "ann", "", ""); err != nil {
		t.Fatal(err)
	}
	if got := w.examples(); len(got) != 1 {
		t.Errorf("after the rejection %+v", got)
	}
	w.change(registry.Op{"op": "deprecate", "target": "p_works"})
	if got := w.examples(); len(got) != 0 {
		t.Errorf("a property that is gone teaches %+v", got)
	}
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

// linksBetween lists the relations found from one class to another, by label.
func linksBetween(t *testing.T, lines []string, from, to string) map[string][]string {
	t.Helper()
	return linksRead(t, lineReader{NewHeuristic()}, lines, from, to)
}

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

// TestRareLinks takes in the only link between two kinds once two pairs state it, in one wording or in two.
func TestRareLinks(t *testing.T) {
	var often []string
	for i := range 6 {
		often = append(often, fmt.Sprintf("Client %d:client | buys | Tool %d:tool", i, i%3),
			fmt.Sprintf("Agent %d:agent | works in | Team %d:team", i, i%3))
	}
	owns := append(often[:len(often):len(often)], "Team 0:team | owns | Tool 0:tool",
		"Team 1:team | owns | Tool 1:tool")
	if got := linksBetween(t, owns, "team", "tool"); len(got) != 1 {
		t.Errorf("a link stated twice: %v", got)
	}
	once := owns[:len(owns)-1]
	if got := linksBetween(t, once, "team", "tool"); len(got) != 0 {
		t.Errorf("a link stated once: %v", got)
	}
	two := append(once[:len(once):len(once)], "Team 2:team | looks after | Tool 2:tool")
	if got := linksBetween(t, two, "team", "tool"); len(got) != 1 {
		t.Errorf("a link stated once in each of two wordings: %v", got)
	}
	known := append(often[:len(often):len(often)], "Client 0:client | rents | Tool 1:tool",
		"Client 1:client | rents | Tool 2:tool")
	if got := linksBetween(t, known, "client", "tool"); len(got) != 1 {
		t.Errorf("a rare wording for a link that is there: %v", got)
	}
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

// mentionStr renders a mention for comparison.
func mentionStr(text string, start, end int, typ string, pron bool, ref string) string {
	return fmt.Sprintf("%q %d-%d type=%q pron=%v ref=%q", text, start, end, typ, pron, ref)
}

// factStr renders a fact for comparison.
func factStr(f recordedFact) string {
	return fmt.Sprintf("s=%q st=%q p=%q o=%q ot=%q v=%q dt=%q status=%s q=%q %d-%d sp=%q c=%.4f ctx=%q cite=%q",
		f.Subject, deref(f.SubjectType), f.Predicate, deref(f.Object), deref(f.ObjectType), deref(f.Value),
		deref(f.Datatype), f.Status, f.Quote, f.Start, f.End, deref(f.Speaker), f.Confidence, f.Context,
		f.CitedContext)
}

// goFact converts a Go fact to the dumped shape.
func goFact(f *RawFact) recordedFact {
	p := recordedFact{Subject: f.Subject, SubjectType: &f.SubjectType, Predicate: f.Predicate,
		ObjectType: &f.ObjectType,
		Datatype:   &f.Datatype, Status: f.Status, Quote: f.Quote, Start: f.Start, End: f.End, Speaker: &f.Speaker,
		Confidence: f.Confidence, Context: f.Context, CitedContext: f.CitedContext}
	if f.HasObject {
		p.Object = &f.Object
	}
	if f.HasValue {
		p.Value = &f.Value
	}
	return p
}

// TestHeuristicExtractionMatchesTheRecording reads every training document with every lexicon pass and compares.
func TestHeuristicExtractionMatchesTheRecording(t *testing.T) {
	fx, docs := loadFixture(t)
	ctx := context.Background()
	be := NewHeuristic()
	n := 0
	for _, pass := range fx.Passes {
		for _, d := range pass.Docs {
			n += len(d.Facts)
		}
	}
	if len(fx.Passes) < 2 || n < 500 {
		t.Fatalf("fixture too small: %d passes, %d facts", len(fx.Passes), n)
	}
	for pi, pass := range fx.Passes {
		view := &SchemaView{TypeLexicon: pass.Lexicon}
		for _, want := range pass.Docs {
			got, err := ExtractDocument(ctx, docs, be, want.DocID, view)
			if err != nil {
				t.Fatal(err)
			}
			compareDX(t, fmt.Sprintf("pass %d doc %s", pi, want.DocID), want, got)
		}
	}
}

// compareDX compares one document's extraction.
func compareDX(t *testing.T, where string, want recordedReading, got *DocExtraction) {
	t.Helper()
	var wm, gm, wf, gf []string
	for _, m := range want.Mentions {
		wm = append(wm, mentionStr(m.Text, m.Start, m.End, deref(m.TypeLabel), m.Pronoun, deref(m.RefersTo)))
	}
	for _, m := range got.Mentions {
		gm = append(gm, mentionStr(m.Text, m.Start, m.End, m.TypeLabel, m.Pronoun, m.RefersTo))
	}
	for _, f := range want.Facts {
		wf = append(wf, factStr(f))
	}
	for _, f := range got.Facts {
		gf = append(gf, factStr(goFact(f)))
	}
	diff(t, where+" mentions", wm, gm)
	diff(t, where+" facts", wf, gf)
	var wh, gh []string
	for _, h := range want.Hints {
		wh = append(wh, fmt.Sprintf("%+v", h))
	}
	for _, h := range got.Hints {
		gh = append(gh, fmt.Sprintf("%+v", h))
	}
	diff(t, where+" hints", wh, gh)
	if want.Dropped != got.Dropped {
		t.Errorf("%s dropped: want %d got %d", where, want.Dropped, got.Dropped)
	}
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

// TestTheRulesReadEveryDenial reads each way to deny a relation, with plain and curly apostrophes.
func TestTheRulesReadEveryDenial(t *testing.T) {
	for _, c := range []struct{ text, status, key string }{
		{"Alice works for Acme.", "asserted", "work for"},
		{"Alice no longer works for Acme.", "negated", "work for"},
		{"Alice doesn't work for Acme.", "negated", "work for"},
		{"Alice doesn’t work for Acme.", "negated", "work for"},
		{"Alice isn't working for Acme.", "negated", "work for"},
		{"Alice isn’t working for Acme.", "negated", "work for"},
		{"Alice cannot work for Acme.", "negated", "work for"},
		{"Alice can't work for Acme.", "negated", "work for"},
		{"Alice won’t work for Acme.", "negated", "work for"},
		{"Alice does not work for Acme.", "negated", "work for"},
		{"Alice works for neither Acme.", "negated", "work for"},
		{"Alice doesn't work for Acme?", "hypothetical", "work for"},
	} {
		ch := Chunk{Text: c.text, SourceType: "page",
			Segments: []Segment{{End: utf8.RuneCountInString(c.text), Kind: "section"}}}
		ex, err := NewHeuristic().Extract(context.Background(), ch, &SchemaView{}, map[string]any{})
		if err != nil || len(ex.Facts) != 1 {
			t.Fatalf("%q: %v %v", c.text, ex, err)
		}
		if f := ex.Facts[0]; f.Status != c.status || knowledge.PredKey(f.Predicate) != c.key || f.Quote != c.text {
			t.Errorf("%q reads as %s %q, quoted %q", c.text, f.Status, knowledge.PredKey(f.Predicate), f.Quote)
		}
	}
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

// TestTheKeyOfAWording keeps what is taught about a plain wording apart from a denial and an end, and only from those.
func TestTheKeyOfAWording(t *testing.T) {
	for text, want := range map[string]string{
		"Alice works for Acme.":                            "work for",
		"Alice can't wait to tell you she works for Acme.": "work for",
		"Alice works for Acme and never complains.":        "work for",
		"Alice, formerly of Globex, works for Acme.":       "work for",
		"Alice doesn't work for Acme.":                     "not work for",
		"Alice no longer works for Acme.":                  "no longer work for",
	} {
		f := &RawFact{Subject: "Alice", Predicate: "works for", Object: "Acme", HasObject: true, Quote: text}
		if got := wordingOf(f); got != want {
			t.Errorf("%q has the key %q, want %q", text, got, want)
		}
	}
}

// TestTheLearnerSeesOneWording reads one relation in three polarities, which are one group of facts for the review
// learner and three wordings for what a person teaches.
func TestTheLearnerSeesOneWording(t *testing.T) {
	seen := map[string]bool{}
	for _, c := range [][2]string{{"works for", "Alice works for Acme."}, {"works for", "Alice doesn't work for Acme."},
		{"doesn't work for", "Alice doesn't work for Acme."}, {"works for", "Alice no longer works for Acme."},
		{"no longer works for", "Alice no longer works for Acme."}} {
		f := &RawFact{Subject: "Alice", Predicate: c[0], Object: "Acme", HasObject: true, Quote: c[1]}
		if got := wordsOf(f); got != "work for" {
			t.Errorf("%q in %q is grouped under %q", c[0], c[1], got)
		}
		if c[0] == "works for" {
			seen[wordingOf(f)] = true
		}
	}
	if len(seen) != 3 {
		t.Errorf("the wordings are %v", seen)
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

// TestSamplesMayFailSideBySide lets several samples fail at once, for the race detector.
func TestSamplesMayFailSideBySide(t *testing.T) {
	d := &Discovery{}
	samplesOf([]int{0, 1, 2, 3}, func(int) error {
		d.fail(context.Canceled)
		return nil
	})
	if d.err == nil {
		t.Error("the error was lost")
	}
}

// TestDaysInTheExtractionPrompt tells the model the days of "last week", and nothing when no time is counted.
func TestDaysInTheExtractionPrompt(t *testing.T) {
	b := newModel(nil, defaultModelConfig())
	ask := func(text string) string {
		_, user := b.extractPrompts(context.Background(), Chunk{Text: text}, &SchemaView{},
			map[string]any{"date": "2023-06-09"})
		return user
	}
	if got := ask("I spoke last week."); !strings.Contains(got, `"last week" is 2023-05-29 to 2023-06-04`) {
		t.Errorf("%q", got)
	}
	if got := ask("I spoke."); !strings.HasSuffix(got, ">>>") {
		t.Errorf("%q", got)
	}
}

// Names that are none, and type words around a name.

// TestNamesAndTypeWords keeps names, drops type words around them, and knows a word that names nothing.
func TestNamesAndTypeWords(t *testing.T) {
	policy := "policy"
	o := &registry.Ontology{Classes: map[string]*registry.ClassDef{
		"policy": {ID: "policy", Label: "policy", Status: "active"},
		"auto":   {ID: "auto", Label: "auto policy", Parent: &policy, Status: "active"},
		"org":    {ID: "org", Label: "organization", Status: "active"}}}
	pp := &population{o: o, clsIx: map[string]string{"policy": "policy", "auto policy": "auto", "organization": "org"}}
	for _, c := range []struct {
		name, cls, bare string
		nameless        bool
	}{
		{"auto policy AP-6377", "auto", "AP-6377", false},
		{"motor policy AP-1001", "auto", "AP-1001", false},
		{"Dell policy AP-1001", "auto", "Dell policy AP-1001", false},
		{"policy HP-3422", "org", "policy HP-3422", false},
		{"policy Winter Cover", "auto", "Winter Cover", false},
		{"AP-450", "auto", "AP-450", false},
		{"policy", "auto", "policy", true},
		{"Organizations", "org", "Organizations", true},
		{"Ann's policy", "auto", "Ann's policy", false},
		{"They", "org", "They", true},
		{"IT", "org", "IT", false},
		{"Policy", "org", "Policy", false},
	} {
		if got := pp.bareName(c.name, c.cls); got != c.bare {
			t.Errorf("%s: %q, want %q", c.name, got, c.bare)
		}
		if got := pp.nameless(c.name, c.cls); got != c.nameless {
			t.Errorf("%s names nothing: %v", c.name, got)
		}
	}
}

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

// TestHeuristicPopulationMatchesTheRecording populates after discovery and compares with the first version's run.
func TestHeuristicPopulationMatchesTheRecording(t *testing.T) {
	fx, docs := loadFixture(t)
	reg := openRegistry(t)
	ctx := context.Background()
	review := knowledge.NewMemReview()
	disc := newDiscovery(docs, reg, review, NewHeuristic(), DefaultParams())
	if _, err := disc.Run(ctx, fx.Train, "", ""); err != nil {
		t.Fatal(err)
	}
	k := openKnowledge(t, reg, review)
	for _, split := range []struct {
		name string
		ids  []string
	}{{"train", fx.Train}, {"test", fx.Test}} {
		got, err := newPopulation(docs, reg, k, NewHeuristic(), DefaultPopParams()).Run(ctx, split.ids, "")
		if err != nil {
			t.Fatal(err)
		}
		want := fx.Population[split.name]
		for key, w := range want {
			if fmt.Sprint(w) != fmt.Sprint(got[key]) {
				t.Errorf("%s stat %s: want %v got %v", split.name, key, w, got[key])
			}
		}
		for key, g := range got {
			if _, ok := want[key]; !ok && fmt.Sprint(g) != "0" {
				t.Errorf("%s stat %s: not recorded, got %v", split.name, key, g)
			}
		}
	}
	o, err := reg.Ontology(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	facts, ents := dumpABox(t, k, o)
	var wantF, wantE []string
	for _, f := range fx.Facts {
		wantF = append(wantF, factLine(f))
	}
	for _, e := range fx.Entities {
		wantE = append(wantE, entLine(e))
	}
	sort.Strings(wantF)
	sort.Strings(wantE)
	diff(t, "facts", wantF, facts)
	diff(t, "entities", wantE, ents)
}

// dumpABox writes every fact and entity the way the fixture holds them, sorted.
func dumpABox(t *testing.T, k *knowledge.Knowledge, o *registry.Ontology) ([]string, []string) {
	t.Helper()
	ctx := context.Background()
	ents, err := k.Store().Rows(ctx, knowledge.Entities, store.Query{})
	if err != nil {
		t.Fatal(err)
	}
	name := map[string]string{}
	var outE []string
	for _, e := range ents {
		name[store.Str(e, "id")] = store.Str(e, "name")
		aliases := store.Strings(e, "aliases")
		if aliases == nil {
			aliases = []string{}
		}
		outE = append(outE, entLine(map[string]any{"name": store.Str(e, "name"),
			"class": labelOf(o, store.Str(e, "class_id")), "aliases": aliases, "status": store.Str(e, "status")}))
	}
	facts, err := k.Store().Rows(ctx, knowledge.Assertions, store.Query{})
	if err != nil {
		t.Fatal(err)
	}
	var outF []string
	for _, a := range facts {
		ev, err := k.Store().Rows(ctx, knowledge.Evidence, store.Query{Where: expr.Eq("target_id", store.Str(a, "id"))})
		if err != nil {
			t.Fatal(err)
		}
		obj := basic.OrNil(store.Str(a, "value_norm"))
		if oid := store.Str(a, "object_id"); oid != "" {
			obj = name[oid]
		}
		outF = append(outF, factLine(map[string]any{"s": name[store.Str(a, "subject_id")],
			"p": labelOf(o, store.Str(a, "property_id")), "o": obj, "status": store.Str(a, "status"),
			"assertion_status": store.Str(a, "assertion_status"), "valid_from": basic.OrNil(store.Str(a, "valid_from")),
			"valid_to": basic.OrNil(store.Str(a, "valid_to")), "confidence": store.Float(a, "confidence"),
			"evidence": len(ev)}))
	}
	sort.Strings(outF)
	sort.Strings(outE)
	return outF, outE
}

// labelOf is the label of a class or property, its id when unknown.
func labelOf(o *registry.Ontology, id string) string {
	if c, ok := o.Classes[id]; ok {
		return c.Label
	}
	if p, ok := o.Properties[id]; ok {
		return p.Label
	}
	return id
}

// factLine renders a fact for comparison.
func factLine(f map[string]any) string {
	return fmt.Sprintf("%v | %v | %v | %v %v | %v..%v | %.6f | %v", f["s"], f["p"], f["o"], f["status"],
		f["assertion_status"], f["valid_from"], f["valid_to"], toF(f["confidence"]), toF(f["evidence"]))
}

// entLine renders an entity for comparison.
func entLine(e map[string]any) string {
	b, _ := json.Marshal(e["aliases"])
	return fmt.Sprintf("%v | %v | %s | %v", e["name"], e["class"], b, e["status"])
}

// The profile discovery on small cases: which words it joins and which it keeps apart, relations between different
// kinds, names that get their type from the draft, a second run that finds nothing new, and the reviewers' rules.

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

// profiled runs the profile discovery over lines and returns the ontology and how many changes the run proposed.
func profiled(t *testing.T, reg *registry.Store, rv knowledge.Review, lines []string) (*registry.Ontology, int) {
	t.Helper()
	ctx, docs := context.Background(), lineDocs(lines)
	res, err := newProfiler(DiscoveryInput{Docs: docs, Registry: reg, Review: rv, Reader: lineReader{NewHeuristic()},
		AutoApply: true}, DefaultProfileParams()).Run(ctx, docs.Order, "", "")
	if err != nil {
		t.Fatal(err)
	}
	o, err := reg.Ontology(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	return o, res.Stats["ops"].(int)
}

// sales are clients and customers who never share a name and do the same things, sellers who do others, and two kinds
// of policy that are bought alike.
func sales() []string {
	var out []string
	for i := range 6 {
		who := []string{"client", "customer"}[i%2]
		out = append(out, fmt.Sprintf("Buyer%d:%s | subscribes to | Plan%d:plan", i, who, i%3),
			fmt.Sprintf("Buyer%d:%s | reported | Fault%d:defect", i, who, i),
			fmt.Sprintf("Seller%d:reseller | sells | Plan%d:plan", i, i%3),
			fmt.Sprintf("Seller%d:reseller | operates | Shop%d:store", i, i),
			fmt.Sprintf("Auto%d:auto policy | covers | Risk%d:risk", i, i),
			fmt.Sprintf("Auto%d:auto policy | renewed by | Seller%d:reseller", i, i),
			fmt.Sprintf("Home%d:home policy | covers | Risk%d:risk", i, i),
			fmt.Sprintf("Home%d:home policy | renewed by | Seller%d:reseller", i, i))
	}
	return out
}

// classOf is the class a word names.
func classOf(o *registry.Ontology, word string) string {
	for _, c := range o.ActiveClasses() {
		if c.Label == word || slices.Contains(c.Aliases, word) {
			return c.ID
		}
	}
	return ""
}

// TestProfileJoinsWordsThatDoTheSame joins client and customer, and keeps resellers and the two kinds of policy apart.
func TestProfileJoinsWordsThatDoTheSame(t *testing.T) {
	o, _ := profiled(t, openRegistry(t), nil, sales())
	if a, b := classOf(o, "client"), classOf(o, "customer"); a == "" || a != b {
		t.Errorf("client is %q and customer %q", a, b)
	}
	for _, p := range [][2]string{{"client", "reseller"}, {"auto policy", "home policy"}} {
		if a, b := classOf(o, p[0]), classOf(o, p[1]); a == "" || b == "" || a == b {
			t.Errorf("%s is %q and %s is %q", p[0], a, p[1], b)
		}
	}
}

// TestProfileFollowsCannotMerge keeps apart what a reviewer said is not one.
func TestProfileFollowsCannotMerge(t *testing.T) {
	rv := knowledge.NewMemReview()
	if _, err := rv.AddRule(context.Background(), "cannot_merge", map[string]any{"a": "client", "b": "customer"}, "",
		""); err != nil {
		t.Fatal(err)
	}
	o, _ := profiled(t, openRegistry(t), rv, sales())
	if a, b := classOf(o, "client"), classOf(o, "customer"); a == "" || b == "" || a == b {
		t.Fatalf("client is %q and customer %q", a, b)
	}
}

// TestProfileIgnoresPropertiesKeptApart joins two classes although two properties of the same names are kept apart.
func TestProfileIgnoresPropertiesKeptApart(t *testing.T) {
	rv := knowledge.NewMemReview()
	if _, err := rv.AddRule(context.Background(), "cannot_merge", map[string]any{"kind": "property", "a": "client",
		"b": "customer"}, "", ""); err != nil {
		t.Fatal(err)
	}
	o, _ := profiled(t, openRegistry(t), rv, sales())
	if a, b := classOf(o, "client"), classOf(o, "customer"); a == "" || a != b {
		t.Fatalf("client is %q and customer %q", a, b)
	}
}

// places are buildings and firms that are both located in a city.
func places() []string {
	var out []string
	for i := range 6 {
		out = append(out, fmt.Sprintf("Tower%d:building | located in | City%d:city", i, i%3),
			fmt.Sprintf("Tower%d:building | designed by | Draw%d:architect", i, i),
			fmt.Sprintf("Firm%d:company | located in | City%d:city", i, i%3),
			fmt.Sprintf("Firm%d:company | employs | Hand%d:worker", i, i))
	}
	return out
}

// TestProfileSplitsARelationBetweenKinds makes one "located in" for buildings and one for companies, and a second run
// over the same texts changes nothing.
func TestProfileSplitsARelationBetweenKinds(t *testing.T) {
	reg := openRegistry(t)
	o, first := profiled(t, reg, nil, places())
	domains := map[string]bool{}
	for _, p := range o.ActiveProperties("") {
		if p.Label == "located in" {
			domains[p.Domain] = true
		}
	}
	if len(domains) != 2 || !domains[classOf(o, "building")] || !domains[classOf(o, "company")] {
		t.Fatalf("located in starts from %v", domains)
	}
	if _, again := profiled(t, reg, nil, places()); first == 0 || again != 0 {
		t.Fatalf("the first run proposed %d changes and the second %d", first, again)
	}
}

// TestProfileTypesNamesFromTheDraft reads "office: Graz" as a relation to an office once office is a class.
func TestProfileTypesNamesFromTheDraft(t *testing.T) {
	var lines []string
	for i, city := range []string{"Graz", "Porto", "Leeds", "Turin", "Lyon", "Bergen"} {
		lines = append(lines, fmt.Sprintf("Agent%d:adjuster | office | %s", i, city),
			fmt.Sprintf("Agent%d:adjuster | visited | %s:office", i, []string{"Oslo", "Bern"}[i%2]))
	}
	o, _ := profiled(t, openRegistry(t), nil, lines)
	for _, p := range o.ActiveProperties("") {
		if p.Label == "office" && p.Kind == "object" && p.Range == classOf(o, "office") {
			return
		}
	}
	t.Fatal("no relation to an office")
}

// TestProfileRefusesParameters refuses values the algorithm cannot work with.
func TestProfileRefusesParameters(t *testing.T) {
	for _, change := range []func(*ProfileParams){func(p *ProfileParams) { p.SameProfile = 0 },
		func(p *ProfileParams) { p.AskProfile = 0.9 }, func(p *ProfileParams) { p.MinRelations = 0 },
		func(p *ProfileParams) { p.SharedInstances = 2 }} {
		p := DefaultProfileParams()
		change(&p)
		if p.Check() == nil {
			t.Errorf("%+v passed", p)
		}
	}
	if err := DefaultProfileParams().Check(); err != nil {
		t.Error(err)
	}
}

// Tests of the questions that are read before the facts, of facts that are looked at again, and of class trees that are
// built in blocks.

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

// TestEachReadingAsksItsOwnQuestions gives every reading other questions, as it gets other facts.
func TestEachReadingAsksItsOwnQuestions(t *testing.T) {
	b := newModel(nil, defaultModelConfig())
	first, second := b.key("questions", nil, "s", "u", 0), b.ForView(1).(*Model).key("questions", nil, "s", "u", 0)
	if first == second {
		t.Error("two readings share their questions")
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

// TestABackwardsRelationIsTurned turns a relation around whose ends are each other's when a model says that this is
// what the sentence states, and only when asked. Otherwise it waits as it was read.
func TestABackwardsRelationIsTurned(t *testing.T) {
	text := "Acme employs Alice."
	fact := saying("Acme", "company", "works for", "Alice", "person", text)
	for name, c := range map[string]struct {
		p       PopParams
		option  int
		subject string
		status  string
	}{"picked": {repairing(), 0, "Alice", "committed"}, "refused": {repairing(), -1, "Acme", "pending"},
		"off": {DefaultPopParams(), 0, "Acme", "pending"}} {
		w := newJobWorld(t)
		got := w.readWith(readsAs(c.option, fact), text, "2026-05-01", c.p)
		if len(got) != 1 || store.Str(got[0], "status") != c.status {
			t.Fatalf("%s: %v", name, got)
		}
		if e, err := w.k.Store().Get(w.ctx, knowledge.Entities, store.Str(got[0], "subject_id")); err != nil ||
			store.Str(e, "name") != c.subject {
			t.Errorf("%s: it goes from %v, %v", name, e, err)
		}
	}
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

// TestAFactIsLeftAloneWhenNothingFits keeps a fact as it was read when the model picks no option, when there is none to
// pick from, and when the fact fits already.
func TestAFactIsLeftAloneWhenNothingFits(t *testing.T) {
	ctx, f := context.Background(), &RawFact{Subject: "a", Object: "b", HasObject: true, Predicate: "was angry at"}
	for _, option := range []int{-1, 7} {
		pp, _ := picking(t, option)
		if m := pp.repairRelation(ctx, f, propRef{}, false, "artist", "event"); m != nil {
			t.Errorf("answer %d gave %+v", option, m)
		}
	}
	pp, asks := picking(t, 0)
	if m := pp.repairRelation(ctx, f, propRef{}, false, "career", "career"); m != nil {
		t.Errorf("nothing fits, got %+v", m)
	}
	if m := pp.repairRelation(ctx, f, propRef{id: "upset"}, true, "event", "artist"); m != nil {
		t.Errorf("a relation that fits became %+v", m)
	}
	if m := pp.repairAttribute(ctx, f, "age", "artist", "integer"); m != nil {
		t.Errorf("an attribute that fits became %+v", m)
	}
	if len(*asks) > 0 {
		t.Errorf("the model was asked %v", *asks)
	}
}

// lineRx reads a line of a question about a hierarchy.
var lineRx = regexp.MustCompile(`(?m)^T(\d+) \| (.*)$`)

// arranger answers questions about a hierarchy from the right one, and notes the most classes it was shown.
func arranger(parent map[string]string, most *int) answerFunc {
	var mu sync.Mutex
	return func(req *gatewayv1.GenerateRequest) (map[string]any, string, error) {
		at, names := map[string]int{}, []string{}
		for i, m := range lineRx.FindAllStringSubmatch(userText(req), -1) {
			path := strings.Split(m[2], " > ")
			names = append(names, path[len(path)-1])
			at[path[len(path)-1]] = i
		}
		mu.Lock()
		*most = max(*most, len(names))
		mu.Unlock()
		var out []any
		for i, n := range names {
			if p, ok := at[parent[n]]; ok && parent[n] != "" {
				out = append(out, map[string]any{"id": i, "parents": []any{p}})
			}
		}
		return map[string]any{"types": out}, "end_turn", nil
	}
}

// TestALongListIsArrangedInBlocks finds the hierarchy of 124 classes without a question that shows more than three
// blocks.
func TestALongListIsArrangedInBlocks(t *testing.T) {
	parent, names := map[string]string{"thing": ""}, []string{"thing"}
	for _, kind := range []string{"animal", "tool", "place"} {
		parent[kind], names = "thing", append(names, kind)
		for i := range 40 {
			n := fmt.Sprintf("%c%c %s", 'a'+i%20, 'a'+i/20, kind)
			parent[n], names = kind, append(names, n)
		}
	}
	most, cfg := 0, defaultModelConfig()
	cfg.TreeBlock = 12
	got, err := newModel(arranger(parent, &most), cfg).ProposeParents(context.Background(), names, 0)
	if err != nil {
		t.Fatal(err)
	}
	right := 0
	for n, ps := range got {
		if slices.Contains(ps, parent[n]) {
			right++
		}
	}
	if right < 115 || most > 36 {
		t.Errorf("%d of 123 parents found, at most %d classes in a question", right, most)
	}
	most, cfg.TreeBlock = 0, 0
	if _, err := newModel(arranger(parent, &most), cfg).ProposeParents(context.Background(), names, 0); err != nil ||
		most != len(names) {
		t.Errorf("without blocks a question shows %d, %v", most, err)
	}
}

// TestATreeHasNoCycle leaves out the parents that would close one, also when two trees are joined.
func TestATreeHasNoCycle(t *testing.T) {
	a := newTree([]string{"a", "b", "c"}, map[string][]string{"a": {"b"}, "b": {"c", "b"}, "c": {"a"}})
	if a.path("a") != "c > b > a" || !slices.Equal(a.tops(), []string{"c"}) {
		t.Errorf("tree %v", a.parents)
	}
	both := joined(a, newTree([]string{"d"}, nil))
	both.put("c", "d")
	both.put("d", "a")
	if both.path("a") != "d > c > b > a" || len(both.parents["d"]) != 0 || len(a.parents["c"]) != 0 {
		t.Errorf("joined %v, first %v", both.parents, a.parents)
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
	for _, p := range []readerParams{{Examples: -1}, {Relations: -1}, {TreeBlock: 2}, {TreeBlock: -1}} {
		if p.Check() == nil {
			t.Errorf("%+v was taken", p)
		}
	}
	if err := (readerParams{Examples: 6, Relations: 20, TreeBlock: 60}).Check(); err != nil {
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

// answered is a model that reports one relation for each quote.
func answered(quotes ...string) (*fakeGen, *Model) {
	var facts []any
	for _, q := range quotes {
		facts = append(facts, map[string]any{"subject": "Acme Corp", "predicate": "subscribes to", "object": "Summit",
			"value": "", "status": "asserted", "quote": q, "confidence": 0.9})
	}
	g := &fakeGen{answers: map[string]any{"You extract knowledge": map[string]any{"facts": facts}}}
	return g, newModel(g, defaultModelConfig())
}

// TestADroppedQuoteIsCounted reads a document whose model answers with a straight apostrophe, with an invented quote
// and without one: the first is stored in the words of the text, the others are counted.
func TestADroppedQuoteIsCounted(t *testing.T) {
	_, b := answered("Acme Corp's on the Summit plan", "Acme Corp signed for Summit.", "")
	docs := newMemDocs()
	ch := modelChunk(saidText)
	docs.Put(&Document{ID: "d1", Body: saidText, SourceType: "transcript"}, []Chunk{ch})
	dx, err := ExtractDocument(context.Background(), docs, b, "d1", &SchemaView{})
	if err != nil {
		t.Fatal(err)
	}
	if len(dx.Facts) != 1 || dx.Facts[0].Quote != "Acme Corp’s on the Summit plan" || dx.Dropped != 2 {
		t.Fatalf("%d facts, %d dropped: %+v", len(dx.Facts), dx.Dropped, dx.Facts)
	}
	if f := dx.Facts[0]; sl(saidText, f.Start, f.End) != f.Quote {
		t.Fatalf("span %d..%d", f.Start, f.End)
	}
}

// TestAModelIsToldTheHeaderOfALongTable names the columns to the reader and to the check of a fact in a later part of a
// table, and says nothing of a table otherwise.
func TestAModelIsToldTheHeaderOfALongTable(t *testing.T) {
	const row = "| Acme Corp | Summit |"
	for _, header := range []string{"", "| Account | Plan |"} {
		g, b := answered(row)
		ch := modelChunk(row + "\n")
		ch.SourceType, ch.TableHeader = "page", header
		ex, err := b.Extract(context.Background(), ch, &SchemaView{}, map[string]any{})
		if err != nil {
			t.Fatal(err)
		}
		if told := strings.Contains(userText(g.calls[0]), "middle of a table"); told != (header != "") ||
			!strings.Contains(userText(g.calls[0]), header) {
			t.Errorf("with header %q the reader is told %s", header, userText(g.calls[0]))
		}
		kept, _ := ground(ch, ex)
		if len(kept.Facts) != 1 || strings.TrimSpace(kept.Facts[0].Context) != header {
			t.Errorf("with header %q: %+v", header, kept.Facts)
		}
	}
}

// TestAQuoteSaysNoMoreThanItsText refuses a quote that runs across the end of a sentence, a paragraph or a row without
// saying so, and one whose number has another sign or other decimals.
func TestAQuoteSaysNoMoreThanItsText(t *testing.T) {
	for _, c := range []struct {
		text, quote string
		want        bool
	}{
		{"We never doubted John. Smith stole the money.", "John Smith stole the money", false},
		{"We never doubted John. Smith stole the money.", "never doubted  John. Smith stole", true},
		{"| name | boss |\n| Bob | Alice |\n| Carol | Dan |", "| Alice | Carol |", false},
		{"| name | boss |\n| Bob | Alice |\n| Carol | Dan |", "| bob | alice |", true},
		{"Margin grew\n\n## Costs\nup by 5%", "grew costs up", false},
		{"The result was -5% this year.", "The result was 5% this year.", false},
		{"The result was 5% this year.", "The result was -5% this year.", false},
		{"The result was -5% this year.", "the result was −5% this year", true},
		{"It took 3.5 days.", "it took 3,5 days", false},
		{"From 2024-05 on.", "from 2024 05 on", true},
	} {
		if _, _, ok := findQuote(c.text, c.quote); ok != c.want {
			t.Errorf("%q in %q: %v", c.quote, c.text, ok)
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

// TestReferencesGetTheirKind types numbered names by the word before the number, whoever numbers them.
func TestReferencesGetTheirKind(t *testing.T) {
	var dxs []*DocExtraction
	for i := range 4 {
		dxs = append(dxs, dxOf(fmt.Sprint("d", i),
			RawFact{Subject: fmt.Sprintf("#incident-%d", 120+i), Predicate: "hit", Object: "Checkout"},
			RawFact{Subject: fmt.Sprintf("purchase order %d", 9000+i), Predicate: "pays", Object: "Acme"},
			RawFact{Subject: fmt.Sprintf("PAY-%d", 10+i), Predicate: "blocks", Object: "Launch"},
			RawFact{Subject: fmt.Sprintf("CASE-%d", 77+i), SubjectType: "case", Predicate: "names", Object: "Acme"},
			RawFact{Subject: fmt.Sprintf("ship-%d", 40+i), SubjectType: fmt.Sprintf("ship-%d", 40+i),
				Predicate: "left", Object: "Piraeus"}))
	}
	dxs = append(dxs, dxOf("d9", RawFact{Subject: "CASE-99", Predicate: "names", Object: "Acme"},
		RawFact{Subject: "tier 2", SubjectType: "level 3 support", Predicate: "helps", Object: "Acme"}))
	known := func(word string) bool { return word == "order" }
	tidyRefs(dxs, known)
	for i, want := range []string{"incident", "order", "", "case", "ship"} {
		if got := dxs[0].Facts[i].SubjectType; got != want || dxs[0].Mentions[i].TypeLabel != want {
			t.Errorf("%s is of type %q, want %q", dxs[0].Facts[i].Subject, got, want)
		}
	}
	if got := dxs[4].Facts[0].SubjectType; got != "case" {
		t.Errorf("CASE-99 is of type %q", got)
	}
	if got := dxs[4].Facts[1].SubjectType; got != "level 3 support" {
		t.Errorf("a type with a number in it became %q", got)
	}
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

// TestRulesReadEntries reads a loaded entry without a model, as they read the same words on a page.
func TestRulesReadEntries(t *testing.T) {
	text := "Alice works for Acme."
	for _, kind := range []string{"page", "entry"} {
		ch := Chunk{Text: text, SourceType: kind,
			Segments: []Segment{{End: utf8.RuneCountInString(text), Kind: "section"}}}
		ex, err := NewHeuristic().Extract(context.Background(), ch, &SchemaView{}, nil)
		if err != nil || len(ex.Facts) != 1 || ex.Facts[0].Quote != text {
			t.Errorf("of the kind %q: %v %v", kind, ex, err)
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
	if _, err := s.StartPopulation(ctx, connect.NewRequest(&extractionv1.StartPopulationRequest{
		DocumentIds: fx.Train[:1]})); err != nil {
		t.Fatal(err)
	}
	dID := discover(t, s, fx)
	pID := populate(t, s, fx)
	checkRuns(t, s)
	checkRunMetrics(t, mem)
	_, err := s.CancelRun(ctx, connect.NewRequest(&extractionv1.GetRunRequest{Id: pID}))
	if rpc.CodeOf(err) != connect.CodeFailedPrecondition {
		t.Fatalf("cancel a finished run: %v", err)
	}
	g, err := s.GetRun(ctx, connect.NewRequest(&extractionv1.GetRunRequest{Id: dID}))
	if err != nil || g.Msg.GetKind() != "discovery" {
		t.Fatalf("get %v %v", g, err)
	}
	pr, err := s.Preview(ctx, connect.NewRequest(&extractionv1.PreviewRequest{DocumentId: fx.Test[0]}))
	if err != nil || len(pr.Msg.GetTriples()) == 0 {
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
	got, err := s.Preview(t.Context(), connect.NewRequest(&extractionv1.PreviewRequest{
		Text: "Acme Corp uses Slack. Acme Corp does not use Jira."}))
	if err != nil {
		t.Fatal(err)
	}
	stances := map[string]bool{}
	for _, x := range got.Msg.GetTriples() {
		stances[x.GetAssertionStatus()] = true
	}
	if !stances["asserted"] {
		t.Errorf("read %v", got.Msg)
	}
	_, err = s.Preview(t.Context(), connect.NewRequest(&extractionv1.PreviewRequest{Text: "x", Format: "docx"}))
	if rpc.CodeOf(err) != connect.CodeInvalidArgument {
		t.Errorf("a format that is no text: %v", err)
	}
}

// discover runs discovery over the training documents, checks it and returns its run id.
func discover(t *testing.T, s *Service, fx *fixture) string {
	t.Helper()
	ctx := context.Background()
	d, err := s.StartDiscovery(ctx, connect.NewRequest(&extractionv1.StartDiscoveryRequest{DocumentIds: fx.Train}))
	if err != nil {
		t.Fatal(err)
	}
	if d.Msg.GetState() != "done" || d.Msg.GetStatementsProposed() != 38 || d.Msg.GetRegistryChangesetId() == "" {
		t.Fatalf("discovery %v", d.Msg)
	}
	if !hasOntology(t, s) {
		t.Fatal("no ontology after discovery")
	}
	return d.Msg.GetId()
}

// populate runs population over the training documents, checks it and returns its run id.
func populate(t *testing.T, s *Service, fx *fixture) string {
	t.Helper()
	p, err := s.StartPopulation(context.Background(),
		connect.NewRequest(&extractionv1.StartPopulationRequest{DocumentIds: fx.Train}))
	if err != nil {
		t.Fatal(err)
	}
	if p.Msg.GetState() != "done" || p.Msg.GetFactsWritten() != 318 || p.Msg.GetDocuments() != int32(len(fx.Train)) {
		t.Fatalf("population %v", p.Msg)
	}
	return p.Msg.GetId()
}

// checkRuns fails unless the three runs are listed and only the population before discovery failed.
func checkRuns(t *testing.T, s *Service) {
	t.Helper()
	l, err := s.ListRuns(context.Background(), connect.NewRequest(&extractionv1.ListRunsRequest{}))
	if err != nil || len(l.Msg.GetRuns()) != 3 {
		t.Fatalf("runs %v %v", l, err)
	}
	failed := 0
	for _, r := range l.Msg.GetRuns() {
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

// readerOf is the reader the service picks for a call.
func readerOf(ctx context.Context, t *testing.T, s *Service) Backend {
	t.Helper()
	be, err := s.Backend(ctx, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	return be
}

// TestModelsOffForceTheHeuristicBackend picks the model backend only when model calls are on.
func TestModelsOffForceTheHeuristicBackend(t *testing.T) {
	s := &Service{Gen: &fakeGen{}}
	model := &settingsv1.Settings{Extraction: &settingsv1.Extraction{Backend: new("model")}}
	ctx := kset.WithOverrides(context.Background(), model)
	if _, ok := readerOf(ctx, t, s).(*Model); !ok {
		t.Fatal("the model backend was not picked")
	}
	for _, name := range kset.Backends[1:] {
		named := &settingsv1.Settings{Extraction: &settingsv1.Extraction{Backend: new(name)}}
		if _, ok := readerOf(kset.WithOverrides(context.Background(), named), t, s).(*Model); !ok {
			t.Fatalf("the setting %q did not pick the model backend", name)
		}
	}
	off := proto.Clone(model).(*settingsv1.Settings)
	off.Llm = &settingsv1.LLM{Off: new(true)}
	if _, ok := readerOf(kset.WithOverrides(context.Background(), off), t, s).(*Heuristic); !ok {
		t.Fatal("models off did not force the heuristic backend")
	}
	step := proto.Clone(model).(*settingsv1.Settings)
	step.Llm = &settingsv1.LLM{DisabledSteps: []string{"extract"}}
	if _, ok := readerOf(kset.WithOverrides(context.Background(), step), t, s).(*Heuristic); !ok {
		t.Fatal("extract off did not force the heuristic backend")
	}
	if _, ok := readerOf(ctx, t, &Service{}).(*Heuristic); !ok {
		t.Fatal("no generator should give the heuristic backend")
	}
}

// TestReaderParameters checks where the model reader's parameters come from: the run's readings, then the algorithm
// settings, then the older extraction settings.
func TestReaderParameters(t *testing.T) {
	s := &Service{Gen: &fakeGen{}}
	ctx := kset.WithOverrides(context.Background(), &settingsv1.Settings{Extraction: &settingsv1.Extraction{
		Gleanings: proto.Int32(4), Readings: proto.Int32(5)}})
	ctx, err := kset.WithAlgorithms(ctx, algo.Choices{"reader": {Name: "model",
		Params: map[string]any{"readings": 2, "workers": 1}}})
	if err != nil {
		t.Fatal(err)
	}
	if c := readerOf(ctx, t, s).(*Model).cfg; c.Gleanings != 4 || c.Views != 2 || c.Workers != 1 {
		t.Fatalf("configured %+v", c)
	}
	be, err := s.Backend(ctx, &RunParams{Readings: 7}, "")
	if err != nil {
		t.Fatal(err)
	}
	if c := be.(*Model).cfg; c.Views != 7 || c.Workers != 1 {
		t.Fatalf("the run asked for 7 readings: %+v", c)
	}
	if be, err = s.Backend(ctx, &RunParams{Backend: "heuristic"}, ""); err != nil {
		t.Fatal(err)
	}
	if _, ok := be.(*Heuristic); !ok {
		t.Fatalf("the run asked for the heuristic reader, got %T", be)
	}
}

// Tests of what the class of a thing rests on: the text itself before the label of a speaker, and more documents
// before fewer.

// callers is a population with the unrelated classes "call participant" and "adjuster" and one above "adjuster".
func callers() *population {
	person := "person"
	return &population{o: &registry.Ontology{Classes: map[string]*registry.ClassDef{
		"caller":   {ID: "caller", Label: "call participant", Status: "active"},
		"person":   {ID: "person", Label: "person", Status: "active"},
		"adjuster": {ID: "adjuster", Label: "adjuster", Status: "active", Parent: &person}}},
		clsIx: map[string]string{"call participant": "caller", "adjuster": "adjuster", "person": "person"},
		stats: map[string]int{}, ents: map[string]*pent{}, entIx: map[string][]*pent{}, refIx: map[string][]*pent{}}
}

// TestSaidBeforeLabel takes the class a text gives before the one of a speaker's label, unless they are on one branch.
func TestSaidBeforeLabel(t *testing.T) {
	label := func(name, cls string) Mention { return Mention{Text: name, TypeLabel: cls, Speaker: true} }
	for _, c := range []struct {
		why   string
		in    DocExtraction
		class string
		said  bool
	}{
		{"labels alone", DocExtraction{Mentions: []Mention{label("Ann", "call participant")}}, "caller", false},
		{"a fact says more", DocExtraction{Mentions: []Mention{label("Ann", "call participant"),
			label("Ann", "call participant")}, Facts: []*RawFact{{Subject: "Ann", SubjectType: "adjuster"}}},
			"adjuster", true},
		{"a mention says more", DocExtraction{Mentions: []Mention{label("Ann", "call participant"),
			{Text: "Ann", TypeLabel: "adjuster"}}}, "adjuster", true},
		{"a label is more specific", DocExtraction{Mentions: []Mention{label("Ann", "adjuster"),
			{Text: "Ann", TypeLabel: "person"}}}, "adjuster", true},
	} {
		pp := callers()
		s := &docState{pp: pp, types: map[string]map[string]int{}, surface: map[string]string{},
			said: map[string]bool{}}
		pp.typesOf(&c.in, s)
		if k := textutil.EntityKey("Ann"); s.docType(k) != c.class || s.said[k] != c.said {
			t.Errorf("%s: %s, said %v", c.why, s.docType(k), s.said[k])
		}
	}
}

// TestMoreDocumentsDecide lets the class that more documents state win over the first one, never on a label alone and
// never against a person.
func TestMoreDocumentsDecide(t *testing.T) {
	type read struct {
		cls  string
		said bool
	}
	for _, c := range []struct {
		why    string
		reads  []read
		locked bool
		want   string
	}{
		{"labels first", []read{{"caller", false}, {"caller", false}, {"adjuster", true}}, false, "adjuster"},
		{"one against one", []read{{"caller", true}, {"adjuster", true}}, false, "caller"},
		{"two against one", []read{{"caller", true}, {"adjuster", true}, {"adjuster", true}}, false, "adjuster"},
		{"labels last", []read{{"adjuster", true}, {"caller", false}, {"caller", false}}, false, "adjuster"},
		{"a person decided", []read{{"caller", false}, {"adjuster", true}}, true, "caller"},
	} {
		pp, id := callers(), ""
		for _, r := range c.reads {
			got, _, err := pp.resolve(context.Background(), "Ann Lee", r.cls, r.said)
			if err != nil || (id != "" && got != id) {
				t.Fatalf("%s: %q after %q, %v", c.why, got, id, err)
			}
			id = got
			pp.ents[id].locked = c.locked
		}
		if got := pp.ents[id].class; got != c.want {
			t.Errorf("%s: %s, want %s", c.why, got, c.want)
		}
	}
}

// TestInLabel tells the name in front of a turn from the same name inside one and from a table cell.
func TestInLabel(t *testing.T) {
	body := "Ann Lee: Hi, this is Ann Lee: your adjuster.\n| Ann Lee: x |\nNo turn here"
	for at, want := range map[int]bool{0: true, 21: false, 47: false, 58: false} {
		if got := inLabel(&Document{SourceType: "transcript", Body: body}, at, at+7); got != want {
			t.Errorf("%d: %v", at, got)
		}
	}
}

// TestEntityTypeFromText takes the ends of a relation from what the text says of a person, not from the label in front
// of the turns, however often it stands there.
func TestEntityTypeFromText(t *testing.T) {
	d := &Discovery{t2c: map[string]string{"call participant": "caller", "adjuster": "adjuster"},
		cl: map[string]*cluster{"caller": {}, "adjuster": {}}}
	dx := &DocExtraction{DocID: "call"}
	for range 9 {
		dx.Mentions = append(dx.Mentions, Mention{Text: "Ann", TypeLabel: "call participant", Speaker: true},
			Mention{Text: "Leo", TypeLabel: "call participant", Speaker: true})
	}
	dx.Facts = []*RawFact{{Subject: "Claim 1", Predicate: "handled by", Object: "Ann", HasObject: true,
		ObjectType: "adjuster"}}
	dx.Mentions = append(dx.Mentions, Mention{Text: "Ann", TypeLabel: "adjuster"})
	d.observe([]*DocExtraction{dx})
	ann, leo := d.etype(textutil.EntityKey("Ann")), d.etype(textutil.EntityKey("Leo"))
	if ann != "adjuster" || leo != "caller" {
		t.Errorf("Ann is a %s and Leo a %s", ann, leo)
	}
}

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

// sheetDocs is one page with a table of n suppliers, cut after each hundred rows.
func sheetDocs(n int) *memDocs {
	const header = "| Supplier | City | Rating |"
	var parts []string
	for i := range n {
		if i%100 == 0 {
			parts = append(parts, "")
		}
		parts[len(parts)-1] += fmt.Sprintf("| Works %c%c%c | %s | %d |\n", 'A'+i/676%26, 'a'+i/26%26, 'a'+i%26,
			[]string{"Oslo", "Lyon", "Porto"}[i%3], i%5+1)
	}
	parts[0] = header + "\n|---|---|---|\n" + parts[0]
	docs, at := newMemDocs(), 0
	chunks := make([]Chunk, len(parts))
	for i, p := range parts {
		chunks[i] = Chunk{ID: fmt.Sprint(i), DocID: "d", Idx: i, Start: at, End: at + len(p), Text: p,
			SourceType: "page", Segments: []Segment{{End: len(p), Kind: "table"}}}
		if i > 0 {
			chunks[i].TableHeader = header
		}
		at += len(p)
	}
	docs.Put(&Document{ID: "d", Title: "suppliers", Body: strings.Join(parts, ""), SourceType: "page",
		Status: "chunked"}, chunks)
	return docs
}

// TestOneSheetTeachesANewKind learns a class and its properties from the only document there is.
func TestOneSheetTeachesANewKind(t *testing.T) {
	for n, want := range map[int]bool{2: false, 6: true} {
		ctx, docs, reg := context.Background(), sheetDocs(n), openRegistry(t)
		if _, err := newDiscovery(docs, reg, nil, NewHeuristic(), DefaultParams()).
			Run(ctx, docs.Order, "", ""); err != nil {
			t.Fatal(err)
		}
		o, err := reg.Ontology(ctx, "")
		if err != nil {
			t.Fatal(err)
		}
		var have []string
		for _, c := range o.Classes {
			have = append(have, c.Label)
		}
		for _, p := range append(o.ActiveProperties("data"), o.ActiveProperties("object")...) {
			have = append(have, p.Label)
		}
		all := " " + strings.Join(have, " ") + " "
		got := strings.Contains(all, " supplier ") && strings.Contains(all, " city ") &&
			strings.Contains(all, " rating ")
		if got != want {
			t.Errorf("%d rows teach %v", n, have)
		}
	}
}

// TestEveryRowIsCitedWithItsHeader reads a table that goes on over many passages.
func TestEveryRowIsCitedWithItsHeader(t *testing.T) {
	dx, err := ExtractDocument(context.Background(), sheetDocs(1000), NewHeuristic(), "d", &SchemaView{})
	if err != nil {
		t.Fatal(err)
	}
	if len(dx.Facts) != 2000 {
		t.Fatalf("%d facts of 1,000 rows", len(dx.Facts))
	}
	for _, f := range dx.Facts {
		if f.CitedContext != "table header: | Supplier | City | Rating |" || f.SubjectType != "supplier" {
			t.Fatalf("%q is cited with %q", f.Quote, f.CitedContext)
		}
	}
}

// TestEdit1 compares names that are one character apart, or are not.
func TestEdit1(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want bool
	}{{"halcyon", "halcyon", true}, {"halcyon", "halcion", true}, {"halcyon", "halcyo", true},
		{"halcyon", "xhalcyon", true},
		{"müller", "muller", true}, {"halcyon", "halcn", false}, {"halcyon", "hblcyen", false}, {"a𝔘b", "ab", true},
		{"a𝔘b", "axb", true}, {"", "a", true}, {"", "ab", false}, {"aaaa", "aaa", true}, {"abcd", "abdc", false}} {
		if edit1(c.a, c.b) != c.want || edit1(c.b, c.a) != c.want {
			t.Errorf("%q and %q", c.a, c.b)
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

// change changes the ontology.
func (w *jobWorld) change(op registry.Op) {
	w.t.Helper()
	if _, err := w.reg.Change(w.ctx, []registry.Op{op}, "human", "ann", ""); err != nil {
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

// ids matches the ids of classes, properties and entities.
var ids = regexp.MustCompile(`\b(p_works|c_person|c_company|(ent|cls|prp)_\w+)\b`)

// TestCorrectionsReachTheModelInWords corrects a status, an object and a class, and follows a new label.
func TestCorrectionsReachTheModelInWords(t *testing.T) {
	w, text := newJobWorld(t), "Alice works for Acme."
	got := w.read(answers(text, nil), text, "2026-05-01")
	if len(got) != 1 {
		t.Fatalf("read %v", got)
	}
	bolt, err := w.k.AddEntity(w.ctx, knowledge.NewEntity{ClassID: "c_company", Name: "Bolt"})
	if err != nil {
		t.Fatal(err)
	}
	fixed, err := w.k.EditFact(w.ctx, store.Str(got[0], "id"), knowledge.FactEdit{ObjectID: bolt}, "ann", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.k.EditFact(w.ctx, fixed, knowledge.FactEdit{AssertionStatus: "negated"}, "ann", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := w.k.Retype(w.ctx, bolt, "c_person", "ann"); err != nil {
		t.Fatal(err)
	}
	w.change(registry.Op{"op": "rename", "target": "p_works", "label": "is employed by"})
	p := w.taught()
	has(t, p, `"object": "Acme", "property": "is employed by", "quote": "Alice works for Acme."`,
		`"object": "Bolt", "property": "is employed by"`,
		`"status": "negated", "subject": "Alice", "verdict": "corrected"`,
		`{"class": "person", "name": "Bolt"}`)
	if id := ids.FindString(p); id != "" || strings.Contains(p, "nil") {
		t.Errorf("the prompt holds the id %q:\n%s", id, p)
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
	prefetch(ctx, docs, be, fx.Train, &SchemaView{}, true)
	if took := time.Since(start); took > 9*time.Second {
		t.Errorf("facts wait until everything is read: %v", took)
	}
}

// paid counts the chunks that were read.
type paid struct {
	slow
	n *atomic.Int64
}

// Extract reads a chunk, slowly enough to be stopped.
func (p paid) Extract(ctx context.Context, ch Chunk, v *SchemaView, dc map[string]any) (*Extraction, error) {
	p.n.Add(1)
	time.Sleep(time.Millisecond)
	return p.Heuristic.Extract(ctx, ch, v, dc)
}

// away are documents whose store cannot be written to.
type away struct{ Docs }

// Hold fails.
func (away) Hold(context.Context, string, string, func(context.Context) error) (bool, error) {
	return false, errors.New("the database is away")
}

// TestAFailedRunStopsAsking fails at the first write and expects next to nothing to be read of the batch after it.
func TestAFailedRunStopsAsking(t *testing.T) {
	onStores(t, func(l *layers) {
		l.seed()
		var ids []string
		for i := range 2 * together {
			in := l.input(l.fx.Train[0])
			in.SourceRef = fmt.Sprint("copy-", i)
			ids = append(ids, l.mem.Put(scope.Default, in))
		}
		b, err := l.s.bind(l.ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		be := paid{slow{NewHeuristic(), &peaks{now: map[string]int{}, most: map[string]int{}}, 4}, &atomic.Int64{}}
		ctx := withCancel(l.ctx, func(context.Context) error { return nil })
		if _, err = newPopulation(away{b.docs}, b.reg, b.k, be, DefaultPopParams()).Run(ctx, ids, ""); err == nil {
			t.Fatal("the run did not fail")
		}
		chunks, err := b.docs.Chunks(l.ctx, ids[0])
		if most := int64((together + together/4) * len(chunks)); err != nil || be.n.Load() > most {
			t.Errorf("%d chunks were read, want at most %d (%v)", be.n.Load(), most, err)
		}
	})
}

// alike gives the verdicts of a test and counts the questions.
type alike struct {
	slow
	same  func(a, b string) bool
	asked *sync.Map
	n     *atomic.Int64
}

// SameConcept answers and notes a question. Like a model backend it answers the same question for free.
func (s alike) SameConcept(_ context.Context, a, b ConceptCard) (string, float64, error) {
	if _, again := s.asked.LoadOrStore([2]string{a.Label, b.Label}, true); !again {
		s.n.Add(1)
	}
	if s.same(a.Label, b.Label) {
		return "same", 1, nil
	}
	return "different", 1, nil
}

// TestAskingAheadCostsNothing checks that questions asked side by side are no more than one after the other, and that
// the groups are the same.
func TestAskingAheadCostsNothing(t *testing.T) {
	words := []string{"a1", "b1", "a2", "c1", "b2", "a3", "c2", "d1", "a4", "b3", "a5", "e1"}
	for name, same := range map[string]func(a, b string) bool{
		"one thing":    func(string, string) bool { return true },
		"some things":  func(a, b string) bool { return a[0] == b[0] },
		"many things":  func(string, string) bool { return false },
		"contrary":     func(a, b string) bool { return (a[0]+b[1])%3 == 0 },
		"one and rest": func(a, b string) bool { return a[0] == 'a' && b[0] == 'a' },
	} {
		run := func(at int, step func(d *Discovery) string) (string, int64) {
			be := alike{slow{NewHeuristic(), nil, at}, same, &sync.Map{}, &atomic.Int64{}}
			d := newDiscovery(nil, nil, nil, be, DefaultParams())
			d.p.EmbedNeighbours = -1
			d.types, d.surface = map[string]*typeObs{}, map[string]*counter[string]{}
			return step(d), be.n.Load()
		}
		for what, step := range map[string]func(d *Discovery) string{
			"words": func(d *Discovery) string {
				cand, g := strset{}, newGroups[string]()
				for _, w := range words {
					d.typesGet(w)
					cand[w] = true
					g.add(w)
				}
				d.neighbours(context.Background(), cand, g)
				return fmt.Sprint(g.root)
			},
			"properties": func(d *Discovery) string {
				var all []*prop
				for i, w := range words {
					p := &prop{kind: "data", label: w, members: []string{w}, flip: map[string]bool{},
						labels: map[string]string{}, forms: map[string]*counter[string]{}, pairs: map[pair]strset{},
						bySD: map[pair]strset{}, docs: strset{}, dtypes: newCounter[string]()}
					if i%5 == 1 {
						p.bound = w
					}
					all = append(all, p)
				}
				var left []string
				for _, p := range d.mergeSame(context.Background(), all) {
					left = append(left, fmt.Sprint(p.members))
				}
				return fmt.Sprint(left)
			},
		} {
			one, before := run(1, step)
			six, ahead := run(6, step)
			if one != six || before != ahead {
				t.Errorf("%s, %s: %d questions give %s, and %d side by side %s", what, name, before, one, ahead, six)
			}
		}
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
			prefetch(context.Background(), docs, be, fx.Train, &SchemaView{}, true)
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
