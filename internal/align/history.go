// What people decided on one class or property over time, read from the versions of its rows. What the matcher did is
// left out: it replaces its suggestions on every run.

package align

import (
	"context"
	"slices"
	"strings"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
)

// Event is one decision of the past. Action is accepted, relation (the match stayed and how close it is changed), note,
// rejected, no_match or taken_back.
type Event struct {
	At       string `json:"at"`
	By       string `json:"by"`
	Action   string `json:"action"`
	Vocab    string `json:"vocab"`
	Term     string `json:"term"`
	Label    string `json:"label"`
	Relation string `json:"relation"`
	Note     string `json:"note"`
}

// maxEvents is the most decisions a history lists.
const maxEvents = 100

// History returns the decisions on an element, newest first, those in one vocabulary when vocab names it.
func (a *Aligner) History(ctx context.Context, elementID, vocab string) ([]Event, error) {
	reg, err := Vocabularies()
	if err != nil {
		return nil, err
	}
	where := expr.InField("data", "element_id", elementID)
	byRow, mark := map[string][]store.Row{}, store.Mark{}
	for {
		const size = 2000
		vs, err := a.St.Range(ctx, store.Window{Kind: alignments.Name, Where: where, After: mark, Limit: size})
		if err != nil {
			return nil, err
		}
		for _, v := range vs {
			byRow[store.Str(v, "id")] = append(byRow[store.Str(v, "id")], v)
		}
		if len(vs) < size {
			break
		}
		mark = store.MarkOf(vs[len(vs)-1])
	}
	out := []Event{}
	for _, vs := range byRow {
		for _, e := range rowEvents(vs) {
			if vocab != "" && e.Vocab != vocab {
				continue
			}
			if t := reg.Find(e.Term); t != nil {
				e.Label = t.Label
			}
			out = append(out, e)
		}
	}
	slices.SortFunc(out, func(x, y Event) int {
		if c := strings.Compare(y.At, x.At); c != 0 {
			return c
		}
		return strings.Compare(x.Action+x.Term, y.Action+y.Term)
	})
	return out[:min(len(out), maxEvents)], nil
}

// rowEvents are the decisions in the versions of one row, oldest first.
func rowEvents(vs []store.Row) []Event {
	var out []Event
	was := map[string]any{"status": "suggested"}
	for _, v := range vs {
		now := store.Map(v, "data")
		if act := actionOf(was, now); act != "" {
			out = append(out, eventOf(act, store.Str(v, "tx_from"), store.Str(v, "author"), now))
		}
		was = now
	}
	last := vs[len(vs)-1]
	if gone := store.Str(last, "tx_to"); gone != "" && store.Str(was, "status") != "suggested" {
		out = append(out, eventOf("taken_back", gone, "", was))
	}
	return out
}

// actionOf says what a person did between two versions of a row, empty when nothing.
func actionOf(was, now map[string]any) string {
	before, after := store.Str(was, "status"), store.Str(now, "status")
	switch {
	case before != after && after == "suggested":
		return "taken_back"
	case before != after:
		return after
	case after == "suggested":
		return ""
	case store.Str(was, "relation") != store.Str(now, "relation"):
		return "relation"
	case store.Str(was, "note") != store.Str(now, "note"):
		return "note"
	}
	return ""
}

// eventOf makes the event of a row's data.
func eventOf(action, at, by string, data map[string]any) Event {
	e := Event{At: at, By: by, Action: action, Vocab: store.Str(data, "vocab"), Term: store.Str(data, "term"),
		Relation: store.Str(data, "relation"), Note: store.Str(data, "note")}
	if e.Term == noTerm {
		e.Term = ""
	}
	return e
}
