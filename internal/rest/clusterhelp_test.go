// Tests of what helps people with clusters, without a model and with a stand-in for one: explanations, suggestions,
// groups by a wish, news, the patterns behind documents, and pins of several clusters.

package rest

import (
	"fmt"
	"strings"
	"testing"
	"time"

	pb "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/clusters/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/documents/clusters"
)

// reports adds reports of failed sign-ins and backups, and returns the ids of each.
func (l client) reports(n int) (first, backups []string) {
	l.t.Helper()
	for i := 1; i <= n; i++ {
		first, backups = append(first, l.report("signin", i)), append(backups, l.report("backup", 100+i))
	}
	return first, backups
}

// TestExplainedClusters sums a pattern and a topic up.
func TestExplainedClusters(t *testing.T) {
	d, srv := serve(t)
	l := client{t: t, d: d, srv: srv}
	l.reports(6)
	top := l.clusters(`{"topics":2}`).Topics[0]
	x := &pb.Explanation{}
	ask := func(id, more string) int {
		return l.grouped("ExplainCluster", fmt.Sprintf(`{"view":{"topics":2},"id":%q%s}`, id, more), x)
	}
	l.want(ask(top.Id, "") == 200 && x.Documents == 6 && !x.ByModel && x.About == "" && len(x.Read) == 0, "%v", x)
	l.want(len(x.Points) == 3 && strings.HasPrefix(x.Points[0], "6 documents came in, all on ") &&
		strings.Contains(x.Points[1], "(100%) follow the pattern"), "points %q", x.Points)
	l.want(ask(top.Patterns[0].Id, "") == 200 && len(x.Points) >= 1, "pattern %v", x)
	l.want(ask("topic:nope", "") == 404 && ask(top.Id, `,"useModel":true`) == 400, "taken")
}

// TestExplainedByModel has a model add to what can be counted about a topic.
func TestExplainedByModel(t *testing.T) {
	d, srv := serve(t)
	l := client{t: t, d: d, srv: srv}
	l.reports(6)
	top := l.clusters(`{"topics":2}`).Topics[0]
	x := &pb.Explanation{}
	ask := func(id, more string) int {
		return l.grouped("ExplainCluster", fmt.Sprintf(`{"view":{"topics":2},"id":%q%s}`, id, more), x)
	}
	m := l.scripts(map[string]string{"explain_cluster": `{"about":" Sign-ins fail. ","cause":"The token had expired.",
		"next":["Look at the token","",  "a","b","c","d"]}`})
	l.want(ask(top.Id, "") == 200 && m.calls == 0, "a model was asked without a wish")
	l.want(ask(top.Id, `,"useModel":true`) == 200 && x.ByModel && x.About == "Sign-ins fail." && x.Cause != "", "%v", x)
	l.want(len(x.Next) == 4 && len(x.Read) == 6 && strings.Contains(m.asked["explain_cluster"], "INC-"), "%v", x)
	m.answers = nil
	l.want(ask(top.Id, `,"useModel":true`) == 503, "a model that does not answer")
}

// TestClusterNews compares two stretches of time. The later one gets twice as many reports as there were, so that
// it counts as growth however long the test takes and however much of the first stretch it looks back on.
func TestClusterNews(t *testing.T) {
	d, srv := serve(t)
	l := client{t: t, d: d, srv: srv}
	l.reports(4)
	news := &pb.ClusterNews{}
	l.want(l.grouped("GetClusterNews", `{"view":{"topics":2}}`, news) == 200 && news.Came == 8, "%v", news)
	l.want(len(news.News) == 2 && news.News[0].Trend == pb.Trend_TREND_NEW && news.News[0].Came == 4 &&
		strings.HasPrefix(news.Report, "8 documents came in the last 7 days"), "%v", news)
	time.Sleep(20 * time.Millisecond)
	since := time.Now().UTC().Format(time.RFC3339Nano)
	for i := range 8 {
		l.report("signin", 50+i)
	}
	ask := fmt.Sprintf(`{"view":{"topics":2},"since":%q`, since)
	l.want(l.grouped("GetClusterNews", ask+`}`, news) == 200 && news.Came == 8, "%v", news)
	l.want(len(news.News) >= 1 && news.News[0].Trend == pb.Trend_TREND_GROWING && news.News[0].Came == 8, "%v", news)
	m := l.scripts(map[string]string{"report_clusters": `{"report":"More sign-ins fail."}`})
	l.want(l.grouped("GetClusterNews", ask+`,"useModel":true}`, news) == 200 && news.ByModel &&
		news.Report == "More sign-ins fail." && strings.Contains(m.asked["report_clusters"], "growing"), "%v", news)
	l.want(l.grouped("GetClusterNews", `{"since":"2999-01-01T00:00:00Z"}`, news) == 400, "news from the future")
}

// TestRegroupedClusters sorts topics by words and by a wish.
func TestRegroupedClusters(t *testing.T) {
	d, srv := serve(t)
	l := client{t: t, d: d, srv: srv}
	l.reports(5)
	out := &pb.RegroupClustersResponse{}
	l.want(l.grouped("RegroupClusters", `{"view":{"topics":2},"wish":"access denied, coffee"}`, out) == 200, "words")
	l.want(len(out.Groups) == 1 && out.Groups[0].Name == "access denied" && out.Groups[0].Documents == 5 &&
		len(out.Rest) == 1 && !out.ByModel && out.View.Topics == 2, "%v", out)
	l.want(l.grouped("RegroupClusters", `{"wish":" "}`, out) == 400, "no wish")
	m := l.scripts(map[string]string{"regroup_clusters": `{"groups":[
		{"name":"Limits","summary":"Something ran out","topics":[1,2,7]},{"name":"Again","summary":"","topics":[2]}]}`})
	l.want(l.grouped("RegroupClusters", `{"view":{"topics":2},"wish":"by cause","useModel":true}`, out) == 200, "wish")
	l.want(len(out.Groups) == 1 && out.Groups[0].Documents == 10 && len(out.Rest) == 0 && out.ByModel &&
		strings.Contains(m.asked["regroup_clusters"], "by cause"), "%v", out)

	parts := out.Groups[0].Topics
	pin := l.pinned(parts[0].Id, fmt.Sprintf(`,"name":"Limits","withIds":[%q]`, parts[1].Id))
	l.want(pin.Documents == 10, "pin %v", pin)
	got := l.clusters(`{"topics":2}`)
	l.want(got.Topics[0].PinId == pin.Id && got.Topics[1].PinId == pin.Id, "both are pinned: %v", got.Topics)
	l.report("backup", 190)
	l.follows(clusters.FollowKind)
	l.follows(clusters.FollowKind)
	l.want(l.clusters(`{"topics":2}`).Pins[0].Documents == 11, "a new document does not follow")
	bad := fmt.Sprintf(`{"view":{"topics":2},"id":%q,"withIds":[%q]}`, parts[0].Id, got.Topics[0].Patterns[0].Id)
	l.want(l.grouped("PinCluster", bad, &pb.Pin{}) == 400, "a topic with a pattern")
}

// odd is a note in the words of none of the others.
const odd = "Lunch in the canteen is lentil soup with fresh bread and apple pie on Friday"

// TestCheckedClusters finds a document that does not belong, has a model look at it, and pins the topic without it.
func TestCheckedClusters(t *testing.T) {
	d, srv := serve(t)
	l := client{t: t, d: d, srv: srv}
	l.reports(12)
	l.do(201, "POST", "/documents", nil, map[string]any{"format": "text", "content": odd, "ref": "canteen"})
	out := &pb.CheckClustersResponse{}
	l.want(l.grouped("CheckClusters", `{"view":{"topics":1}}`, out) == 200 && !out.ByModel, "%v", out)
	split := l.advice(out, pb.Advice_ADVICE_SPLIT)
	l.want(split != nil && len(split.Parts) == 2 && split.Kind == pb.Kind_KIND_TOPIC, "%v", out)
	out = &pb.CheckClustersResponse{}
	l.want(l.grouped("CheckClusters", `{"view":{"topics":2}}`, out) == 200, "check")
	misfit := l.advice(out, pb.Advice_ADVICE_MISFIT)
	l.want(misfit != nil && len(misfit.Misfits) == 1 && misfit.Misfits[0].Line == odd, "%v", out)
	m := l.scripts(map[string]string{"check_clusters": `{"suggestions":[{"number":1,"holds":true,"why":"It is lunch."},
		{"number":2,"holds":false,"why":""},{"number":3,"holds":false,"why":""}]}`})
	all := len(out.Suggestions)
	l.want(l.grouped("CheckClusters", `{"view":{"topics":2},"useModel":true}`, out) == 200 && out.ByModel, "model")
	l.want(len(out.Suggestions) == 1 && out.Suggestions[0].Why == "It is lunch." && int(out.Dropped) == all-1 &&
		strings.Contains(m.asked["check_clusters"], "lentil"), "%v", out)

	bad := fmt.Sprintf(`{"view":{"topics":2},"id":%q,"withoutIds":["nope"]}`, misfit.Id)
	l.want(l.grouped("PinCluster", bad, &pb.Pin{}) == 400, "without a document that is not in it")
	id := misfit.Misfits[0].Id
	pin := l.pinned(misfit.Id, fmt.Sprintf(`,"withoutIds":[%q]`, id))
	l.want(pin.LeftOut == 1 && pin.Documents == 12, "pin %v", pin)
	l.follows(clusters.FollowKind)
	l.follows(clusters.FollowKind)
	l.want(l.clusters(`{"topics":2}`).Pins[0].Documents == 12, "it came back")
}

// advice is the first suggestion of a kind.
func (l client) advice(out *pb.CheckClustersResponse, a pb.Advice) *pb.Suggestion {
	for _, s := range out.Suggestions {
		if s.Advice == a {
			return s
		}
	}
	return nil
}

// TestPatternsBehindDocuments says which patterns some documents follow, and starts no work for it.
func TestPatternsBehindDocuments(t *testing.T) {
	d, srv := serve(t)
	l := client{t: t, d: d, srv: srv}
	first, backups := l.reports(5)
	ask := fmt.Sprintf(`{"documentIds":[%q,%q,%q,"gone"]}`, first[0], first[1], backups[0])
	out := &pb.FindClustersResponse{}
	l.want(l.grouped("FindClusters", ask, out) == 200 && out.Unknown == 4 && len(out.Patterns) == 0, "%v", out)
	l.clusters(`{}`)
	l.want(l.grouped("FindClusters", ask, out) == 200 && out.Unknown == 1 && len(out.Patterns) == 2, "%v", out)
	p := out.Patterns[0]
	l.want(p.Documents == 5 && len(p.DocumentIds) == 2 && strings.Contains(p.Name, "[…]") && p.PinId == "", "%v", p)
	l.want(l.grouped("GetCluster", fmt.Sprintf(`{"id":%q}`, p.Id), &pb.Cluster{}) == 200, "the pattern is not there")
}
