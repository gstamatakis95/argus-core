// A test that the reads of a screen ask the database as often for many facts as for a few.

package rest

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
)

// counting is a database that counts its selects.
type counting struct {
	db.DB
	n *atomic.Int64
}

// countingTx is a transaction of it.
type countingTx struct {
	db.Tx
	n *atomic.Int64
}

// InTx runs a transaction that counts.
func (c counting) InTx(ctx context.Context, s scope.Scope, fn func(context.Context, db.Tx) error) error {
	return c.DB.InTx(ctx, s, func(ctx context.Context, tx db.Tx) error { return fn(ctx, countingTx{tx, c.n}) })
}

// Select counts one more.
func (c countingTx) Select(ctx context.Context, t *db.Table, q db.Query) ([]db.Row, error) {
	c.n.Add(1)
	return c.Tx.Select(ctx, t, q)
}

// TestSelectsDoNotGrowWithTheFacts reads an entity with 5 facts and one with 40, in every way there is.
func TestSelectsDoNotGrowWithTheFacts(t *testing.T) {
	var selects atomic.Int64
	layered(t, func(d db.DB) db.DB { return counting{d, &selects} })
	took := map[string][]int64{}
	for _, n := range []int{5, 40} {
		l, id := seats(t)
		l.ops(map[string]any{"op": "add_property", "id": "prp_tag", "label": "tagged", "domain": "cls_account",
			"range": "string", "kind": "data", "cardinality": "many"})
		for i := range n {
			l.do(201, "POST", "/ui/facts", nil, map[string]any{"subject_id": id, "property_id": "prp_tag",
				"value": fmt.Sprint("v", i)})
		}
		for _, p := range []string{"/entities/ID", "/temporal/timeline/ID", "/ui/entities/ID",
			"/ui/facts"} {
			was := selects.Load()
			l.do(200, "GET", strings.Replace(p, "ID", id, 1), nil, nil)
			took[p] = append(took[p], selects.Load()-was)
		}
	}
	for p, n := range took {
		if n[1] > n[0]+5 {
			t.Errorf("%s takes %d selects with 5 facts and %d with 40", p, n[0], n[1])
		}
	}
}

// TestRowsComeInPages reads facts and entities a page at a time, however many are asked for.
func TestRowsComeInPages(t *testing.T) {
	l, id := seats(t)
	for i := range 3 {
		l.state(201, id, fmt.Sprint(i), fmt.Sprintf("202%d-01-01", i), "")
		l.entity(fmt.Sprint("More ", i))
	}
	for path, all := range map[string]int{"/ui/facts": 3, "/ui/entities": 4} {
		seen := map[string]bool{}
		for offset := range all {
			rows := l.items(path, map[string]string{"offset": fmt.Sprint(offset), "limit": "1", "state": "all"})
			l.want(len(rows) == 1, "%s answers %d rows at %d", path, len(rows), offset)
			seen[rows[0]["id"].(string)] = true
		}
		l.want(len(seen) == all, "%s shows %d of %d", path, len(seen), all)
		n := len(l.items(path, map[string]string{"limit": "100000", "state": "all"}))
		l.want(n == all, "%s answers %d of %d", path, n, all)
	}
}
