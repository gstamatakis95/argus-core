// Rest (internal/rest). Changes of the tree of a taxonomy that must not break it.

package rest

import (
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"

	pb "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/taxonomies/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/documents/taxonomies"
)

// TestMergesFollowEachOther merges A into B and B into C in one change. What a person decided about a document of A
// must be under C then.
func TestMergesFollowEachOther(t *testing.T) {
	d, srv := serve(t)
	l := client{t: t, d: d, srv: srv}
	doc := l.letters("garden", 0, 1)[0]
	lost := 0
	for i := range 12 {
		tax := &pb.Taxonomy{}
		l.sorted("CreateTaxonomy", fmt.Sprintf(`{"name":"T%d","empty":true,"upkeep":"UPKEEP_OFF"}`, i), tax)
		now := l.changed(tax.Id, `{"add":{"label":"Aaa"}},{"add":{"label":"Bbb"}},{"add":{"label":"Ccc"}}`).Taxonomy
		id := map[string]string{}
		for _, x := range now.Subjects {
			id[x.Label] = x.Id
		}
		l.sorted("PlaceDocument", fmt.Sprintf(`{"taxonomyId":%q,"subjectId":%q,"documentId":%q}`, tax.Id, id["Aaa"],
			doc), &pb.PlaceDocumentResponse{})
		l.changed(tax.Id, fmt.Sprintf(`{"merge":{"ids":[%q],"into":%q}},{"merge":{"ids":[%q],"into":%q}}`, id["Aaa"],
			id["Bbb"], id["Bbb"], id["Ccc"]))
		got := l.taxonomy(tax.Id)
		of := l.under(got, id["Ccc"])
		if of.Total != 1 || of.Documents[0].By != pb.By_BY_PERSON {
			lost++
		}
	}
	if lost > 0 {
		t.Fatalf("in %d of 12 taxonomies the document that a person filed is not under the merged subject", lost)
	}
}

// TestUndoRefusesTwoOfOneName renames X, adds a subject with the old name beside it and undoes the rename.
func TestUndoRefusesTwoOfOneName(t *testing.T) {
	d, srv := serve(t)
	l := client{t: t, d: d, srv: srv}
	tax := &pb.Taxonomy{}
	l.sorted("CreateTaxonomy", `{"name":"Mine","empty":true,"upkeep":"UPKEEP_OFF"}`, tax)
	x := l.changed(tax.Id, `{"add":{"label":"Billing"}}`).Taxonomy.Subjects[0].Id
	first := l.changed(tax.Id, fmt.Sprintf(`{"edit":{"id":%q,"label":"Invoices"}}`, x))
	l.changed(tax.Id, `{"add":{"label":"Billing"}}`)
	code := l.sorts("UndoChange", fmt.Sprintf(`{"id":%q}`, first.ChangeId), &pb.UndoChangeResponse{})
	var names []string
	for _, s := range l.stateOf(tax.Id).Subjects {
		names = append(names, s.Label)
	}
	slices.Sort(names)
	t.Logf("undo answered %d, the top has %s", code, strings.Join(names, ", "))
	if len(names) == 2 && names[0] == names[1] {
		t.Fatalf("two subjects beside each other are called %s", names[0])
	}
}

// TestTwoEditorsMakeNoCircle repeats the two moves until both are taken.
func TestTwoEditorsMakeNoCircle(t *testing.T) {
	d, srv := serve(t)
	l := client{t: t, d: d, srv: srv}
	tax := &pb.Taxonomy{}
	l.sorted("CreateTaxonomy", `{"name":"Mine","empty":true,"upkeep":"UPKEEP_OFF"}`, tax)
	now := l.changed(tax.Id, `{"add":{"label":"X"}},{"add":{"label":"Y"}}`).Taxonomy
	x, y := now.Subjects[0].Id, now.Subjects[1].Id
	move := func(id, under string) int {
		return l.sorts("ChangeTaxonomy", fmt.Sprintf(`{"id":%q,"steps":[{"move":{"id":%q,"parentId":%q}}]}`, tax.Id, id,
			under), &pb.ChangeTaxonomyResponse{})
	}
	for i := range 300 {
		var wg sync.WaitGroup
		var a, b int
		wg.Go(func() { a = move(x, y) })
		wg.Go(func() { b = move(y, x) })
		wg.Wait()
		got := &pb.Taxonomy{}
		l.sorted("GetTaxonomy", fmt.Sprintf(`{"id":%q}`, tax.Id), got)
		if a == 200 && b == 200 {
			t.Fatalf("round %d: both moves were taken, %d subjects in the tree and %d listed", i, got.SubjectCount,
				len(got.Subjects))
		}
		move(x, "")
		move(y, "")
	}
}

// TestUndoMakesNoCircle moves X from under P to the top, then P under X, then undoes the first move.
func TestUndoMakesNoCircle(t *testing.T) {
	d, srv := serve(t)
	l := client{t: t, d: d, srv: srv}
	tax := &pb.Taxonomy{}
	l.sorted("CreateTaxonomy", `{"name":"Mine","empty":true,"upkeep":"UPKEEP_OFF"}`, tax)
	now := l.changed(tax.Id, `{"add":{"label":"P"}},{"add":{"label":"X","parentId":"new:P"}}`).Taxonomy
	id := map[string]string{}
	for _, x := range now.Subjects {
		id[x.Label] = x.Id
	}
	first := l.changed(tax.Id, fmt.Sprintf(`{"move":{"id":%q,"parentId":""}}`, id["X"]))
	l.changed(tax.Id, fmt.Sprintf(`{"move":{"id":%q,"parentId":%q}}`, id["P"], id["X"]))
	code := l.sorts("UndoChange", fmt.Sprintf(`{"id":%q}`, first.ChangeId), &pb.UndoChangeResponse{})
	t.Logf("undo of the first move answered %d", code)
	got := &pb.Taxonomy{}
	l.sorted("GetTaxonomy", fmt.Sprintf(`{"id":%q}`, tax.Id), got)
	t.Logf("subjectCount=%d, subjects listed=%d", got.SubjectCount, len(got.Subjects))
	for _, x := range got.Subjects {
		t.Logf("  %s under %q", x.Label, x.ParentId)
	}
	if code == 200 && len(got.Subjects) == 0 {
		t.Errorf("the undo made a cycle: both subjects are gone from the tree")
	}
	t.Log("now the job that follows the taxonomy runs")
	l.follows(taxonomies.FollowKind)
	t.Log("the job came back")
}
