// Tests of what a model is told about facts that no source states, or that another source denies.

package ask

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/internal/answers/search"
	"github.com/gstamatakis95/argus-knowledge-base/internal/answers/search/searchtest"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
)

// said is a cited fact about what Globex uses.
func said(n int, value, stance, until string) Citation {
	f := &CitedFact{Subject: &EntityName{ID: "e1", Name: "Globex"}, Value: value, Stance: stance}
	f.Property.ID, f.Property.Label, f.ValidTo = "p1", "relies on", basic.Text(until)
	return Citation{N: n, Kind: kindFact, CitedFact: f}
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

// TestARangeHoldsAllOfIt: a fact that began in the last month of a range is part of the answer.
func TestARangeHoldsAllOfIt(t *testing.T) {
	_, _, ask := asking(t)
	if got := ask("Which plan is Juniper Retail on between March and May?").Answer; !strings.Contains(got, "Summit") {
		t.Errorf("Summit holds since 2 May: %s", got)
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

// Which entity a name in a question means.

// TestAnUnknownNameIsNotReadAsAnother asks about names that are not on record, and about short, long and misspelt
// forms of names that are.
func TestAnUnknownNameIsNotReadAsAnother(t *testing.T) {
	_, _, ask := asking(t)
	for _, c := range []struct{ q, status, says string }{
		{"How many seats does Zebra Retail have?", statusNone, "called “Zebra Retail”"},
		{"how many seats does zebra retail have", statusNone, "called “zebra retail”"},
		{"How many seats does Juniper Foods have?", statusNone, "called “Juniper Foods”"},
		{"Who opened the ticket TCK-9004?", statusNone, "called “TCK-9004”"},
		{"What about Zebra Foods?", statusNone, "called “Zebra Foods”"},
		{"Is there an account called Zebra?", statusNone, "called “Zebra”"},
		{"What changed about Zebra Foods this month?", statusNone, "called “Zebra Foods”"},
		{"Which plan is Juniper Retail on and does it use Zebra Cloud?", statusPartial, "**Juniper Retail**"},
		{"how many seats does globex have?", statusNone, "called “globex”"},
		{"what is globex's plan?", statusNone, "called “globex”"},
		{"who is the owner of apollo 11?", statusNone, "called “apollo 11”"},
		{"what changed for globex in June?", statusNone, "called “globex”"},
		{"does globex use bulk export", statusPartial, "**Bulk Export**"},
		{"which plan is globex on", statusPartial, "**4** plans"},
		{"how many big accounts do we have", statusPartial, "**8** accounts"},
		{"how many seats do clients have", statusAnswered, "**8** facts"},
		{"does anyone use bulk export", statusAnswered, "**Bulk Export**"},
		{"what is the seat count of each account", statusAnswered, "**8** accounts"},
		{"which account has the most seats", statusAnswered, "**Brightwater Energy** comes first"},
		{"top 5 accounts by seats", statusAnswered, "And 3 more"},
		{"Which accounts do not use bulk export?", statusPartial, "**Bulk Export**"},
		{"has juniper retail renewed", statusPartial, "**Juniper Retail**"},
		{"Which accounts subscribed to Summit in July 2026?", statusPartial, "in July 2026"},
		{"What is the seat count of Juniper Retail?", statusAnswered, "**112**"},
		{"Who uses Live Dashboards?", statusAnswered, "**Live Dashboards**"},
		{"Tell me about Juniper Retail", statusAnswered, "**Juniper Retail**"},
		{"How many seats does Juniper have?", statusAmbiguous, "“Juniper” could be 2 things"},
		{"our partner juniper seats", statusAmbiguous, "“juniper” could be 2 things"},
		{"How many seats does Brightwater have?", statusAnswered, "**849**"},
		{"How many seats does Junipr Retail Group Inc have?", statusAnswered, "**112**"},
		{"Which Plan Is Dr Juniper Retail On?", statusAnswered, "**Summit**"},
		{"List the accounts. Name each one.", statusAnswered, "**8** accounts"},
		{"Which accounts have more than 500 seats?", statusAnswered, "**690**"},
	} {
		if out := ask(c.q); out.Status != c.status || !strings.Contains(out.Answer, c.says) {
			t.Errorf("%s: %s %q %q", c.q, out.Status, out.Answer, out.Notes)
		}
	}
}

// TestWordsThatAreNotUsed: a word of the schema that the answer does not go by is told, one that it goes by is not.
func TestWordsThatAreNotUsed(t *testing.T) {
	env, a, _ := asking(t)
	lx, err := newLexicon(env.Ctx, a.B.Explorer())
	if err != nil {
		t.Fatal(err)
	}
	for q, want := range map[string]string{
		"How many open tickets are there?":       "open",
		"Who owns the most tickets?":             "",
		"Which tickets were opened by accounts?": "",
		"Which accounts have more than 5 seats?": "",
	} {
		var got []string
		for _, w := range lx.understand(q, nil, nil, nil).strange {
			got = append(got, w.raw)
		}
		if strings.Join(got, " ") != want {
			t.Errorf("%s: %q, want %q", q, got, want)
		}
	}
}

// TestDatesInValues reads the ways a value gives a date. One without a year may be in any.
func TestDatesInValues(t *testing.T) {
	today := date(2026, 12, 17)
	for text, want := range map[string]string{
		"2027-01-03": "2027-01-03 2027-01-04", "2027-01-03T10:00:00Z": "2027-01-03 2027-01-04",
		"Nov. 16, 2022": "2022-11-16 2022-11-17", "September 2026": "2026-09-01 2026-10-01",
		"2028": "2028-01-01 2029-01-01", "no earlier than 2025": "2025-01-01 2026-01-01",
		"Sept. 3": "0001-01-01 9999-01-01", "lunar South Pole": "",
		"a contract of $2.9 billion that NASA gave SpaceX in 2021": "",
	} {
		got := ""
		if d := dateIn(text, today); d != nil {
			got = isoDay(d.Start) + " " + isoDay(d.End)
		}
		if got != want {
			t.Errorf("%s: %q, want %q", text, got, want)
		}
	}
}

// TestSizes reads how large a value is, with its unit, whatever way it is written.
func TestSizes(t *testing.T) {
	r := &run{today: date(2026, 12, 17)}
	for text, want := range map[string]string{"$2.89 billion": "2890000000 USD", "1,200 euros": "1200 EUR",
		"75k":                  "75000 ",
		"approximately 10-day": "864000 time", "3 days and 4 hours": "273600 time",
		"1.4 million miles": "1400000 miles",
		"nothing":           "no", "12 seats": "12 seats", "5 m": "5 m", "£3m": "3000000 GBP"} {
		size, unit, ok := r.sizeOf(&standing{}, text)
		got := fmt.Sprintf("%.0f %s", size, unit)
		if !ok {
			got = "no"
		}
		if got != want {
			t.Errorf("%s is %q, want %q", text, got, want)
		}
	}
	early, _, _ := r.sizeOf(&standing{dates: true}, "no earlier than 2025")
	late, _, _ := r.sizeOf(&standing{dates: true}, "Nov. 16, 2026")
	if _, _, ok := r.sizeOf(&standing{dates: true}, "soon"); ok || early == 0 || early >= late {
		t.Errorf("dates are %v and %v", early, late)
	}
}

// TestALabelOfSeveral writes the label of a class for one thing and for more.
func TestALabelOfSeveral(t *testing.T) {
	for label, more := range map[string]string{"company": "companies", "day": "days", "launch": "launches",
		"class": "classes", "account": "accounts"} {
		if one, got := severalOf(label, 1), severalOf(label, 6); one != label || got != more {
			t.Errorf("%s: %q and %q", label, one, got)
		}
	}
}
