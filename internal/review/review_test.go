// Ported review tests: tags follow what people do on facts, entities and the schema. Bulk tags fail one by one.
// review items are decided, edited and deferred. The gated mode reads the settings.

package review

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/internal/registry"
)

// TestTagsFollowWhatPeopleDo tags a fact, an entity, a class and a property, and reads the tags back.
func TestTagsFollowWhatPeopleDo(t *testing.T) {
	e := newEnv(t)
	facts := e.world()
	must(e.r.Tag(e.ctx, "fact", facts[0], "ACCEPTED", "Tom"))
	a := e.row(facts[0])
	failIf(t, store.Float(a, "confidence") != 1 || !store.Bool(a, "locked"), "accepted fact: %v", a)
	must(e.r.Tag(e.ctx, "fact", facts[1], "REJECTED", "Tom"))
	b := e.row(facts[1])
	failIf(t, store.Str(b, "status") != "rejected", "rejected fact: %v", b)
	must(e.r.Tag(e.ctx, "entity", e.ids["Acme Corp"], "ACCEPTED", "Tom"))
	ent := must(e.r.graph.Entity(e.ctx, e.ids["Acme Corp"]))
	failIf(t, !store.Bool(ent, "locked"), "accepted entity is not locked: %v", ent)
	must(e.r.Tag(e.ctx, "class", "c_acc", "ACCEPTED", "Maria"))
	o := must(e.reg.Ontology(e.ctx, ""))
	failIf(t, !o.Classes["c_acc"].Locked, "accepted class is not locked")
	res := must(e.r.Tag(e.ctx, "property", "p_works", "REJECTED", "Maria"))
	failIf(t, res["applied"] == nil, "rejecting a property deprecates it: %v", res)
	o = must(e.reg.Ontology(e.ctx, ""))
	failIf(t, o.Properties["p_works"].Status != "deprecated", "status %s", o.Properties["p_works"].Status)
	tags := must(e.r.Tags(e.ctx))
	failIf(t, tags[facts[0]] != "ACCEPTED" || tags[facts[1]] != "REJECTED" || tags[e.ids["Acme Corp"]] != "ACCEPTED",
		"tags %v", tags)
	st := must(e.r.SchemaTags(e.ctx))
	failIf(t, st["c_acc"].Tag != "ACCEPTED" || st["c_acc"].By != "Maria", "schema tags %v", st)
	_, err := e.r.Tag(e.ctx, "fact", facts[2], "MAYBE", "Tom")
	failIf(t, err == nil, "an unknown tag is refused")
	_, err = e.r.Tag(e.ctx, "widget", facts[2], "ACCEPTED", "Tom")
	failIf(t, !errors.Is(err, fault.ErrInvalid), "an unknown kind is refused: %v", err)
}

// TestBulkTagsFailOneByOne tags many targets. An unknown id fails alone.
func TestBulkTagsFailOneByOne(t *testing.T) {
	e := newEnv(t)
	facts := e.world()
	n, failed, err := e.r.TagMany(e.ctx, []TagTarget{{"fact", facts[0]}, {"fact", "ass_nothing"},
		{"fact", facts[2]}}, "ACCEPTED", "Tom")
	failIf(t, err != nil || n != 2 || len(failed) != 1 || failed[0].ID != "ass_nothing", "%d %v %v", n, failed, err)
}

// TestARejectedItemBlocksTheFactAndHumanEditsHold decides open review items by accept, reject, edit and defer.
func TestARejectedItemBlocksTheFactAndHumanEditsHold(t *testing.T) {
	e := newEnv(t)
	facts := e.world()
	add := func(target string) string {
		return must(e.r.AddItem(e.ctx, knowledge.Item{Kind: "assertion", TargetID: target,
			Payload: map[string]any{"reason": "low confidence"}, Priority: 0.5, Confidence: 0.4}))
	}
	rej, ed, def := add(facts[0]), add(facts[2]), add(facts[3])
	e.decide(rej, "reject", "Tom", "wrong plan", EditIn{})
	failIf(t, store.Str(e.row(facts[0]), "status") != "rejected", "the rejected fact is blocked")
	_, _, err := e.r.DecideItem(e.ctx, rej, "accept", "Tom", "", EditIn{})
	failIf(t, !errors.Is(err, fault.ErrInvalid) || !strings.HasSuffix(err.Error(), "item is already rejected"),
		"a decided item stays decided: %v", err)
	e.decide(ed, "edit", "Tom", "", EditIn{Fact: knowledge.FactEdit{Value: "125", HasValue: true}})
	edited := must(e.k.Store().Rows(e.ctx, knowledge.Assertions, store.Query{Where: expr.And(
		expr.Eq("subject_id", e.ids["Acme Corp"]), expr.Eq("property_id", "p_seats"), expr.Eq("origin", "human"))}))
	failIf(t, len(edited) != 1 || store.Str(edited[0], "value") != "125" || !store.Bool(edited[0], "locked"),
		"the edit is a locked human fact: %v", edited)
	e.decide(def, "defer", "Tom", "", EditIn{})
	it := must(e.r.Item(e.ctx, def))
	failIf(t, store.Str(it, "status") != "deferred", "a deferred item is set aside: %v", it)
	_, _, err = e.r.DecideItem(e.ctx, add(facts[5]), "shrug", "Tom", "", EditIn{})
	failIf(t, !strings.HasSuffix(fmt.Sprint(err), "unknown action shrug"), "unknown action: %v", err)
}

// TestTheGatedModeIsOffByDefault reads the review settings.
func TestTheGatedModeIsOffByDefault(t *testing.T) {
	e := newEnv(t)
	gated, threshold := Mode(e.ctx)
	failIf(t, gated || threshold <= 0 || threshold > 1, "mode %v %v", gated, threshold)
}

// TestAnEditThatClashesWithAPlanWaits decides an agent's edit that a planned change stands in the way of.
func TestAnEditThatClashesWithAPlanWaits(t *testing.T) {
	e := newEnv(t)
	must(e.reg.Change(e.ctx, []registry.Op{{"op": "rename", "target": "c_acc", "label": "patron",
		"effective": "2099-01-01"}}, "human", "Tom", ""))
	add := func(label string) string {
		return must(e.r.AddItem(e.ctx, knowledge.Item{Kind: "planned_conflict", Payload: map[string]any{
			"op": map[string]any{"op": "add_class", "id": "c_" + label, "label": label}}}))
	}
	clash, free := add("patron"), add("harbour")
	_, _, err := e.r.DecideItem(e.ctx, clash, "accept", "Tom", "", EditIn{})
	failIf(t, !errors.Is(err, fault.ErrInvalid) || !strings.Contains(err.Error(), "planned for 2099-01-01"),
		"accept: %v", err)
	it := must(e.r.Item(e.ctx, clash))
	failIf(t, store.Str(it, "status") != "open", "the item stays open: %v", it)
	e.decide(clash, "reject", "Tom", "", EditIn{})
	e.decide(free, "accept", "Tom", "", EditIn{})
	o := must(e.reg.Ontology(e.ctx, ""))
	failIf(t, o.Classes["c_harbour"] == nil || o.Classes["c_patron"] != nil, "classes %v", o.Classes)
}

// TestAPurgeTakesTheWordingOutOfQuestions checks a question that a fact read from a purged document raised, now and in
// its versions, and one that such a fact is only the older side of.
func TestAPurgeTakesTheWordingOutOfQuestions(t *testing.T) {
	e := newEnv(t)
	ask := func(newer, older string) string {
		return must(e.r.AddItem(e.ctx, knowledge.Item{Kind: "contradiction", TargetID: older, Payload: map[string]any{
			"pair": []any{newer, older}, "reason": "replacement", "detail": "instead of SECRET"}}))
	}
	raised, other := ask("fact_gone", "fact_left"), ask("fact_left", "fact_gone")
	e.ok(e.r.PurgeQuotes(e.ctx, []string{"doc_gone"}, []string{"fact_gone"}, nil))
	for id, want := range map[string]bool{raised: false, other: true} {
		row := must(e.r.st.Get(e.ctx, Items, id))
		past := must(e.r.st.VersionsOf(e.ctx, Items.Name, id))
		if got := strings.Contains(fmt.Sprint(row, past), "SECRET"); got != want {
			t.Errorf("the wording is there: %v, want %v: %v", got, want, row)
		}
	}
}
