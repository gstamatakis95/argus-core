// Package labelling asks how well the topics of Argus agree with how people sorted public texts, by where the topics
// come from: k-means over words, k-means over the vectors of an embedding model when the settings name one, and the
// labels that a language model gives. Everything runs through the services of Argus, in this process and in memory.
package labelling

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"unicode"

	"google.golang.org/protobuf/proto"

	"github.com/gstamatakis95/argus-knowledge-base/benchmarks/evals/metrics"
	"github.com/gstamatakis95/argus-knowledge-base/benchmarks/public"
	pb "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/clusters/v1"
	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	gatewayv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/llmgateway/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/answers/ask"
	"github.com/gstamatakis95/argus-knowledge-base/internal/core"
	"github.com/gstamatakis95/argus-knowledge-base/internal/documents/clusters"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/config"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/jobs"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
	"github.com/gstamatakis95/argus-knowledge-base/internal/llmgateway"
	port "github.com/gstamatakis95/argus-knowledge-base/ports/llmgateway"
	"github.com/gstamatakis95/argus-knowledge-base/ports/llmgateway/providers"
)

const (
	seed     = 13
	standard = 1000 // texts of a set
	page     = 500  // documents of one answer
	// fewest is how few texts a right group has before it is left out, since nobody can find a group of one.
	fewest = 2
)

// M is a JSON object.
type M = map[string]any

// Options are what a run is made with.
type Options struct {
	Config config.Config
	Model  func() port.Generator // nil without a model
	N      int                   // texts of a set, 0 for the standard
	Set    string                // one set, empty for all
	Log    func(string)
	URL    string // the database of the overviews, one in memory when empty. It keeps the texts when it is Postgres
}

// set is a set of texts, with what a person would ask to have them labelled by.
type set struct{ name, criterion string }

// sets are the sets in the order of the report. The criterion of the newsgroups asks for the broad subjects of the
// people, and those of the others for the narrow ones.
var sets = []set{
	{"questions", "What the customer wants to have done or explained"},
	{"newsgroups", "The broad field that the discussion belongs to, such as science or sports"},
	{"encyclopedia", "What kind of thing the entry describes"},
}

// opened counts the places, so that each has a database of its own.
var opened atomic.Int64

// provider serves the kept answers, and the vectors of the model that the settings name.
type provider struct {
	port.Generator
	vectors *port.Gateway
}

// Info names the provider.
func (p provider) Info() *gatewayv1.ProviderInfo {
	i := &gatewayv1.ProviderInfo{Name: "kept",
		Capabilities: []gatewayv1.Capability{gatewayv1.Capability_CAPABILITY_GENERATE}}
	if p.vectors != nil {
		i.Capabilities = append(i.Capabilities, gatewayv1.Capability_CAPABILITY_EMBED)
	}
	return i
}

// Embed asks the model of the settings.
func (p provider) Embed(ctx context.Context, r *gatewayv1.EmbedRequest) (*gatewayv1.EmbedResponse, error) {
	return p.vectors.Embed(ctx, r)
}

// place is a running argus with the texts of a set.
type place struct {
	*core.Domains
	meaning bool
	set     set
	right   map[string]public.Sorted // by document
	order   []string
}

// Run scores the sets one after the other.
func Run(ctx context.Context, o Options) (M, error) {
	heads, found := M{}, M{}
	for _, s := range sets {
		if o.Set != "" && o.Set != s.name {
			continue
		}
		h, f, err := o.one(ctx, s)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", s.name, err)
		}
		heads[s.name], found[s.name] = h, f
	}
	if len(heads) == 0 {
		return nil, fmt.Errorf("there is no set %q", o.Set)
	}
	return M{"headline": heads, "labels": found}, nil
}

// one scores a set in every way there is.
func (o Options) one(ctx context.Context, s set) (M, M, error) {
	ctx = scope.With(textutil.WithIDs(ctx, seed), scope.Default)
	p, err := o.open(ctx, s)
	if err != nil {
		return nil, nil, err
	}
	defer p.Close()
	texts, err := public.SubjectTexts(ctx, s.name, seed)
	if err != nil {
		return nil, nil, err
	}
	n := o.N
	if n <= 0 {
		n = standard
	}
	if err := p.fill(ctx, texts[:min(n, len(texts))]); err != nil {
		return nil, nil, err
	}
	heads, found := M{}, M{}
	keep := func(name string, v *pb.View) error {
		h, names, err := p.score(ctx, v)
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		o.Log(fmt.Sprintf("%s, %s: %d of %d groups, %v", s.name, name, len(names)-1, p.groups(narrowOf), h))
		heads[name], found[name] = h, names
		return nil
	}
	k := p.groups(narrowOf)
	ways := map[string]pb.By{"words": pb.By_BY_WORDS}
	if p.meaning {
		if err := p.read(ctx); err != nil {
			return nil, nil, err
		}
		ways["meaning"] = pb.By_BY_MEANING
	}
	for name, by := range ways {
		if err := keep(name, &pb.View{By: by, Topics: k}); err != nil {
			return nil, nil, err
		}
	}
	if o.Model == nil {
		return heads, found, nil
	}
	for _, x := range []struct {
		name string
		ask  *pb.StartLabellingRequest
	}{
		{"labels", &pb.StartLabellingRequest{}},
		{"labels_counted", &pb.StartLabellingRequest{Groups: k}},
		{"labels_criterion", &pb.StartLabellingRequest{Criterion: s.criterion}},
	} {
		v, err := p.label(ctx, x.ask)
		if err == nil {
			err = keep(x.name, v)
		}
		if err != nil {
			return nil, nil, err
		}
	}
	return heads, found, nil
}

// open starts argus with the settings of the run.
func (o Options) open(ctx context.Context, s set) (*place, error) {
	gw := port.New(port.Routes{"embed": {"kept", "hash"}})
	gw.Register(providers.NewHash(0))
	p := &place{set: s, right: map[string]public.Sorted{},
		meaning: o.Config.Settings.Settings.GetSearch().GetEmbedder() == "llm"}
	own := provider{}
	if o.Model != nil {
		own.Generator = o.Model()
	}
	if p.meaning {
		all, err := providers.Configured(ctx, o.Config.Models)
		if err != nil {
			return nil, err
		}
		d, err := llmgateway.Build(ctx, llmgateway.Options{Models: o.Config.Models, Providers: all})
		if err != nil {
			return nil, err
		}
		own.vectors = d.Gateway
	}
	if o.Model != nil || p.meaning {
		gw.Register(own)
	}
	var err error
	where := o.URL
	if where == "" || where == "memory://" {
		where = fmt.Sprintf("memory://labelling%d", opened.Add(1))
	}
	p.Domains, err = core.Open(ctx, core.Options{URL: where,
		Config: o.Config, LLM: &llmgateway.Domain{Gateway: gw, Handler: &llmgateway.Handler{Gateway: gw}}})
	return p, err
}

// fill stores the texts whose group has others.
func (p *place) fill(ctx context.Context, texts []public.Sorted) error {
	many := map[string]int{}
	for _, t := range texts {
		many[t.Narrow]++
	}
	for i, t := range texts {
		if many[t.Narrow] < fewest {
			continue
		}
		id, err := p.put(ctx, strconv.Itoa(i), t)
		if err != nil {
			return err
		}
		if _, twice := p.right[id]; !twice {
			p.order = append(p.order, id)
		}
		p.right[id] = t
	}
	return nil
}

// groups is how many groups people made, at one of the two levels.
func (p *place) groups(level func(public.Sorted) string) int32 {
	all := map[string]bool{}
	for _, t := range p.right {
		all[level(t)] = true
	}
	return int32(min(len(all), 100)) //nolint:gosec // at most 100
}

// narrowOf is the narrow group of a text.
func narrowOf(t public.Sorted) string { return t.Narrow }

// put stores a text.
func (p *place) put(ctx context.Context, ref string, t public.Sorted) (string, error) {
	return p.Ingest.Content(ctx, t.Body, "text", "text-"+ref, t.Title, nil)
}

// read has the embedding model read every text. Until then topics by meaning come from words.
func (p *place) read(ctx context.Context) error {
	for before := int32(-1); ; {
		all, err := p.Clusters.All(ctx, scope.Default, &pb.View{By: pb.By_BY_MEANING})
		if err != nil || all.Reading == nil {
			return err
		}
		if all.Reading.Done <= before {
			return fmt.Errorf("the embedding model stopped after %d texts: %s", before, all.Reading.Note)
		}
		before = all.Reading.Done
		if _, err := p.Run(ctx, jobs.Job{Kind: clusters.ReadKind, Scope: scope.Default}); err != nil {
			return err
		}
	}
}

// label has the texts labelled, and gives the view of the labels.
func (p *place) label(ctx context.Context, ask *pb.StartLabellingRequest) (*pb.View, error) {
	plan, err := p.Clusters.PlanLabels(ctx, scope.Default, &pb.PlanLabellingRequest{EveryDocument: true})
	if err != nil {
		return nil, err
	}
	ask = proto.CloneOf(ask)
	ask.EveryDocument, ask.MaxCalls = true, 2*plan.Calls+10
	l, err := p.Clusters.StartLabels(ctx, scope.Default, ask, &commonv1.Author{Id: "bench"})
	if err != nil {
		return nil, err
	}
	for l.State == pb.LabellingState_LABELLING_STATE_RUNNING {
		if _, err := p.Run(ctx, jobs.Job{Kind: clusters.LabelKind, Scope: scope.Default,
			Payload: json.RawMessage(fmt.Sprintf(`{"id":%q}`, l.Id))}); err != nil {
			return nil, err
		}
		all, err := p.Clusters.ListLabels(ctx, scope.Default)
		if err != nil {
			return nil, err
		}
		l = all.Labellings[slices.IndexFunc(all.Labellings, func(x *pb.Labelling) bool { return x.Id == l.Id })]
	}
	if l.Left > 0 {
		return nil, errors.New(l.Note)
	}
	return &pb.View{By: pb.By_BY_LABEL, Of: l.Id}, nil
}

// score reads every topic of a view and compares them with what people said. Labels can have two levels: the broad
// ones are compared with the broad groups, and both with the narrow groups. A number
// of topics is asked for as people have groups, at either level.
func (p *place) score(ctx context.Context, v *pb.View) (M, []string, error) {
	all, err := p.Clusters.All(ctx, scope.Default, v)
	if err != nil {
		return nil, nil, err
	}
	low := proto.CloneOf(v)
	if all.Levels > 1 {
		low.Level = all.Levels
	}
	high := proto.CloneOf(v)
	if v.Topics > 0 {
		high.Topics = p.groups(func(t public.Sorted) string { return t.Broad })
	}
	top, first, err := p.topics(ctx, v)
	if err != nil {
		return nil, nil, err
	}
	wide, _, err := p.topics(ctx, high)
	if err != nil {
		return nil, nil, err
	}
	fine, names, err := p.topics(ctx, low)
	if err != nil {
		return nil, nil, err
	}
	broad, narrow := map[string]string{}, map[string]string{}
	for id, t := range p.right {
		broad[id], narrow[id] = t.Broad, t.Narrow
	}
	out := M{"filed": basic.Round(float64(len(fine))/float64(len(p.order)), 4),
		"narrow": metrics.BCubed(fine, narrow, p.order)["f1"], "right": basic.Round(p.matched(fine, narrow), 4),
		"narrow_top": metrics.BCubed(top, narrow, p.order)["f1"]}
	if broad[p.order[0]] != "" {
		out["broad"] = metrics.BCubed(wide, broad, p.order)["f1"]
	}
	return out, append([]string{fmt.Sprintf("%d groups at the top: %s", len(first), strings.Join(first, "; "))},
		names...), nil
}

// topics are the topic of each document, without those that no topic fits, and the names of the topics.
func (p *place) topics(ctx context.Context, v *pb.View) (map[string]string, []string, error) {
	all, err := p.Clusters.All(ctx, scope.Default, v)
	if err != nil {
		return nil, nil, err
	}
	of := map[string]string{}
	var names []string
	for _, t := range all.Topics {
		if t.Rest == pb.Rest_REST_NONE {
			continue
		}
		names = append(names, fmt.Sprintf("%s (%d)", nameOf(t), t.Documents))
		for from := int32(0); from < t.Documents; from += page {
			c, err := p.Clusters.One(ctx, scope.Default, &pb.GetClusterRequest{View: v, Id: t.Id,
				Limit: page, Offset: from})
			if err != nil {
				return nil, nil, err
			}
			for _, d := range c.Listed {
				of[d.Id] = t.Id
			}
		}
	}
	return of, names, nil
}

// nameOf is the name of a topic, or its most telling words.
func nameOf(t *pb.Topic) string {
	if t.Name != "" {
		return t.Name
	}
	return fmt.Sprint(t.Words[:min(3, len(t.Words))])
}

// matched is the share of texts that are right when each topic stands for one group, in the best way to pair them.
func (p *place) matched(got, want map[string]string) float64 {
	rows, cols := map[string]int{}, map[string]int{}
	at := func(m map[string]int, k string) int {
		if _, ok := m[k]; !ok {
			m[k] = len(m)
		}
		return m[k]
	}
	pairs := map[[2]int]float64{}
	for id, g := range got {
		pairs[[2]int{at(rows, g), at(cols, want[id])}]++
	}
	cost := make([][]float64, len(rows))
	for i := range cost {
		cost[i] = make([]float64, len(cols))
		for j := range cost[i] {
			cost[i][j] = -pairs[[2]int{i, j}]
		}
	}
	sum := 0.0
	for _, x := range metrics.Assign(cost) {
		sum -= cost[x[0]][x[1]]
	}
	return sum / float64(len(p.order))
}

// Overviews: does Ask find every kind of thing that a question about everything is about? The texts are entries of an
// encyclopedia, which people sorted into kinds, such as politicians into mayors, governors and five more. Each question
// asks for all kinds of one thing. It counts how many kinds the cited passages have, and how many of the passages are
// about the thing at all.

const (
	overviewTexts = 6000
	fewKinds      = 3 // a thing with fewer kinds is no question
	fewOfKind     = 3 // and a kind with fewer texts is none
)

// asking is a way to ask, with the most passages that it lists.
type asking struct {
	name, mode string
	passages   int
}

// askings are the ways that are compared: Ask as it answers by itself, Ask with the same room as an overview, and
// overviews that read more or less.
var askings = []asking{{"rules", "", 0}, {"rules_25", "", 25}, {"overview_25", "overview", 25},
	{"overview", "overview", 0}, {"overview_300", "overview", 300}}

// RunOverviews asks every question in every way.
func RunOverviews(ctx context.Context, o Options) (M, error) {
	ctx = scope.With(textutil.WithIDs(ctx, seed), scope.Default)
	p, err := o.open(ctx, set{name: "encyclopedia"})
	if err != nil {
		return nil, err
	}
	defer p.Close()
	texts, err := public.SubjectTexts(ctx, "encyclopedia", seed)
	if err != nil {
		return nil, err
	}
	n := o.N
	if n <= 0 {
		n = overviewTexts
	}
	if err := p.fill(ctx, texts[:min(n, len(texts))]); err != nil {
		return nil, err
	}
	kinds := p.kinds()
	o.Log(fmt.Sprintf("%d texts, %d questions", len(p.order), len(kinds)))
	heads := M{}
	for _, how := range askings {
		h, err := p.ask(ctx, how, kinds)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", how.name, err)
		}
		o.Log(fmt.Sprintf("%s: %v", how.name, h))
		heads[how.name] = h
	}
	return M{"headline": heads, "texts": len(p.order), "questions": len(kinds)}, nil
}

// kinds are the kinds of every thing that has enough of them, and how many texts each has.
func (p *place) kinds() map[string]map[string]int {
	out := map[string]map[string]int{}
	for _, t := range p.right {
		if out[t.Narrow] == nil {
			out[t.Narrow] = map[string]int{}
		}
		out[t.Narrow][t.Finest]++
	}
	maps.DeleteFunc(out, func(_ string, in map[string]int) bool {
		enough := 0
		for _, n := range in {
			if n >= fewOfKind {
				enough++
			}
		}
		return enough < fewKinds
	})
	return out
}

// ask asks for the kinds of every thing, and tells the share of kinds found, the share of passages about the thing, and
// how many passages and milliseconds an answer took.
func (p *place) ask(ctx context.Context, how asking, kinds map[string]map[string]int) (M, error) {
	a, err := p.Asker(ctx)
	if err != nil {
		return nil, err
	}
	var found, right, read, took, first, grouped float64
	for _, thing := range basic.SortedKeys(kinds) {
		q := ask.Request{Question: fmt.Sprintf("What does the collection say about each kind of %s?", spaced(thing)),
			Options: ask.Options{MaxPassages: how.passages}}
		if err := q.ReadMode(how.mode); err != nil {
			return nil, err
		}
		out, err := a.Ask(ctx, q)
		if err != nil {
			return nil, err
		}
		seen, hits := map[string]bool{}, 0
		for _, c := range out.Citations {
			if t := p.right[c.Evidence[0].DocID]; t.Narrow == thing {
				hits++
				seen[t.Finest] = true
			}
		}
		found += float64(len(seen)) / float64(len(kinds[thing]))
		right += float64(hits) / float64(max(1, len(out.Citations)))
		read += float64(len(out.Citations))
		took += out.Stats.TookMS
		if o := out.Overview; o != nil {
			grouped++
			hits := 0
			for _, c := range o.Groups[0].Citations {
				if p.right[out.Citations[c-1].Evidence[0].DocID].Narrow == thing {
					hits++
				}
			}
			first += float64(hits) / float64(len(o.Groups[0].Citations))
		}
	}
	n := float64(len(kinds))
	out := M{"kinds": basic.Round(found/n, 3), "right": basic.Round(right/n, 3), "read": basic.Round(read/n, 1),
		"ms": math.Round(took / n)}
	if grouped > 0 {
		out["first_group_right"] = basic.Round(first/grouped, 3)
	}
	return out, nil
}

// spaced writes a name such as SportsTeam as words.
func spaced(name string) string {
	var b strings.Builder
	for i, r := range name {
		if i > 0 && unicode.IsUpper(r) {
			b.WriteByte(' ')
		}
		b.WriteRune(unicode.ToLower(r))
	}
	return b.String()
}
