// Tests of what a model is told about facts that no source states, or that another source denies.

package ask

import (
	"strings"
	"testing"
	"time"

	"github.com/gstamatakis95/argus-core/internal/kit/loose"
	"github.com/gstamatakis95/argus-core/internal/knowledge/factview"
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

// TestDayOfTheSource tells a start that a source states from the day on which something was only said.
func TestDayOfTheSource(t *testing.T) {
	f := factview.Cited{Fact: factview.Fact{ID: "a1", Value: "Slack", AssertionStatus: "asserted",
		ValidFrom: "2026-06-10"}}
	if got := factRow(cite(f, 1, "")); !strings.Contains(got, "held from 10 Jun 2026 and still holds") {
		t.Errorf("a start that the source states: %q", got)
	}
	f.SourceDay = true
	if got := factRow(cite(f, 1, "")); strings.Contains(got, "held from") ||
		!strings.Contains(got, "said on 10 Jun 2026, no source says since when, and still holds") {
		t.Errorf("the day of the source: %q", got)
	}
}

// TestSaidOnce leaves out a fact whose only source is a passage that the model reads anyway.
func TestSaidOnce(t *testing.T) {
	quote := func(doc, text string) Quote { return Quote{DocID: doc, Quote: text} }
	from := func(n int, value, review, until string, quotes ...Quote) Citation {
		c := said(n, value, "asserted", until)
		c.Review, c.Evidence, c.EvidenceCount = review, quotes, len(quotes)
		return c
	}
	here, there := quote("d1", "we use Slack"), quote("d2", "Slack it is")
	passage := Citation{N: 6, Kind: kindPassage, Text: "Call",
		Evidence: []Quote{quote("d1", "Globex: we use Slack and like it")}}
	e := &evidence{r: &run{cites: &cites{list: []Citation{from(1, "read here", "UNREVIEWED", "", here),
		from(2, "read there too", "UNREVIEWED", "", here, there), from(3, "accepted", "ACCEPTED", "", here),
		from(4, "ended", "UNREVIEWED", "2026-06-01", here), from(5, "without a quote", "UNREVIEWED", ""), passage}}}}
	got := e.told()
	for value, want := range map[string]bool{"read here": false, "read there too": true, "accepted": true,
		"ended": true, "without a quote": true, "we use Slack and like it": true} {
		if strings.Contains(got, value) != want {
			t.Errorf("%s: want %v in\n%s", value, want, got)
		}
	}
}
