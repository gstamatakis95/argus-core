// Tests of labels that a language model gives documents, with a stand-in for the model that knows a few words.

package rest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"

	"google.golang.org/protobuf/types/known/structpb"

	pb "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/clusters/v1"
	gatewayv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/llmgateway/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/documents/clusters"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/jobs"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	kset "github.com/gstamatakis95/argus-knowledge-base/internal/kit/settings"
)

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
		l.do(201, "POST", "/documents", nil, map[string]any{"format": "text", "content": text,
			"ref": fmt.Sprintf("note-%d", n)})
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
	l.want(x.State == pb.LabellingState_LABELLING_STATE_STOPPED && strings.Contains(x.Note, "no credit"), "%v", x)
	m.fail = false
	x = l.starts(`{"maxCalls":5}`)
	l.want(l.grouped("ChangeLabelling", fmt.Sprintf(`{"id":%q,"stop":true}`, x.Id), x) == 200, "stop")
	asked := len(m.steps)
	x = l.labels(x.Id)
	l.want(len(m.steps) == asked && x.State == pb.LabellingState_LABELLING_STATE_STOPPED, "it ran on: %v", x)
}
