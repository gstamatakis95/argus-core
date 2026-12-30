// The alignment workflow against Postgres, through AlignService and the registry's export (the ports of the
// service tests of tests/test_align.py): decisions survive a new matching run, a slot holds one accepted term,
// exports carry only what was accepted, and every write has both time axes.

package align

import (
	"context"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/types/known/timestamppb"

	alignv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/align/v1"
	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db/dbtest"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rdf"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rpc"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/registry"
)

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
