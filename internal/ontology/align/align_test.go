// Tests of taking parts of a standard over, of notes on decisions and of the history of a match.

package align

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/types/known/timestamppb"

	alignv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/align/v1"
	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db/dbtest"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rdf"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rpc"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/ontology/registry"
)

// TestStandardNamesAreSpoken writes the names of terms as people say them.
func TestStandardNamesAreSpoken(t *testing.T) {
	for in, want := range map[string]string{"legalName": "legal name", "vatID": "vat ID", "URLTemplate": "URL template",
		"LocalBusiness": "local business", "NGO": "NGO", "has authorized party": "has authorized party",
		"iso6523Code": "iso6523 code", "name": "name"} {
		if got := spoken(in); got != want {
			t.Errorf("%s is %q, not %q", in, got, want)
		}
	}
}

// offers reads what schema.org has for a class.
func (f *fixture) offers(id string) *Offers {
	f.t.Helper()
	x, err := f.al.Offers(f.ctx, id, "schema")
	if err != nil {
		f.t.Fatal(err)
	}
	return x
}

// offer writes an offer in one line: its name, what it holds, where it is inherited from, and ours that it meets.
func (f *fixture) offer(id, term string) string {
	f.t.Helper()
	x := f.offers(id)
	for _, o := range append(x.Properties, x.Kinds...) {
		if o.ID != term {
			continue
		}
		out := o.Name + ", " + o.RangeLabel
		if o.From != nil {
			out += ", from " + o.From.Label
		}
		if o.Have != nil {
			out += ", have " + o.Have.Label
		}
		if o.Like != nil {
			out += ", like " + o.Like.Label
		}
		return out
	}
	f.t.Fatalf("%s is not offered", term)
	return ""
}

// matched is a fixture whose contact and account are matched to schema.org.
func matched(t *testing.T) (f *fixture, contact, account string) {
	t.Helper()
	f = newFixture(t)
	contact, account = f.o.FindClass("contact").ID, f.o.FindClass("account").ID
	f.decide(&alignv1.DecideRequest{Id: contact, Vocab: "schema", Action: "accept", Term: "schema:Person"})
	f.decide(&alignv1.DecideRequest{Id: account, Vocab: "schema", Action: "accept", Term: "schema:Organization"})
	return f, contact, account
}

// TestNothingIsOfferedWithoutAMatch asks before anything is accepted.
func TestNothingIsOfferedWithoutAMatch(t *testing.T) {
	f := newFixture(t)
	id := f.o.FindClass("contact").ID
	if x := f.offers(id); x.Term != "" || len(x.Properties) > 0 {
		t.Errorf("offers: %v", x)
	}
	if _, err := f.al.Taking(f.ctx, id, "schema", "dana", []Take{{Term: "schema:email"}}); err == nil {
		t.Error("something was taken over")
	}
}

// TestOffersKnowWhatIsThere looks at what schema.org has for a person, before and after a property is matched.
func TestOffersKnowWhatIsThere(t *testing.T) {
	f, contact, account := matched(t)
	for term, want := range map[string]string{"schema:worksFor": "works for, account, like from",
		"schema:birthDate": "birth date, date", "schema:url": "url, string, from Thing",
		"schema:Patient": "patient, ", "schema:email": "email, string, like email"} {
		if got := f.offer(contact, term); got != want {
			t.Errorf("%s: %q, not %q", term, got, want)
		}
	}
	email := f.o.FindProperty("email", "data").ID
	f.decide(&alignv1.DecideRequest{Id: email, Vocab: "schema", Action: "accept", Term: "schema:email"})
	if got := f.offer(contact, "schema:email"); got != "email, string, have email" {
		t.Errorf("after matching: %q", got)
	}
	if got := f.offer(account, "schema:email"); got != "email, string" {
		t.Errorf("the email of a contact is not one of an account: %q", got)
	}
}

// TestTakingPlansOpsAndMatches takes over a property we have, a new one under another name, and a kind.
func TestTakingPlansOpsAndMatches(t *testing.T) {
	f, contact, _ := matched(t)
	plan, err := f.al.Taking(f.ctx, contact, "schema", "dana", []Take{{Term: "schema:email"},
		{Term: "schema:birthDate", Label: "born on", Range: "string"}, {Term: "schema:Patient"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Ops) != 2 || len(plan.Matches) != 3 {
		t.Fatalf("plan: %+v", plan)
	}
	if m := plan.Matches[0]; m.ElementID != f.o.FindProperty("email", "data").ID || m.Relation != "closeMatch" {
		t.Errorf("the email we have: %+v", m)
	}
	if op := plan.Ops[0]; op["label"] != "born on" || op["range"] != "string" || op["domain"] != contact {
		t.Errorf("birth date: %v", op)
	}
	if op := plan.Ops[1]; op["op"] != "add_class" || op["parent"] != contact {
		t.Errorf("patient: %v", op)
	}
	if plan.Matches[2].Relation != "exactMatch" {
		t.Errorf("patient: %+v", plan.Matches[2])
	}
	if _, err := f.al.Taking(f.ctx, contact, "schema", "dana", []Take{{Term: "schema:Ticket"}}); err == nil {
		t.Error("a term that is not offered was taken")
	}
}

// TestNotesAndHistory writes a note, changes a match and takes it back, and reads what happened.
func TestNotesAndHistory(t *testing.T) {
	f := newFixture(t)
	id := f.o.FindClass("person").ID
	say := func(action, term, relation, note, by string) connect.Code {
		_, code := f.decide(&alignv1.DecideRequest{Id: id, Vocab: "schema", Action: action, Term: term,
			Relation: relation, Note: note, Reviewer: by})
		return code
	}
	if say("note", "", "", "too early", "dana") != connect.CodeInvalidArgument {
		t.Error("a note without a decision")
	}
	for _, x := range [][5]string{{"accept", "schema:Person", "closeMatch", "", "dana"},
		{"note", "", "", "agreed", "lee"},
		{"accept", "schema:Person", "exactMatch", "", "dana"}, {"note", "schema:Person", "", "", "lee"},
		{"reject", "schema:Patient", "", "", "dana"}, {"reset", "", "", "", "dana"},
		{"no_match", "", "", "", "lee"}, {"note", "", "", "ours alone", "lee"}} {
		if code := say(x[0], x[1], x[2], x[3], x[4]); code != 0 {
			t.Fatalf("%v: %v", x, code)
		}
	}
	if n := f.element(f.view(nil), "class", "person").GetSlots()["schema"].GetNoMatch(); n.GetNote() != "ours alone" {
		t.Errorf("no equivalent: %v", n)
	}
	es, err := f.al.History(f.ctx, id, "schema")
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range es {
		got = append(got, strings.TrimSpace(e.Action+" "+e.Label+" "+e.Note+" "+e.By))
	}
	want := []string{"note  ours alone lee", "no_match   lee", "taken_back Person", "rejected Patient  dana",
		"note Person  lee", "relation Person agreed dana", "note Person agreed lee", "accepted Person  dana"}
	if !slices.Equal(got, want) {
		t.Errorf("history:\n%s", strings.Join(got, "\n"))
	}
	if other, err := f.al.History(f.ctx, id, "fibo"); err != nil || len(other) != 0 {
		t.Errorf("fibo: %v %v", other, err)
	}
}

// The labelled-set evaluation (the alignment benchmark): the same numbers as the first version on the same demo
// ontologies, and the floors of tests/test_align.py.

// evalAll runs the evaluation over both demo domains.
func evalAll(t *testing.T) (map[string]Metrics, Metrics) {
	t.Helper()
	ix := index(t)
	var all []EvalRow
	doms := map[string]Metrics{}
	for _, dom := range []string{"saas_support", "insurance_claims"} {
		rows := EvalSlots(demo(t, dom), dom, ix)
		doms[dom] = EvalMetrics(rows)
		all = append(all, rows...)
	}
	return doms, EvalMetrics(all)
}

// TestLabelledSetMatchesTheRecording compares every metric with the first version's run.
func TestLabelledSetMatchesTheRecording(t *testing.T) {
	var want struct {
		Domains map[string]map[string]any `json:"domains"`
		All     map[string]any            `json:"all"`
	}
	b, err := os.ReadFile("testdata/eval.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &want); err != nil {
		t.Fatal(err)
	}
	doms, all := evalAll(t)
	asMap := func(m Metrics) map[string]any {
		b, _ := json.Marshal(m)
		var out map[string]any
		_ = json.Unmarshal(b, &out)
		return out
	}
	if got := asMap(all); !reflect.DeepEqual(got, want.All) {
		t.Errorf("all:\n got %v\nwant %v", got, want.All)
	}
	for d, m := range doms {
		if got := asMap(m); !reflect.DeepEqual(got, want.Domains[d]) {
			t.Errorf("%s:\n got %v\nwant %v", d, got, want.Domains[d])
		}
	}
}

// TestLabelledSetFloors ports test_labelled_set_floors: hit@1 0.80, precision 0.86, recall 0.69, restraint 0.93
// today, against these floors.
func TestLabelledSetFloors(t *testing.T) {
	doms, m := evalAll(t)
	if *m.Hit1 < 0.70 || *m.Hit3 < 0.80 || *m.Precision < 0.80 || *m.Recall < 0.60 || *m.Restraint < 0.85 ||
		*m.ECE > 0.20 {
		t.Errorf("below the floors: %+v", m)
	}
	if *doms["insurance_claims"].Hit1 < 0.70 {
		t.Errorf("held-out domain hit@1 %v", *doms["insurance_claims"].Hit1)
	}
	if *m.Hit1 != 0.8 || *m.Precision != 0.857 || *m.Recall != 0.686 || *m.Restraint != 0.927 {
		t.Errorf("eval-align numbers moved: %+v", m)
	}
}

// TestOnlyCalibrationMissesItsGate checks the gates of the labelled sets, of which the calibration is the known miss.
func TestOnlyCalibrationMissesItsGate(t *testing.T) {
	_, m := evalAll(t)
	failed := []string{}
	for _, g := range Gates(m) {
		if !g.Pass {
			failed = append(failed, g.Metric)
		}
	}
	if !reflect.DeepEqual(failed, []string{"ece"}) {
		t.Errorf("gates failed: %v", failed)
	}
}

// Export parity: from the same mapping rows, the mapping axioms equal rdflib's graph, and the sssom table and the
// JSON-LD context equal the first version's byte for byte.

// mappingRows reads the rows the first version's Aligner.mappings returned.
func mappingRows(t *testing.T, mode string) []Mapping {
	t.Helper()
	b, err := os.ReadFile("testdata/mappings_" + mode + ".json")
	if err != nil {
		t.Fatal(err)
	}
	var rows []Mapping
	if err := json.Unmarshal(b, &rows); err != nil {
		t.Fatal(err)
	}
	return rows
}

// read reads a testdata file.
func read(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// TestMappingExportsMatchTheRecording compares the three outputs for accepted and all mappings.
func TestMappingExportsMatchTheRecording(t *testing.T) {
	o := demo(t, "saas_support")
	reg, err := Vocabularies()
	if err != nil {
		t.Fatal(err)
	}
	dateRe := regexp.MustCompile(`# mapping_date: "([0-9-]+)"`)
	for _, mode := range []string{"accepted", "all"} {
		rows := mappingRows(t, mode)
		g := rdf.NewGraph()
		g.Bind("ont", rdf.ONT)
		addMappings(g, o, reg, rows)
		want, err := rdf.ReadTurtle(read(t, "mappings_"+mode+".nt"), "")
		if err != nil {
			t.Fatal(err)
		}
		if got, exp := g.Canonical(), want.Canonical(); !reflect.DeepEqual(got, exp) {
			t.Errorf("%s: OWL mappings differ\n got:\n%s\nwant:\n%s", mode, strings.Join(got, "\n"),
				strings.Join(exp, "\n"))
		}
		tsv := read(t, "sssom_"+mode+".tsv")
		if got := sssom(o, reg, rows, rdf.ONT, dateRe.FindStringSubmatch(tsv)[1]); got != tsv {
			t.Errorf("%s: sssom differs\n got:\n%s\nwant:\n%s", mode, got, tsv)
		}
		ctx, err := jsonldContext(o, rows, rdf.ONT)
		if want := read(t, "context_"+mode+".jsonld"); err != nil || ctx != want {
			t.Errorf("%s: context differs (%v)\n got:\n%s\nwant:\n%s", mode, err, ctx, want)
		}
	}
}

// TestOddIDsHaveOneIRI exports an element whose id needs encoding: every format names it by the same IRI.
func TestOddIDsHaveOneIRI(t *testing.T) {
	o := registry.New()
	for _, op := range []registry.Op{{"op": "add_class", "id": "my c%", "label": "c"},
		{"op": "add_property", "id": "my p", "kind": "data", "label": "p", "domain": "my c%", "range": "string"}} {
		if _, err := o.Apply(op, "seed"); err != nil {
			t.Fatal(err)
		}
	}
	reg, err := Vocabularies()
	if err != nil {
		t.Fatal(err)
	}
	ctx, err := jsonldContext(o, nil, rdf.ONT)
	if err != nil {
		t.Fatal(err)
	}
	row := Mapping{ElementID: "my c%", ElementKind: "class", SlotTerm: SlotTerm{Term: "schema:Thing",
		Relation: "exactMatch", Status: "accepted"}}
	for text, want := range map[string]string{ctx: `"ont:my%20c%25"`, ctx + " ": `"ont:my%20p"`,
		sssom(o, reg, []Mapping{row}, rdf.ONT, "2026-01-01"): "ont:my%20c%25\t",
		registry.ToOWL(o, nil).Turtle():                      "<" + rdf.ONT + "my%20c%25>",
		registry.ToSHACL(o).Turtle():                         "<" + rdf.ONT + "my%20c%25>"} {
		if !strings.Contains(text, want) {
			t.Errorf("no %s in\n%s", want, text)
		}
	}
}

// TestTermInfoMatchesTheRecording compares the term lookups of the screen.
func TestTermInfoMatchesTheRecording(t *testing.T) {
	reg, err := Vocabularies()
	if err != nil {
		t.Fatal(err)
	}
	var want map[string]any
	if err := json.Unmarshal([]byte(read(t, "terms.json")), &want); err != nil {
		t.Fatal(err)
	}
	for id, w := range want {
		d, err := TermInfo(reg, id)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := json.Marshal(d)
		var got any
		_ = json.Unmarshal(b, &got)
		if !reflect.DeepEqual(got, w) {
			t.Errorf("%s:\n got %s\nwant %v", id, b, w)
		}
	}
	if _, err := TermInfo(reg, "schema:Nope"); err == nil || err.Error() != "not found: 'schema:Nope'" {
		t.Errorf("unknown term: %v", err)
	}
}

// TestContextKeysStayApart names properties that share a label, also when their class is missing or the same.
func TestContextKeysStayApart(t *testing.T) {
	o := demo(t, "saas_support")
	class := o.ActiveClasses()[0]
	for i, p := range o.ActiveProperties("")[:4] {
		p.Label, p.Domain = "shared name", class.ID
		if i == 3 {
			p.Domain = "gone"
		}
	}
	want := 1 + len(o.ActiveClasses()) + len(o.ActiveProperties(""))
	s, err := jsonldContext(o, nil, "x:")
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Context map[string]any `json:"@context"`
	}
	if err := json.Unmarshal([]byte(s), &got); err != nil {
		t.Fatal(err)
	}
	of := "sharedNameOf" + contextKey(class.Label, true)
	if len(got.Context) != want || got.Context["sharedName"] == nil || got.Context[of] == nil ||
		got.Context[of+"2"] == nil {
		t.Fatalf("%d keys for %d elements in %s", len(got.Context), want, s)
	}
}

// TestCheckGoldIsSorted lists the missing terms in one order.
func TestCheckGoldIsSorted(t *testing.T) {
	missing := CheckGold(&Registry{})
	if len(missing) < 10 || !sort.StringsAreSorted(missing) {
		t.Fatalf("%d missing terms, in no order", len(missing))
	}
}

// matcher parity: on the demo ontologies the first version's heuristic agents learned, every candidate (term,
// relation, confidence, signals and evidence) equals what the first version's matcher put up, and the behaviour
// tests of tests/test_align.py hold.

// demo reads the ontology the first version's heuristic agents learned from a demo corpus.
func demo(t *testing.T, domain string) *registry.Ontology {
	t.Helper()
	b, err := os.ReadFile("testdata/ontology_" + domain + ".json")
	if err != nil {
		t.Fatal(err)
	}
	o, err := registry.FromDict(b)
	if err != nil {
		t.Fatal(err)
	}
	return o
}

// index returns the lexical index of the shipped vocabularies.
func index(t *testing.T) *Index {
	t.Helper()
	ix, err := GetIndex("none")
	if err != nil {
		t.Fatal(err)
	}
	return ix
}

// candDict is a candidate as the first version's to_dict writes it.
func candDict(c *candidate) map[string]any {
	sig := map[string]any{}
	for _, k := range c.Signals.Keys {
		sig[k] = basic.Round(c.Signals.Vals[k], 3)
	}
	why := []any{}
	for _, w := range c.Why {
		why = append(why, w)
	}
	return map[string]any{"term": c.Term.ID, "vocab": c.Term.Vocab, "confidence": basic.Round(c.Confidence, 3),
		"relation": c.Relation, "signals": sig, "why": why}
}

// TestMatcherMatchesTheRecording compares every candidate of both demo ontologies with the first version's.
func TestMatcherMatchesTheRecording(t *testing.T) {
	var want map[string]map[string]map[string][]map[string]any
	b, err := os.ReadFile("testdata/matches.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &want); err != nil {
		t.Fatal(err)
	}
	ix := index(t)
	for dom, elems := range want {
		o := demo(t, dom)
		got := newMatcher(o, ix, nil, 10).Run()
		bad := 0
		for eid, byv := range elems {
			for vid, cands := range byv {
				var g []map[string]any
				for _, c := range got[eid].Get(vid) {
					g = append(g, candDict(c))
				}
				for i := range cands {
					delete(cands[i], "raw")
				}
				gj, _ := json.Marshal(g)
				wj, _ := json.Marshal(cands)
				var gn, wn any
				_ = json.Unmarshal(gj, &gn)
				_ = json.Unmarshal(wj, &wn)
				if !reflect.DeepEqual(gn, wn) {
					bad++
					if bad < 4 {
						t.Errorf("%s %s %s (%s):\n got %s\nwant %s", dom, eid, vid, label(o, eid), gj, wj)
					}
				}
			}
		}
		if bad > 0 {
			t.Errorf("%s: %d slots differ", dom, bad)
		}
	}
}

// label is the label of an element.
func label(o *registry.Ontology, id string) string {
	if c, ok := o.Classes[id]; ok {
		return c.Label
	}
	if p, ok := o.Properties[id]; ok {
		return p.Label
	}
	return "?"
}

// byLabel finds an active element by kind and label.
func byLabel(t *testing.T, o *registry.Ontology, kind, lab string) string {
	t.Helper()
	if kind == "class" {
		for _, c := range o.ActiveClasses() {
			if c.Label == lab {
				return c.ID
			}
		}
	}
	for _, p := range o.ActiveProperties("") {
		if kind == "property" && p.Label == lab {
			return p.ID
		}
	}
	t.Fatalf("no %s %q", kind, lab)
	return ""
}

// TestMatcherRanksReadsRelationsAndResistsHomonyms ports test_matcher_ranks_reads_relations_and_resists_homonyms.
func TestMatcherRanksReadsRelationsAndResistsHomonyms(t *testing.T) {
	o := demo(t, "saas_support")
	res := newMatcher(o, index(t), nil, 5).Run()
	top := func(kind, lab, vid string) *candidate { return res[byLabel(t, o, kind, lab)].Get(vid)[0] }
	acc := top("class", "account", "schema")
	if acc.Term.ID != "schema:Organization" || acc.Relation != "closeMatch" || acc.Confidence <= 0.9 {
		t.Errorf("account: %+v", acc)
	}
	if top("class", "person", "schema").Relation != "exactMatch" {
		t.Error("person is not an exact match")
	}
	child := top("class", "support agent", "schema")
	if child.Term.ID != "schema:Person" || child.Relation != "broadMatch" || child.Signals.Get("inherited") == 0 ||
		child.Confidence >= top("class", "person", "schema").Confidence {
		t.Errorf("support agent: %+v", child)
	}
	works := top("property", "from", "schema")
	if works.Term.ID != "schema:worksFor" || works.Signals.Get("structure") != 1.0 {
		t.Errorf("from: %+v", works)
	}
	checkHomonyms(t, o, res)
}

// checkHomonyms checks that a ledger account is not a customer and that an outage has no counterpart.
func checkHomonyms(t *testing.T, o *registry.Ontology, res map[string]*byVocab) {
	fibo := res[byLabel(t, o, "class", "account")].Get("fibo")
	if fibo[0].Term.ID != "cmns-org:Organization" {
		t.Errorf("fibo account: %s", fibo[0].Term.ID)
	}
	for _, c := range fibo {
		if c.Term.ID == "fibo-fbc-pas-caa:Account" && c.Confidence >= fibo[0].Confidence-0.2 {
			t.Error("the ledger account is too close")
		}
	}
	outage := res[byLabel(t, o, "class", "outage")]
	for _, v := range outage.Order {
		for _, c := range outage.Get(v) {
			if c.Confidence >= suggestAt {
				t.Errorf("outage suggests %s", c.Term.ID)
			}
		}
	}
}

// TestMatcherIsDeterministic runs the matcher twice.
func TestMatcherIsDeterministic(t *testing.T) {
	o := demo(t, "saas_support")
	run := func() string {
		var b strings.Builder
		res := newMatcher(o, index(t), nil, 5).Run()
		for _, c := range o.ActiveClasses() {
			for _, v := range res[c.ID].Order {
				for _, x := range res[c.ID].Get(v) {
					fmt.Fprintf(&b, "%v\n", candDict(x))
				}
			}
		}
		return b.String()
	}
	if a, b := run(), run(); a != b {
		t.Error("two runs differ")
	}
}

// TestVocabulariesAndSearch ports test_vocabularies_are_shipped_and_the_labelled_set_names_real_terms.
func TestVocabulariesAndSearch(t *testing.T) {
	reg, err := Vocabularies()
	if err != nil {
		t.Fatal(err)
	}
	if reg.Order[0] != "schema" || reg.ByID["fibo"] == nil {
		t.Fatalf("order %v", reg.Order)
	}
	if reg.ByID["schema"].Meta().Classes <= 800 || reg.ByID["fibo"].Meta().Properties <= 800 {
		t.Error("too few terms")
	}
	if p := reg.Find("schema:Organization").Parents; !reflect.DeepEqual(p, []string{"schema:Thing"}) {
		t.Errorf("parents %v", p)
	}
	anc := reg.ByID["fibo"].Ancestors("fibo-fbc-dae-gty:InsurancePolicy", 12)
	if !slices.Contains(anc, "fibo-fnd-agr-ctr:WrittenContract") {
		t.Error("insurance policy is not a written contract")
	}
	if m := CheckGold(reg); len(m) > 0 {
		t.Errorf("missing terms %v", m)
	}
	var want map[string][]string
	b, _ := os.ReadFile("testdata/search.json")
	_ = json.Unmarshal(b, &want)
	ix := index(t)
	for q, ids := range map[string][3]string{"works for": {"works for", "property", "schema"},
		"insurance policy": {"insurance policy", "class", ""}, "organisation": {"organisation", "", ""},
		"email": {"email", "", "fibo"}} {
		var got []string
		for _, x := range ix.SearchTerms(ids[0], ids[1], ids[2], 12) {
			got = append(got, x.ID)
		}
		if fmt.Sprint(got) != fmt.Sprint(want[q]) {
			t.Errorf("search %q: got %v want %v", q, got, want[q])
		}
	}
}

// TestAVocabularyCanBeAdded reads a vocabulary an operator put into their folder.
func TestAVocabularyCanBeAdded(t *testing.T) {
	dir := t.TempDir()
	UseFolder(dir)
	defer UseFolder("")
	addVocabulary(t, dir, "crm.json.gz", fileVocab{ID: "crm", Name: "CRM",
		Prefixes: map[string]string{"crm": "https://example.org/crm#"},
		Terms: []fileTerm{
			{ID: "crm:SupportTicket", IRI: "https://example.org/crm#SupportTicket", K: "c", L: "support ticket",
				D: "A record of a customer problem handled by support."},
			{ID: "crm:assignedTo", IRI: "https://example.org/crm#assignedTo", K: "p", L: "assigned to",
				Dom: []string{"crm:SupportTicket"}},
		}})
	reg, err := Vocabularies()
	if err != nil {
		t.Fatal(err)
	}
	if reg.Find("crm:SupportTicket") == nil || reg.Find("crm:SupportTicket").Label != "support ticket" {
		t.Fatal("the added vocabulary is not loaded")
	}
	o := demo(t, "saas_support")
	ix, err := GetIndex("none")
	if err != nil {
		t.Fatal(err)
	}
	top := newMatcher(o, ix, nil, 5).Run()[byLabel(t, o, "property", "owner")].Get("crm")
	if len(top) == 0 || top[0].Term.ID != "crm:assignedTo" || top[0].Confidence < suggestAt {
		t.Errorf("owner in crm: %v", top)
	}
}

// addVocabulary writes a vocabulary into a folder, in the format of the ones that ship with the program.
func addVocabulary(t *testing.T, dir, name string, v fileVocab) {
	t.Helper()
	f, err := os.Create(filepath.Join(dir, name))
	if err != nil {
		t.Fatal(err)
	}
	z := gzip.NewWriter(f)
	if err := errors.Join(json.NewEncoder(z).Encode(v), z.Close(), f.Close()); err != nil {
		t.Fatal(err)
	}
}

// The alignment workflow against Postgres, through AlignService and the registry's export (the ports of the
// service tests of tests/test_align.py): decisions survive a new matching run, a slot holds one accepted term,
// exports carry only what was accepted, and every write has both time axes.

// fixture is one test's align domain over a fresh schema with the SaaS demo ontology.
type fixture struct {
	t   *testing.T
	ctx context.Context
	o   *registry.Ontology
	al  *Aligner
	svc *Service
}

// newFixture opens the domain.
func newFixture(t *testing.T) *fixture {
	t.Helper()
	d := dbtest.Schema(t, Migrations()...)
	ctx := context.Background()
	st, err := store.Open(ctx, d, scope.Default, Tables()...)
	if err != nil {
		t.Fatal(err)
	}
	o := demo(t, "saas_support")
	al := &Aligner{St: st, Onto: staticOntology{O: o}}
	return &fixture{t: t, ctx: ctx, o: o, al: al, svc: &Service{Al: al}}
}

// view reads the screen.
func (f *fixture) view(at *commonv1.TimePoint) *alignv1.ViewResponse {
	f.t.Helper()
	r, err := f.svc.View(f.ctx, connect.NewRequest(&alignv1.ViewRequest{At: at}))
	if err != nil {
		f.t.Fatal(err)
	}
	return r.Msg
}

// element finds an element of the screen.
func (f *fixture) element(v *alignv1.ViewResponse, kind, label string) *alignv1.Element {
	for _, e := range v.GetElements() {
		if e.GetKind() == kind && e.GetLabel() == label {
			return e
		}
	}
	f.t.Fatalf("no %s %s", kind, label)
	return nil
}

// refresh runs the matcher.
func (f *fixture) refresh() *alignv1.State {
	f.t.Helper()
	r, err := f.svc.Refresh(f.ctx, connect.NewRequest(&alignv1.RefreshRequest{}))
	if err != nil {
		f.t.Fatal(err)
	}
	return r.Msg.GetState()
}

// decide sends a decision and returns the answer and the error code (0 when none).
func (f *fixture) decide(req *alignv1.DecideRequest) (*alignv1.DecideResponse, connect.Code) {
	f.t.Helper()
	r, err := f.svc.Decide(f.ctx, connect.NewRequest(req))
	if err != nil {
		return nil, rpc.CodeOf(err)
	}
	return r.Msg, 0
}

// owl builds the OWL export's graph with the mappings.
func (f *fixture) owl(mappings string) *rdf.Graph {
	f.t.Helper()
	g := registry.ToOWL(f.o, nil)
	if err := (&Extras{Al: f.al}).AddMappings(f.ctx, g, f.o, mappings); err != nil {
		f.t.Fatal(err)
	}
	return g
}

// export runs the registry's export with the align extras.
func (f *fixture) export(format, mappings string) string {
	f.t.Helper()
	s, err := registry.Export(f.ctx, f.o, format, registry.ExportOptions{Mappings: mappings, Review: true,
		Store: true, Extras: &Extras{Al: f.al}})
	if err != nil {
		f.t.Fatal(err)
	}
	return s
}

// skosTriples counts the triples with a SKOS relation as predicate.
func skosTriples(g *rdf.Graph, rel string) int {
	n := 0
	for _, t := range g.Triples() {
		if t.P == rdf.I(rdf.SKOS+rel) {
			n++
		}
	}
	return n
}

// TestDecisionsSurviveANewMatchingRun ports test_decisions_survive_a_new_matching_run_and_export_only_what_was_
// accepted.
func TestDecisionsSurviveANewMatchingRun(t *testing.T) {
	f := newFixture(t)
	if f.view(nil).GetState() != nil {
		t.Fatal("state before the first run")
	}
	if n := f.refresh().GetSuggestions(); n <= 10 {
		t.Fatalf("%d suggestions", n)
	}
	v := f.view(nil)
	if v.GetVocabularies()[0].GetId() != "schema" || v.GetVocabularies()[1].GetId() != "fibo" || v.GetStale() != 0 {
		t.Fatalf("vocabularies %v stale %d", v.GetVocabularies(), v.GetStale())
	}
	person := f.element(v, "class", "person")
	first := person.GetSlots()["schema"].GetSuggestion()
	if person.GetSlots()["schema"].GetState() != "suggested" || len(first.GetWhy()) == 0 {
		t.Fatalf("person: %v", person.GetSlots()["schema"])
	}
	if g := f.owl("accepted"); skosTriples(g, "exactMatch")+skosTriples(g, "closeMatch") > 0 {
		t.Error("a mapping triple before anyone accepted one")
	}
	g := f.owl("all")
	axioms := g.Subjects(rdf.I(registry.ALIGN+"status"), rdf.L("suggested"))
	if len(axioms) == 0 || len(g.Objects(registry.IRI(person.GetId()), rdf.I(rdf.SKOS+first.GetRelation()))) > 0 {
		t.Error("suggestions must be annotated axioms only")
	}
	f.decideAndCheck(person, first)
}

// decideAndCheck runs the decisions of the test on the person class.
func (f *fixture) decideAndCheck(person *alignv1.Element, first *alignv1.SlotTerm) {
	t, pid := f.t, person.GetId()
	if r, _ := f.decide(&alignv1.DecideRequest{Id: pid, Vocab: "schema", Action: "reject",
		Term: first.GetTerm()}); r.GetState() != "rejected" {
		t.Fatalf("reject: %v", r)
	}
	slot := f.element(f.view(nil), "class", "person").GetSlots()["schema"]
	if len(slot.GetRejected()) == 0 || slot.GetRejected()[0].GetTerm() != first.GetTerm() ||
		slot.GetSuggestion().GetTerm() == first.GetTerm() {
		t.Fatalf("after reject: %v", slot)
	}
	if _, code := f.decide(&alignv1.DecideRequest{Id: pid, Vocab: "schema", Action: "accept",
		Term: "schema:Patient"}); code != 0 {
		t.Fatalf("accept Patient: %v", code)
	}
	r, _ := f.decide(&alignv1.DecideRequest{Id: pid, Vocab: "schema", Action: "accept", Term: first.GetTerm(),
		Relation: "exactMatch", Reviewer: "dana"})
	if r.GetState() != "accepted" {
		t.Fatalf("accept: %v", r)
	}
	if r, _ := f.decide(&alignv1.DecideRequest{Id: pid, Vocab: "fibo", Action: "no_match"}); r.GetState() !=
		"no_match" {
		t.Fatalf("no_match: %v", r)
	}
	if _, code := f.decide(&alignv1.DecideRequest{Id: pid, Vocab: "schema", Action: "accept",
		Term: "schema:email"}); code != connect.CodeInvalidArgument {
		t.Errorf("a property for a class: %v", code)
	}
	if _, code := f.decide(&alignv1.DecideRequest{Id: "cls_nope", Vocab: "schema",
		Action: "no_match"}); code != connect.CodeNotFound {
		t.Errorf("unknown element: %v", code)
	}
	f.afterRefresh(person, first)
}

// afterRefresh checks that the decisions survive a new matching run, then undoes one.
func (f *fixture) afterRefresh(person *alignv1.Element, first *alignv1.SlotTerm) {
	t, pid := f.t, person.GetId()
	if f.refresh().GetSuggestions() == 0 {
		t.Fatal("no suggestions on the second run")
	}
	after := f.element(f.view(nil), "class", "person").GetSlots()
	acc := after["schema"].GetAccepted()
	if after["schema"].GetState() != "accepted" || acc.GetTerm() != first.GetTerm() || acc.GetDecidedBy() != "dana" {
		t.Errorf("schema slot after refresh: %v", after["schema"])
	}
	if after["fibo"].GetState() != "no_match" || after["fibo"].GetSuggestion() != nil {
		t.Errorf("fibo slot after refresh: %v", after["fibo"])
	}
	if len(after["schema"].GetRejected()) != 0 {
		t.Error("the rejection was not replaced by the acceptance")
	}
	f.checkAcceptedExport(person, first)
	if r, _ := f.decide(&alignv1.DecideRequest{Id: pid, Vocab: "fibo", Action: "reset"}); r.GetState() != "reset" {
		t.Fatalf("reset: %v", r)
	}
	if f.element(f.view(nil), "class", "person").GetSlots()["fibo"].GetState() == "no_match" {
		t.Error("reset left the no_match")
	}
}

// checkAcceptedExport checks the OWL export after the person class was mapped.
func (f *fixture) checkAcceptedExport(person *alignv1.Element, first *alignv1.SlotTerm) {
	t := f.t
	rows, err := f.al.Mappings(f.ctx, "accepted")
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, r := range rows {
		if r.ElementID == person.GetId() && r.Vocab == "schema" {
			n++
		}
	}
	if n != 1 {
		t.Errorf("%d accepted terms in one slot", n)
	}
	g := f.owl("accepted")
	u, term := registry.IRI(person.GetId()), rdf.I(first.GetIri())
	if !g.Has(u, rdf.I(rdf.SKOS+"exactMatch"), term) || !g.Has(u, rdf.I(rdf.OWL+"equivalentClass"), term) {
		t.Error("the accepted exact match is not in the OWL export")
	}
	ax := g.Subjects(rdf.I(rdf.OWL+"annotatedSource"), u)
	if len(ax) != 1 || !g.Has(ax[0], rdf.I(registry.ALIGN+"status"), rdf.L("accepted")) ||
		!g.Has(ax[0], rdf.I(registry.ALIGN+"decidedBy"), rdf.L("dana")) {
		t.Errorf("axioms of person: %v", ax)
	}
	if s := f.export("owl", "accepted"); !strings.Contains(s, "skos:exactMatch") {
		t.Error("the registry export lacks the mapping")
	}
}

// TestOtherFormats ports test_other_formats_and_the_instance_graph_in_standard_terms (the instance formats
// belong to the knowledge domain and are left out).
func TestOtherFormats(t *testing.T) {
	f := newFixture(t)
	f.refresh()
	mc := 0.6
	b, err := f.svc.BulkAccept(f.ctx, connect.NewRequest(&alignv1.BulkAcceptRequest{MinConfidence: &mc,
		Reviewer: "dana"}))
	if err != nil {
		t.Fatal(err)
	}
	n := int(b.Msg.GetAccepted())
	if n < 3 {
		t.Fatalf("%d accepted", n)
	}
	acc := 0
	for _, e := range f.view(nil).GetElements() {
		for _, s := range e.GetSlots() {
			if s.GetAccepted() != nil {
				acc++
				if s.GetAccepted().GetDecidedBy() != "dana" {
					t.Error("not decided by dana")
				}
			}
		}
	}
	if acc != n {
		t.Errorf("%d accepted slots, bulk said %d", acc, n)
	}
	f.checkSSSOM(n)
	if ctx := f.export("jsonld-context", "accepted"); !strings.Contains(ctx, `"ont": "https://argus.example/ont/"`) ||
		!strings.Contains(ctx, `"https://schema.org/`) {
		t.Errorf("context:\n%s", ctx)
	}
	f.checkLookups()
}

// checkSSSOM checks the mapping table after n slots were accepted by dana.
func (f *fixture) checkSSSOM(n int) {
	t := f.t
	tsv := f.export("sssom", "accepted")
	var body [][]string
	for ln := range strings.SplitSeq(strings.TrimRight(tsv, "\n"), "\n") {
		if !strings.HasPrefix(ln, "#") {
			body = append(body, strings.Split(ln, "\t"))
		}
	}
	if len(body) != n+1 || body[0][4] != "object_id" || !strings.Contains(tsv, "#   schema: \"https://schema.org/\"") {
		t.Errorf("sssom: %d rows\n%s", len(body), tsv)
	}
	for _, r := range body[1:] {
		if !strings.HasPrefix(r[3], "skos:") || r[8] != "dana" {
			t.Errorf("sssom row %v", r)
		}
	}
}

// checkLookups checks the term lookups of the screen.
func (f *fixture) checkLookups() {
	t := f.t
	term, err := f.svc.GetTerm(f.ctx, connect.NewRequest(&alignv1.GetTermRequest{Id: "schema:Organization"}))
	if err != nil || term.Msg.GetPath()[0].GetId() != "schema:Thing" {
		t.Errorf("term: %v %v", term, err)
	}
	if _, err := f.svc.GetTerm(f.ctx, connect.NewRequest(&alignv1.GetTermRequest{Id: "x:y"})); rpc.CodeOf(err) !=
		connect.CodeNotFound || !strings.Contains(err.Error(), "not found: 'x:y'") {
		t.Errorf("unknown term: %v", err)
	}
	s, err := f.svc.SearchTerms(f.ctx, connect.NewRequest(&alignv1.SearchTermsRequest{Q: "insurance policy",
		Kind: "class"}))
	if err != nil || s.Msg.GetTerms()[0].GetId() != "fibo-fbc-dae-gty:InsurancePolicy" {
		t.Errorf("search: %v %v", s, err)
	}
	vs, err := f.svc.ListVocabularies(f.ctx, connect.NewRequest(&alignv1.ListVocabulariesRequest{}))
	if err != nil || len(vs.Msg.GetVocabularies()) < 2 {
		t.Errorf("vocabularies: %v %v", vs, err)
	}
}

// TestDecisionsHaveHistory ports test_shacl_still_validates_and_decisions_have_history: the screen as known
// before the decisions has none, and writes under a view are refused.
func TestDecisionsHaveHistory(t *testing.T) {
	f := newFixture(t)
	f.refresh()
	t0 := time.Now()
	time.Sleep(20 * time.Millisecond)
	if _, err := f.al.BulkAccept(f.ctx, 0.6, "", "", "reviewer"); err != nil {
		t.Fatal(err)
	}
	states := func(v *alignv1.ViewResponse) map[string]bool {
		out := map[string]bool{}
		for _, e := range v.GetElements() {
			for _, s := range e.GetSlots() {
				out[s.GetState()] = true
			}
		}
		return out
	}
	if !states(f.view(nil))["accepted"] {
		t.Error("nothing accepted")
	}
	if states(f.view(&commonv1.TimePoint{KnownAt: timestamppb.New(t0)}))["accepted"] {
		t.Error("accepted as known before the decisions")
	}
	vs, err := f.al.St.Range(f.ctx, store.Window{Kind: "alignments", Limit: 5})
	if err != nil || len(vs) == 0 {
		t.Errorf("no versions of alignments: %v", err)
	}
	ctx := store.WithView(f.ctx, registry.Point(&commonv1.TimePoint{KnownAt: timestamppb.New(t0)}))
	if _, err := f.svc.Refresh(ctx, connect.NewRequest(&alignv1.RefreshRequest{})); err == nil {
		t.Error("a write under a view")
	}
}

// TestEmbedderSetting checks that a named sentence embedder is refused and auto falls back to the lexical one.
func TestEmbedderSetting(t *testing.T) {
	if e, err := newEmbedder("auto"); err != nil || e.Name != "none" {
		t.Errorf("auto: %v %v", e, err)
	}
	if _, err := newEmbedder("m2v:minishlab/potion-base-8M"); err == nil {
		t.Error("a model2vec embedder loaded")
	}
}

// Tests of what a slot holds: a replaced hand-picked term goes away, decisions made at once leave one accepted term, an
// export reads the ontology it is given.

// TestAReplacedHandPickIsNoSuggestion replaces a term picked by hand, by another or by no_match, and takes that back.
func TestAReplacedHandPickIsNoSuggestion(t *testing.T) {
	for _, second := range []*alignv1.DecideRequest{{Action: "accept", Term: "schema:Hospital"}, {Action: "no_match"}} {
		f := newFixture(t)
		f.refresh()
		id := f.element(f.view(nil), "class", "bug").GetId()
		for _, d := range []*alignv1.DecideRequest{{Action: "accept", Term: "schema:Patient"}, second,
			{Action: "reset"}} {
			d.Id, d.Vocab = id, "schema"
			if _, code := f.decide(d); code != 0 {
				t.Fatalf("%v: %v", d, code)
			}
		}
		if s := f.element(f.view(nil), "class", "bug").GetSlots()["schema"]; s.GetState() != "none" {
			t.Errorf("after %s and reset: %v", second.GetAction(), s)
		}
		b, err := f.svc.BulkAccept(f.ctx, connect.NewRequest(&alignv1.BulkAcceptRequest{}))
		if err != nil {
			t.Fatal(err)
		}
		for _, it := range b.Msg.GetItems() {
			if it.GetTerm() == "schema:Patient" {
				t.Errorf("the bulk accept took the replaced term")
			}
		}
	}
}

// meeting is a database whose readers of alignments wait for each other for a moment, so that two changes that read
// before they lock both see the state before either.
type meeting struct {
	db.DB
	mu   sync.Mutex
	here int
	both chan struct{}
}

// meetingTx is a transaction of a meeting.
type meetingTx struct {
	db.Tx
	m *meeting
}

// InTx runs fn in a transaction whose reads meet.
func (m *meeting) InTx(ctx context.Context, s scope.Scope, fn func(context.Context, db.Tx) error) error {
	return m.DB.InTx(ctx, s, func(ctx context.Context, tx db.Tx) error { return fn(ctx, meetingTx{tx, m}) })
}

// Select reads, then waits for the other reader or a moment.
func (x meetingTx) Select(ctx context.Context, t *db.Table, q db.Query) ([]db.Row, error) {
	rows, err := x.Tx.Select(ctx, t, q)
	if t.Name != alignments.Name {
		return rows, err
	}
	x.m.mu.Lock()
	x.m.here++
	if x.m.here == 2 {
		close(x.m.both)
	}
	x.m.mu.Unlock()
	select {
	case <-x.m.both:
	case <-time.After(150 * time.Millisecond):
	}
	return rows, err
}

// atOnce runs two changes of the bug class on a fresh domain so that they meet, and returns the rows of its schema.org
// slot and the errors.
func atOnce(t *testing.T, changes ...func(a *Aligner, id string) error) ([]store.Row, []error) {
	t.Helper()
	ctx := context.Background()
	d := &meeting{DB: dbtest.Schema(t, Migrations()...), both: make(chan struct{})}
	st, err := store.Open(ctx, d, scope.Default, Tables()...)
	if err != nil {
		t.Fatal(err)
	}
	o := demo(t, "saas_support")
	a, id := &Aligner{St: st, Onto: staticOntology{O: o}}, ""
	for _, c := range o.ActiveClasses() {
		if c.Label == "person" {
			id = c.ID
		}
	}
	errs := make([]error, len(changes))
	var wg sync.WaitGroup
	for i, change := range changes {
		wg.Go(func() { errs[i] = change(a, id) })
	}
	wg.Wait()
	rows, err := st.Rows(ctx, alignments, store.Query{Where: expr.And(expr.Eq("element_id", id),
		expr.Eq("vocab", "schema"))})
	if err != nil {
		t.Fatal(err)
	}
	return rows, errs
}

// accept is a change that accepts a term.
func accept(term string) func(*Aligner, string) error {
	return func(a *Aligner, id string) error {
		_, err := a.Decide(context.Background(), Decision{ElementID: id, Vocab: "schema", Action: "accept", Term: term})
		return err
	}
}

// TestDecisionsAtOnce lets two people decide on one slot at the same moment, and a person during a refresh.
func TestDecisionsAtOnce(t *testing.T) {
	refresh := func(a *Aligner, _ string) error {
		_, err := a.Refresh(context.Background(), "agent")
		return err
	}
	for name, second := range map[string]func(*Aligner, string) error{"another term": accept("schema:Hospital"),
		"the same term": accept("schema:Person"), "a refresh": refresh} {
		rows, errs := atOnce(t, accept("schema:Person"), second)
		for _, err := range errs {
			if err != nil {
				t.Errorf("%s: %v", name, err)
			}
		}
		if n := len(withStatus(rows, "accepted")); n != 1 {
			t.Errorf("%s: %d accepted terms", name, n)
		}
		seen := map[string]bool{}
		for _, r := range rows {
			if term := store.Str(r, "term"); seen[term] {
				t.Errorf("%s: %s has two rows", name, term)
			} else {
				seen[term] = true
			}
		}
	}
}

// TestBulkAcceptKeepsADecisionMadeMeanwhile leaves a suggestion alone that a person rejected after it was listed.
func TestBulkAcceptKeepsADecisionMadeMeanwhile(t *testing.T) {
	f := newFixture(t)
	f.refresh()
	p := f.element(f.view(nil), "class", "person")
	term := p.GetSlots()["schema"].GetSuggestion().GetTerm()
	f.decide(&alignv1.DecideRequest{Id: p.GetId(), Vocab: "schema", Action: "reject", Term: term})
	got, err := f.al.decideWhen(f.ctx, Decision{ElementID: p.GetId(), Vocab: "schema", Action: "accept", Term: term},
		stillSuggested)
	if got != nil || err != nil {
		t.Fatalf("the rejection was overruled: %v %v", got, err)
	}
}

// TestExportOfAnOlderVersion exports the mappings of the ontology it is given, not of the one the aligner reads.
func TestExportOfAnOlderVersion(t *testing.T) {
	f := newFixture(t)
	f.refresh()
	p := f.element(f.view(nil), "class", "person")
	accept := &alignv1.DecideRequest{Id: p.GetId(), Vocab: "schema", Action: "accept", Term: "schema:Person"}
	if _, code := f.decide(accept); code != 0 {
		t.Fatal(code)
	}
	latest := demo(t, "saas_support")
	latest.Classes[p.GetId()].Status = "rejected"
	f.al.Onto = staticOntology{O: latest}
	if s := f.export("sssom", "accepted"); !strings.Contains(s, "schema:Person\t") {
		t.Errorf("the older version lost its mapping:\n%s", s)
	}
	f.al.Onto, f.o = staticOntology{O: f.o}, latest
	if s := f.export("sssom", "accepted"); strings.Contains(s, "schema:Person\t") {
		t.Errorf("a mapping of an element that this version lacks:\n%s", s)
	}
}
