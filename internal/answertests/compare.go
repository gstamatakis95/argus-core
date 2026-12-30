// Comparing two runs of a dataset: which answers got worse, which better.

package answertests

import (
	"context"

	pb "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/answertests/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
)

// comparable refuses two runs whose verdicts do not mean the same, because different models graded them.
func comparable(a, b *pb.Run) error {
	if a.GraderModel != "" && b.GraderModel != "" && a.GraderModel != b.GraderModel {
		return fault.Invalid("the runs were graded by different models (%s and %s), so their verdicts cannot be "+
			"compared", a.GraderModel, b.GraderModel)
	}
	return nil
}

// Compare pairs the results of two runs by question.
func (s *Service) Compare(ctx context.Context, tenant, beforeID, afterID string) (*pb.CompareRunsResponse, error) {
	out := &pb.CompareRunsResponse{}
	var err error
	if out.Before, err = s.Run(ctx, tenant, beforeID); err != nil {
		return nil, err
	}
	if out.After, err = s.Run(ctx, tenant, afterID); err != nil {
		return nil, err
	}
	if out.Before.DatasetId != out.After.DatasetId {
		return nil, fault.Invalid("the runs are of different datasets")
	}
	if err := comparable(out.Before, out.After); err != nil {
		return nil, err
	}
	before, _, err := s.Results(ctx, tenant, beforeID)
	if err != nil {
		return nil, err
	}
	after, hidden, err := s.Results(ctx, tenant, afterID)
	if err != nil {
		return nil, err
	}
	out.Hidden = int32(hidden)
	was := map[string]*pb.Result{}
	for _, r := range before {
		was[r.Question.Id] = r
	}
	for _, r := range after {
		b := was[r.Question.Id]
		if b == nil {
			out.OnlyAfter++
			continue
		}
		delete(was, r.Question.Id)
		place(out, &pb.Pair{Before: b, After: r})
	}
	out.OnlyBefore = int32(len(was))
	return out, nil
}

// place puts a pair where it belongs.
func place(out *pb.CompareRunsResponse, p *pb.Pair) {
	b, a := rank(p.Before.Verdict), rank(p.After.Verdict)
	switch {
	case a < 0 || b < 0 || !sameQuestion(p.Before.Question, p.After.Question):
		out.Unclear = append(out.Unclear, p)
	case a > b:
		out.Worse = append(out.Worse, p)
	case a < b:
		out.Better = append(out.Better, p)
	default:
		out.Same = append(out.Same, p)
	}
}
