// Moments: when a change is judged. Statements that hold at different times cannot contradict each other, so they are
// looked at together only when there is a moment at which they all hold.

package reasoner

import (
	"context"
	"fmt"
	"slices"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	reasonerv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/reasoner/v1"
	registryv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/registry/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
)

// maxMoments is at how many moments the statements of one request are judged. Each needs a model of its own, and other
// changes of the scope wait meanwhile.
const maxMoments = 20

// moment is a point in time, now when at is nil, and the positions of the statements that hold then.
type moment struct {
	at *commonv1.TimePoint
	in []int
}

// momentsOf picks the moments to judge statements at. Every statement holds at one of them, and any statements that
// hold at some time together do so at one of them. Now comes first when a statement holds now,
// then the moments at which the most do. A moment is left out when all that holds then holds at one before it.
func momentsOf(sts []*reasonerv1.Statement, now time.Time) []*moment {
	var past []*moment
	seen := map[time.Time]bool{}
	for _, st := range sts {
		from, to := st.GetValidity().GetFrom(), st.GetValidity().GetTo()
		var at time.Time
		switch {
		case from != nil:
			at = from.AsTime()
		case to != nil && !to.AsTime().After(now):
			at = to.AsTime().Add(-time.Microsecond)
		default:
			continue
		}
		if !seen[at] {
			seen[at] = true
			past = append(past, &moment{at: &commonv1.TimePoint{ValidAt: timestamppb.New(at)}, in: holding(sts, at)})
		}
	}
	slices.SortStableFunc(past, func(a, b *moment) int { return len(b.in) - len(a.in) })
	var out []*moment
	if in := holding(sts, now); len(in) > 0 {
		out = append(out, &moment{in: in})
	}
	for _, m := range past {
		if !slices.ContainsFunc(out, func(o *moment) bool { return within(m.in, o.in) }) {
			out = append(out, m)
		}
	}
	return out
}

// holding lists the positions of the statements that hold at a time.
func holding(sts []*reasonerv1.Statement, at time.Time) []int {
	var out []int
	for i, st := range sts {
		if holds(st, at) {
			out = append(out, i)
		}
	}
	return out
}

// holds tells whether a statement holds at a time.
func holds(st *reasonerv1.Statement, at time.Time) bool {
	from, to := st.GetValidity().GetFrom(), st.GetValidity().GetTo()
	return (from == nil || !from.AsTime().After(at)) && (to == nil || to.AsTime().After(at))
}

// within tells whether every position of a sorted list is in another one.
func within(a, b []int) bool {
	for _, i := range a {
		if _, ok := slices.BinarySearch(b, i); !ok {
			return false
		}
	}
	return true
}

// steady is a registry that can tell when its ontology reads the same: two times with one key do.
type steady interface {
	OntologyKeys(ctx context.Context, sc *commonv1.Scope, at []*commonv1.TimePoint) ([]string, error)
}

// judging opens the views of the moments of one change. What does not differ between them is read once: the added
// statements, and the ontology for all moments at which it is the same. Views with the same statements share the model
// too, see cache. What the knowledge graph says around an individual is read at each moment, since facts have a
// validity of their own that the graph does not tell.
type judging struct {
	s     *Service
	sc    scope.Scope
	now   time.Time
	keys  map[*moment]string
	ontos map[string]*registryv1.Ontology
	added []*reasonerv1.Statement
}

// judging prepares the views of the moments of some statements. Too many moments are refused.
func (s *Service) judging(ctx context.Context, sc scope.Scope, sts []*reasonerv1.Statement) (*judging, []*moment,
	error) {
	j := &judging{s: s, sc: sc, now: time.Now(), keys: map[*moment]string{}, ontos: map[string]*registryv1.Ontology{}}
	ms := momentsOf(sts, j.now)
	if len(ms) > maxMoments {
		return nil, nil, fault.Invalid("the statements hold at %d times "+
			"that have to be looked at one by one, and one request may have %d: split it", len(ms), maxMoments)
	}
	times, points := make([]time.Time, len(ms)), make([]*commonv1.TimePoint, len(ms))
	for i, m := range ms {
		times[i], points[i], j.keys[m] = j.timeOf(m), m.at, fmt.Sprint(i)
	}
	if r, ok := s.Registry.(steady); ok {
		keys, err := r.OntologyKeys(ctx, scopeMsg(sc), points)
		if err != nil {
			return nil, nil, err
		}
		for i, m := range ms {
			j.keys[m] = keys[i]
		}
	}
	var err error
	j.added, err = s.Store.AtAny(ctx, sc, times)
	return j, ms, err
}

// timeOf is the time of a moment.
func (j *judging) timeOf(m *moment) time.Time {
	if m.at == nil {
		return j.now
	}
	return m.at.GetValidAt().AsTime()
}

// open opens the view of a moment.
func (j *judging) open(ctx context.Context, m *moment) (*view, error) {
	o := j.ontos[j.keys[m]]
	if o == nil {
		var err error
		if o, err = j.s.ontology(ctx, j.sc, m.at); err != nil {
			return nil, err
		}
		j.ontos[j.keys[m]] = o
	}
	var added []*reasonerv1.Statement
	for _, i := range holding(j.added, j.timeOf(m)) {
		added = append(added, j.added[i])
	}
	return j.s.viewFrom(ctx, j.sc, m.at, o, added)
}
