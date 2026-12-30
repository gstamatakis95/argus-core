// What came since a moment: the time since then is compared with as much time before it. The numbers need no model.
// A model can be asked to word a report about them.

package clusters

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	pb "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/clusters/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/algo"
	"github.com/gstamatakis95/argus-knowledge-base/internal/clusters/grouping"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/ports/llmgateway"
	"github.com/gstamatakis95/argus-knowledge-base/prompts"
)

const (
	// NewsStep is the step of the LLM Gateway that writes a report.
	NewsStep = "report_clusters"

	day       = 24 * time.Hour
	usually   = 7 * day // how far back news go
	mostNews  = 50
	someCame  = 3  // the documents that make a change worth telling
	toldNews  = 15 // the changes that a model is told
	mostReply = 2000
)

// change is a piece of news as a reporter is told about it.
type change struct {
	Trend   string `json:"trend"`
	What    string `json:"what"` // pattern or topic
	Name    string `json:"name"`
	Came    int32  `json:"came"`
	Before  int32  `json:"came_before"`
	All     int32  `json:"documents"`
	Example string `json:"example,omitempty"`
}

// period is the time that news are about.
type period struct {
	Since, Until time.Time
	Came, Before int32
}

// reporter words what changed.
type reporter interface {
	// Sizes are how many examples it wants and how many characters of each, 0 for none.
	Sizes() (examples, chars int)
	Report(ctx context.Context, p period, all []change) (string, error)
}

// reporters are the algorithms that word a report.
var reporters = algo.NewStage[llmgateway.Generator, reporter]("cluster_news", "numbers")

// init registers the algorithms.
func init() {
	algo.Register(reporters, "numbers", "Says how many documents came and which patterns and topics are new, growing "+
		"or quiet, in a few sentences made from the numbers. Needs no model.", struct{}{},
		func(llmgateway.Generator, struct{}) (reporter, error) { return byNumbers{}, nil })
	algo.Register(reporters, byAModel, "A language model writes a short report from the same numbers and an example "+
		"of each change.", sizes{Examples: 10, Chars: 400}, func(g llmgateway.Generator, z sizes) (reporter, error) {
		return modelReporter{z, g}, nil
	})
}

// News says what came since a moment.
func (s *Service) News(ctx context.Context, sc scope.Scope, m *pb.GetClusterNewsRequest) (*pb.ClusterNews, error) {
	now := time.Now()
	since := now.Add(-usually)
	if m.Since != nil {
		since = m.Since.AsTime()
	}
	if !since.Before(now) || since.Unix() <= 0 {
		return nil, fault.Invalid("since must be a moment in the past")
	}
	out := &pb.ClusterNews{Since: timestamppb.New(since), Before: timestamppb.New(since.Add(since.Sub(now)))}
	var all []change
	var how reporter
	err := s.see(ctx, sc, m.View, func(ctx context.Context, x *sight) error {
		var err error
		if how, out.ByModel, err = choose(ctx, s, reporters, NewsStep, m.UseModel); err != nil {
			return err
		}
		if err := x.news(ctx, since, now, out); err != nil {
			return err
		}
		all, err = x.changes(ctx, how, out.News)
		return err
	})
	if err != nil {
		return nil, err
	}
	ctx, _, err = s.Home.In(ctx, sc)
	if err != nil {
		return nil, err
	}
	out.Report, err = how.Report(ctx, period{since, now, out.Came, out.CameBefore}, all)
	return out, err
}

// tally counts the documents of a cluster by when they came.
type tally struct{ all, came, before int }

// add counts a document that came at a moment.
func (t *tally) add(taken, since, start int64) {
	t.all++
	switch {
	case taken >= since:
		t.came++
	case taken >= start:
		t.before++
	}
}

// trend is what the numbers say, unspecified when nothing much happened.
func (t tally) trend() pb.Trend {
	switch {
	case t.came == t.all:
		return pb.Trend_TREND_NEW
	case t.came >= someCame && t.came >= 2*t.before:
		return pb.Trend_TREND_GROWING
	case t.came == 0 && t.before >= someCame:
		return pb.Trend_TREND_QUIET
	}
	return pb.Trend_TREND_UNSPECIFIED
}

// moved is a cluster with something to tell.
type moved struct {
	tally
	kind pb.Kind
	i    int
}

// news counts the documents of every pattern and topic since a moment and in as much time before it.
func (x *sight) news(ctx context.Context, since, now time.Time, out *pb.ClusterNews) error {
	from, start := since.UnixMicro(), since.Add(since.Sub(now)).UnixMicro()
	patterns, topics := make([]tally, len(x.g.patterns)), make([]tally, len(x.g.topics))
	var total tally
	for i, d := range x.c.docs {
		if x.c.leaf(i) < 0 {
			continue
		}
		p := x.holding(pb.Kind_KIND_PATTERN, i)
		for _, t := range []*tally{&total, &patterns[p], &topics[x.g.topicOf[p]]} {
			t.add(d.taken, from, start)
		}
	}
	out.Came, out.CameBefore = basic.Int32(total.came), basic.Int32(total.before)
	var found []moved
	whole := map[tally]bool{}
	for i, t := range patterns {
		if t.all >= x.g.minSize && t.trend() != 0 {
			found = append(found, moved{t, pb.Kind_KIND_PATTERN, i})
			whole[tally{x.g.topicOf[i], t.all, 0}] = true
		}
	}
	for i, t := range topics {
		if t.all >= x.g.minSize && t.trend() != 0 && !whole[tally{i, t.all, 0}] {
			found = append(found, moved{t, pb.Kind_KIND_TOPIC, i})
		}
	}
	slices.SortStableFunc(found, func(a, b moved) int { return cmp.Compare(b.size(), a.size()) })
	return x.tellNews(ctx, found[:min(len(found), mostNews)], out)
}

// size is how large a change is.
func (t tally) size() int { return max(t.came-t.before, t.before-t.came) }

// tellNews writes the changes with the names of their clusters.
func (x *sight) tellNews(ctx context.Context, found []moved, out *pb.ClusterNews) error {
	for _, m := range found {
		name, err := x.nameOf(ctx, m.kind, m.i)
		if err != nil {
			return err
		}
		n := &pb.News{Trend: m.trend(), Kind: m.kind, Name: name, Came: basic.Int32(m.came),
			CameBefore: basic.Int32(m.before),
			Documents:  basic.Int32(m.all), Id: x.idOf(m.kind, m.i)}
		out.News = append(out.News, n)
	}
	return nil
}

// idOf names a cluster.
func (x *sight) idOf(kind pb.Kind, i int) string {
	if kind == pb.Kind_KIND_TOPIC {
		return x.topicID(i)
	}
	return x.patternID(i)
}

// changes are the largest changes as a reporter is told about them.
func (x *sight) changes(ctx context.Context, how reporter, all []*pb.News) ([]change, error) {
	examples, chars := how.Sizes()
	var ids []string
	for _, n := range all[:min(len(all), examples)] {
		ids = append(ids, centralOf(n.Id))
	}
	body, err := x.s.bodies(ctx, ids)
	if err != nil {
		return nil, err
	}
	var out []change
	for i, n := range all {
		c := change{Trend: strings.ToLower(strings.TrimPrefix(n.Trend.String(), "TREND_")), What: kindWord(n.Kind),
			Name: n.Name, Came: n.Came, Before: n.CameBefore, All: n.Documents}
		if i < len(ids) {
			c.Example = grouping.Short(body[ids[i]].Body, chars)
		}
		out = append(out, c)
	}
	return out, nil
}

// centralOf is the central document of a cluster, from its id.
func centralOf(id string) string { return id[strings.Index(id, ":")+1:] }

// byNumbers makes sentences of the numbers.
type byNumbers struct{}

// Sizes is nothing.
func (byNumbers) Sizes() (examples, chars int) { return 0, 0 }

// Report says how many documents came, how many clusters changed, and which changed the most.
func (byNumbers) Report(_ context.Context, p period, all []change) (string, error) {
	span := days(p.Until.Sub(p.Since))
	out := []string{fmt.Sprintf("%s came in the last %s, after %d in the %s before.", many(int(p.Came), "document"),
		span, p.Before, span)}
	n := map[string]int{}
	for _, c := range all {
		n[c.Trend]++
	}
	var parts []string
	for _, trend := range []string{"new", "growing", "quiet"} {
		if n[trend] > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", n[trend], trend))
		}
	}
	if len(parts) == 0 {
		return out[0] + " No cluster changed much.", nil
	}
	out = append(out, "Of the patterns and topics, "+strings.Join(parts, ", ")+".")
	for _, c := range all[:min(3, len(all))] {
		out = append(out, fmt.Sprintf("“%s”: %s, %d before.", c.Name, many(int(c.Came), "document"), c.Before))
	}
	return strings.Join(out, " "), nil
}

// many is a number with what it counts.
func many(n int, what string) string {
	if n == 1 {
		return "1 " + what
	}
	return fmt.Sprintf("%d %ss", n, what)
}

// days is a length of time in days, or in hours when it is short.
func days(d time.Duration) string {
	if d < 2*day {
		return many(max(1, int(d.Round(time.Hour)/time.Hour)), "hour")
	}
	return many(int(d.Round(day)/day), "day")
}

// modelReporter has a language model write the report.
type modelReporter struct {
	sizes
	gen llmgateway.Generator
}

// Sizes are those of the settings.
func (m modelReporter) Sizes() (examples, chars int) { return m.Examples, m.Chars }

// Report makes one call, none when nothing changed.
func (m modelReporter) Report(ctx context.Context, p period, all []change) (string, error) {
	plain, err := byNumbers{}.Report(ctx, p, all)
	if err != nil || len(all) == 0 {
		return plain, err
	}
	list, err := lines(all[:min(len(all), toldNews)])
	if err != nil {
		return "", err
	}
	var out struct {
		Report string `json:"report"`
	}
	err = ask(ctx, m.gen, question{step: NewsStep, system: prompts.Text("clusters/report"),
		text:   prompts.Fill("clusters/report_message", "numbers", plain, "changes", list),
		answer: map[string]any{"report": aText}}, &out)
	if err != nil {
		return "", err
	}
	return clean(out.Report, mostReply), nil
}

// clean is a text of a model without spaces around it, cut when it is very long. Its line breaks stay.
func clean(s string, most int) string {
	s = strings.TrimSpace(s)
	if r := []rune(s); len(r) > most {
		return string(r[:most]) + "…"
	}
	return s
}
