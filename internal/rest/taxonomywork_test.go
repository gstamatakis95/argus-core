// Rest (internal/rest). What becomes of a taxonomy while its jobs and people work on it at the same time.

package rest

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	pb "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/taxonomies/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/documents/taxonomies"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/jobs"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
)

// worked runs the queued jobs of taxonomies as a worker does, and says how many there were.
func (l client) worked() int {
	l.t.Helper()
	n := 0
	for {
		got, err := l.d.Jobs.Claim(l.t.Context(), jobs.Claim{Kinds: []string{taxonomies.FollowKind}, Worker: "w",
			N: 10, Cap: 10, Lease: time.Minute})
		if err != nil {
			l.t.Fatal(err)
		}
		if len(got) == 0 {
			return n
		}
		for _, j := range got {
			n++
			if _, err := l.d.Run(l.t.Context(), j); err != nil {
				l.t.Fatal(err)
			}
			if _, err := l.d.Jobs.Finish(l.t.Context(), j.ID, "w", jobs.Outcome{End: "done"}); err != nil {
				l.t.Fatal(err)
			}
		}
	}
}

// stateOf reads the state of a taxonomy.
func (l client) stateOf(id string) *pb.Taxonomy {
	l.t.Helper()
	out := &pb.Taxonomy{}
	l.sorted("GetTaxonomy", fmt.Sprintf(`{"id":%q}`, id), out)
	return out
}

// TestTwoTaxonomiesInOneSecond makes two taxonomies in the same second, with a worker that is quick.
func TestTwoTaxonomiesInOneSecond(t *testing.T) {
	d, srv := serve(t)
	l := client{t: t, d: d, srv: srv}
	for _, about := range []string{"refund", "password", "parcel"} {
		l.letters(about, 0, 15)
	}
	l.worked()
	for try := range 5 {
		for time.Now().Nanosecond() > 300_000_000 {
			time.Sleep(10 * time.Millisecond)
		}
		at := time.Now().Unix()
		a, b := &pb.Taxonomy{}, &pb.Taxonomy{}
		l.sorted("CreateTaxonomy", fmt.Sprintf(`{"name":"First %d"}`, try), a)
		ran := l.worked()
		l.sorted("CreateTaxonomy", fmt.Sprintf(`{"name":"Second %d"}`, try), b)
		if time.Now().Unix() != at {
			continue
		}
		again := l.worked()
		t.Logf("jobs after the first: %d, after the second: %d", ran, again)
		t.Logf("first is %v, second is %v with %d subjects", l.stateOf(a.Id).State, l.stateOf(b.Id).State,
			len(l.stateOf(b.Id).Subjects))
		if l.stateOf(b.Id).State == pb.State_STATE_DRAFTING && again == 0 {
			t.Fatalf("the second taxonomy of a second has no job and stays a draft")
		}
		return
	}
}

// TestTakingBackNoDecisionLeavesTheTaxonomyReady clears a decision that is not there, twice.
func TestTakingBackNoDecisionLeavesTheTaxonomyReady(t *testing.T) {
	d, srv := serve(t)
	l := client{t: t, d: d, srv: srv}
	tax := l.drafted()
	l.worked()
	refunds := l.on(tax, "refund").Id
	doc := l.under(tax, refunds).Documents[0].Id
	clear := fmt.Sprintf(`{"taxonomyId":%q,"subjectId":%q,"documentId":%q,"clear":true}`, tax.Id, refunds, doc)
	for i := range 2 {
		put := &pb.PlaceDocumentResponse{}
		l.sorted("PlaceDocument", clear, put)
		n := l.worked()
		t.Logf("round %d: change %q, jobs %d, state %v", i, put.ChangeId, n, l.stateOf(tax.Id).State)
	}
	if s := l.stateOf(tax.Id).State; s != pb.State_STATE_READY {
		t.Fatalf("the taxonomy stays %v and no job is queued", s)
	}
}

// TestNoDraftBesideWhatAPersonMade adds subjects while the taxonomy waits for documents. The draft comes on top.
func TestNoDraftBesideWhatAPersonMade(t *testing.T) {
	d, srv := serve(t)
	l := client{t: t, d: d, srv: srv}
	tax := &pb.Taxonomy{}
	l.sorted("CreateTaxonomy", `{"name":"Letters"}`, tax)
	l.worked()
	t.Logf("with no documents: %v %q", l.stateOf(tax.Id).State, l.stateOf(tax.Id).Note)
	l.changed(tax.Id, `{"add":{"label":"Refunds","otherNames":["refund card charge"]}},{"add":{"label":"Passwords",
		"otherNames":["password login reset"]}},{"add":{"label":"Parcels","otherNames":["parcel courier delivery"]}}`)
	for _, about := range []string{"refund", "password", "parcel"} {
		l.letters(about, 0, 15)
	}
	got := l.taxonomy(tax.Id)
	for _, s := range got.Subjects {
		t.Logf("  %-28s by a person: %-5v documents: %d", s.Label, s.ByPerson, s.Documents)
	}
	if len(got.Subjects) > 3 {
		t.Fatalf("the draft added %d subjects beside the 3 that a person made", len(got.Subjects)-3)
	}
}

// refusing refuses every subject.
type refusing struct{ taxonomies.Graph }

// Show refuses.
func (refusing) Show(context.Context, taxonomies.Node) (string, error) {
	return "", fault.Invalid("The ontology does not take the words for subjects")
}

// TestOneTaxonomyDoesNotStopTheOthers puts one taxonomy in a graph that refuses it and makes a second one.
func TestOneTaxonomyDoesNotStopTheOthers(t *testing.T) {
	d, srv := serve(t)
	l := client{t: t, d: d, srv: srv}
	first := l.drafted()
	d.Taxonomies.Graph = refusing{d.Taxonomies.Graph}
	l.sorted("UpdateTaxonomy", fmt.Sprintf(`{"id":%q,"inGraph":true}`, first.Id), &pb.Taxonomy{})
	second := &pb.Taxonomy{}
	l.sorted("CreateTaxonomy", `{"name":"Second"}`, second)
	for range 6 {
		_, err := d.Run(t.Context(), jobs.Job{Kind: taxonomies.FollowKind, Scope: scope.Default})
		t.Logf("job: %v", err)
	}
	a, b := &pb.Taxonomy{}, &pb.Taxonomy{}
	l.sorted("GetTaxonomy", fmt.Sprintf(`{"id":%q}`, first.Id), a)
	l.sorted("GetTaxonomy", fmt.Sprintf(`{"id":%q}`, second.Id), b)
	t.Logf("first: %v, note %q. second: %v with %d subjects", a.State, a.Note, b.State, len(b.Subjects))
	if b.State == pb.State_STATE_DRAFTING {
		t.Fatalf("the second taxonomy is never drafted, and the first says nothing of the error")
	}
}

// interrupted calls once when the job shows the first subject.
type interrupted struct {
	taxonomies.Graph
	once *func()
}

// Show runs what waits and goes on.
func (g interrupted) Show(ctx context.Context, n taxonomies.Node) (string, error) {
	if do := *g.once; do != nil {
		*g.once = nil
		do()
	}
	return g.Graph.Show(ctx, n)
}

// TestTakenOutOfTheGraphWhileShown takes a taxonomy out of the graph while the job puts it there.
func TestTakenOutOfTheGraphWhileShown(t *testing.T) {
	d, srv := serve(t)
	l := client{t: t, d: d, srv: srv}
	tax := l.drafted()
	var do func()
	d.Taxonomies.Graph = interrupted{d.Taxonomies.Graph, &do}
	do = func() {
		l.sorted("UpdateTaxonomy", fmt.Sprintf(`{"id":%q,"inGraph":false}`, tax.Id), &pb.Taxonomy{})
	}
	l.sorted("UpdateTaxonomy", fmt.Sprintf(`{"id":%q,"inGraph":true}`, tax.Id), &pb.Taxonomy{})
	now := l.taxonomy(tax.Id)
	left := 0
	for _, s := range now.Subjects {
		if s.EntityId != "" {
			left++
		}
	}
	t.Logf("in the graph: %v, subjects with an entity: %d of %d", now.InGraph, left, len(now.Subjects))
	if !now.InGraph && left > 0 {
		t.Fatalf("the taxonomy is not in the graph, and %d of its subjects are", left)
	}
}

// TestReadyOnlyWithCountsOfNow adds a subject and files a document there while a job is at its last step.
func TestReadyOnlyWithCountsOfNow(t *testing.T) {
	d, srv := serve(t)
	l := client{t: t, d: d, srv: srv}
	tax := l.drafted()
	l.worked()
	doc := l.under(tax, tax.Subjects[0].Id).Documents[0].Id
	var do func()
	d.Taxonomies.Graph = interrupted{d.Taxonomies.Graph, &do}
	l.sorted("UpdateTaxonomy", fmt.Sprintf(`{"id":%q,"inGraph":true}`, tax.Id), &pb.Taxonomy{})
	fresh := ""
	do = func() {
		got := l.changed(tax.Id, `{"add":{"label":"By hand"}}`).Taxonomy
		for _, s := range got.Subjects {
			if s.Label == "By hand" {
				fresh = s.Id
			}
		}
		l.sorted("PlaceDocument", fmt.Sprintf(`{"taxonomyId":%q,"subjectId":%q,"documentId":%q}`, tax.Id, fresh, doc),
			&pb.PlaceDocumentResponse{})
	}
	l.follows(taxonomies.FollowKind)
	now := &pb.Taxonomy{}
	l.sorted("GetTaxonomy", fmt.Sprintf(`{"id":%q}`, tax.Id), now)
	there := l.under(now, fresh).Total
	shown := int32(-1)
	for _, s := range now.Subjects {
		if s.Id == fresh {
			shown = s.Documents
		}
	}
	t.Logf("state %v, the new subject has %d document, its count says %d", now.State, there, shown)
	if now.State == pb.State_STATE_READY && shown != there {
		t.Errorf("the taxonomy says it is ready and counts %d where %d is filed", shown, there)
	}
	t.Logf("jobs that still wait: %d", l.worked())
}

// TestPurgedDocumentLeavesTheTaxonomy purges a document and looks for what the taxonomy still says of it.
func TestPurgedDocumentLeavesTheTaxonomy(t *testing.T) {
	d, srv := serve(t)
	l := client{t: t, d: d, srv: srv}
	var doc map[string]any
	raw := l.do(201, "POST", "/documents", nil, map[string]any{"format": "text", "ref": "complaint-of-jane-zanzibar",
		"content": letter("refund", 99) + strings.Repeat(" The refund for zanzibarsecret is late.", 6)})
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	id, _ := doc["id"].(string)
	tax := l.drafted()
	of := &pb.GetDocumentSubjectsResponse{}
	l.sorted("GetDocumentSubjects", fmt.Sprintf(`{"documentId":%q}`, id), of)
	if len(of.Filed) == 0 {
		t.Skip("the document is under no subject")
	}
	l.sorted("PlaceDocument", fmt.Sprintf(`{"taxonomyId":%q,"subjectId":%q,"documentId":%q}`, tax.Id,
		l.on(tax, "parcel").Id, id), &pb.PlaceDocumentResponse{})
	l.do(200, "DELETE", "/documents/"+id, map[string]string{"by": "dana", "purge": "true"}, nil)
	l.taxonomy(tax.Id)

	done := &pb.ListChangesResponse{}
	l.sorted("ListChanges", fmt.Sprintf(`{"taxonomyId":%q}`, tax.Id), done)
	named := false
	for _, c := range done.Changes {
		t.Logf("change: %s", c.Title)
		named = named || strings.Contains(c.Title, "zanzibar")
	}
	tree, _, err := d.Taxonomies.Tree(t.Context(), scope.Default, tax.Id)
	if err != nil {
		t.Fatal(err)
	}
	worded := false
	for _, s := range tree.Subjects {
		if v, ok := s.Words["zanzibarsecret"]; ok {
			t.Logf("subject %s is still found by zanzibarsecret (%.3f)", s.Label, v)
			worded = true
		}
	}
	shown := false
	for _, s := range l.taxonomy(tax.Id).Subjects {
		for _, w := range s.Words {
			shown = shown || w.Text == "zanzibarsecret"
		}
	}
	t.Logf("name in the history: %v, word kept with a subject: %v, word shown: %v", named, worded, shown)
	if named || worded {
		t.Fatalf("the purged document is still in the taxonomy")
	}
}
