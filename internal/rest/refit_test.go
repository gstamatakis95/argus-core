// Tests of what a change says about the facts it breaks: an edit of the ontology, its undo, and merged entities.

package rest

import (
	"testing"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
)

// agentSays writes a fact as the agents do, and returns its id.
func (l client) agentSays(id, property, value string) string {
	l.t.Helper()
	w := l.wb()
	fid, err := w.k.WriteFact(w.ctx, knowledge.FactIn{SubjectID: id, PropertyID: property, Value: value,
		Origin: "agent", Confidence: 0.9}, knowledge.WriteStats{})
	l.want(err == nil && fid != "", "write: %v", err)
	return fid
}

// status is the state of a fact.
func (l client) status(id string) string {
	l.t.Helper()
	w := l.wb()
	row, err := w.k.Store().Get(w.ctx, knowledge.Assertions, id)
	l.want(err == nil, "fact: %v", err)
	return store.Str(row, "status")
}

// counts compares what an answer says about the facts that fit differently now.
func (l client) counts(answer map[string]any, held, released, confirmed, disagree float64) {
	l.t.Helper()
	got, _ := answer["revalidation"].(map[string]any)
	l.want(got["held"] == held && got["released"] == released && got["confirmed"] == confirmed &&
		got["disagree"] == disagree, "got %v, want held %v, released %v, confirmed %v, disagree %v", got, held,
		released, confirmed, disagree)
}

// TestAnEditSaysWhatItBreaks gives a property another class while an agent and a person have used it, takes that back,
// and lets a property hold one value where an entity has two.
func TestAnEditSaysWhatItBreaks(t *testing.T) {
	l, acme := seats(t)
	l.ops(map[string]any{"op": "add_class", "id": "cls_site", "label": "site"},
		map[string]any{"op": "add_property", "id": "prp_colour", "label": "colour", "domain": "cls_account",
			"range": "string", "kind": "data", "cardinality": "many"})
	red, blue := l.agentSays(acme, "prp_colour", "red"), l.agentSays(acme, "prp_colour", "blue")
	l.says(acme, "prp_colour", "green")
	moved := l.ops(map[string]any{"op": "set_domain_range", "target": "prp_colour", "domain": "cls_site",
		"range": "string", "kind": "data"})
	l.counts(moved, 2, 0, 1, 0)
	l.want(l.status(red) == "pending" && l.status(blue) == "pending", "the agent's facts do not wait")
	open := l.list("/review/items", map[string]string{"kind": "violation"})
	l.want(len(open) == 1, "one question for one property, not %v", open)
	l.revert(moved["changeset_id"])
	l.want(l.status(red) == "committed" && l.status(blue) == "committed", "the undo does not release the facts")
	open = l.list("/review/items", map[string]string{"kind": "violation"})
	l.want(len(open) == 0, "still asked about: %v", open)
	l.counts(l.ops(map[string]any{"op": "set_cardinality", "target": "prp_colour", "cardinality": "one"}), 0, 0, 0, 1)
	l.counts(l.ops(map[string]any{"op": "rename", "target": "cls_site", "label": "place"},
		map[string]any{"op": "set_parent", "target": "cls_site", "parent": "cls_account"}), 0, 0, 0, 0)
}

// TestAMergeSaysWhatItBreaks merges entities with other values and of another class, and takes a merge back.
func TestAMergeSaysWhatItBreaks(t *testing.T) {
	l, acme := seats(t)
	twin := l.entity("Acme Corporation")
	l.agentSays(acme, "prp_seats", "10")
	l.agentSays(twin, "prp_seats", "20")
	joined := map[string]any{"target": acme, "sources": []any{twin}}
	l.counts(l.obj("POST", "/ui/entities/merge", nil, joined), 0, 0, 0, 1)
	l.ops(map[string]any{"op": "add_class", "id": "cls_site", "label": "site"})
	other := l.entity("Hall 5")
	hall := l.agentSays(other, "prp_seats", "30")
	l.do(200, "POST", "/ui/entities/retype", nil, map[string]any{"ids": []any{other}, "class_id": "cls_site"})
	l.want(l.status(hall) == "pending", "a retyped entity keeps a fact that does not fit")
	third := l.entity("Hall Five")
	out := l.obj("POST", "/ui/entities/merge", nil, map[string]any{"target": third, "sources": []any{other}})
	l.counts(out, 0, 1, 0, 0)
}
