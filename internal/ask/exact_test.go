// Tests that an answer says no more than the facts do: a yes only to what was asked, a window that begins and ends
// where the question says, the newest changes first, and a card of its own for each state of a fact.

package ask

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge/factview"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/loose"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/internal/search"
	"github.com/gstamatakis95/argus-knowledge-base/internal/search/searchtest"
)

// asking loads the dated world and returns it with a function that asks a question on its last day.
func asking(t *testing.T) (*searchtest.Env, *Asker, func(q string) *Answer) {
	t.Helper()
	env := searchtest.Load(t)
	b, err := search.New(search.Options{Knowledge: env.K, Registry: search.StaticRegistry{S: env.Schema},
		Docs: env.Library}).For(env.Ctx)
	if err != nil {
		t.Fatal(err)
	}
	a := &Asker{B: b}
	return env, a, func(q string) *Answer {
		t.Helper()
		out, err := a.Ask(env.Ctx, Request{Question: q, Today: time.Date(2026, 12, 17, 0, 0, 0, 0, time.UTC),
			Mode: "rules"})
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
}

// TestYesOnlyToWhatWasAsked: a fact about something else than the question names is shown without a yes or a no.
func TestYesOnlyToWhatWasAsked(t *testing.T) {
	_, _, ask := asking(t)
	for q, want := range map[string]string{
		"Does Juniper Retail subscribe to Zendesk?":           "**Juniper Retail** subscribes",
		"Is Juniper Retail subscribed to the plan Zendesk?":   "**Juniper Retail** subscribes",
		"Does Juniper Retail subscribe to Summit?":            "Yes. **Juniper Retail** subscribes",
		"Does Juniper Retail subscribe to the Summit plan?":   "Yes. **Juniper Retail** subscribes",
		"Does Juniper Retail have 7 seats?":                   "**Juniper Retail**'s seat count is **112**",
		"Does Juniper Retail have 112 seats?":                 "Yes. **Juniper Retail**'s seat count is **112**",
		"Does Juniper Retail have more than 100 seats?":       "Yes. **Juniper Retail**'s seat count is **112**",
		"Does Juniper Retail use Custom Roles?":               "No. **Juniper Retail** does not use",
		"Did Juniper Retail have 96 seats on 1 March 2026?":   "Yes. On 1 Mar 2026, **Juniper Retail**'s",
		"Did Juniper Retail have 1000 seats on 1 March 2026?": "On 1 Mar 2026, **Juniper Retail**'s",
	} {
		if got := ask(q).Answer; !strings.HasPrefix(got, want) {
			t.Errorf("%s\n got %q\nwant %q", q, got, want)
		}
	}
}

// TestARangeHoldsAllOfIt: a fact that began in the last month of a range is part of the answer.
func TestARangeHoldsAllOfIt(t *testing.T) {
	_, _, ask := asking(t)
	if got := ask("Which plan is Juniper Retail on between March and May?").Answer; !strings.Contains(got, "Summit") {
		t.Errorf("Summit holds since 2 May: %s", got)
	}
}

// TestOnlyTheNamedClassIsCounted: the number of plans is not the number of accounts that have one.
func TestOnlyTheNamedClassIsCounted(t *testing.T) {
	_, _, ask := asking(t)
	if got := ask("How many plans are there?").Answer; !strings.Contains(got, "**4**") {
		t.Errorf("there are 4 plans: %s", got)
	}
}

// TestAListOfAPeriod: a list leaves out what has a date outside the period, and says what it has no date for.
func TestAListOfAPeriod(t *testing.T) {
	env, _, ask := asking(t)
	const q = "List the accounts in March 2020"
	all := ask(q)
	if strings.Contains(all.Answer, "March 2020") ||
		!strings.Contains(fmt.Sprint(all.Notes), "nothing on record dates") {
		t.Errorf("claims a time for accounts without a date: %s %v", all.Answer, all.Notes)
	}
	list := all.Interpretation.EntityList
	if _, err := env.K.Store().Update(env.Ctx, knowledge.Entities, expr.Eq("id", list[0].ID), "",
		store.Row{"valid_from": "2026-06-01"}); err != nil {
		t.Fatal(err)
	}
	if got := ask(q).Interpretation.EntityList; len(got) != len(list)-1 {
		t.Errorf("%d of %d accounts, one of them began later", len(got), len(list))
	}
}

// TestChangesOfReviewedFacts: a fact that the options leave out is not shown as one that left the record.
func TestChangesOfReviewedFacts(t *testing.T) {
	env, a, _ := asking(t)
	req := Request{Question: "What changed about Juniper Retail since June 2026?", Mode: "rules",
		Today: time.Date(2026, 12, 17, 0, 0, 0, 0, time.UTC)}
	req.ReviewedOnly = true
	out, err := a.Ask(env.Ctx, req)
	if err != nil || strings.Contains(out.Answer, "no longer on record") {
		t.Errorf("%v %v", out, err)
	}
}

// TestChangesBeforeAndAfter: changes after a day leave that day out, and changes before it end with the day before.
func TestChangesBeforeAndAfter(t *testing.T) {
	today := time.Date(2026, 12, 17, 0, 0, 0, 0, time.UTC)
	for q, want := range map[string]string{
		"What changed after 1 March 2026?":  "2026-03-02T00:00:00.000000+00:00  after 1 Mar 2026",
		"What changed after March 2026?":    "2026-04-01T00:00:00.000000+00:00  after March 2026",
		"What changed since 1 March 2026?":  "2026-03-01T00:00:00.000000+00:00  since 1 Mar 2026",
		"What changed before 1 March 2026?": " 2026-02-28T23:59:59.999999+00:00 before 1 Mar 2026",
	} {
		k := ReadTime(q, today).Known
		if got := fmt.Sprint(k.From, " ", k.At, " ", k.Label); got != want {
			t.Errorf("%s: %s, want %s", q, got, want)
		}
	}
}

// TestTheNewestChangesAreRead: with more versions on record than one read returns, a question with no start is about
// the newest ones, one about a name reads on until it finds them, and one that cannot read all says so.
func TestTheNewestChangesAreRead(t *testing.T) {
	pages, most := changePage, maxChanges
	t.Cleanup(func() { changePage, maxChanges = pages, most })
	env, a, ask := asking(t)
	changePage = 7
	st := env.K.Store()
	log, err := st.RawRows(env.Ctx, store.Versions, store.Query{Where: expr.Eq("kind", "assertions"),
		Order: []expr.Order{expr.Asc("tx_from"), expr.Asc("vid")}})
	if err != nil || len(log) < 60 {
		t.Fatal(len(log), err)
	}
	r := &run{a: a, u: &understood{}}
	for _, c := range []struct {
		name string
		most int
		want []store.Row
	}{{"the newest", recentChanges, log[len(log)-recentChanges:]}, {"all", 0, log}} {
		got, all, err := r.learned(env.Ctx, st, "", "", c.most)
		if err != nil || !all || len(got) != len(c.want) {
			t.Fatalf("%s: %d of %d, %v %v", c.name, len(got), len(c.want), all, err)
		}
		for i := range got {
			if got[i]["vid"] != c.want[i]["vid"] {
				t.Fatalf("%s: version %d is another one", c.name, i)
			}
		}
	}
	first := store.Map(log[0], "data")
	r.u.Entities = []factview.Entity{{ID: loose.String(first["subject_id"])}}
	if got, _, err := r.learned(env.Ctx, st, "", "", 0); err != nil || got[0]["vid"] != log[0]["vid"] {
		t.Errorf("the oldest change of a name was not found: %v", err)
	}
	maxChanges = 14
	if out := ask("What changed since January 2026?"); !strings.Contains(fmt.Sprint(out.Notes), "left out") {
		t.Errorf("notes %v", out.Notes)
	}
}

// TestOnlyTheChangesOfANameAreRead: a question about one entity or property reads the versions about it and no others,
// so it finds the oldest of them within one page of the log.
func TestOnlyTheChangesOfANameAreRead(t *testing.T) {
	pages, most := changePage, maxChanges
	t.Cleanup(func() { changePage, maxChanges = pages, most })
	env, a, _ := asking(t)
	st := env.K.Store()
	log, err := st.RawRows(env.Ctx, store.Versions, store.Query{Where: expr.Eq("kind", "assertions"),
		Order: []expr.Order{expr.Asc("tx_from"), expr.Asc("vid")}})
	if err != nil {
		t.Fatal(err)
	}
	first := store.Map(log[0], "data")
	subject, property := loose.String(first["subject_id"]), loose.String(first["property_id"])
	for id, r := range map[string]*run{
		subject:  {a: a, u: &understood{Entities: []factview.Entity{{ID: subject}}}},
		property: {a: a, u: &understood{}, pids: map[string]bool{property: true}},
	} {
		want := 0
		for _, v := range log {
			d := store.Map(v, "data")
			if slices.Contains([]string{loose.String(d["subject_id"]), loose.String(d["object_id"]),
				loose.String(d["property_id"])}, id) {
				want++
			}
		}
		changePage, maxChanges = want+1, want+1
		got, all, err := r.learned(env.Ctx, st, "", "", 0)
		if err != nil || !all || len(got) != want || want == len(log) || got[0]["vid"] != log[0]["vid"] {
			t.Errorf("%s: read %d of %d changes, all %v, %v", id, len(got), want, all, err)
		}
	}
}

// TestAFactChangedInPlaceHasTwoCards: a fact cited as it was and as it is today has a number and a card for each,
// unless both say the same.
func TestAFactChangedInPlaceHasTwoCards(t *testing.T) {
	fact := func(v string) Fact {
		return Fact{Fact: factview.Fact{ID: "ast_1", Subject: &factview.Entity{ID: "e", Name: "Acme"},
			Property: factview.Property{ID: "p", Label: "seat count", Kind: "data"}, Value: v}}
	}
	c := &cites{}
	got := []int{c.n(fact("40"), "answer"), c.n(fact("40"), "today"), c.n(fact("50"), "today"),
		c.n(fact("50"), "today")}
	if fmt.Sprint(got) != "[1 1 2 2]" || c.list[1].Value != "50" || c.list[1].N != 2 {
		t.Errorf("numbers %v, cards %v", got, c.list)
	}
}

// TestFactsOfASubjectAreNotCutShort: a limit counts the facts of the subject, not those that point at it.
func TestFactsOfASubjectAreNotCutShort(t *testing.T) {
	env, a, _ := asking(t)
	rows, err := env.K.Store().Rows(env.Ctx, knowledge.Entities, store.Query{Where: expr.Eq("name", "Juniper Retail")})
	if err != nil || len(rows) != 1 {
		t.Fatal(rows, err)
	}
	id := store.Str(rows[0], "id")
	plan, err := env.K.AddEntity(env.Ctx, knowledge.NewEntity{ClassID: store.Str(rows[0], "class_id"), Name: "Child"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.K.Store().Insert(env.Ctx, knowledge.Assertions, store.Row{"subject_id": plan, "object_id": id,
		"property_id": env.Schema.ActiveProperties("object")[0].ID, "status": "committed",
		"assertion_status": "asserted", "confidence": 0.9}); err != nil {
		t.Fatal(err)
	}
	out, err := a.factsAsOf(env.Ctx, args{"subject_id": id, "limit": 1.0}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := out.(map[string]any); len(got["items"].([]any)) != 1 || got["total"].(int) < 2 {
		t.Errorf("got %v", got)
	}
}
