// Discovery against the Python reference and on small cases.

package extraction

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/gstamatakis95/argus-core/internal/kit/expr"
	"github.com/gstamatakis95/argus-core/internal/kit/store"
	"github.com/gstamatakis95/argus-core/internal/registry"
)

// TestHeuristicDiscoveryMatchesPython runs discovery over the training split and compares the change set.
func TestHeuristicDiscoveryMatchesPython(t *testing.T) {
	fx, docs := loadFixture(t)
	reg := openRegistry(t)
	ctx := context.Background()
	res, err := NewDiscovery(docs, reg, nil, NewHeuristic(), DefaultParams()).Run(ctx, fx.Train, "", "")
	if err != nil {
		t.Fatal(err)
	}
	rows, err := reg.St.Rows(ctx, registry.ChangeOps, store.Query{Where: expr.Eq("changeset_id", res.ChangesetID),
		Order: []expr.Order{expr.Asc("idx")}})
	if err != nil {
		t.Fatal(err)
	}
	var got []map[string]any
	var meta []string
	for _, r := range rows {
		got = append(got, store.Map(r, "op"))
		meta = append(meta, metaStr(r["confidence"], r["support"], r["evidence"]))
	}
	if len(got) < 30 {
		t.Fatalf("only %d ops", len(got))
	}
	diff(t, "ops", labelled(fx.Ops), labelled(got))
	var want []string
	for _, m := range fx.OpMeta {
		want = append(want, metaStr(m["confidence"], m["support"], m["evidence"]))
	}
	diff(t, "op meta", want, meta)
	for _, k := range []string{"documents", "ops", "applied", "lock_conflicts", "invalid", "facts_seen",
		"dropped_ungrounded", "version"} {
		if fmt.Sprint(fx.Discovery[k]) != fmt.Sprint(res.Stats[k]) {
			t.Errorf("stat %s: want %v got %v", k, fx.Discovery[k], res.Stats[k])
		}
	}
}

// metaStr renders an op's confidence, support and evidence for comparison.
func metaStr(conf, support, ev any) string {
	b, _ := json.Marshal(store.Normalize(ev))
	return fmt.Sprintf("%.3f %v %s", toF(conf), support, b)
}

// toF reads a number.
func toF(v any) float64 {
	switch x := v.(type) {
	case float64:
		return x
	case int:
		return float64(x)
	case int64:
		return float64(x)
	}
	return -1
}
