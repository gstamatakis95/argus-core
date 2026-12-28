// Tests of what a purge erases, and of what it leaves.

package knowledge

import (
	"fmt"
	"strings"
	"testing"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
)

// TestPurgeErasesTheWordsOfADocument checks that no table and no version holds words of a purged document, while a
// value that another document gives too stays.
func TestPurgeErasesTheWordsOfADocument(t *testing.T) {
	o := scenarioOntology()
	o.AddProperty(Property{ID: "p_note", Kind: "data", Label: "note", Domain: "c_acc", Range: "string"})
	e := newEnv(t, o)
	acme := e.entity("Acme", "c_acc")
	gone, stays := e.doc("2024-01-01"), e.doc("2024-02-01")
	say := func(value string, docs ...string) string {
		id := ""
		for i, d := range docs {
			id = must(e.k.WriteFact(e.ctx, FactIn{SubjectID: acme, PropertyID: "p_note", Value: value,
				ValidFrom: "2024-01-01", Confidence: 0.9, Features: map[string]any{"sentence": "SECRET sentence",
					"temporal": map[string]any{"rule": "on", "phrase": "SECRET day"}},
				Evidence: []Span{{DocID: d, Start: i, End: i + 5, Quote: "SECRET quote",
					Speaker: "SECRET"}}}, WriteStats{}))
		}
		return id
	}
	say("SECRET value", gone)
	both := say("shared value", gone, stays)
	wrong := say("SECRET mistake", gone)
	errIf(t, e.k.RejectFact(e.ctx, wrong, "ann", "", "") != nil, "reject")
	must(e.review.AddItem(e.ctx, Item{Kind: "assertion", TargetID: both, Payload: map[string]any{"doc_id": gone,
		"quote": "SECRET quote"}}))
	must(e.k.NewSummaries(e.ctx, nil).Refresh(e.ctx, nil, false))
	must(e.k.st.Insert(e.ctx, FactLinks, store.Row{"kind": "contradicts", "a_id": both, "b_id": wrong,
		"reason": "replacement", "detail": "instead of SECRET", "status": "applied"}))
	c := &contradictions{k: e.k, stats: map[string]int{}}
	errIf(t, c.ask(e.ctx, e.row(Assertions, wrong), e.row(Assertions, both), "replacement", "instead of SECRET", 0.5,
		"") != nil, "ask")

	out := must(e.k.SourcesRemoved(e.ctx, []string{gone}, "x", "human", "ann", true))
	errIf(t, out.PurgedVersions == 0, "no version was erased")
	for _, tab := range append([]*store.Table{store.Versions}, tables...) {
		for _, r := range must(e.k.st.RawRows(e.ctx, tab, store.Query{})) {
			row := fmt.Sprint(r)
			of := store.Str(store.Map(r, "data"), "doc_id") + store.Str(r, "doc_id")
			errIf(t, strings.Contains(strings.ToUpper(row), "SECRET") && of != stays, "%s still says %s", tab.Name, row)
		}
	}
	rules, items := must(e.review.ActiveRules(e.ctx, "fact_example")), must(e.review.Items(e.ctx, ""))
	errIf(t, strings.Contains(strings.ToUpper(fmt.Sprint(rules, items)), "SECRET"), "review still says %v %v",
		rules, items)
	a := e.row(Assertions, both)
	errIf(t, a["value"] != "shared value" || a["status"] != "committed", "the shared fact is %v", a)
}
