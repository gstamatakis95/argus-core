// Tests that what is being decided is not shown as decided, and is not lost from the lists of what is open.

package rest

import (
	"context"
	"testing"

	"github.com/gstamatakis95/argus-core/internal/kit/expr"
	"github.com/gstamatakis95/argus-core/internal/kit/store"
	"github.com/gstamatakis95/argus-core/internal/review"
)

// TestDecidingIsOpen puts an item, a suggestion and two proposals in the state between open and decided.
func TestDecidingIsOpen(t *testing.T) {
	l := loaded(t)
	l.team()
	ctx := context.Background()
	rv, err := l.d.R(ctx)
	if err != nil {
		t.Fatal(err)
	}
	st := rv.Store()
	put := func(table *store.Table, row store.Row) string {
		id, err := st.Insert(ctx, table, row)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	fact := l.obj("GET", "/ui/facts", nil, nil)["items"].([]any)[0].(map[string]any)["id"].(string)
	item := put(review.Items, store.Row{"kind": "audit", "target_id": fact, "status": stateDeciding,
		"priority": 1000.0, "payload": map[string]any{}})
	put(review.Suggestions, store.Row{"kind": "answer", "status": stateDeciding, "agent": "a",
		"payload": map[string]any{"question": "q"}, "why": "w", "times": 1})
	var props []string
	for _, s := range []string{stateDeciding, stateOpen, "declined"} {
		props = append(props, put(review.Proposals, store.Row{"title": s, "ops": []any{}, "status": s,
			"author": "Ann", "votes": map[string]any{}}))
	}
	rows := l.list("/review/items", nil)
	l.want(rows[0]["id"] == item && rows[0]["status"] == stateOpen, "items %v", rows[0])
	first := l.obj("GET", "/ui/queue", nil, nil)["items"].([]any)[0].(map[string]any)
	l.want(first["id"] == item, "queue %v", first)
	says := l.obj("GET", "/review/suggestions", map[string]string{"state": ""}, nil)
	one := says["items"].([]any)[0].(map[string]any)
	counts := says["counts"].(map[string]any)
	l.want(one["status"] == stateOpen && counts[stateOpen] == 1.0 && counts[stateDeciding] == nil,
		"suggestions %v", says)
	open := l.list("/ui/team/proposals", map[string]string{"status": stateOpen})
	l.want(len(open) == 2 && open[0]["id"] == props[1] && open[1]["id"] == props[0] && open[1]["status"] == stateOpen,
		"proposals %v", open)
	shown := l.obj("GET", "/ui/team/proposals/"+props[0], nil, nil)
	l.want(shown["status"] == stateOpen && shown["moved_on"] != nil, "proposal %v", shown)
	l.do(200, "POST", "/ui/facts/"+fact+"/edit", nil, map[string]any{"edit": map[string]any{}, "reviewer": "Ann"})
	left, err := st.Count(ctx, review.Items, expr.And(expr.Eq("id", item), inState(stateOpen)))
	l.want(err == nil && left == 0, "the item of an edited fact is still open: %v", err)
}
