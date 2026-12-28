// Tests of the history: walking it page by page shows every row of both logs once.

package rest

import (
	"fmt"
	"testing"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/internal/registry"
)

// history walks the history a page at a time and lists the rows it counts and shows.
func (l client) history(query map[string]string) (rows []string, pages int) {
	l.t.Helper()
	for ; pages < 500; pages++ {
		out := l.obj("GET", "/ui/history", query, nil)
		for _, it := range out["items"].([]any) {
			g := it.(map[string]any)
			for _, e := range g["entries"].([]any) {
				rows = append(rows, fmt.Sprint(g["layer"], e.(map[string]any)["seq"]))
			}
		}
		if out["next_before"] == nil {
			return rows, pages + 1
		}
		query["before"] = out["next_before"].(string)
	}
	l.t.Fatal("the history does not end")
	return nil, 0
}

// TestHistoryShowsEveryRowOnce walks the history of both logs in pages of several sizes.
func TestHistoryShowsEveryRowOnce(t *testing.T) {
	l, id := seats(t)
	for i := range 5 {
		l.state(201, id, fmt.Sprint(i), fmt.Sprintf("2026-02-0%d", i+1), "")
		l.ops(map[string]any{"op": "add_class", "label": fmt.Sprintf("class %d", i)})
	}
	log := l.list("/log", nil)
	for _, limit := range []string{"1", "2", "3", "200"} {
		rows, pages := l.history(map[string]string{"limit": limit})
		seen := map[string]bool{}
		for _, r := range rows {
			l.want(!seen[r], "limit %s: %s twice", limit, r)
			seen[r] = true
		}
		l.want(len(rows) == len(log) && (pages > 3) == (limit != "200"), "limit %s: %d rows of %d in %d pages", limit,
			len(rows), len(log), pages)
	}
	n, _ := l.history(map[string]string{"limit": "1", "layer": "tbox"})
	l.want(len(n) == 7, "tbox rows %v", n)
	for _, bad := range []string{"12", "nope", "YXxifGM"} {
		l.do(422, "GET", "/ui/history", map[string]string{"before": bad}, nil)
	}
}

// TestTiesInTheHistory gives rows of both logs one time, as a clock may.
func TestTiesInTheHistory(t *testing.T) {
	l, _ := seats(t)
	w, at := l.wb(), "2030-01-01T00:00:00.000000+00:00"
	for i := range 3 {
		row := store.Row{"op": map[string]any{"op": "note"}, "author_kind": "human", "author": fmt.Sprint(i),
			"version": "", "created_at": at}
		for tb, layer := range map[*store.Table]string{knowledge.Oplog: "abox", registry.OpLog: "tbox"} {
			r, st := store.Copy(row), w.k.Store()
			if r["layer"] = layer; layer == "tbox" {
				r["version"], st = "9.0.0", w.reg.St
			}
			if _, err := st.Insert(w.ctx, tb, r); err != nil {
				t.Fatal(err)
			}
		}
	}
	rows, err := w.logRows(histQuery{})
	if err != nil {
		t.Fatal(err)
	}
	for i, r := range rows {
		p := placeOf(r)
		rest, err := w.logRows(histQuery{before: &p})
		l.want(err == nil && len(rest) == len(rows)-i-1, "after row %d there are %d of %d", i, len(rest), len(rows))
	}
}
