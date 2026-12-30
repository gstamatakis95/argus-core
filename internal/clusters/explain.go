// Summing a cluster up. What can be counted is said without a model: how many documents there are and when they came,
// what stands most often in the places where they differ, which patterns a topic is made of. A model can be asked to
// read a few of the documents and say what they are about, what the cause may be and what to look at next.

package clusters

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	pb "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/clusters/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/algo"
	"github.com/gstamatakis95/argus-knowledge-base/internal/clusters/grouping"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/ports/llmgateway"
	"github.com/gstamatakis95/argus-knowledge-base/prompts"
)

const (
	// ExplainStep is the step of the LLM Gateway that explains a cluster.
	ExplainStep = "explain_cluster"

	mostNext    = 5
	mostPoints  = 8
	mostSaid    = 600
	usualValue  = 0.4 // the share that a value needs to be told as the usual one
	fewPatterns = 3
)

// about is a cluster as an explainer is told about it.
type about struct {
	Kind     string
	Name     string
	Points   []string
	Examples []string
}

// insight is what an explainer adds to the numbers.
type insight struct {
	About string   `json:"about"`
	Cause string   `json:"cause"`
	Next  []string `json:"next"`
}

// explainer says what a cluster is about.
type explainer interface {
	// Sizes are how many documents it reads and how many characters of each, 0 for none.
	Sizes() (examples, chars int)
	Explain(ctx context.Context, a about) (insight, error)
}

// explainers are the algorithms that explain a cluster.
var explainers = algo.NewStage[llmgateway.Generator, explainer]("cluster_explain", "numbers")

// init registers the algorithms.
func init() {
	algo.Register(explainers, "numbers", "Says what can be counted about a cluster and nothing else. Needs no model.",
		struct{}{}, func(llmgateway.Generator, struct{}) (explainer, error) { return onlyNumbers{}, nil })
	algo.Register(explainers, byAModel, "A language model reads a few documents of the cluster and says what they are "+
		"about, what the cause may be and what to look at next.", sizes{Examples: 6, Chars: 1500},
		func(g llmgateway.Generator, z sizes) (explainer, error) { return modelExplainer{z, g}, nil })
}

// Explain sums a cluster up.
func (s *Service) Explain(ctx context.Context, sc scope.Scope, m *pb.ExplainClusterRequest) (*pb.Explanation, error) {
	var out *pb.Explanation
	var how explainer
	var told about
	err := s.see(ctx, sc, m.View, func(ctx context.Context, x *sight) error {
		kind, i, err := x.find(m.Id)
		if err != nil {
			return err
		}
		var model bool
		if how, model, err = choose(ctx, s, explainers, ExplainStep, m.UseModel); err != nil {
			return err
		}
		if out, err = x.explained(ctx, kind, i); err != nil {
			return err
		}
		out.ByModel = model
		told, err = x.told(ctx, how, kind, i, out)
		return err
	})
	if err != nil {
		return nil, err
	}
	if ctx, _, err = s.Home.In(ctx, sc); err != nil {
		return nil, err
	}
	got, err := how.Explain(ctx, told)
	if err != nil {
		return nil, err
	}
	out.About, out.Cause = clean(got.About, mostSaid), clean(got.Cause, mostSaid)
	for _, n := range got.Next[:min(len(got.Next), mostNext)] {
		if n = clean(n, mostSummary); n != "" {
			out.Next = append(out.Next, n)
		}
	}
	return out, nil
}

// explained is what can be counted.
func (x *sight) explained(ctx context.Context, kind pb.Kind, i int) (*pb.Explanation, error) {
	name, err := x.nameOf(ctx, kind, i)
	if err != nil {
		return nil, err
	}
	in := x.within(kind, i)
	out := &pb.Explanation{Id: x.idOf(kind, i), Name: name, Documents: basic.Int32(len(in)),
		Points: []string{x.whenCame(in)}}
	var more []string
	if kind == pb.Kind_KIND_PATTERN {
		more, err = x.usualValues(ctx, i, in)
	} else {
		more, err = x.madeOf(ctx, i, len(in))
	}
	out.Points = append(out.Points, more[:min(len(more), mostPoints-1)]...)
	return out, err
}

// whenCame says when the documents came.
func (x *sight) whenCame(in []int) string {
	now := time.Now()
	since := now.Add(-usually)
	var t tally
	for _, d := range in {
		t.add(x.c.docs[d].taken, since.UnixMicro(), since.Add(-usually).UnixMicro())
	}
	first, last := time.UnixMicro(x.c.docs[in[len(in)-1]].taken), time.UnixMicro(x.c.docs[in[0]].taken)
	span := "all on " + last.UTC().Format("2 January 2006")
	if f, l := first.UTC().Format("2 January 2006"), last.UTC().Format("2 January 2006"); f != l {
		span = "from " + f + " to " + l
	}
	return fmt.Sprintf("%s came in, %s. %d of them in the last 7 days, %d in the 7 days before.",
		many(len(in), "document"), span, t.came, t.before)
}

// usualValues says what stands most often in the places where the documents of a pattern differ.
func (x *sight) usualValues(ctx context.Context, i int, in []int) ([]string, error) {
	ds, _, err := x.differences(ctx, i, in)
	if err != nil {
		return nil, err
	}
	n := int32(min(len(in), setSide+1)) //nolint:gosec // about sixty
	var out []string
	for _, d := range ds {
		if len(d.Values) == 0 || d.Before == "" {
			continue
		}
		most := d.Values[0]
		if most.Text == "" || float64(most.Documents) < usualValue*float64(n) {
			continue
		}
		out = append(out, fmt.Sprintf("After “%s” there is mostly “%s”: in %d of %d documents that were compared.",
			d.Before, most.Text, most.Documents, n))
	}
	return out, nil
}

// madeOf says which patterns a topic is made of, and what is near it.
func (x *sight) madeOf(ctx context.Context, t, all int) ([]string, error) {
	var of []int
	loose := 0
	for i, p := range x.g.patterns {
		switch {
		case x.g.topicOf[i] != t:
		case p.Texts < x.g.minSize:
			loose += p.Texts
		default:
			of = append(of, i)
		}
	}
	names, err := x.lines(ctx, of[:min(len(of), fewPatterns)])
	if err != nil {
		return nil, err
	}
	var out []string
	for _, i := range of[:min(len(of), fewPatterns)] {
		n := x.g.patterns[i].Texts
		out = append(out, fmt.Sprintf("%s (%d%%) follow the pattern “%s”.", many(n, "document"), 100*n/all,
			names[i].Name))
	}
	if loose > 0 {
		out = append(out, fmt.Sprintf("%s in no pattern.", many(loose, "document")))
	}
	if near := x.g.topics[t].Nearest; near >= 0 {
		name, _, err := x.called(ctx, near)
		if err != nil {
			return nil, err
		}
		out = append(out, "The nearest other topic is “"+name+"”.")
	}
	return out, nil
}

// told gathers what an explainer is told, and notes the documents that it is shown.
func (x *sight) told(ctx context.Context, how explainer, kind pb.Kind, i int, out *pb.Explanation) (about, error) {
	a := about{Kind: kindWord(kind), Name: out.Name, Points: out.Points}
	examples, chars := how.Sizes()
	if examples == 0 {
		return a, nil
	}
	ids := x.some(kind, i, examples)
	body, err := x.s.bodies(ctx, ids)
	if err != nil {
		return a, err
	}
	for _, id := range ids {
		d := body[id]
		a.Examples = append(a.Examples, grouping.Short(d.Body, chars))
		out.Read = append(out.Read, &pb.Document{Id: id, Title: d.Name(), Date: d.Date,
			Line: grouping.Short(opening(id, d.Body).Quote, lineLong)})
	}
	return a, nil
}

// some are documents that show what a cluster is like: for a topic those of its patterns, and else ones that are
// evenly taken, the central one first.
func (x *sight) some(kind pb.Kind, i, n int) []string {
	var out []string
	if kind == pb.Kind_KIND_TOPIC {
		out = x.examples(i, n)
	} else {
		out = []string{x.c.central(x.g.patterns[i])}
	}
	in := x.within(kind, i)
	few := min(n, len(in))
	for k := range few {
		if id := x.c.docs[in[k*len(in)/few]].id; len(out) < n && !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	return out
}

// onlyNumbers adds nothing to the numbers.
type onlyNumbers struct{}

// Sizes is nothing.
func (onlyNumbers) Sizes() (examples, chars int) { return 0, 0 }

// Explain says nothing more.
func (onlyNumbers) Explain(context.Context, about) (insight, error) { return insight{}, nil }

// modelExplainer has a language model read documents of the cluster.
type modelExplainer struct {
	sizes
	gen llmgateway.Generator
}

// Sizes are those of the settings.
func (m modelExplainer) Sizes() (examples, chars int) { return m.Examples, m.Chars }

// Explain makes one call.
func (m modelExplainer) Explain(ctx context.Context, a about) (out insight, err error) {
	list, err := lines(a.Examples)
	if err != nil {
		return out, err
	}
	err = ask(ctx, m.gen, question{step: ExplainStep, system: prompts.Text("clusters/explain"),
		text: prompts.Fill("clusters/explain_message", "kind", a.Kind, "name", a.Name, "points",
			strings.Join(a.Points, "\n"), "examples", list),
		answer: map[string]any{"about": aText, "cause": aText, "next": texts}}, &out)
	return out, err
}
