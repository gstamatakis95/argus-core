// Tests of what the pictures of the clusters are drawn from: places, growth, numbers of topics, words and the example.

package rest

import (
	"fmt"
	"strings"
	"testing"

	pb "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/clusters/v1"
)

// TestClusterMap looks at the map of two kinds of reports, and into it.
func TestClusterMap(t *testing.T) {
	d, srv := serve(t)
	l := client{t: t, d: d, srv: srv}
	l.reports(12)
	all := l.clusters(`{"topics":2}`)
	m := &pb.ClusterMap{}
	l.want(l.grouped("GetClusterMap", `{"view":{"topics":2}}`, m) == 200 && len(m.Spots) == 2 && len(m.Apart) == 1,
		"%v", m)
	a, b := m.Spots[0], m.Spots[1]
	l.want(a.Documents == 12 && a.Lately == 12 && len(a.Patterns) >= 1 && a.Patterns[0].Name != "", "%v", a)
	between := (a.X-b.X)*(a.X-b.X) + (a.Y-b.Y)*(a.Y-b.Y)
	l.want(between-m.Apart[0]*m.Apart[0] < 1e-6 && m.Apart[0]*m.Apart[0]-between < 1e-6, "%v and %v", between, m.Apart)
	inside := &pb.ClusterMap{}
	l.want(l.grouped("GetClusterMap", fmt.Sprintf(`{"view":{"topics":2},"id":%q}`, a.Id), inside) == 200 &&
		len(inside.Spots) == len(all.Topics[0].Patterns), "%v", inside)
	l.want(l.grouped("GetClusterMap", fmt.Sprintf(`{"id":%q}`, a.Patterns[0].Id), inside) == 200 &&
		len(inside.Spots) == 0 && len(inside.Dots) == 1 && inside.Dots[0].Documents == 12 && inside.Dots[0].Title != "",
		"%v", inside)
	l.want(l.grouped("GetClusterMap", `{"id":"topic:nope"}`, inside) == 404, "a topic that is not there")
}

// TestClusterGrowth looks at the documents over time, of all topics, of one and of a pattern.
func TestClusterGrowth(t *testing.T) {
	d, srv := serve(t)
	l := client{t: t, d: d, srv: srv}
	l.reports(12)
	a := l.clusters(`{"topics":2}`).Topics[0]
	g := &pb.ClusterGrowth{}
	l.want(l.grouped("GetClusterGrowth", `{"view":{"topics":2}}`, g) == 200 && len(g.Growth) == 2 &&
		sum(g.Documents) == 24 && sum(g.Growth[0].Came) == 12 && len(g.Starts) == len(g.Documents), "%v", g)
	l.want(l.grouped("GetClusterGrowth", fmt.Sprintf(`{"view":{"topics":2},"id":%q}`, a.Id), g) == 200 &&
		sum(g.Documents) == 12 && g.Growth[0].Kind == pb.Kind_KIND_PATTERN, "%v", g)
	l.want(l.grouped("GetClusterGrowth", fmt.Sprintf(`{"id":%q}`, a.Patterns[0].Id), g) == 200 && len(g.Growth) == 1 &&
		sum(g.Growth[0].Came) == a.Patterns[0].Documents, "%v", g)
}

// TestClusterLevels looks at how topics split when their number grows.
func TestClusterLevels(t *testing.T) {
	d, srv := serve(t)
	l := client{t: t, d: d, srv: srv}
	l.reports(12)
	v := &pb.ClusterLevels{}
	l.want(l.grouped("GetClusterLevels", `{"view":{"topics":2}}`, v) == 200 && len(v.Trials) == 1 &&
		len(v.Levels) == 2 && v.Levels[1].Topics == 2 && len(v.Levels[1].Groups) == 2, "%v", v)
	per := map[int32]int32{}
	for _, f := range v.Flows {
		per[f.Level] += f.Documents
	}
	l.want(len(per) == 1 && per[0] == 24 && len(v.Flows) == 2, "%v", v.Flows)
}

// TestClusterDetails reads what one topic and one pattern show besides their documents.
func TestClusterDetails(t *testing.T) {
	d, srv := serve(t)
	l := client{t: t, d: d, srv: srv}
	l.reports(12)
	top := l.clusters(`{"topics":2}`).Topics[0]
	c := &pb.Cluster{}
	l.want(l.grouped("GetCluster", fmt.Sprintf(`{"view":{"topics":2},"id":%q}`, top.Id), c) == 200 && c.OfAll == 24 &&
		len(c.Telling) > 2 && c.Telling[0].Documents == 12 && c.Telling[0].Everywhere == 12, "%v", c.Telling)
	l.want(l.grouped("GetCluster", fmt.Sprintf(`{"id":%q}`, top.Patterns[0].Id), c) == 200 && len(c.Example) > 2,
		"%v", c)
	marked, text := 0, strings.Builder{}
	for _, p := range c.Example {
		text.WriteString(p.Text)
		if p.Difference > 0 {
			marked++
			l.want(int(p.Difference) <= len(c.Differences), "%v", p)
		}
	}
	l.want(marked > 1 && strings.Contains(text.String(), "INC-"), "%q", text.String())
}

// sum adds counts.
func sum(all []int32) int32 {
	n := int32(0)
	for _, x := range all {
		n += x
	}
	return n
}
