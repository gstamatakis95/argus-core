// Moments: when a change is judged. Statements that hold at different times cannot contradict each other, so they are
// looked at together only when there is a moment at which they all hold.

package reasoner

import (
	"slices"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	commonv1 "github.com/gstamatakis95/argus-core/gen/go/argus/common/v1"
	reasonerv1 "github.com/gstamatakis95/argus-core/gen/go/argus/reasoner/v1"
)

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
		from, to := st.GetValidity().GetFrom(), st.GetValidity().GetTo()
		if (from == nil || !from.AsTime().After(at)) && (to == nil || to.AsTime().After(at)) {
			out = append(out, i)
		}
	}
	return out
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
