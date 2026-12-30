// Which patterns some documents follow. Forty documents that say a fact may be forty copies of one message, and whoever
// weighs the fact should see that.

package clusters

import (
	"cmp"
	"context"
	"slices"

	pb "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/clusters/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
)

// mostAsked is how many documents can be asked about at once.
const mostAsked = 1000

// Find says which patterns some documents follow. It starts no work: in a namespace whose clusters nobody ever looked
// at, all of the documents are unknown.
func (s *Service) Find(ctx context.Context, sc scope.Scope, m *pb.FindClustersRequest) (*pb.FindClustersResponse,
	error) {
	if len(m.DocumentIds) > mostAsked {
		return nil, fault.Invalid("ask about at most %d documents at once", mostAsked)
	}
	ctx, st, err := s.Home.In(ctx, sc)
	if err != nil {
		return nil, err
	}
	out := &pb.FindClustersResponse{Unknown: basic.Int32(len(m.DocumentIds))}
	known, err := stateOf(ctx, st)
	if err != nil || known == nil || len(m.DocumentIds) == 0 {
		return out, err
	}
	n, err := st.Count(ctx, places, expr.And(expr.In("id", m.DocumentIds...), expr.Ne("wording", "")))
	if err != nil || n == 0 {
		return out, err
	}
	_, model, err := s.model(ctx)
	if err != nil {
		return nil, err
	}
	v, err := s.viewOf(nil, model != "")
	if err != nil {
		return nil, err
	}
	x := &sight{s: s, st: st, model: model}
	return out, x.look(ctx, v, func(ctx context.Context, x *sight) error {
		return x.follows(ctx, m.DocumentIds, out)
	})
}

// follows sorts documents by the patterns that they are in.
func (x *sight) follows(ctx context.Context, docs []string, out *pb.FindClustersResponse) error {
	in := map[int][]string{}
	out.Unknown = 0
	for _, id := range docs {
		at, ok := x.c.doc(id)
		if !ok {
			out.Unknown++
			continue
		}
		p := x.holding(pb.Kind_KIND_PATTERN, at)
		if x.g.patterns[p].Texts < x.g.minSize {
			out.Alone++
			continue
		}
		in[p] = append(in[p], id)
	}
	all := sortedInts(in)
	names, err := x.lines(ctx, all)
	if err != nil {
		return err
	}
	for _, p := range all {
		pin := x.pinOf(pb.Kind_KIND_PATTERN, p)
		name := names[p].Name
		for _, r := range x.pins {
			if pin != "" && store.Str(r, "id") == pin {
				name = store.Str(r, "name")
			}
		}
		out.Patterns = append(out.Patterns, &pb.Follows{Id: x.patternID(p), Name: name, PinId: pin,
			Documents: basic.Int32(x.g.patterns[p].Texts), DocumentIds: in[p]})
	}
	slices.SortStableFunc(out.Patterns, func(a, b *pb.Follows) int {
		return cmp.Compare(len(b.DocumentIds), len(a.DocumentIds))
	})
	return nil
}

// sortedInts are the keys of a map in order.
func sortedInts[V any](m map[int]V) []int {
	out := make([]int, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}
