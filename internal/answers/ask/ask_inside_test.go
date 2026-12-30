// Tests of what a model is told about facts that no source states, or that another source denies.

package ask

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/internal/answers/search"
	"github.com/gstamatakis95/argus-knowledge-base/internal/answers/search/searchtest"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
)

// said is a cited fact about what Globex uses.
func said(n int, value, stance, until string) Citation {
	f := &CitedFact{Subject: &EntityName{ID: "e1", Name: "Globex"}, Value: value, Stance: stance}
	f.Property.ID, f.Property.Label, f.ValidTo = "p1", "relies on", basic.Text(until)
	return Citation{N: n, Kind: kindFact, CitedFact: f}
}

// TestPairs names two sources that contradict each other today, and one that says that what was considered happened.
func TestPairs(t *testing.T) {
	r := &run{tday: isoDay(time.Date(2026, 12, 24, 0, 0, 0, 0, time.UTC)), cites: &cites{list: []Citation{
		said(1, "Slack", "asserted", ""), said(2, "Slack", "negated", ""),
		said(3, "Teams", "asserted", "2026-06-01"), said(4, "Teams", "negated", ""),
		said(5, "Jira", "hypothetical", ""), said(6, "Jira", "negated", ""),
		said(7, "Zoom", "requested", ""), said(8, "Zoom", "asserted", "")}}}
	got := r.pairs()
	if strings.Count(got, "\n") != 2 || !strings.Contains(got, "[1] and [2] contradict") ||
		!strings.Contains(got, "[7] speaks of a possibility or a wish. According to [8]") {
		t.Errorf("%q", got)
	}
}

// TestWhatNoSourceStates marks denials, possibilities and wishes, so that they are not told as facts.
func TestWhatNoSourceStates(t *testing.T) {
	for stance, want := range map[string]string{"negated": "| denied", "hypothetical": "| a plan or a possibility",
		"requested": "| asked for"} {
		if got := factRow(said(1, "Slack", stance, "")); !strings.Contains(got, want) {
			t.Errorf("%s: %q", stance, got)
		}
	}
	if got := factRow(said(1, "Slack", "asserted", "")); strings.Count(got, "|") != 3 {
		t.Errorf("a plain fact has a mark: %q", got)
	}
}

// TestDeniedOnce gives a denied fact that has a sentence no second "not".
func TestDeniedOnce(t *testing.T) {
	c := said(1, "Slack", "negated", "")
	c.sentence, c.Evidence = "Globex does not use Slack.", []Quote{{Quote: "no Slack here"}}
	for _, row := range []string{factRow(c), noteRow(c)} {
		if !strings.Contains(row, c.sentence) || strings.Contains(row, "denied") || strings.Contains(row, "relies on") {
			t.Errorf("%q", row)
		}
	}
}

// TestSpokenDaysOfAPassage writes the days of "last week" under a passage, counted from the day of its source.
func TestSpokenDaysOfAPassage(t *testing.T) {
	c := Citation{N: 1, Kind: kindPassage, Text: "Call", from: "2023-05-03",
		Evidence: []Quote{{Quote: "We moved last week, and a month ago we planned it."}}}
	want := "counted from 3 May 2023: “last week” is 24 Apr 2023 to 30 Apr 2023, “a month ago” is April 2023"
	if got := passageRow(c); !strings.HasSuffix(got, want) {
		t.Errorf("%q", got)
	}
	c.from = ""
	if got := passageRow(c); !strings.HasSuffix(got, ">>>") {
		t.Errorf("without a day: %q", got)
	}
}

// TestPassageOfALongTable names the columns above a passage that starts inside a table, for a model and in the short
// piece that an answer by rules quotes.
func TestPassageOfALongTable(t *testing.T) {
	const head = "| Account | Plan |"
	rows := strings.Repeat("| Acme | Summit |\n", 30) + "\nZulu is no customer."
	hit := map[string]any{"id": "p", "text": rows, "start": 5000, "table_header": head}
	if got := passageRow(passageOf(hit)); !strings.Contains(got, "<<<\n"+head+"\n…\n| Acme | Summit |\n") {
		t.Errorf("%q", got)
	}
	c := &cites{}
	c.passage(hit, []string{"acme"})
	c.passage(hit, []string{"no customer"})
	c.passage(map[string]any{"text": head + "\n" + rows}, []string{"nothing"})
	for i, want := range []string{head, head, ""} {
		if q := c.list[i].Evidence[0]; string(q.Context) != want {
			t.Errorf("piece %d has the columns %q, want %q", i, q.Context, want)
		}
	}
	if q := c.list[0].Evidence[0]; q.Start != 5000 {
		t.Errorf("the piece starts at %d", q.Start)
	}
}

// TestDayOfTheSource tells a start that a source states from the day on which something was only said.
func TestDayOfTheSource(t *testing.T) {
	f := knowledge.Cited{FactView: knowledge.FactView{ID: "a1", Value: "Slack", AssertionStatus: "asserted",
		ValidFrom: "2026-06-10"}}
	if got := factRow(cite(f, 1, "")); !strings.Contains(got, "held from 10 Jun 2026 and still holds") {
		t.Errorf("a start that the source states: %q", got)
	}
	f.TimeSaid = "last week"
	if got := factRow(cite(f, 1, "")); !strings.Contains(got, "held from 10 Jun 2026 (told as “last week”)") {
		t.Errorf("a start counted from the source: %q", got)
	}
	f.SourceDay = true
	if got := factRow(cite(f, 1, "")); strings.Contains(got, "held from") ||
		!strings.Contains(got, "said on 10 Jun 2026, no source says since when, and still holds") {
		t.Errorf("the day of the source: %q", got)
	}
}

// TestNotesUnderPassages puts a fact whose only source is a passage shown under that passage, and lists the others.
func TestNotesUnderPassages(t *testing.T) {
	quote := func(doc, text string) Quote { return Quote{DocID: doc, Quote: text} }
	from := func(n int, value, review, until string, quotes ...Quote) Citation {
		c := said(n, value, "asserted", until)
		c.Review, c.Evidence, c.EvidenceCount, c.ValidFrom = review, quotes, len(quotes), "2026-05-01"
		return c
	}
	here, there := quote("d1", "we use Slack"), quote("d2", "Slack it is")
	passage := func(n int, doc, text string) Citation {
		return Citation{N: n, Kind: kindPassage, Text: "Call", Evidence: []Quote{quote(doc, text)}}
	}
	e := &evidence{r: &run{cites: &cites{list: []Citation{from(1, "read here", "UNREVIEWED", "", here),
		from(2, "read there too", "UNREVIEWED", "", here, there), from(3, "accepted", "ACCEPTED", "", here),
		from(4, "ended", "UNREVIEWED", "2026-06-01", here), from(5, "without a quote", "UNREVIEWED", ""),
		passage(6, "d1", "Globex: we use Slack and like it"), passage(7, "d3", "Globex: we use Slack")}}}}
	got := e.told()
	note := "[1] read from it: “we use Slack” as Globex | relies on | read here | from 1 May 2026"
	last := -1
	for _, want := range []string{"[6] passage", note, "[7] passage", "[2] Globex", "[3] Globex", "[4] Globex",
		"[5] Globex"} {
		at := strings.Index(got, want)
		if at <= last {
			t.Errorf("%q is at %d, after %d in\n%s", want, at, last, got)
		}
		last = at
	}
}

// TestSentenceOfAFact gives the model the sentence of a fact, and does not call a fact uncertain whose ends are only of
// other kinds than its property was made for.
func TestSentenceOfAFact(t *testing.T) {
	f := knowledge.Cited{FactView: knowledge.FactView{ID: "a1", Value: "Slack", AssertionStatus: "asserted",
		State:      "pending",
		Sentence:   "Globex moved to Slack in May 2026 because calls failed.",
		Violations: []any{"range: chat tool is not a phone system"}},
		Evidence: []knowledge.EvidenceView{{Quote: "we moved, calls failed"}}, EvidenceCount: 1}
	for _, row := range []string{factRow(cite(f, 1, "")), noteRow(cite(f, 1, ""))} {
		if !strings.Contains(row, f.Sentence) || strings.Contains(row, "held for review") {
			t.Errorf("%q", row)
		}
	}
	f.Violations = append(f.Violations, "datatype: expected date, got string")
	if row := factRow(cite(f, 1, "")); !strings.Contains(row, "held for review") {
		t.Errorf("a wrong value: %q", row)
	}
}

// Tests that an answer says no more than the facts do: a yes only to what was asked, a window that begins and ends
// where the question says, the newest changes first, and a card of its own for each state of a fact.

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
	r.u.Entities = []knowledge.EntityView{{ID: basic.String(first["subject_id"])}}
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
	subject, property := basic.String(first["subject_id"]), basic.String(first["property_id"])
	for id, r := range map[string]*run{
		subject:  {a: a, u: &understood{Entities: []knowledge.EntityView{{ID: subject}}}},
		property: {a: a, u: &understood{}, pids: map[string]bool{property: true}},
	} {
		want := 0
		for _, v := range log {
			d := store.Map(v, "data")
			if slices.Contains([]string{basic.String(d["subject_id"]), basic.String(d["object_id"]),
				basic.String(d["property_id"])}, id) {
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
		return Fact{FactView: knowledge.FactView{ID: "ast_1", Subject: &knowledge.EntityView{ID: "e", Name: "Acme"},
			Property: knowledge.PropertyView{ID: "p", Label: "seat count", Kind: "data"}, Value: v}}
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

// Which entity a name in a question means.

// TestAnExactNameWins picks the entity called as the question says, before others that only share its words.
func TestAnExactNameWins(t *testing.T) {
	lx := &lexicon{ents: map[string]knowledge.EntityView{"a": {Name: "Melanie"}, "b": {Name: "Melanie's"},
		"c": {Name: "Mel"}, "d": {Name: "melanie"}}}
	for _, c := range []struct{ ids, want []string }{
		{[]string{"b", "a", "c"}, []string{"a"}},
		{[]string{"a", "d"}, []string{"a", "d"}},
		{[]string{"b", "c"}, []string{"b", "c"}},
	} {
		if got := lx.called(c.ids, "melanie"); !slices.Equal(got, c.want) {
			t.Errorf("of %v: %v, want %v", c.ids, got, c.want)
		}
	}
	lx.ents["family"] = knowledge.EntityView{Name: "Ann's family"}
	lx.ents["trip"] = knowledge.EntityView{Name: "Ann's family trip"}
	name := strings.Join(key("Ann's family"), " ")
	if got := lx.called([]string{"trip", "family"}, name); !slices.Equal(got, []string{"family"}) {
		t.Errorf("another name of the trip counts as much as the family's own: %v", got)
	}
}

// TestOneNameForSeveral asks back only when the names differ, because a choice between equal names says nothing.
func TestOneNameForSeveral(t *testing.T) {
	twins := []knowledge.EntityView{{ID: "a", Name: "Ann's family"}, {ID: "b", Name: "Ann's Family"}}
	u := &understood{}
	u.several("Ann's family", twins)
	if len(u.Ambiguous) != 0 || len(u.Entities) != 2 || len(u.Notes) != 1 {
		t.Errorf("twins: %+v", u)
	}
	u = &understood{}
	u.several("Ann", []knowledge.EntityView{{ID: "a", Name: "Ann Lee"}, {ID: "b", Name: "Ann Moe"}})
	if len(u.Ambiguous) != 1 || len(u.Entities) != 0 {
		t.Errorf("two people: %+v", u)
	}
}
