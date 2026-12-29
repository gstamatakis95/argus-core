// How clusters grow: their documents counted by the hour, day, week, month or year. A document counts on the day it is
// about, and one that names no day when it came.

package clusters

import (
	"context"
	"slices"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	pb "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/clusters/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
)

const (
	mostGrowing = 100
	// Few documents with a day long before the others, such as an old report, would leave no room for the rest. The
	// time starts where all but this share of the documents are, when that makes it much shorter.
	longAgo     = 0.01
	muchShorter = 4
)

// Growth counts the documents of clusters over time.
func (s *Service) Growth(ctx context.Context, sc scope.Scope, m *pb.GetClusterGrowthRequest) (*pb.ClusterGrowth,
	error) {
	out := &pb.ClusterGrowth{}
	err := s.see(ctx, sc, m.View, func(ctx context.Context, x *sight) error {
		rows, of, err := x.rows(ctx, m.Id)
		if err != nil {
			return err
		}
		var at []int64
		var in []int
		days := false
		for i, d := range x.c.docs {
			if x.c.leaf(i) < 0 {
				continue
			}
			row, ok := of(x.holding(pb.Kind_KIND_PATTERN, i))
			if !ok {
				continue
			}
			when := d.taken
			if d.about != 0 {
				when, days = d.about, true
			}
			at, in = append(at, when), append(in, row)
		}
		if len(at) == 0 {
			return nil
		}
		from, to := spanOf(at)
		if m.Since != nil {
			from = m.Since.AsTime().UTC()
			to = later(from, to)
		}
		out.Step = stepFor(from, to, days)
		starts := stepsOf(out.Step, from, to)
		for _, t := range starts {
			out.Starts = append(out.Starts, timestamppb.New(t))
		}
		tallied(at, in, starts, rows, out)
		return nil
	})
	return out, err
}

// rows are the clusters whose growth is asked for, and which of them the documents of a pattern belong to, -1 for none
// of them. ok is false for documents that are not asked about.
func (x *sight) rows(ctx context.Context, id string) ([]*pb.Growth, func(pattern int) (int, bool), error) {
	if id == "" {
		all := make([]int, len(x.g.topics))
		for t := range all {
			all[t] = t
		}
		rows, err := x.growing(ctx, pb.Kind_KIND_TOPIC, all)
		return rows, func(p int) (int, bool) { return x.g.topicOf[p], true }, err
	}
	kind, at, err := x.find(id)
	if err != nil {
		return nil, nil, err
	}
	if kind == pb.Kind_KIND_PATTERN {
		rows, err := x.growing(ctx, kind, []int{at})
		return rows, func(p int) (int, bool) { return 0, p == at }, err
	}
	var own []int
	for i, p := range x.g.patterns {
		if x.g.topicOf[i] == at && p.Texts >= x.g.minSize && len(own) < mostGrowing {
			own = append(own, i)
		}
	}
	row := map[int]int{}
	for k, i := range own {
		row[i] = k
	}
	rows, err := x.growing(ctx, pb.Kind_KIND_PATTERN, own)
	return rows, func(p int) (int, bool) {
		if k, ok := row[p]; ok {
			return k, true
		}
		return -1, x.g.topicOf[p] == at
	}, err
}

// growing are rows for some clusters of one kind, still without numbers.
func (x *sight) growing(ctx context.Context, kind pb.Kind, all []int) ([]*pb.Growth, error) {
	if kind == pb.Kind_KIND_PATTERN {
		if _, err := x.lines(ctx, all); err != nil {
			return nil, err
		}
	}
	out := []*pb.Growth{}
	for _, i := range all {
		name, err := x.nameOf(ctx, kind, i)
		if err != nil {
			return nil, err
		}
		var n int
		if kind == pb.Kind_KIND_PATTERN {
			n = x.g.patterns[i].Texts
		} else {
			n = x.g.topics[i].Texts
		}
		out = append(out, &pb.Growth{Id: x.idOf(kind, i), Kind: kind, Name: name, Documents: count(n)})
	}
	return out, nil
}

// spanOf is the time that some moments cover, without a few that are long before the others.
func spanOf(at []int64) (from, to time.Time) {
	sorted := slices.Sorted(slices.Values(at))
	first, last := sorted[0], sorted[len(sorted)-1]
	if most := sorted[int(longAgo*float64(len(sorted)))]; (last - first) > muchShorter*(last-most) {
		first = most
	}
	return time.UnixMicro(first).UTC(), time.UnixMicro(last).UTC()
}

// later is the later one of two moments.
func later(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

// stepFor is the step that shows a time in a few dozen parts. Documents that only name a day are not counted by hours.
func stepFor(from, to time.Time, days bool) pb.Step {
	switch long := to.Sub(from); {
	case long <= 3*day && !days:
		return pb.Step_STEP_HOUR
	case long <= 92*day:
		return pb.Step_STEP_DAY
	case long <= 2*366*day:
		return pb.Step_STEP_WEEK
	case long <= 10*366*day:
		return pb.Step_STEP_MONTH
	}
	return pb.Step_STEP_YEAR
}

// startOf is where the step starts that a moment is in, and next is the start of the one after it.
func startOf(step pb.Step, t time.Time) (start, next time.Time) {
	y, m, d := t.Date()
	switch step {
	case pb.Step_STEP_HOUR:
		start = t.Truncate(time.Hour)
		return start, start.Add(time.Hour)
	case pb.Step_STEP_WEEK:
		start = time.Date(y, m, d-(int(t.Weekday())+6)%7, 0, 0, 0, 0, time.UTC)
		return start, start.AddDate(0, 0, 7)
	case pb.Step_STEP_MONTH:
		start = time.Date(y, m, 1, 0, 0, 0, 0, time.UTC)
		return start, start.AddDate(0, 1, 0)
	case pb.Step_STEP_YEAR:
		start = time.Date(y, 1, 1, 0, 0, 0, 0, time.UTC)
		return start, start.AddDate(1, 0, 0)
	}
	start = time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
	return start, start.AddDate(0, 0, 1)
}

// stepsOf are the starts of all steps from one moment to another.
func stepsOf(step pb.Step, from, to time.Time) []time.Time {
	var out []time.Time
	for start, next := startOf(step, from); !start.After(to); start, next = startOf(step, next) {
		out = append(out, start)
	}
	return out
}

// tallied counts documents by step, for all and for each row.
func tallied(at []int64, in []int, starts []time.Time, rows []*pb.Growth, out *pb.ClusterGrowth) {
	edges := make([]int64, len(starts))
	for i, t := range starts {
		edges[i] = t.UnixMicro()
	}
	out.Documents = make([]int32, len(starts))
	for _, r := range rows {
		r.Came = make([]int32, len(starts))
	}
	for i, t := range at {
		k, exact := slices.BinarySearch(edges, t)
		if !exact {
			k--
		}
		if k < 0 {
			out.Earlier++
			continue
		}
		out.Documents[k]++
		if in[i] >= 0 {
			rows[in[i]].Came[k]++
		}
	}
	out.Growth = rows
}
