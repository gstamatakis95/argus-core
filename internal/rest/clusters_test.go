// Tests of clusters over the real domains: documents come in, patterns and topics are found, a pattern and a topic are
// pinned to the graph, new documents follow, and everything can be taken back. No model is at hand.

package rest

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"

	pb "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/clusters/v1"
	gatewayv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/llmgateway/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/clusters"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/index"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/jobs"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	kset "github.com/gstamatakis95/argus-knowledge-base/internal/kit/settings"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
)

// grouped calls ClustersService, reads the answer into out and returns the status.
func (l client) grouped(method, body string, out proto.Message) int {
	l.t.Helper()
	path, h := (&clusters.Handler{S: l.d.Clusters}).Mount()
	r := httptest.NewRequestWithContext(l.t.Context(), http.MethodPost, path+method, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		l.t.Log(method, w.Body.String())
	} else {
		if err := protojson.Unmarshal(w.Body.Bytes(), out); err != nil {
			l.t.Fatal(err)
		}
	}
	return w.Code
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
	raw := l.do(201, "POST", "/documents", nil, map[string]any{"format": "text", "content": text,
		"ref": fmt.Sprintf("%s-%d", kind, n)})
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
	l.do(200, "DELETE", "/documents/"+denials[0], nil, nil)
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
	index.Embedder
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
	d.Clusters.Embedder = func(context.Context) (index.Embedder, error) { return m, nil }
	for n := 1; n <= 5; n++ {
		l.report("signin", n)
		l.report("backup", 100+n)
	}
	got := l.clusters(`{"topics":2}`)
	l.want(got.View.By == pb.By_BY_MEANING && got.Reading.GetTotal() == 2 && got.Reading.Note == "", "%v", got)
	l.follows(clusters.ReadKind)
	got = l.clusters(`{"topics":2}`)
	l.want(strings.Contains(got.Reading.GetNote(), "out of order") && len(got.Topics) == 2, "%v", got.Reading)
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
	l.do(200, "PUT", "/ui/settings", nil, map[string]any{"merge": true, "settings": map[string]any{
		"algorithms": map[string]any{"cluster_names": map[string]any{"name": "model"}}}})
	got := l.clusters(`{"topics":2}`)
	l.want(got.NamesOn && got.Naming.GetTotal() == 2 && got.Naming.Done == 0 && got.Topics[0].Name == "", "%v", got)
	l.titles(2)
	got = l.clusters(`{"topics":2}`)
	l.want(strings.Contains(got.Naming.GetNote(), "no credit") && len(got.Topics) == 2, "%v", got.Naming)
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
		l.do(200, "DELETE", "/documents/"+id, nil, nil)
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
