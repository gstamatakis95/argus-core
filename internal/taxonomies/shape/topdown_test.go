// Tests of drafting from the top down, with a stand-in that answers as a model could, also wrongly.

package shape

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
)

// reader is a stand-in for a model. It knows the broad and the narrow topic of a text by its words, and stops after
// some calls when that is set.
type reader struct {
	calls, stop int
	asked       []string
}

// readerKinds are the words of the texts of kinds, with what they are about.
var readerKinds = [][3]string{{"refund", "Payments", "Refunds"}, {"invoice", "Payments", "Invoices"},
	{"courier", "Parcels", "Delivery"}, {"customs", "Parcels", "Customs"}, {"tulip", "Garden", "Tulips"},
	{"password", "", ""}}

// Ask answers both prompts. A level takes one subject at a time, so that the rest needs another call.
func (r *reader) Ask(_ context.Context, prompt string, in any, _ map[string]any, out any) error {
	r.calls++
	r.asked = append(r.asked, prompt)
	if r.stop > 0 && r.calls > r.stop {
		return fmt.Errorf("%w: enough", ErrModel)
	}
	var q struct {
		Above     []string
		Documents []struct{ Text string }
		Topics    []struct {
			N     int
			Topic string
		}
	}
	raw, err := json.Marshal(in)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(raw, &q); err != nil {
		return err
	}
	answer := map[string]any{}
	if prompt == "taxonomies/topics" {
		ds := []map[string]any{{"n": 99, "topic": "Not there"}, {"n": -1, "topic": "Not there"}}
		for n, d := range q.Documents {
			for _, k := range readerKinds {
				if strings.Contains(d.Text, k[0]) {
					ds = append(ds, map[string]any{"n": n, "topic": k[min(len(q.Above), 1)+1]})
				}
			}
		}
		answer["documents"] = ds
	} else {
		first := map[string]any{"label": q.Topics[0].Topic, "definition": " One. ", "other_names": []string{},
			"topics": []int{q.Topics[0].N, 77, -2}}
		answer["subjects"] = []any{first, map[string]any{"label": " ", "topics": []int{1}}}
	}
	if raw, err = json.Marshal(answer); err != nil {
		return err
	}
	return json.Unmarshal(raw, out)
}

// outlined is a tree as text, with the number of texts of each subject.
func outlined(ns []*Node) string {
	var out []string
	for _, n := range ns {
		s := fmt.Sprintf("%s %d", n.Label, len(n.Texts))
		if len(n.Under) > 0 {
			s += " (" + outlined(n.Under) + ")"
		}
		out = append(out, s)
	}
	slices.Sort(out)
	return strings.Join(out, ", ")
}

// TestTopDown reads all of the texts, then a part of them, and with a model that stops.
func TestTopDown(t *testing.T) {
	c, _ := kinds(t)
	way := standardTopDown
	way.Batch, way.Dense = 7, 10
	draft := func(w TopDown, r *reader) (string, error) {
		w.ask = r
		top, err := w.Build(t.Context(), c, Plan{Depth: 2})
		return outlined(top), err
	}
	whole := "Garden 10, Parcels 20 (Customs 10, Delivery 10), Payments 20 (Invoices 10, Refunds 10)"
	if got, err := draft(way, &reader{}); got != whole || err != nil {
		t.Errorf("the tree is %s, %v", got, err)
	}
	part := way
	part.Sample = 30
	if got, err := draft(part, &reader{}); err != nil || got != "Garden 5, Parcels 10 (Customs 5, Delivery 5), "+
		"Payments 10 (Invoices 5, Refunds 5)" && got != "Parcels 10, Payments 10" {
		t.Errorf("the tree of a sample is %s, %v", got, err)
	}
	if got, err := draft(way, &reader{stop: 13}); !errors.Is(err, ErrModel) ||
		got != "Garden 10, Parcels 20, Payments 20" {
		t.Errorf("a model that stopped after the first level leaves %s, %v", got, err)
	}
	plain, err := standardGroups.Build(t.Context(), c, Plan{Depth: 2})
	if err != nil {
		t.Fatal(err)
	}
	if got, err := draft(way, &reader{stop: 3}); !errors.Is(err, ErrModel) || got != outlined(plain) {
		t.Errorf("a model that stopped at once leaves %s, %v", got, err)
	}
	if top, err := way.Build(t.Context(), c, Plan{Depth: 2}); err != nil || outlined(top) != outlined(plain) {
		t.Errorf("without a model the tree is %s, %v", outlined(top), err)
	}
}
