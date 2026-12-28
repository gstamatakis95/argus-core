// Tests of the ends that follow from the timeline when a person corrects or rejects a value, and when a source goes.

package knowledge

import (
	"testing"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
)

// plans is an account with four plans and what a person does with them.
func plans(t *testing.T) *env {
	e := accounts(t, "Acme")
	for _, n := range []string{"Basic", "Pro", "Team", "Enterprise"} {
		e.entity(n, "c_plan")
	}
	return e
}

// accept has a person accept a fact.
func (e *env) accept(id string) {
	e.t.Helper()
	failIf(e.t, e.k.AcceptFact(e.ctx, id, "ann", "") != nil, "accept")
}

// reject has a person reject a fact.
func (e *env) reject(id string) {
	e.t.Helper()
	failIf(e.t, e.k.RejectFact(e.ctx, id, "ann", "", "") != nil, "reject")
}

// TestACorrectionEndsTheConfirmedValueBeforeIt corrects the value after a confirmed one, in one step and by rejecting
// it and accepting another.
func TestACorrectionEndsTheConfirmedValueBeforeIt(t *testing.T) {
	for _, steps := range []int{1, 2} {
		e := plans(t)
		basic := e.write("Acme", "p_sub", "Basic", "2024-01-01", "", false)
		wrong := e.write("Acme", "p_sub", "Pro", "2025-01-01", "", false)
		e.write("Acme", "p_sub", "Enterprise", "2099-01-01", "", false)
		e.accept(basic)
		right := ""
		if steps == 1 {
			right = must(e.k.EditFact(e.ctx, wrong, FactEdit{ObjectID: e.ids["Team"]}, "ann", ""))
		} else {
			e.reject(wrong)
			e.wantSpan("Basic in between", basic, "2024-01-01..2099-01-01 committed")
			right = e.write("Acme", "p_sub", "Team", "2025-01-01", "", false)
			e.accept(right)
		}
		e.wantSpan("Basic", basic, "2024-01-01..2025-01-01 superseded")
		e.wantSpan("Team", right, "2025-01-01..2099-01-01 committed")
	}
}

// TestAValueWithoutADateKeepsItsPlace takes a value away, by hand or with its source, next to one without a date that
// a person accepted and that ended the one before it.
func TestAValueWithoutADateKeepsItsPlace(t *testing.T) {
	today := store.Now()[:10]
	for name, c := range map[string]struct{ first, second string }{
		"before": {"2024-01-01", "2023-01-01"}, "between": {"2024-01-01", "2025-01-01"},
	} {
		for _, deleted := range []bool{false, true} {
			t.Run(name, func(t *testing.T) {
				e := plans(t)
				basic := e.write("Acme", "p_sub", "Basic", c.first, "", false)
				gone := e.doc(c.second)
				wrong := must(e.k.WriteFact(e.ctx, FactIn{SubjectID: e.ids["Acme"], PropertyID: "p_sub",
					ObjectID: e.ids["Team"], ValidFrom: c.second, Confidence: 0.9,
					Evidence: []Span{{DocID: gone, End: 4, Quote: "Team"}}}, WriteStats{}))
				now := e.write("Acme", "p_sub", "Pro", "", "", false)
				e.accept(now)
				if deleted {
					must(e.k.SourcesRemoved(e.ctx, []string{gone}, "x", "human", "ann", false))
				} else {
					e.reject(wrong)
				}
				e.wantSpan("Basic", basic, c.first+".."+today+" superseded")
				e.wantSpan("Pro", now, ".. committed")
				e.reject(now)
				e.wantSpan("Basic without Pro", basic, c.first+".. committed")
			})
		}
	}
}

// TestCorrectingAValueWithoutADateMovesNoEnd corrects one that was accepted earlier.
func TestCorrectingAValueWithoutADateMovesNoEnd(t *testing.T) {
	e := plans(t)
	basic := e.write("Acme", "p_sub", "Basic", "2024-01-01", "", false)
	wrong := e.write("Acme", "p_sub", "Pro", "", "", false)
	e.accept(wrong)
	must(e.k.update(e.ctx, Assertions, expr.Eq("id", basic), store.Row{"valid_to": "2025-03-01"}))
	right := must(e.k.EditFact(e.ctx, wrong, FactEdit{ObjectID: e.ids["Team"]}, "ann", ""))
	e.wantSpan("Basic", basic, "2024-01-01..2025-03-01 superseded")
	e.wantSpan("Team", right, ".. committed")
}

// TestACorrectedDenialEndsWhatItDenies corrects a denial to the same thing and to another one.
func TestACorrectedDenialEndsWhatItDenies(t *testing.T) {
	const ended, open = "2024-01-01..2025-01-01 superseded", "2024-01-01.. committed"
	for object, want := range map[string][2]string{"SSO": {ended, open}, "API": {open, ended}} {
		e := accounts(t, "Acme")
		sso := e.write("Acme", "p_uses", "SSO", "2024-01-01", "", false)
		api := e.write("Acme", "p_uses", "API", "2024-01-01", "", false)
		no := e.write("Acme", "p_uses", "SSO", "2025-01-01", "", true)
		must(e.k.EditFact(e.ctx, no, FactEdit{ObjectID: e.ids[object], AssertionStatus: "negated"}, "ann", ""))
		e.wantSpan("SSO, denied "+object, sso, want[0])
		e.wantSpan("API, denied "+object, api, want[1])
	}
}
