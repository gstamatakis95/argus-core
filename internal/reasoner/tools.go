// The agent tools of the reasoner, for MCP and AskService: questions with proofs, reasons, repairs and the SHACL check.
// They only read. Names, descriptions and input schemas are in tools.json.

package reasoner

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/types/known/timestamppb"

	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	reasonerv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/reasoner/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/tool"
)

//go:embed tools.json
var toolsJSON []byte

var _ tool.Set = Toolset{}

// Toolset offers the reasoner's questions to agents.
type Toolset struct{ S *Service }

// toolArgs are the arguments of every tool here. Each tool reads its own.
type toolArgs struct {
	Thing, Kind, Part, Whole, Relation, Subject, Object, Name, Shapes string
	Names                                                             []string
	Limit                                                             int32
	ValidAt                                                           string `json:"valid_at"`
	TxAt                                                              string `json:"tx_at"`
}

// Tools lists the tools.
func (Toolset) Tools() []tool.Tool {
	return tool.Parse(toolsJSON)
}

// Call runs one tool. A question that cannot be answered as asked is answered with its error.
func (t Toolset) Call(ctx context.Context, name string, raw []byte) (any, error) {
	run, ok := map[string]func(context.Context, *view, toolArgs) (map[string]any, error){"is_a": t.isA,
		"is_part_of": t.isPartOf, "why": t.why, "why_not": t.whyNot, "describe_term": t.describe,
		"check_data": t.check}[name]
	if !ok {
		return nil, tool.Unknown(name)
	}
	var in toolArgs
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &in); err != nil {
			return map[string]any{"error": "the arguments do not fit the tool: " + err.Error()}, nil
		}
	}
	out, err := t.run(ctx, in, run)
	if ce, ok := errors.AsType[*connect.Error](err); ok {
		switch ce.Code() {
		case connect.CodeInvalidArgument, connect.CodeNotFound, connect.CodeResourceExhausted:
			return map[string]any{"error": ce.Message()}, nil
		}
	}
	if err != nil {
		return nil, err
	}
	return out, nil
}

// run opens the view of a call and runs its tool.
func (t Toolset) run(ctx context.Context, in toolArgs,
	run func(context.Context, *view, toolArgs) (map[string]any, error)) (map[string]any, error) {
	at, err := in.at()
	if err != nil {
		return nil, invalid(err)
	}
	v, err := t.S.open(ctx, scope.Of(ctx), at)
	if err != nil {
		return nil, err
	}
	out, err := run(ctx, v, in)
	return out, invalid(err)
}

// at is the point in time a call asks about, nil for now.
func (in toolArgs) at() (*commonv1.TimePoint, error) {
	return PointOf(in.ValidAt, in.TxAt)
}

// PointOf reads a point in time from its two days or instants, nil when both are empty, which is now.
func PointOf(validAt, txAt string) (*commonv1.TimePoint, error) {
	valid, err := timeOf(validAt)
	if err != nil {
		return nil, err
	}
	known, err := timeOf(txAt)
	if err != nil || valid == nil && known == nil {
		return nil, err
	}
	return &commonv1.TimePoint{ValidAt: valid, KnownAt: known}, nil
}

// timeOf reads a day or an instant.
func timeOf(s string) (*timestamppb.Timestamp, error) {
	n, err := bitemporal.NormTime(s)
	if err != nil || n == "" {
		return nil, err
	}
	for _, layout := range []string{time.RFC3339Nano, time.DateOnly} {
		if at, err := time.Parse(layout, n); err == nil {
			return timestamppb.New(at), nil
		}
	}
	return nil, fmt.Errorf("%s is not a day or an instant", s)
}

// known refuses names that nothing has: an agent that misspells a name should not read "unknown" as the answer.
func (v *view) known(ctx context.Context, names ...string) error {
	for _, n := range names {
		n = strings.TrimSpace(n)
		if n == "" {
			return errors.New("a name is empty")
		}
		kind, id, err := v.term(ctx, anyTerm, n)
		if err != nil {
			return err
		}
		if !v.names.known(kind, id) {
			return fmt.Errorf("nothing is called %q", n)
		}
	}
	return nil
}

// question is the statement "subject relation object" of a call.
func (v *view) question(ctx context.Context, in toolArgs) (*reasonerv1.Statement, error) {
	if err := v.known(ctx, in.Subject, in.Object); err != nil {
		return nil, err
	}
	relation := strings.TrimSpace(in.Relation)
	if key := spoken(relation); key == "" || key == "is a" {
		return v.isA(ctx, in.Subject, in.Object)
	}
	if err := v.relation(relation); err != nil {
		return nil, err
	}
	return partOf(in.Subject, in.Object, relation), nil
}

// relation refuses a relation nobody knows. No relation is fine.
func (v *view) relation(name string) error {
	if name == "" {
		return nil
	}
	id, err := v.names.find(relationTerm, name)
	if err == nil && id == "" {
		err = fmt.Errorf("no relation is called %q", name)
	}
	return err
}

// partOf states that something is part of something, by one relation or any.
func partOf(part, whole, relation string) *reasonerv1.Statement {
	return &reasonerv1.Statement{Axiom: &reasonerv1.Statement_PartOf{PartOf: &reasonerv1.PartOf{Part: part,
		Whole: whole, Relation: relation}}}
}

// isA answers is_a.
func (t Toolset) isA(ctx context.Context, v *view, in toolArgs) (map[string]any, error) {
	if err := v.known(ctx, in.Thing, in.Kind); err != nil {
		return nil, err
	}
	r, err := t.S.IsA(ctx, connect.NewRequest(&reasonerv1.IsARequest{Scope: v.scope(), Sub: in.Thing, Sup: in.Kind,
		At: v.at}))
	if err != nil {
		return nil, err
	}
	return answerOf(r.Msg), nil
}

// isPartOf answers is_part_of.
func (t Toolset) isPartOf(ctx context.Context, v *view, in toolArgs) (map[string]any, error) {
	if err := errors.Join(v.known(ctx, in.Part, in.Whole), v.relation(in.Relation)); err != nil {
		return nil, err
	}
	r, err := t.S.IsPartOf(ctx, connect.NewRequest(&reasonerv1.IsPartOfRequest{Scope: v.scope(), Part: in.Part,
		Whole: in.Whole, Relation: in.Relation, At: v.at}))
	if err != nil {
		return nil, err
	}
	out := answerOf(r.Msg)
	out["reading"] = r.Msg.GetReading()
	return out, nil
}

// why answers why.
func (t Toolset) why(ctx context.Context, v *view, in toolArgs) (map[string]any, error) {
	st, err := v.question(ctx, in)
	if err != nil {
		return nil, err
	}
	r, err := t.S.Explain(ctx, connect.NewRequest(&reasonerv1.ExplainRequest{Scope: v.scope(), Statement: st,
		Limit: in.Limit, At: v.at}))
	if err != nil {
		return nil, err
	}
	reasons := []any{}
	for _, x := range r.Msg.GetReasons() {
		reasons = append(reasons, statementsOf(x.GetStatements()))
	}
	return map[string]any{"truth": truthWord(r.Msg.GetTruth()), "reasons": reasons,
		"complete": r.Msg.GetComplete()}, nil
}

// whyNot answers why_not.
func (t Toolset) whyNot(ctx context.Context, v *view, in toolArgs) (map[string]any, error) {
	st, err := v.question(ctx, in)
	if err != nil {
		return nil, err
	}
	r, err := t.S.WhyNot(ctx, connect.NewRequest(&reasonerv1.WhyNotRequest{Scope: v.scope(), Statement: st,
		Limit: in.Limit, At: v.at}))
	if err != nil {
		return nil, err
	}
	would := []any{}
	for _, x := range r.Msg.GetRepairs() {
		would = append(would, map[string]any{"statement": x.GetAdd().GetText(), "side_effects": x.GetSideEffects()})
	}
	out := map[string]any{"truth": truthWord(r.Msg.GetTruth()), "would_follow_with": would}
	if b := r.Msg.GetBlocker(); b != nil {
		out["ruled_out_by"] = proofLines(nil, b, 0)
	}
	return out, nil
}

// describe answers describe_term.
func (t Toolset) describe(ctx context.Context, v *view, in toolArgs) (map[string]any, error) {
	if err := v.known(ctx, in.Name); err != nil {
		return nil, err
	}
	r, err := t.S.Describe(ctx, connect.NewRequest(&reasonerv1.DescribeRequest{Scope: v.scope(), Name: in.Name,
		At: v.at}))
	if err != nil {
		return nil, err
	}
	follows := []any{}
	for _, e := range r.Msg.GetEntailments() {
		follows = append(follows, map[string]any{"text": e.GetText(), "relation": e.GetRelation(),
			"object": e.GetObject()})
	}
	kind := strings.ToLower(strings.TrimPrefix(r.Msg.GetKind().String(), "TERM_KIND_"))
	return map[string]any{"id": r.Msg.GetName(), "label": r.Msg.GetLabel(), "kind": kind, "follows": follows}, nil
}

// check answers check_data.
func (t Toolset) check(ctx context.Context, v *view, in toolArgs) (map[string]any, error) {
	limit := in.Limit
	if limit <= 0 {
		limit = 50
	}
	r, err := t.S.Validate(ctx, connect.NewRequest(&reasonerv1.ValidateRequest{Scope: v.scope(), Shapes: in.Shapes,
		Names: in.Names, Limit: limit, At: v.at}))
	if err != nil {
		return nil, err
	}
	results := []any{}
	for _, x := range r.Msg.GetResults() {
		results = append(results, map[string]any{"entity": x.GetFocus(), "text": x.GetText(),
			"severity": x.GetSeverity(), "only_after_reasoning": x.GetAfterReasoning()})
	}
	return map[string]any{"conforms": r.Msg.GetConforms(), "total": r.Msg.GetTotal(), "results": results}, nil
}

// answerOf shapes an answer: the verdict, the proof as indented lines and the statements it rests on.
func answerOf(a *reasonerv1.Answer) map[string]any {
	out := map[string]any{"truth": truthWord(a.GetTruth()), "answer": a.GetText(),
		"because": statementsOf(a.GetBecause())}
	if a.GetProof() != nil {
		out["proof"] = proofLines(nil, a.GetProof(), 0)
	}
	if a.GetContradictory() {
		out["warning"] = "the statements contradict each other somewhere, so read this with care"
	}
	return out
}

// truthWord is a truth in one word.
func truthWord(t reasonerv1.Truth) string {
	return strings.ToLower(strings.TrimPrefix(t.String(), "TRUTH_"))
}

// statementsOf lists statements by id and words.
func statementsOf(sts []*reasonerv1.Statement) []any {
	out := make([]any, len(sts))
	for i, st := range sts {
		out[i] = map[string]any{"id": st.GetId(), "text": st.GetText()}
	}
	return out
}

// proofLines writes a proof as lines, each premise further in than its conclusion.
func proofLines(out []string, p *reasonerv1.Proof, depth int) []string {
	line := strings.Repeat("  ", depth) + p.GetConclusion()
	if p.GetReason() != "" {
		line += " (" + p.GetReason() + ")"
	}
	out = append(out, line)
	for _, q := range p.GetPremises() {
		out = proofLines(out, q, depth+1)
	}
	return out
}
