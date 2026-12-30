// Tests of what a model is told about facts that no source states, or that another source denies.

package ask

import (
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
