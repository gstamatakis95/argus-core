// Tests of facts that wait only because their ends are of other kinds than their relation was made for.

package knowledge

import (
	"testing"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
)

// TestOneQuestionPerRelation writes facts whose relation was made for other kinds. All of them wait and are kept, but
// the list of doubts asks once for each relation and kinds. What a person wrote always asks for itself.
func TestOneQuestionPerRelation(t *testing.T) {
	e := accounts(t, "Acme")
	person, sso := e.entity("Ana", "c_contact"), e.entity("SSO", "c_feature")
	tool, api := e.entity("Jira", "c_tool"), e.entity("API", "c_feature")
	stats := WriteStats{}
	write := func(s, p, o, origin string) string {
		return must(e.k.WriteFact(e.ctx, FactIn{SubjectID: s, PropertyID: p, ObjectID: o, Origin: origin,
			Confidence: 0.9}, stats))
	}
	open := func() int {
		n := 0
		for _, it := range must(e.review.Items(e.ctx, "violation")) {
			if it.Status == "open" {
				n++
			}
		}
		return n
	}
	first := write(person, "p_uses", sso, "agent")
	second := write(person, "p_uses", api, "agent")
	failIf(t, open() != 1, "%d questions for one relation and one kind", open())
	for _, id := range []string{first, second} {
		failIf(t, store.Str(e.row(Assertions, id), "status") != "pending", "a fact does not wait: %s", e.span(id))
	}
	write(e.ids["Acme"], "p_uses", tool, "agent")
	failIf(t, open() != 2, "%d questions once another kind came", open())
	write(person, "p_int", tool, "agent")
	failIf(t, open() != 3, "%d questions once another relation came", open())
	errIf(t, stats["queued"] != 4, "%d facts wait, not 4", stats["queued"])
	must(0, e.review.SupersedeOpen(e.ctx, first))
	write(tool, "p_int", tool, "agent")
	write(person, "p_uses", tool, "human")
	write(person, "p_uses", e.entity("Slack", "c_tool"), "human")
	failIf(t, open() != 5, "%d questions, a person's facts ask for themselves", open())
}

// TestOnlyKinds tells a doubt about the ontology from one about the value.
func TestOnlyKinds(t *testing.T) {
	kinds := []any{"domain: tool is not a account", "range: plan is not a tool"}
	errIf(t, !OnlyKinds(kinds), "kinds alone")
	errIf(t, OnlyKinds(append(kinds, "datatype: expected date, got string")), "a wrong value too")
	errIf(t, OnlyKinds(nil), "nothing is wrong")
}
