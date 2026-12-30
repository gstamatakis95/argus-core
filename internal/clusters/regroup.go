// Groups that somebody asks for. The topics are what the documents say on their own. Somebody may want them sorted
// another way, such as by cause or by the team that has to act. The topics stay as they are and are only put together,
// so a wish costs a call or two however many documents there are. Without a model a wish is a list of words.

package clusters

import (
	"cmp"
	"context"
	"slices"
	"strings"

	pb "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/clusters/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/algo"
	"github.com/gstamatakis95/argus-knowledge-base/internal/clusters/grouping"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/form"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/ports/llmgateway"
	"github.com/gstamatakis95/argus-knowledge-base/prompts"
)

const (
	// RegroupStep is the step of the LLM Gateway that puts topics into groups.
	RegroupStep = "regroup_clusters"

	mostWish   = 500 // characters
	mostGroups = 30
	hasWord    = 1.0 / 3 // the share of the documents of a topic that must have a word
)

// part is a topic as a regrouper is told about it.
type part struct {
	Number    int      `json:"number"`
	Name      string   `json:"name"`
	Words     []string `json:"words"`
	Documents int      `json:"documents"`
	Examples  []string `json:"examples,omitempty"`
	// Shares are the words that many of its documents have, with the share of them that do.
	Shares map[string]float64 `json:"-"`
}

// pile is some topics that belong together, by number.
type pile struct {
	Name    string `json:"name"`
	Summary string `json:"summary"`
	Topics  []int  `json:"topics"`
}

// regrouper puts topics into the groups that somebody wants.
type regrouper interface {
	// Sizes are how many examples of each topic it wants and how many characters of each, 0 for none.
	Sizes() (examples, chars int)
	Regroup(ctx context.Context, wish string, all []part) ([]pile, error)
}

// regroupers are the algorithms that do it.
var regroupers = algo.NewStage[llmgateway.Generator, regrouper]("cluster_regroup", "words")

// init registers the algorithms.
func init() {
	algo.Register(regroupers, "words", "Makes a group for each word of the wish, of the topics whose documents have "+
		"it. Needs no model.", struct{}{},
		func(llmgateway.Generator, struct{}) (regrouper, error) { return byList{}, nil })
	algo.Register(regroupers, byAModel, "A language model puts the topics into the groups that a wish in plain words "+
		"asks for, and names them.", sizes{Examples: 1, Chars: 300},
		func(g llmgateway.Generator, z sizes) (regrouper, error) { return modelRegrouper{z, g}, nil })
}

// Regroup puts the topics of a view into the groups that somebody asks for.
func (s *Service) Regroup(ctx context.Context, sc scope.Scope, m *pb.RegroupClustersRequest) (
	*pb.RegroupClustersResponse, error) {
	wish := strings.Join(strings.Fields(m.Wish), " ")
	if wish == "" || len([]rune(wish)) > mostWish {
		return nil, fault.Invalid("say how to group the topics, in at most %d characters", mostWish)
	}
	out := &pb.RegroupClustersResponse{}
	var how regrouper
	var all []part
	var parts []*pb.Part
	err := s.see(ctx, sc, m.View, func(ctx context.Context, x *sight) error {
		var err error
		if how, out.ByModel, err = choose(ctx, s, regroupers, RegroupStep, m.UseModel); err != nil {
			return err
		}
		out.View = x.g.message()
		if all, err = x.parts(ctx, how); err != nil {
			return err
		}
		for t, p := range all {
			parts = append(parts, &pb.Part{Id: x.topicID(t), Name: p.Name, Documents: basic.Int32(p.Documents)})
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if ctx, _, err = s.Home.In(ctx, sc); err != nil {
		return nil, err
	}
	piles, err := how.Regroup(ctx, wish, all)
	if err != nil {
		return nil, err
	}
	sortInto(out, piles, parts)
	return out, nil
}

// parts are the topics with what a regrouper wants to know.
func (x *sight) parts(ctx context.Context, how regrouper) ([]part, error) {
	examples, chars := how.Sizes()
	out, shown, ids := make([]part, len(x.g.topics)), make([][]string, len(x.g.topics)), []string{}
	for t, d := range x.g.topics {
		name, _, err := x.called(ctx, t)
		if err != nil {
			return nil, err
		}
		out[t] = part{Number: t + 1, Name: name, Words: x.g.words[t], Documents: d.Texts, Shares: x.shares(t)}
		if examples > 0 {
			shown[t] = x.examples(t, examples)
			ids = append(ids, shown[t]...)
		}
	}
	body, err := x.s.bodies(ctx, ids)
	if err != nil {
		return nil, err
	}
	for t := range out {
		for _, id := range shown[t] {
			out[t].Examples = append(out[t].Examples, grouping.Short(body[id].Body, chars))
		}
	}
	return out, nil
}

// shares are the words that at least a third of the documents of a topic have.
func (x *sight) shares(t int) map[string]float64 {
	f, topic := x.c.forest, x.g.topics[t]
	n, seen, leaves := make([]int, f.Words.Len()), make([]int, f.Words.Len()), 0
	for _, p := range topic.Points {
		for _, l := range x.c.base[p].Leaves {
			leaves++
			for _, w := range f.Leaves[l].Words {
				if seen[w] != leaves {
					seen[w], n[w] = leaves, n[w]+f.Leaves[l].Texts
				}
			}
		}
	}
	out := map[string]float64{}
	for w, k := range n {
		if share := float64(k) / float64(max(1, topic.Texts)); share >= hasWord {
			out[f.Words.Word(int32(w))] = share //nolint:gosec // the number of a word
		}
	}
	return out
}

// sortInto writes the groups, the largest first. A topic is in the first group that names it, and what is in none is
// the rest.
func sortInto(out *pb.RegroupClustersResponse, piles []pile, parts []*pb.Part) {
	in := make([]bool, len(parts))
	for _, p := range piles[:min(len(piles), mostGroups)] {
		g := &pb.Regrouped{Name: grouping.Short(p.Name, mostTitle), Summary: grouping.Short(p.Summary, mostSummary)}
		for _, n := range p.Topics {
			if n < 1 || n > len(parts) || in[n-1] {
				continue
			}
			in[n-1] = true
			g.Topics, g.Documents = append(g.Topics, parts[n-1]), g.Documents+parts[n-1].Documents
		}
		if g.Name != "" && len(g.Topics) > 0 {
			out.Groups = append(out.Groups, g)
		}
	}
	slices.SortStableFunc(out.Groups, func(a, b *pb.Regrouped) int { return cmp.Compare(b.Documents, a.Documents) })
	for i, p := range parts {
		if !in[i] {
			out.Rest = append(out.Rest, p)
		}
	}
}

// byList makes a group for each word of a list.
type byList struct{}

// Sizes is nothing.
func (byList) Sizes() (examples, chars int) { return 0, 0 }

// Regroup puts a topic into the group of the words that most of its documents have, if enough of them do.
func (byList) Regroup(_ context.Context, wish string, all []part) ([]pile, error) {
	var out []pile
	var words [][]string
	for one := range strings.FieldsFuncSeq(wish, func(r rune) bool { return r == ',' || r == ';' }) {
		var keys []string
		for _, t := range form.Tokens(one, 10) {
			keys = append(keys, t.Key)
		}
		if len(keys) > 0 {
			out, words = append(out, pile{Name: strings.TrimSpace(one)}), append(words, keys)
		}
	}
	for _, p := range all {
		best, most := -1, 0.0
		for i, w := range words {
			has := 1.0
			for _, key := range w {
				has = min(has, p.Shares[key])
			}
			if has > most {
				best, most = i, has
			}
		}
		if best >= 0 {
			out[best].Topics = append(out[best].Topics, p.Number)
		}
	}
	return out, nil
}

// modelRegrouper has a language model make the groups.
type modelRegrouper struct {
	sizes
	gen llmgateway.Generator
}

// Sizes are those of the settings.
func (m modelRegrouper) Sizes() (examples, chars int) { return m.Examples, m.Chars }

// Regroup makes one call.
func (m modelRegrouper) Regroup(ctx context.Context, wish string, all []part) ([]pile, error) {
	list, err := lines(all)
	if err != nil {
		return nil, err
	}
	var out struct {
		Groups []pile `json:"groups"`
	}
	err = ask(ctx, m.gen, question{step: RegroupStep, system: prompts.Text("clusters/regroup"),
		text: prompts.Fill("clusters/regroup_message", "wish", wish, "topics", list),
		answer: map[string]any{"groups": listOf(map[string]any{"name": aText, "summary": aText,
			"topics": numbers})}}, &out)
	return out.Groups, err
}
