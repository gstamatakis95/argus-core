// Checking the clusters. The distances find what may be wrong (suspects.go). A model can be asked to read examples of
// each case and to drop those that do not hold, with a reason that a person can follow. Nothing changes until somebody
// accepts a suggestion, by pinning two clusters as one or by taking documents out of a pin.

package clusters

import (
	"cmp"
	"context"
	"slices"
	"strings"

	pb "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/clusters/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/algo"
	"github.com/gstamatakis95/argus-knowledge-base/internal/clusters/grouping"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/ports/llmgateway"
	"github.com/gstamatakis95/argus-knowledge-base/prompts"
)

// CheckStep is the step of the LLM Gateway that checks clusters.
const CheckStep = "check_clusters"

// doubt is a suggestion as a checker is told about it.
type doubt struct {
	Number   int      `json:"number"`
	Advice   string   `json:"suggestion"` // misfit, split or join
	Cluster  string   `json:"cluster"`
	Other    string   `json:"other,omitempty"`
	Parts    string   `json:"parts,omitempty"`
	Examples []string `json:"examples"` // of the cluster, or of its first part
	Against  []string `json:"against"`  // the misfits, or documents of the other cluster or part
	ids      []string // of the documents in Examples
	others   []string // and in Against
}

// verdict is what a checker says about a suggestion.
type verdict struct {
	Holds bool   `json:"holds"`
	Why   string `json:"why"`
}

// checker looks into suggestions.
type checker interface {
	// Sizes are how many documents of each side it reads and how many characters of each, 0 for none.
	Sizes() (examples, chars int)
	// Check says of the suggestions, by number, which hold. One that it says nothing about holds.
	Check(ctx context.Context, all []doubt) (map[int]verdict, error)
}

// checkers are the algorithms that check the clusters.
var checkers = algo.NewStage[llmgateway.Generator, checker]("cluster_check", "distances")

// init registers the algorithms.
func init() {
	algo.Register(checkers, "distances", "Lists what the distances between documents speak against: misfits, clusters "+
		"to split and clusters to join. Needs no model.", struct{}{},
		func(llmgateway.Generator, struct{}) (checker, error) { return trusting{}, nil })
	algo.Register(checkers, byAModel, "A language model reads examples of each case that the distances find, drops "+
		"the ones that do not hold and gives a reason for the others.", sizes{Examples: 2, Chars: 400},
		func(g llmgateway.Generator, z sizes) (checker, error) { return modelChecker{z, g}, nil })
}

// Check suggests what to change about the clusters.
func (s *Service) Check(ctx context.Context, sc scope.Scope, m *pb.CheckClustersRequest) (*pb.CheckClustersResponse,
	error) {
	out := &pb.CheckClustersResponse{}
	var how checker
	var all []*suspect
	var told []doubt
	err := s.see(ctx, sc, m.View, func(ctx context.Context, x *sight) error {
		var err error
		if how, out.ByModel, err = choose(ctx, s, checkers, CheckStep, m.UseModel); err != nil {
			return err
		}
		if all, err = x.suspects(ctx); err != nil {
			return err
		}
		told, err = x.doubts(ctx, how, all)
		return err
	})
	if err != nil {
		return nil, err
	}
	if ctx, _, err = s.Home.In(ctx, sc); err != nil {
		return nil, err
	}
	said, err := how.Check(ctx, told)
	if err != nil {
		return nil, err
	}
	for i, x := range all {
		v, known := said[i+1]
		if known && !v.Holds {
			out.Dropped++
			continue
		}
		x.Why = cmp.Or(grouping.Short(v.Why, mostSummary), x.Why)
		out.Suggestions = append(out.Suggestions, x.Suggestion)
	}
	return out, nil
}

// doubts are the suggestions with examples.
func (x *sight) doubts(ctx context.Context, how checker, all []*suspect) ([]doubt, error) {
	examples, chars := how.Sizes()
	if examples == 0 {
		return nil, nil
	}
	out := make([]doubt, len(all))
	var ids []string
	for i, s := range all {
		d := doubt{Number: i + 1, Advice: strings.ToLower(strings.TrimPrefix(s.Advice.String(), "ADVICE_")),
			Cluster: s.Name, Other: s.OtherName, Parts: s.words(), ids: x.some(s.kind, s.at, examples)}
		switch s.Advice {
		case pb.Advice_ADVICE_JOIN:
			d.others = x.some(s.kind, s.other, examples)
		case pb.Advice_ADVICE_SPLIT:
			d.ids, d.others = s.halves[0], slices.Concat(s.halves[1:]...)
		default:
			d.others = s.misfits[:min(len(s.misfits), examples)]
			d.ids = slices.DeleteFunc(d.ids, func(id string) bool { return slices.Contains(d.others, id) })
		}
		out[i], ids = d, slices.Concat(ids, d.ids, d.others)
	}
	body, err := x.s.bodies(ctx, ids)
	if err != nil {
		return nil, err
	}
	read := func(ids []string) []string {
		texts := make([]string, len(ids))
		for i, id := range ids {
			texts[i] = body[id].Body
		}
		return shortened(texts, chars)
	}
	for i := range out {
		out[i].Examples, out[i].Against = read(out[i].ids), read(out[i].others)
	}
	return out, nil
}

// trusting believes the distances.
type trusting struct{}

// Sizes is nothing.
func (trusting) Sizes() (examples, chars int) { return 0, 0 }

// Check drops nothing.
func (trusting) Check(context.Context, []doubt) (map[int]verdict, error) { return nil, nil }

// modelChecker has a language model look into the suggestions.
type modelChecker struct {
	sizes
	gen llmgateway.Generator
}

// Sizes are those of the settings.
func (m modelChecker) Sizes() (examples, chars int) { return m.Examples, m.Chars }

// Check makes one call, none without a suggestion.
func (m modelChecker) Check(ctx context.Context, all []doubt) (map[int]verdict, error) {
	if len(all) == 0 {
		return nil, nil
	}
	list, err := lines(all)
	if err != nil {
		return nil, err
	}
	var out struct {
		Suggestions []struct {
			Number int `json:"number"`
			verdict
		} `json:"suggestions"`
	}
	err = ask(ctx, m.gen, question{step: CheckStep, system: prompts.Text("clusters/check"),
		text: prompts.Fill("clusters/check_message", "suggestions", list),
		answer: map[string]any{"suggestions": listOf(map[string]any{"number": aNumber, "holds": aYesNo,
			"why": aText})}}, &out)
	if err != nil {
		return nil, err
	}
	said := map[int]verdict{}
	for _, v := range out.Suggestions {
		said[v.Number] = v.verdict
	}
	return said, nil
}
