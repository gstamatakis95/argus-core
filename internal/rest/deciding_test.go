// Tests that what is being decided is not shown as decided, and is not lost from the lists of what is open.

package rest

import (
	"context"
	"testing"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/review"
)

// TestDecidingIsOpen puts an item, a suggestion and two proposals in the state between open and decided.
func TestDecidingIsOpen(t *testing.T) {
	l := loaded(t)
	l.team()
	ctx := context.Background()
	rv, err := l.d.ReviewIn(ctx)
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
	item := put(review.Items, store.Row{"kind": "audit", "target_id": fact, "status": "deciding",
		"priority": 1000.0, "payload": map[string]any{}})
	put(review.Suggestions, store.Row{"kind": "answer", "status": "deciding", "agent": "a",
		"payload": map[string]any{"question": "q"}, "why": "w", "times": 1})
	var props []string
	for _, s := range []string{"deciding", review.StateOpen, "declined"} {
		props = append(props, put(review.Proposals, store.Row{"title": s, "ops": []any{}, "status": s,
			"author": "Ann", "votes": map[string]any{}}))
	}
	rows := l.list("/review/items", nil)
	l.want(rows[0]["id"] == item && rows[0]["status"] == review.StateOpen, "items %v", rows[0])
	first := l.obj("GET", "/ui/queue", nil, nil)["items"].([]any)[0].(map[string]any)
	l.want(first["id"] == item, "queue %v", first)
	says := l.obj("GET", "/review/suggestions", map[string]string{"state": ""}, nil)
	one := says["items"].([]any)[0].(map[string]any)
	counts := says["counts"].(map[string]any)
	l.want(one["status"] == review.StateOpen && counts[review.StateOpen] == 1.0 && counts["deciding"] == nil,
		"suggestions %v", says)
	open := l.list("/ui/team/proposals", map[string]string{"status": review.StateOpen})
	l.want(len(open) == 2 && open[0]["id"] == props[1] && open[1]["id"] == props[0] &&
		open[1]["status"] == review.StateOpen,
		"proposals %v", open)
	shown := l.obj("GET", "/ui/team/proposals/"+props[0], nil, nil)
	l.want(shown["status"] == review.StateOpen && shown["moved_on"] != nil, "proposal %v", shown)
	l.do(200, "POST", "/ui/facts/"+fact+"/edit", nil, map[string]any{"edit": map[string]any{}, "reviewer": "Ann"})
	left, err := st.Count(ctx, review.Items, expr.And(expr.Eq("id", item), review.InState(review.StateOpen)))
	l.want(err == nil && left == 0, "the item of an edited fact is still open: %v", err)
}
