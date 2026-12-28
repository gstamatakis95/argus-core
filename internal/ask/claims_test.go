// Tests of what a model is told about facts that no source states, or that another source denies.

package ask

import (
	"strings"
	"testing"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/loose"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge/factview"
)

// said is a cited fact about what Globex uses.
func said(n int, value, stance, until string) Citation {
	f := &CitedFact{Subject: &EntityName{ID: "e1", Name: "Globex"}, Value: value, Stance: stance}
	f.Property.ID, f.Property.Label, f.ValidTo = "p1", "relies on", loose.Text(until)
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
	f := factview.Cited{Fact: factview.Fact{ID: "a1", Value: "Slack", AssertionStatus: "asserted",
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
	f := factview.Cited{Fact: factview.Fact{ID: "a1", Value: "Slack", AssertionStatus: "asserted", State: "pending",
		Sentence:   "Globex moved to Slack in May 2026 because calls failed.",
		Violations: []any{"range: chat tool is not a phone system"}},
		Evidence: []factview.Evidence{{Quote: "we moved, calls failed"}}, EvidenceCount: 1}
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
