// Tests of a cluster that is unpinned while the job that links its documents is at work.

package rest

import (
	"context"
	"fmt"
	"testing"

	pb "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/clusters/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/documents/clusters"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
)

// meanwhile is the graph of the clusters. Before the job connects the documents of a pin, somebody else does
// something, once.
type meanwhile struct {
	clusters.Graph
	first func()
}

// Connect lets the other one go first.
func (g *meanwhile) Connect(ctx context.Context, n clusters.Node, docs []string,
	places func(docs []string) (map[string]clusters.Place, error)) error {
	if g.first != nil {
		do := g.first
		g.first = nil
		do()
	}
	return g.Graph.Connect(ctx, n, docs, places)
}

// TestUnpinnedWhileLinking pins a pattern and unpins it at once, as Undo does, while the job that links its
// documents has started. Nothing that the job writes after that stays.
func TestUnpinnedWhileLinking(t *testing.T) {
	d, srv := serve(t)
	l := client{t: t, d: d, srv: srv}
	l.incidents()
	top := l.clusters(`{"topics":2}`).Topics[0]
	pin := l.pinned(top.Patterns[0].Id, `,"name":"Expired session","linkClassId":"cls_incident"`)
	d.Clusters.Graph = &meanwhile{Graph: d.Clusters.Graph, first: func() {
		gone := &pb.UnpinClusterResponse{}
		l.want(l.grouped("UnpinCluster", fmt.Sprintf(`{"pinId":%q}`, pin.Id), gone) == 200 && !gone.EntityKept,
			"not unpinned")
	}}
	l.follows(clusters.FollowKind)
	ctx := scope.With(t.Context(), scope.Default)
	e, err := d.Knowledge.Entity(ctx, pin.EntityId)
	l.want(err == nil, "%v", err)
	mentions, err := d.Knowledge.Store().Count(ctx, knowledge.Mentions, expr.Eq("entity_id", pin.EntityId))
	l.want(err == nil, "%v", err)
	l.want(len(l.clusters(`{}`).Pins) == 0, "still pinned")
	if n := l.linked(pin.EntityId); n > 0 || mentions > 0 {
		t.Errorf("the cluster is unpinned and its entity is %s, but it has %d live facts and %d mentions that no "+
			"pin will take back", store.Str(e, "status"), n, mentions)
	}
	l.follows(clusters.FollowKind)
	l.follows(clusters.FollowKind)
	if n := l.linked(pin.EntityId); n > 0 {
		t.Errorf("two more jobs later it still has %d live facts", n)
	}
}
