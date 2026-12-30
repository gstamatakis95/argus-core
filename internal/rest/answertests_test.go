// Tests of the answer tests over the real domains: Ask, the graph, the queue and the deletion of a document.

package rest

import (
	"errors"
	"testing"

	"google.golang.org/protobuf/proto"

	pb "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/answertests/v1"
	askv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/ask/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/answers/answertests"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/jobs"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
)

// tested runs questions against the loaded namespace and returns their results.
func (l client) tested(o *pb.AskOptions, qs ...*pb.Question) []*pb.Result {
	l.t.Helper()
	ctx, s := l.t.Context(), l.d.Tests
	d, err := s.PutDataset(ctx, "default", &pb.Dataset{Name: "Plans"})
	if err != nil {
		l.t.Fatal(err)
	}
	if _, err := s.PutQuestions(ctx, "default", d.Id, qs, nil); err != nil {
		l.t.Fatal(err)
	}
	run, err := s.StartRun(ctx, scope.Default, &pb.StartRunRequest{DatasetId: d.Id, UseModel: true, Grade: true,
		Ask: o})
	if err != nil {
		l.t.Fatal(err)
	}
	w := &jobs.Worker{Store: l.d.Jobs, Kinds: []string{answertests.JobKind}, Handler: l.d.Run}
	for range qs {
		if _, err := w.RunOnce(ctx); err != nil {
			l.t.Fatal(err)
		}
	}
	rs, _, err := s.Results(ctx, "default", run.Id)
	if err != nil {
		l.t.Fatal(err)
	}
	return rs
}

// TestAnswerTests asks for a fact, an unknown thing, and rows of the graph, with no model at hand.
func TestAnswerTests(t *testing.T) {
	l := loaded(t)
	plan := func(value string) *pb.Question {
		return &pb.Question{Text: "Which plan does Acme Corp subscribe to?", Checks: &pb.Checks{Facts: []*pb.Fact{
			{Subject: "Acme Corp", Property: "subscribes to", Value: value}}}}
	}
	query := func(rows ...string) *pb.Question {
		return &pb.Question{Text: "Who is on Summit?", Checks: &pb.Checks{Sparql: &pb.Sparql{Rows: rows, Query: l.named(
			"SELECT ?a WHERE { ?s ont:subscribes_to /rdfs:label 'Summit' ; rdfs:label ?a }")}}}
	}
	early := query()
	early.AsOf = "1990-01-01"
	broken := query("x")
	broken.Checks.Sparql.Query = "SELECT nope"
	worded := plan("Summit")
	worded.Checks.Answer = "The Summit plan"
	rs := l.tested(nil,
		plan("Summit"), plan("Launch"), query("Cobalt Inc", "Acme Corp"), query("Acme Corp"), broken, worded,
		&pb.Question{Text: "Who won the chess final in Reykjavik?", Checks: &pb.Checks{Unknown: true}})
	for i, want := range []pb.Verdict{1, 3, 1, 3, 4, 4, 1} {
		l.want(rs[i].Done && rs[i].Verdict == want, "question %d: %v", i, rs[i])
	}
	l.want(rs[0].Answer.Text != "" && len(rs[0].Answer.Citations) > 0 && rs[0].Answer.Citations[0].Quote != "",
		"the answer is kept %v", rs[0].Answer)
	for _, d := range l.items("/ui/documents", nil) {
		l.do(200, "DELETE", "/documents/"+d["id"].(string), nil, nil)
	}
	got, _, err := l.d.Tests.Results(t.Context(), "default", rs[0].RunId)
	l.want(err == nil && got[0].Answer.Erased && got[0].Answer.Text == "" && got[0].Verdict == 1,
		"the words of deleted documents are gone %v %v", got, err)
}

// TestAnswerTestsAskOptions asks with passages only, and refuses options that leave nothing to answer from.
func TestAnswerTestsAskOptions(t *testing.T) {
	l, no := loaded(t), proto.Bool(false)
	rs := l.tested(&pb.AskOptions{Include: &askv1.Include{Facts: no}}, &pb.Question{
		Text: "Which plan does Acme Corp subscribe to?", Checks: &pb.Checks{Unknown: true}})
	l.want(len(rs[0].Answer.GetCitations()) > 0, "an answer from passages %v", rs[0])
	for _, c := range rs[0].Answer.GetCitations() {
		l.want(c.Kind == "passage", "a citation that is no passage %v", c)
	}
	said := map[string]bool{}
	for _, day := range []string{"2026-07-20", "2020-07-20"} {
		rs = l.tested(&pb.AskOptions{Today: day}, &pb.Question{Text: "What did Acme Corp subscribe to 2 months ago?",
			Checks: &pb.Checks{Unknown: true}})
		said[rs[0].Answer.Text] = true
	}
	l.want(len(said) == 2, "the day does not matter: %v", said)
	for _, o := range []*pb.AskOptions{{Include: &askv1.Include{Facts: no, Passages: no}},
		{Limits: &askv1.Limits{BudgetUsd: 1}}, {Today: "yesterday"}} {
		_, err := l.d.Tests.StartRun(t.Context(), scope.Default, &pb.StartRunRequest{DatasetId: "any", Ask: o})
		l.want(errors.Is(err, fault.ErrInvalid), "refused %v: %v", o, err)
	}
}
