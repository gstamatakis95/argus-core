// Tests of the grader that asks a model, with a fake model.

package answertests

import (
	"context"
	"strings"
	"testing"

	"google.golang.org/protobuf/types/known/structpb"

	pb "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/answertests/v1"
	gatewayv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/llmgateway/v1"
	port "github.com/gstamatakis95/argus-knowledge-base/ports/llmgateway"
)

// fakeModel answers every call with one JSON object and keeps the last request.
type fakeModel struct {
	port.Generator
	says map[string]any
	last *gatewayv1.GenerateRequest
}

// Generate returns what the model says at a cost of a cent.
func (m *fakeModel) Generate(_ context.Context, r *gatewayv1.GenerateRequest) (*gatewayv1.GenerateResponse, error) {
	m.last = r
	st, err := structpb.NewStruct(m.says)
	return &gatewayv1.GenerateResponse{Structured: st, Usage: &gatewayv1.Usage{CostUsd: 0.01}}, err
}

// TestGrade covers a full set of verdicts, one that is missing, and what the model is sent.
func TestGrade(t *testing.T) {
	good := map[string]any{"verdict": "right", "reason": "same plan"}
	m := &fakeModel{says: map[string]any{"expected": good, "statements": []any{
		map[string]any{"verdict": "wrong", "reason": "no date"}}}}
	g := ModelGrader{Gen: m, Ready: func(context.Context) bool { return true }}
	s := Sheet{Run: "aru_1", Question: "Which plan?", Answer: "Summit", Expected: "Summit",
		Statements: []string{"It names the date"}, BudgetUSD: 2}
	got, err := g.Grade(t.Context(), s)
	if err != nil {
		t.Fatal(err)
	}
	if got.Answer.Verdict != pb.Verdict_VERDICT_RIGHT || got.Statements[0].Verdict != pb.Verdict_VERDICT_WRONG ||
		!got.Answer.ByModel || got.SpendUSD != 0.01 {
		t.Fatalf("marks %v", got)
	}
	c := m.last.Context
	if c.Step != Step || c.RunId != "aru_1" || c.BudgetUsd != 2 ||
		!strings.Contains(m.last.Messages[0].Content[0].GetText(), "It names the date") {
		t.Fatalf("request %v", m.last)
	}
	m.says["statements"] = []any{}
	if got, err = g.Grade(t.Context(), s); err != nil || got.Answer.Verdict != pb.Verdict_VERDICT_NOT_GRADED ||
		len(got.Statements) != 1 || got.SpendUSD != 0.01 {
		t.Fatalf("a missing verdict %v %v", got, err)
	}
}

// TestModel covers the name of the model that grades, and that there is none without a gateway.
func TestModel(t *testing.T) {
	g := ModelGrader{Gen: &fakeModel{}, Ready: func(context.Context) bool { return true }}
	if g.Model(t.Context(), nil) == "" || (ModelGrader{}).Model(t.Context(), nil) != "" {
		t.Fatal("the model's name")
	}
}
