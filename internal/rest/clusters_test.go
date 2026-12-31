// Tests of clusters over the real domains: documents come in, patterns and topics are found, a pattern and a topic are
// pinned to the graph, new documents follow, and everything can be taken back. No model is at hand.

package rest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"

	pb "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/clusters/v1"
	gatewayv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/llmgateway/v1"
	recordsv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/records/v1"
	taxonomiesv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/taxonomies/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/documents/clusters"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/docs"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/jobs"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	kset "github.com/gstamatakis95/argus-knowledge-base/internal/kit/settings"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
)

// grouped calls ClustersService, reads the answer into out and returns the status.
func (l client) grouped(method, body string, out proto.Message) int {
	l.t.Helper()
	w := l.rpc(l.d.Clusters.Calls(), method, body)
	return l.answered(method, w, out)
}

// clusters groups the documents.
func (l client) clusters(view string) *pb.Clusters {
	l.t.Helper()
	out := &pb.Clusters{}
	code := l.grouped("GetClusters", `{"view":`+view+`}`, out)
	l.want(code == http.StatusOK, "clusters: %d", code)
	return out
}

// follows runs one job of the clusters.
func (l client) follows(kind string) {
	l.t.Helper()
	if _, err := l.d.Run(l.t.Context(), jobs.Job{Kind: kind, Scope: scope.Default}); err != nil {
		l.t.Fatal(err)
	}
}

// report adds a report of a failed sign-in or of a failed backup about an incident.
func (l client) report(kind string, n int) string {
	l.t.Helper()
	text := fmt.Sprintf("Sign-in service, incident INC-%d.\nAccess denied for user %s from 10.0.%d.7, the session "+
		"token had expired.\nThe login page asks for the password again.", n, strings.Repeat("x", n%7+1), n)
	if kind == "backup" {
		text = fmt.Sprintf("Storage service, incident INC-%d.\nNightly backup of volume vol-%d stopped after %d MB, "+
			"the bucket quota is used up.\nThe snapshot was not restored.", n, n*31, n*977)
	}
	var d map[string]any
	raw := l.do(200, "IngestService/PutDocument",
		map[string]any{"format": "text", "content": text, "ref": fmt.Sprintf("%s-%d", kind, n)})
	if err := json.Unmarshal(raw, &d); err != nil {
		l.t.Fatal(err)
	}
	id, _ := d["id"].(string)
	l.want(id != "", "no document: %v", d)
	return id
}

// incident adds the entity of an incident that a document names.
func (l client) incident(class, doc string, n int) {
	l.t.Helper()
	ctx := scope.With(l.t.Context(), scope.Default)
	name := fmt.Sprintf("INC-%d", n)
	id, err := l.d.Knowledge.AddEntity(ctx, knowledge.NewEntity{ClassID: class, Name: name})
	if err != nil {
		l.t.Fatal(err)
	}
	if err := l.d.Knowledge.Mention(ctx, id, class, "test", []knowledge.Span{{DocID: doc, End: 7,
		Quote: name}}); err != nil {
		l.t.Fatal(err)
	}
}

// linked counts the live facts that point at an entity.
func (l client) linked(entity string) int {
	l.t.Helper()
	n, err := l.d.Knowledge.Store().Count(scope.With(l.t.Context(), scope.Default), knowledge.Assertions,
		expr.And(expr.Eq("object_id", entity), expr.Eq("status", "committed")))
	if err != nil {
		l.t.Fatal(err)
	}
	return n
}

// pinned pins a cluster of the view with two topics.
func (l client) pinned(id, more string) *pb.Pin {
	l.t.Helper()
	out := &pb.Pin{}
	code := l.grouped("PinCluster", fmt.Sprintf(`{"view":{"topics":2},"id":%q%s}`, id, more), out)
	l.want(code == http.StatusOK, "not pinned: %d", code)
	return out
}

// incidents are twelve reports of failed sign-ins and eight of failed backups, each about an incident. It returns the
// first ones.
func (l client) incidents() []string {
	l.t.Helper()
	l.ops(map[string]any{"op": "add_class", "id": "cls_incident", "label": "incident"})
	var denials []string
	for n := 1; n <= 12; n++ {
		id := l.report("signin", n)
		denials = append(denials, id)
		l.incident("cls_incident", id, n)
		if n <= 8 {
			l.incident("cls_incident", l.report("backup", 100+n), 100+n)
		}
	}
	return denials
}

// TestClusters finds patterns and topics, and says what differs in a pattern.
func TestClusters(t *testing.T) {
	d, srv := serve(t)
	l := client{t: t, d: d, srv: srv}
	l.want(l.clusters(`{}`).Documents == 0, "an empty namespace has documents")
	l.incidents()
	got := l.clusters(`{"topics":2}`)
	l.want(got.Documents == 20 && len(got.Topics) == 2 && got.Patterns == 2, "clusters %v", got)
	l.want(got.Loose == 0 && !got.CanReadMeaning, "clusters %v", got)
	top := got.Topics[0]
	l.want(top.Documents == 12 && len(top.Words) > 0 && top.Measures.Gap > 0.3, "topic %v", top)
	p := top.Patterns[0]
	l.want(strings.Contains(p.Name, "[…]") && p.Measures.Separation > 0.5, "pattern %v", p)
	one := &pb.Cluster{}
	l.want(l.grouped("GetCluster", fmt.Sprintf(`{"view":{"topics":2},"id":%q}`, p.Id), one) == 200, "no cluster")
	l.want(one.Documents == 12 && len(one.Listed) == 12 && len(one.Differences) >= 3, "one %v", one)
	l.want(len(one.Classes) == 1 && one.Classes[0].Suggested && one.Classes[0].Documents == 12, "%v", one.Classes)
	for _, bad := range []string{`{"id":"nope"}`, `{"id":"pattern:nope"}`} {
		l.want(l.grouped("GetCluster", bad, one) == 404, "%s is found", bad)
	}
	for _, bad := range []string{`{"topics":101}`, `{"distance":2}`, `{"minSize":-1}`, `{"by":"BY_MEANING"}`} {
		l.want(l.grouped("GetClusters", `{"view":`+bad+`}`, got) == 400, "%s is taken", bad)
	}
}

// TestPinnedClusters pins a pattern and a topic to the graph, adds and deletes documents, and unpins the pattern.
func TestPinnedClusters(t *testing.T) {
	d, srv := serve(t)
	l := client{t: t, d: d, srv: srv}
	denials := l.incidents()
	top := l.clusters(`{"topics":2}`).Topics[0]
	pin := l.pinned(top.Patterns[0].Id, `,"name":"Expired session","linkClassId":"cls_incident"`)
	about := l.pinned(top.Id, "")
	l.want(l.grouped("PinCluster", fmt.Sprintf(`{"view":{"topics":2},"id":%q}`, top.Id), &pb.Pin{}) == 400, "twice")
	l.follows(clusters.FollowKind)
	l.want(l.linked(pin.EntityId) == 12, "the pattern has %d links", l.linked(pin.EntityId))
	l.want(l.linked(about.EntityId) == 1, "the topic has %d links", l.linked(about.EntityId))
	l.incident("cls_incident", l.report("signin", 50), 50)
	l.report("backup", 150)
	l.follows(clusters.FollowKind)
	l.follows(clusters.FollowKind)
	l.want(l.linked(pin.EntityId) == 13, "a new document is not linked: %d", l.linked(pin.EntityId))
	got := l.clusters(`{"topics":2}`)
	l.want(len(got.Pins) == 2 && got.Pins[1].Added == 1 && got.Pins[1].Documents == 13, "pins %v", got.Pins)
	l.want(got.Topics[0].Patterns[0].PinId == pin.Id && got.Topics[0].PinId == about.Id, "marks %v", got.Topics)
	l.do(200, "SourcesService/DeleteSource", map[string]any{"id": denials[0]})
	l.want(l.linked(pin.EntityId) == 12 && l.clusters(`{}`).Pins[1].Documents == 12, "a deleted document stays")
	gone := &pb.UnpinClusterResponse{}
	l.want(l.grouped("UnpinCluster", fmt.Sprintf(`{"pinId":%q}`, pin.Id), gone) == 200, "not unpinned")
	l.want(!gone.EntityKept && l.linked(pin.EntityId) == 0 && len(l.clusters(`{}`).Pins) == 1, "still pinned")
	e, err := l.d.Knowledge.Entity(scope.With(t.Context(), scope.Default), pin.EntityId)
	l.want(err == nil && store.Str(e, "status") == "orphaned", "the entity %v %v", e, err)
	l.want(l.grouped("UnpinCluster", fmt.Sprintf(`{"pinId":%q}`, pin.Id), gone) == 404, "unpinned twice")
}

// reader is an embedding model that knows two subjects. It fails when it is told to.
type reader struct {
	docs.Embedder
	broken bool
	read   int
}

// Name is the name of the model.
func (*reader) Name() string { return "llm:test" }

// Embed reads texts.
func (r *reader) Embed(_ context.Context, texts []string) ([][]float32, error) {
	if r.broken {
		return nil, fmt.Errorf("out of order")
	}
	r.read += len(texts)
	out := make([][]float32, len(texts))
	for i, s := range texts {
		out[i] = []float32{1, 0.1, 0}
		if strings.Contains(s, "backup") {
			out[i] = []float32{0, 0.1, 1}
		}
	}
	return out, nil
}

// TestClustersByMeaning has a model read the documents in the background, says so when it does not answer, and reads
// only what is new.
func TestClustersByMeaning(t *testing.T) {
	d, srv := serve(t)
	l := client{t: t, d: d, srv: srv}
	m := &reader{broken: true}
	d.Clusters.Embedder = func(context.Context) (docs.Embedder, error) { return m, nil }
	for n := 1; n <= 5; n++ {
		l.report("signin", n)
		l.report("backup", 100+n)
	}
	got := l.clusters(`{"topics":2}`)
	l.want(got.View.By == pb.By_BY_MEANING && got.Reading.GetTotal() == 2 && got.Reading.Note == "", "%v", got)
	l.follows(clusters.ReadKind)
	got = l.clusters(`{"topics":2}`)
	l.want(strings.Contains(got.Reading.GetNote(), "did not accept the call") && len(got.Topics) == 2,
		"%v", got.Reading)
	l.want(l.grouped("PinCluster", fmt.Sprintf(`{"view":{"topics":2},"id":%q}`, got.Topics[0].Id), &pb.Pin{}) == 400,
		"a topic that will change is pinned")
	m.broken = false
	l.follows(clusters.ReadKind)
	got = l.clusters(`{"topics":2}`)
	l.want(got.Reading == nil && len(got.Topics) == 2 && got.Topics[0].Measures.Separation > 0.9, "%v", got)
	l.want(m.read == 2, "the model read %d texts", m.read)
	pin := &pb.Pin{}
	l.want(l.grouped("PinCluster", fmt.Sprintf(`{"view":{"topics":2},"id":%q}`, got.Topics[0].Id), pin) == 200, "pin")
	l.report("signin", 60)
	l.report("backup", 160)
	l.follows(clusters.ReadKind)
	l.follows(clusters.FollowKind)
	got = l.clusters(`{"topics":2}`)
	l.want(got.Pins[0].Documents == 6 && got.Pins[0].Added == 1, "%v", got.Pins)
	raw, err := json.Marshal(got.Pins[0].Name)
	l.want(err == nil && len(raw) > 4, "no name")
}

// titler is a language model that names topics after the number it was given. It fails when it is told to.
type titler struct {
	broken bool
	calls  int
	read   string
}

// Generate names the topics of a message.
func (m *titler) Generate(_ context.Context, q *gatewayv1.GenerateRequest) (*gatewayv1.GenerateResponse, error) {
	if m.broken {
		return nil, fmt.Errorf("no credit")
	}
	m.calls++
	m.read = q.Messages[0].Content[0].GetText()
	_, asked, _ := strings.Cut(m.read, "Name these groups:\n")
	var topics []any
	for _, line := range strings.Split(strings.TrimSpace(asked), "\n") {
		var t struct{ Number int }
		if err := json.Unmarshal([]byte(line), &t); err != nil {
			return nil, err
		}
		topics = append(topics, map[string]any{"number": t.Number, "name": fmt.Sprintf("Subject %d", t.Number),
			"summary": "What it is about.", "same_as": t.Number - 1})
	}
	topics = append(topics, map[string]any{"number": 99, "name": "Nobody asked", "summary": "", "same_as": 0})
	st, err := structpb.NewStruct(map[string]any{"topics": topics})
	return &gatewayv1.GenerateResponse{Structured: st}, err
}

// TestNamedTopics turns the names of a language model on: they are written in the background, once, they move no
// document, they stay when documents come, and they go with the documents they were made from.
func TestNamedTopics(t *testing.T) {
	d, srv := serve(t)
	l := client{t: t, d: d, srv: srv}
	m := &titler{broken: true}
	d.Clusters.LLM = m
	kset.InstallLLM(nil)
	var ids []string
	for n := 1; n <= 5; n++ {
		ids = append(ids, l.report("signin", n), l.report("backup", 100+n))
	}
	before := l.clusters(`{"topics":2}`)
	l.want(before.CanName && !before.NamesOn && before.Naming == nil, "names are on: %v", before)
	l.do(200, settings+"Put", map[string]any{"merge": true, "settings": map[string]any{
		"algorithms": map[string]any{"cluster_names": map[string]any{"name": "model"}}}})
	got := l.clusters(`{"topics":2}`)
	l.want(got.NamesOn && got.Naming.GetTotal() == 2 && got.Naming.Done == 0 && got.Topics[0].Name == "", "%v", got)
	l.titles(2)
	got = l.clusters(`{"topics":2}`)
	l.want(strings.Contains(got.Naming.GetNote(), "did not accept the call") && len(got.Topics) == 2, "%v", got.Naming)
	m.broken = false
	l.titles(2)
	got = l.clusters(`{"topics":2}`)
	l.want(got.Naming == nil && m.calls == 1 && strings.Contains(m.read, "10.0."), "%d calls, %v", m.calls, got.Naming)
	for i, x := range got.Topics {
		l.want(x.Id == before.Topics[i].Id && x.Documents == before.Topics[i].Documents, "a name moved documents")
		l.want(strings.HasPrefix(x.Name, "Subject ") && x.Summary != "" && x.SameAsId == got.Topics[1-i].Id, "%v", x)
	}
	l.keepsNames(got.Topics[0], ids)
}

// keepsNames looks at a named topic by itself, adds documents and then deletes the ones it was named after.
func (l client) keepsNames(named *pb.Topic, ids []string) {
	l.t.Helper()
	one := &pb.Cluster{}
	l.grouped("GetCluster", fmt.Sprintf(`{"view":{"topics":2},"id":%q}`, named.Id), one)
	l.want(one.Name == named.Name && one.Summary == named.Summary, "%v", one)
	l.report("signin", 60)
	l.report("backup", 160)
	again := l.clusters(`{"topics":2}`)
	l.want(again.Documents == 12 && again.Naming == nil && again.Topics[0].Name != "", "%v", again)
	for _, id := range ids {
		l.do(200, "SourcesService/DeleteSource", map[string]any{"id": id})
	}
	gone := l.clusters(`{"topics":2}`)
	l.want(gone.Documents == 2 && gone.Topics[0].Name == "" && gone.Naming.GetTotal() > 0, "%v", gone)
}

// titles runs the job that names topics.
func (l client) titles(topics int) {
	l.t.Helper()
	if _, err := l.d.Run(l.t.Context(), jobs.Job{Kind: clusters.NameKind, Scope: scope.Default,
		Payload: json.RawMessage(fmt.Sprintf(`{"topics":%d}`, topics))}); err != nil {
		l.t.Fatal(err)
	}
}

// Tests of what helps people with clusters, without a model and with a stand-in for one: explanations, suggestions,
// groups by a wish, news, the patterns behind documents, and pins of several clusters.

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
	l.scripts(map[string]string{"report_clusters": `{"report":["a","b"]}`})
	raw := l.do(503, "ClustersService/GetClusterNews", map[string]any{"useModel": true,
		"view": map[string]any{"topics": 2}})
	l.want(strings.Contains(string(raw), "in a form that can be read"), "no JSON: %s", raw)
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
	l.do(200, "IngestService/PutDocument", map[string]any{"format": "text", "content": odd, "ref": "canteen"})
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

// Tests of what the pictures of the clusters are drawn from: places, growth, numbers of topics, words and the example.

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

// Tests of clusters by groups that are there already, over the real domains: the fields of records and the subjects of
// a taxonomy, with a person who moves a document and a view inside one subject.

// TestClustersByField uploads records and groups them by one of their fields, and by the kind of their source.
func TestClustersByField(t *testing.T) {
	d, srv := serve(t)
	l := client{t: t, d: d, srv: srv}
	for n := range 12 {
		l.do(200, "IngestService/PutDocument",
			map[string]any{"format": "json", "ref": fmt.Sprintf("event-%d", n),
				"content": fmt.Sprintf(`{"event":"e%d","rule":{"severity":%q},"host":"h%d"}`, n,
					[]string{"high", "low", "low"}[n%3], n)})
	}
	l.report("signin", 1)
	list := &pb.ListClusterSourcesResponse{}
	l.want(l.grouped("ListClusterSources", `{}`, list) == 200 && len(list.Sources) == 5, "sources %v", list)
	l.want(list.Sources[0].By == pb.By_BY_SUBJECT && list.Sources[0].Missing != "", "subjects %v", list.Sources[0])
	var names []string
	for _, c := range list.Sources[3].Choices {
		names = append(names, c.Of)
	}
	l.want(fmt.Sprint(names) == "[field:rule.severity]", "fields %v", names)
	got := l.clusters(`{"by":"BY_FIELD","of":"field:rule.severity"}`)
	l.want(len(got.Topics) == 3 && got.Topics[0].Label == "low" && got.Topics[0].Documents == 8 &&
		got.Topics[2].Rest == pb.Rest_REST_NONE && got.OfName == "rule.severity", "groups %v", got)
	one := l.clusters(`{"inside":{"by":"BY_FIELD","of":"field:rule.severity","label":"high"}}`)
	l.want(one.Documents == 4 && one.AllDocuments == 13 && one.InsideName == "high", "inside %v", one)
}

// TestClustersBySubject drafts a taxonomy and groups the documents by its subjects. A document counts where a person
// put it.
func TestClustersBySubject(t *testing.T) {
	d, srv := serve(t)
	l := client{t: t, d: d, srv: srv}
	tax := l.drafted()
	refunds := l.on(tax, "refund")
	list := &pb.ListClusterSourcesResponse{}
	l.want(l.grouped("ListClusterSources", `{}`, list) == 200 && len(list.Sources[0].Choices) == 1, "%v", list)
	of := list.Sources[0].Choices[0].Of
	l.want(of == tax.Id && list.Sources[0].Choices[0].Name == "Letters", "%v", list.Sources[0])
	view := fmt.Sprintf(`{"by":"BY_SUBJECT","of":%q}`, of)
	before := l.clusters(view)
	l.want(before.Documents == 45 && before.Levels >= 1 && len(before.Topics) >= 3, "%v", before)
	was := topicOf(before, refunds.Id)
	l.want(was != nil && was.Name == refunds.Label && was.Documents >= 13, "%v", was)
	moved := l.letters("garden", 0, 1)[0]
	l.taxonomy(tax.Id)
	l.sorted("PlaceDocument", fmt.Sprintf(`{"taxonomyId":%q,"documentId":%q,"subjectId":%q,"author":{"id":"dana"}}`,
		of, moved, refunds.Id), &taxonomiesv1.PlaceDocumentResponse{})
	after := l.clusters(view)
	l.want(topicOf(after, refunds.Id).Documents == was.Documents+1, "%v after %v", topicOf(after, refunds.Id), was)
	usual, found := l.clusters(`{}`), l.clusters(`{"topics":2}`)
	l.want(usual.View.By == pb.By_BY_SUBJECT && usual.View.Of == of, "a taxonomy goes first: %v", usual.View)
	l.want(found.View.By == pb.By_BY_WORDS && len(found.Topics) == 2, "a number means found topics: %v", found.View)
	inside := l.clusters(fmt.Sprintf(`{"inside":{"by":"BY_SUBJECT","of":%q,"label":%q}}`, of, refunds.Id))
	l.want(inside.Documents == was.Documents+1 && inside.InsideName == refunds.Label, "%v", inside)
	l.want(l.grouped("GetClusters", `{"view":{"by":"BY_SUBJECT","of":"tax_gone"}}`, after) == 400, "a lost taxonomy")
}

// topicOf is the topic with a label.
func topicOf(c *pb.Clusters, label string) *pb.Topic {
	for _, t := range c.Topics {
		if t.Label == label {
			return t
		}
	}
	return nil
}

// TestGroupsMeasuredByMeaning compares groups that are there already by meaning once a model has read the documents,
// and finds topics by meaning inside one of them.
func TestGroupsMeasuredByMeaning(t *testing.T) {
	d, srv := serve(t)
	l := client{t: t, d: d, srv: srv}
	m := &reader{}
	d.Clusters.Embedder = func(context.Context) (docs.Embedder, error) { return m, nil }
	for n := 1; n <= 5; n++ {
		l.report("signin", n)
		l.report("backup", 100+n)
	}
	view := `{"by":"BY_FIELD","of":"source"}`
	got := l.clusters(view)
	l.want(got.Reading == nil && len(got.Topics) == 1 && got.Topics[0].Documents == 10, "%v", got)
	l.follows(clusters.ReadKind)
	got = l.clusters(view)
	l.want(m.read == 2 && got.Topics[0].Measures.Spread > 0.2, "read %d: %v", m.read, got)
	inside := l.clusters(fmt.Sprintf(
		`{"by":"BY_MEANING","topics":2,"inside":{"by":"BY_FIELD","of":"source","label":%q}}`,
		got.Topics[0].Label))
	l.want(m.read == 2 && len(inside.Topics) == 2 && inside.Topics[0].Measures.Separation > 0.9, "%v", inside)
}

// Tests of labels that a language model gives documents, with a stand-in for the model that knows a few words.

// tagger labels by the first of its words that a text has. It leaves out one text the first time it sees it.
type tagger struct {
	mu     sync.Mutex
	words  map[string]string // the label for a word
	draft  []string
	tidy   string // the answer that tidies
	forgot string // a word of a text that it leaves out once
	fail   bool
	mute   int // how many answers from here on hold nothing
	steps  []string
	last   string
}

// Generate answers the step that is asked.
func (m *tagger) Generate(_ context.Context, q *gatewayv1.GenerateRequest) (*gatewayv1.GenerateResponse, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	text := q.Messages[0].Content[0].GetText()
	m.steps, m.last = append(m.steps, q.Context.Step), text
	if m.fail {
		return nil, errors.New("no credit")
	}
	if m.mute > 0 {
		m.mute--
		return &gatewayv1.GenerateResponse{}, nil
	}
	var v map[string]any
	switch {
	case strings.Contains(text, "A sample of the documents"):
		v = map[string]any{"labels": m.drafts()}
	case strings.Contains(text, "The small labels:"):
		v = map[string]any{"labels": []any{map[string]any{"number": 1, "under": 1},
			map[string]any{"number": 2, "under": 0}, map[string]any{"number": 9, "under": 1}}}
	case strings.HasPrefix(text, "Sorted by"):
		if err := json.Unmarshal([]byte(m.tidy), &v); err != nil {
			return nil, err
		}
	default:
		v = map[string]any{"documents": m.sort(text)}
	}
	st, err := structpb.NewStruct(v)
	return &gatewayv1.GenerateResponse{Structured: st}, err
}

// drafts are the labels it proposes.
func (m *tagger) drafts() []any {
	var out []any
	for _, d := range m.draft {
		out = append(out, map[string]any{"name": d, "about": "About " + d})
	}
	return out
}

// sort labels the documents of a message.
func (m *tagger) sort(text string) []any {
	labels, documents, _ := strings.Cut(text, "The documents:")
	known := map[string]int{}
	for line := range strings.Lines(labels) {
		var l struct {
			Number int
			Name   string
		}
		if json.Unmarshal([]byte(line), &l) == nil {
			known[l.Name] = l.Number
		}
	}
	var out []any
	for line := range strings.Lines(documents) {
		var d struct {
			Number int
			Text   string
		}
		if json.Unmarshal([]byte(line), &d) != nil {
			continue
		}
		if m.forgot != "" && strings.Contains(d.Text, m.forgot) {
			m.forgot = ""
			continue
		}
		one := map[string]any{"number": d.Number, "label": 0, "new_label": "", "about": ""}
		for word, label := range m.words {
			if strings.Contains(d.Text, word) {
				if one["label"] = known[label]; known[label] == 0 {
					one["new_label"], one["about"] = label, "About "+label
				}
			}
		}
		out = append(out, one)
	}
	return out
}

// tags gives the clusters the stand-in.
func (l client) tags(m *tagger) {
	l.d.Clusters.LLM = m
	kset.InstallLLM(nil)
}

// labels runs the job of a labelling, and reads the labelling.
func (l client) labels(id string) *pb.Labelling {
	l.t.Helper()
	if _, err := l.d.Run(l.t.Context(), jobs.Job{Kind: clusters.LabelKind, Scope: scope.Default,
		Payload: json.RawMessage(fmt.Sprintf(`{"id":%q}`, id))}); err != nil {
		l.t.Fatal(err)
	}
	list := &pb.ListLabellingsResponse{}
	l.want(l.grouped("ListLabellings", `{}`, list) == 200, "list")
	for _, x := range list.Labellings {
		if x.Id == id {
			return x
		}
	}
	l.t.Fatalf("no labelling %s in %v", id, list)
	return nil
}

// starts starts a labelling.
func (l client) starts(body string) *pb.Labelling {
	l.t.Helper()
	out := &pb.Labelling{}
	l.want(l.grouped("StartLabelling", body, out) == 200, "start %s", body)
	return out
}

// tickets adds five reports of failed sign-ins, four of failed backups and two notes with nothing in common.
func (l client) tickets() {
	for n := range 5 {
		l.report("signin", n)
	}
	for n := range 4 {
		l.report("backup", n)
	}
	for n, text := range []string{"The canteen has soup on Monday.", "Parking is closed for the summer party."} {
		l.do(200, "IngestService/PutDocument",
			map[string]any{"format": "text", "content": text, "ref": fmt.Sprintf("note-%d", n)})
	}
}

// piles are the topics of a view as text.
func piles(c *pb.Clusters) string {
	var out []string
	for _, t := range c.Topics {
		out = append(out, fmt.Sprintf("%s %d", t.Name, t.Documents))
	}
	return strings.Join(out, ", ")
}

// TestLabelDocuments has every document labelled by a criterion, and looks at the labels as topics.
func TestLabelDocuments(t *testing.T) {
	d, srv := serve(t)
	l := client{t: t, d: d, srv: srv}
	l.tickets()
	m := &tagger{words: map[string]string{"Access": "Wrong password", "ackup": "Disk full", "Parking": "No room"},
		draft: []string{"Wrong password", "wrong password."}, forgot: "canteen",
		tidy: `{"groups":[{"name":"Storage","about":"Storage is short","labels":[2,3]},
			{"name":"x","about":"","labels":[1,9]}]}`}
	l.tags(m)
	plan := &pb.LabellingPlan{}
	l.want(l.grouped("PlanLabelling", `{}`, plan) == 200 && plan.Documents == 11 && plan.Texts < 11 && plan.Calls == 3,
		"plan %v", plan)
	each := &pb.LabellingPlan{}
	l.want(l.grouped("PlanLabelling", `{"everyDocument":true}`, each) == 200 && each.Texts == 11, "plan %v", each)
	l.want(len(m.steps) == 0, "a plan asks no model: %v", m.steps)
	x := l.starts(`{"criterion":"root  cause","everyDocument":true,"maxCalls":9,"author":{"id":"dana"}}`)
	l.want(x.State == pb.LabellingState_LABELLING_STATE_RUNNING && x.Criterion == "root cause", "%v", x)
	view := fmt.Sprintf(`{"by":"BY_LABEL","of":%q}`, x.Id)
	l.want(piles(l.clusters(view)) == "Not labelled yet 11", "%s", piles(l.clusters(view)))
	x = l.labels(x.Id)
	l.want(x.State == pb.LabellingState_LABELLING_STATE_DONE && x.Calls == 4 && x.Texts == 11 && x.Left == 0,
		"after the run %v, steps %v", x, m.steps)
	got := l.clusters(view)
	l.want(piles(got) == "Storage 5, Wrong password 5, No label fits 1" && got.Levels == 2 &&
		got.OfName == "root cause",
		"%s, %v", piles(got), got)
	below := l.clusters(fmt.Sprintf(`{"by":"BY_LABEL","of":%q,"level":2}`, x.Id))
	l.want(piles(below) == "Wrong password 5, Disk full 4, No room 1, No label fits 1", "%s", piles(below))
	l.report("signin", 9)
	l.want(strings.Contains(piles(l.clusters(view)), "Not labelled yet 1"), "%s", piles(l.clusters(view)))
	list := &pb.ListLabellingsResponse{}
	l.want(l.grouped("ListLabellings", `{}`, list) == 200 && list.Labellings[0].Left == 1, "new documents: %v", list)
	l.want(l.grouped("ChangeLabelling", fmt.Sprintf(`{"id":%q,"moreCalls":1}`, x.Id), x) == 200, "%v", x)
	x = l.labels(x.Id)
	l.want(x.Texts == 12 && x.Calls == 5 && x.State == pb.LabellingState_LABELLING_STATE_DONE, "goes on: %v", x)
	l.want(piles(l.clusters(view)) == "Wrong password 6, Storage 5, No label fits 1", "%s", piles(l.clusters(view)))
	l.want(l.grouped("DeleteLabelling", fmt.Sprintf(`{"id":%q}`, x.Id), &pb.DeleteLabellingResponse{}) == 200, "delete")
	l.want(l.grouped("GetClusters", `{"view":`+view+`}`, got) != 200, "a labelling that is gone")
}

// TestLabelsAsManyAsWanted puts the small labels under the largest ones when the model leaves more than were asked for.
func TestLabelsAsManyAsWanted(t *testing.T) {
	d, srv := serve(t)
	l := client{t: t, d: d, srv: srv}
	l.tickets()
	l.tags(&tagger{words: map[string]string{"Access": "Wrong password", "ackup": "Disk full", "Parking": "No room"},
		tidy: `{"groups":[]}`})
	x := l.labels(l.starts(`{"groups":1,"everyDocument":true,"maxCalls":9}`).Id)
	l.want(x.State == pb.LabellingState_LABELLING_STATE_DONE, "%v", x)
	top := l.clusters(fmt.Sprintf(`{"by":"BY_LABEL","of":%q}`, x.Id))
	l.want(piles(top) == "Wrong password 9, No label fits 1, No room 1" ||
		piles(top) == "Wrong password 9, No room 1, No label fits 1", "%s", piles(top))
	low := l.clusters(fmt.Sprintf(`{"by":"BY_LABEL","of":%q,"level":2}`, x.Id))
	l.want(strings.Contains(piles(low), "Wrong password 5, Disk full 4"), "%s", piles(low))
}

// TestLabellingEnds stops at the most calls, when the model does not answer and when somebody says so.
func TestLabellingEnds(t *testing.T) {
	d, srv := serve(t)
	l := client{t: t, d: d, srv: srv}
	l.tickets()
	l.want(l.grouped("StartLabelling", `{"maxCalls":3}`, &pb.Labelling{}) == 400, "a start without a model")
	missing := &pb.LabellingPlan{}
	l.want(l.grouped("PlanLabelling", `{}`, missing) == 200 && missing.Missing != "", "%v", missing)
	m := &tagger{words: map[string]string{"Access": "Access"}, tidy: `{"groups":[]}`}
	l.tags(m)
	for _, bad := range []string{`{}`, `{"maxCalls":99999}`, `{"maxCalls":3,"groups":-1}`,
		`{"maxCalls":3,"criterion":"` + strings.Repeat("a", 400) + `"}`} {
		l.want(l.grouped("StartLabelling", bad, &pb.Labelling{}) == 400, "%s", bad)
	}
	x := l.labels(l.starts(`{"maxCalls":1}`).Id)
	l.want(x.State == pb.LabellingState_LABELLING_STATE_STOPPED && x.Calls == 1 && x.Texts == 0 &&
		strings.Contains(x.Note, "1 call"), "%v", x)
	x = l.labels(l.starts(`{"maxCalls":5,"labels":["Access","Storage"," access "]}`).Id)
	l.want(x.State == pb.LabellingState_LABELLING_STATE_DONE && x.Calls == 2 && x.Labels == 2, "own labels: %v", x)
	m.mute = 1
	x = l.labels(l.starts(`{"maxCalls":5,"labels":["Access"]}`).Id)
	l.want(x.State == pb.LabellingState_LABELLING_STATE_DONE && x.Calls == 2 && x.Left == 0, "asked again: %v", x)
	m.fail = true
	x = l.labels(l.starts(`{"maxCalls":5}`).Id)
	l.want(x.State == pb.LabellingState_LABELLING_STATE_STOPPED && strings.HasSuffix(x.Note, "did not accept the call"),
		"%v", x)
	m.fail = false
	x = l.starts(`{"maxCalls":5}`)
	l.want(l.grouped("ChangeLabelling", fmt.Sprintf(`{"id":%q,"stop":true}`, x.Id), x) == 200, "stop")
	asked := len(m.steps)
	x = l.labels(x.Id)
	l.want(len(m.steps) == asked && x.State == pb.LabellingState_LABELLING_STATE_STOPPED, "it ran on: %v", x)
}

// Tests of facts from patterns over the real domains: a pattern is read once, its documents become records, a person
// switches the facts on, new documents follow, and everything can be taken back. No model is at hand but a stand-in.

// answering is a language model with an answer for each step. It keeps what it was asked.
type answering struct {
	answers map[string]string
	asked   map[string]string
	calls   int
}

// Generate gives the answer of the step.
func (m *answering) Generate(_ context.Context, q *gatewayv1.GenerateRequest) (*gatewayv1.GenerateResponse, error) {
	step := q.Context.Step
	m.calls++
	m.asked[step] = q.Messages[0].Content[0].GetText()
	var v map[string]any
	if err := json.Unmarshal([]byte(m.answers[step]), &v); err != nil {
		return nil, fmt.Errorf("no answer for %s", step)
	}
	st, err := structpb.NewStruct(v)
	return &gatewayv1.GenerateResponse{Structured: st}, err
}

// scripts gives the clusters a language model with answers.
func (l client) scripts(answers map[string]string) *answering {
	m := &answering{answers: answers, asked: map[string]string{}}
	l.d.Clusters.LLM = m
	kset.InstallLLM(nil)
	return m
}

// failure adds a message about a failed login.
func (l client) failure(n int, ref string) string {
	l.t.Helper()
	var d map[string]any
	raw := l.do(200, "IngestService/PutDocument", map[string]any{"format": "text", "ref": ref, "content": fmt.Sprintf(
		"Login failed for user %s from 10.0.0.%d on host web-%d after %d attempts.\nThe account stays open.",
		[]string{"anna", "bert", "carl", "dora", "emil", "faye", "gina", "hugo"}[n%8], n, n%3, 3+n%5)})
	if err := json.Unmarshal(raw, &d); err != nil {
		l.t.Fatal(err)
	}
	id, _ := d["id"].(string)
	return id
}

// failures adds some of them and pins their pattern.
func (l client) failures(n int) ([]string, *pb.Pin) {
	l.t.Helper()
	var ids []string
	for i := range n {
		ids = append(ids, l.failure(i+1, fmt.Sprintf("login-%d", i+1)))
	}
	got := l.clusters(`{"topics":1}`)
	pin := &pb.Pin{}
	l.want(l.grouped("PinCluster", fmt.Sprintf(`{"view":{"topics":1},"id":%q}`, got.Topics[0].Patterns[0].Id),
		pin) == 200, "not pinned")
	return ids, pin
}

// reads reads a pinned pattern and returns the kind of records that came of it.
func (l client) reads(body string) *recordsv1.Kind {
	l.t.Helper()
	pin := &pb.Pin{}
	l.want(l.grouped("ReadPattern", body, pin) == 200 && pin.RecordKindId != "", "not read: %v", pin)
	l.follows(clusters.FollowKind)
	l.follow()
	for _, k := range l.kinds().Kinds {
		if k.Id == pin.RecordKindId {
			return k
		}
	}
	l.t.Fatalf("no kind %s", pin.RecordKindId)
	return nil
}

// ruled are the rules of a kind as text.
func ruled(k *recordsv1.Kind) string {
	var out []string
	for _, r := range k.Rules {
		s := r.Field + "=" + strings.ToLower(strings.TrimPrefix(r.Goes.String(), "GOES_")) + ":" + r.Name
		if r.About != "" {
			s += "@" + r.About
		}
		out = append(out, s)
	}
	slices.Sort(out)
	return strings.Join(out, " ")
}

// TestFactsFromAPattern reads a pattern without a model, switches its facts on, and follows its documents.
func TestFactsFromAPattern(t *testing.T) {
	d, srv := serve(t)
	l := client{t: t, d: d, srv: srv}
	ids, pin := l.failures(12)
	k := l.reads(fmt.Sprintf(`{"pinId":%q}`, pin.Id))
	l.want(k.Name == "Login failed" && !k.Active && k.Records == 12 && k.OfTexts, "kind %v", k)
	l.want(ruled(k) == "from_ip=thing:IP address host=thing:Host user=thing:User", "rules %s", ruled(k))
	l.want(len(l.stated()) == 0, "facts before anybody said so: %v", l.stated())
	l.want(l.find(`{"field":"host","values":["web-1"]}`).Total == 4, "not filtered")
	one := &recordsv1.Record{}
	l.want(l.recorded("GetRecord", fmt.Sprintf(`{"id":%q}`, ids[0]), one) == 200 && len(one.Values) == 4, "%v", one)

	k.Rules = append(k.Rules, &recordsv1.Rule{Field: "attempts", Goes: recordsv1.Goes_GOES_FACT, Name: "attempts"})
	k.Active, k.NameField = true, "from_ip"
	l.setKind(k)
	facts := l.stated()
	l.want(len(facts) == 12*4, "%d facts: %s", len(facts), strings.Join(facts, "\n"))
	l.has("10.0.0.1 | user | bert", "10.0.0.1 | host | web-1", "10.0.0.1 | attempts | 4")

	l.failure(40, "login-40")
	l.follows(clusters.FollowKind)
	l.follows(clusters.FollowKind)
	l.follow()
	l.has("10.0.0.40 | user | anna", "10.0.0.40 | host | web-1")
	l.failure(41, "login-40")
	l.follows(clusters.FollowKind)
	l.follow()
	l.has("10.0.0.41 | host | web-2")

	out := &pb.Pin{}
	l.want(l.grouped("ChangePin", fmt.Sprintf(`{"pinId":%q,"leaveOutIds":[%q]}`, pin.Id, ids[0]), out) == 200 &&
		out.Documents == 12 && out.LeftOut == 1, "left out: %v", out)
	l.follows(clusters.FollowKind)
	l.follow()
	l.want(!slices.Contains(l.stated(), "10.0.0.1 | host | web-1"), "a document that was left out still says it")
	l.want(l.grouped("ChangePin", fmt.Sprintf(`{"pinId":%q,"putBackIds":[%q]}`, pin.Id, ids[0]), out) == 200, "back")
	l.follows(clusters.FollowKind)
	l.follow()
	l.has("10.0.0.1 | host | web-1")

	l.want(l.grouped("ReadPattern", fmt.Sprintf(`{"pinId":%q}`, pin.Id), out) == 400, "read twice")
	l.want(l.grouped("UnpinCluster", fmt.Sprintf(`{"pinId":%q}`, pin.Id), &pb.UnpinClusterResponse{}) == 200, "unpin")
	l.follow()
	l.want(len(l.stated()) == 0 && len(l.kinds().Kinds) == 0 && l.find("").Total == 0, "left: %v", l.stated())
}

// TestAPatternLeadsToRecords has a person say that a field of a pattern names people that are records themselves.
func TestAPatternLeadsToRecords(t *testing.T) {
	d, srv := serve(t)
	l := client{t: t, d: d, srv: srv}
	var users []map[string]any
	for i, name := range []string{"anna", "bert", "carl", "dora", "emil", "faye", "gina", "hugo"} {
		users = append(users, map[string]any{"login": name, "name": "Person " + strings.ToUpper(name[:1]),
			"team": []string{"sales", "support"}[i%2], "since": "2025-03-01"})
	}
	l.drop("users.jsonl", users...)
	_, pin := l.failures(12)
	k := l.reads(fmt.Sprintf(`{"pinId":%q}`, pin.Id))
	at := slices.IndexFunc(k.Rules, func(r *recordsv1.Rule) bool { return r.Field == "user" })
	l.want(at >= 0, "rules %s", ruled(k))
	k.Rules[at].RecordKind = l.kindCalled("User").Id
	k.Active, k.NameField = true, "from_ip"
	l.setKind(k)
	l.has("10.0.0.1 | user | Person B", "10.0.0.1 | host | web-1")
	l.lacks("10.0.0.1 | user | bert")
	l.want(l.grouped("UnpinCluster", fmt.Sprintf(`{"pinId":%q}`, pin.Id), &pb.UnpinClusterResponse{}) == 200, "unpin")
	l.follow()
	l.want(!slices.Contains(l.stated(), "10.0.0.1 | user | Person B"), "left: %v", l.stated())
	l.has("Person B | team | support")
}

// TestAModelReadsAPattern has a model name the fields in one call, and reads the pattern again without it.
func TestAModelReadsAPattern(t *testing.T) {
	d, srv := serve(t)
	l := client{t: t, d: d, srv: srv}
	_, pin := l.failures(9)
	ask := fmt.Sprintf(`{"pinId":%q,"useModel":true,"again":true}`, pin.Id)
	l.want(l.grouped("ReadPattern", ask, &pb.Pin{}) == 400, "asked a model that is not there")
	m := l.scripts(map[string]string{"read_pattern": `{"name":"Failed login","fields":[
		{"number":1,"name":"Account","goes":"thing","called":"User","about":0},
		{"number":2,"name":"source IP","goes":"fact","called":"last address","about":1},
		{"number":3,"name":"server","goes":"thing","called":"Machine","about":0},
		{"number":4,"name":"","goes":"nothing","called":"","about":0},
		{"number":9,"name":"nobody asked","goes":"fact","called":"x","about":0}]}`})
	k := l.reads(ask)
	l.want(m.calls == 1 && strings.Contains(m.asked["read_pattern"], "attempts"), "%d calls: %v", m.calls, m.asked)
	l.want(k.Name == "Failed login" && k.Records == 9, "kind %v", k)
	l.want(ruled(k) == "account=thing:User server=thing:Machine source_ip=fact:last address@account", "%s", ruled(k))
	k.Active = true
	l.setKind(k)
	l.has("dora | last address | 10.0.0.3")

	k = l.reads(fmt.Sprintf(`{"pinId":%q,"again":true}`, pin.Id))
	l.want(k.Name == "Login failed" && k.Records == 9 && len(l.kinds().Kinds) == 1, "kinds %v", l.kinds())
	l.want(len(l.stated()) == 0, "facts of the first reading stay: %v", l.stated())
}

// Tests of a cluster that is unpinned while the job that links its documents is at work.

// meanwhile is the graph of the clusters. Before the job connects the documents of a pin, somebody else does
// something, once.
type meanwhile struct {
	clusters.Graph
	first func()
}

// Connect lets the other one go first.
func (g *meanwhile) Connect(ctx context.Context, n clusters.Node, docs []string,
	places func(docs []string) (map[string]clusters.Place, error)) error {
	if g.first != nil {
		do := g.first
		g.first = nil
		do()
	}
	return g.Graph.Connect(ctx, n, docs, places)
}

// TestUnpinnedWhileLinking pins a pattern and unpins it at once, as Undo does, while the job that links its
// documents has started. Nothing that the job writes after that stays.
func TestUnpinnedWhileLinking(t *testing.T) {
	d, srv := serve(t)
	l := client{t: t, d: d, srv: srv}
	l.incidents()
	top := l.clusters(`{"topics":2}`).Topics[0]
	pin := l.pinned(top.Patterns[0].Id, `,"name":"Expired session","linkClassId":"cls_incident"`)
	d.Clusters.Graph = &meanwhile{Graph: d.Clusters.Graph, first: func() {
		gone := &pb.UnpinClusterResponse{}
		l.want(l.grouped("UnpinCluster", fmt.Sprintf(`{"pinId":%q}`, pin.Id), gone) == 200 && !gone.EntityKept,
			"not unpinned")
	}}
	l.follows(clusters.FollowKind)
	ctx := scope.With(t.Context(), scope.Default)
	e, err := d.Knowledge.Entity(ctx, pin.EntityId)
	l.want(err == nil, "%v", err)
	mentions, err := d.Knowledge.Store().Count(ctx, knowledge.Mentions, expr.Eq("entity_id", pin.EntityId))
	l.want(err == nil, "%v", err)
	l.want(len(l.clusters(`{}`).Pins) == 0, "still pinned")
	if n := l.linked(pin.EntityId); n > 0 || mentions > 0 {
		t.Errorf("the cluster is unpinned and its entity is %s, but it has %d live facts and %d mentions that no "+
			"pin will take back", store.Str(e, "status"), n, mentions)
	}
	l.follows(clusters.FollowKind)
	l.follows(clusters.FollowKind)
	if n := l.linked(pin.EntityId); n > 0 {
		t.Errorf("two more jobs later it still has %d live facts", n)
	}
}

// What clusters report about their work.

// TestClustersAreMeasured looks at clusters, pins one and adds a document, and reads what was reported.
func TestClustersAreMeasured(t *testing.T) {
	mem := &telemetry.Memory{}
	telemetry.Use(mem)
	defer telemetry.Use(telemetry.Null{})
	d, srv := serve(t)
	l := client{t: t, d: d, srv: srv}
	l.incidents()
	l.pinned(l.clusters(`{"topics":2}`).Topics[0].Patterns[0].Id, "")
	l.follows(clusters.FollowKind)
	l.report("signin", 50)
	l.follows(clusters.FollowKind)
	for step, want := range map[string]float64{"take": 21, "follow": 1, "read": 0} {
		got := mem.Total("argus.clusters.documents", map[string]string{"step": step})
		l.want(got == want, "%s: %v documents, want %v", step, got, want)
	}
	for _, step := range []string{"take", "load", "group"} {
		took := mem.Total("argus.work.duration", map[string]string{"feature": "clusters", "step": step})
		l.want(took > 0, "%s took no time", step)
	}
	held := mem.Total("argus.clusters.held", nil)
	l.want(held >= 41, "documents in memory: %v", held)
}
