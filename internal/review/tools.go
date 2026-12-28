// The agent tools of the review domain: suggest a fact, report a wrong answer, and see what became of either. They are
// the only agent tools that write, and all they write is a suggestion for a person to accept or reject. Names,
// descriptions and input schemas are in tools.json.

package review

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/tool"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
)

//go:embed tools.json
var toolsJSON []byte

var _ tool.Set = Toolset{}

// Toolset offers suggestions to agents.
type Toolset struct{ R *Review }

// Tools lists the tools.
func (Toolset) Tools() []tool.Tool {
	return tool.Parse(toolsJSON)
}

// Call runs one tool. A claim that cannot be taken as made is answered with its error.
func (t Toolset) Call(ctx context.Context, name string, raw []byte) (any, error) {
	run, ok := map[string]func(context.Context, *Review, []byte) (map[string]any, error){"suggest_fact": suggestTool,
		"report_wrong_answer": reportTool, "suggestion_status": statusTool}[name]
	if !ok {
		return nil, tool.Unknown(name)
	}
	r := t.R
	if s, bound := scope.From(ctx); bound {
		var err error
		if r, err = t.R.For(ctx, s); err != nil {
			return nil, err
		}
	}
	if len(raw) == 0 {
		raw = []byte("{}")
	}
	out, err := run(ctx, r, raw)
	var bad *json.UnmarshalTypeError
	var syntax *json.SyntaxError
	switch {
	case errors.As(err, &bad), errors.As(err, &syntax):
		return map[string]any{"error": "the arguments do not fit the tool: " + err.Error()}, nil
	case errors.Is(err, ErrInvalid), errors.Is(err, ErrNotFound), errors.Is(err, knowledge.ErrInvalid),
		errors.Is(err, store.ErrReadOnlyView):
		return map[string]any{"error": strings.TrimPrefix(err.Error(), ErrInvalid.Error()+": ")}, nil
	case err != nil:
		return nil, err
	}
	return out, nil
}

// suggestTool answers suggest_fact.
func suggestTool(ctx context.Context, r *Review, raw []byte) (map[string]any, error) {
	var c FactClaim
	if err := json.Unmarshal(raw, &c); err != nil {
		return nil, err
	}
	return received(r.SuggestFact(ctx, c))
}

// reportTool answers report_wrong_answer.
func reportTool(ctx context.Context, r *Review, raw []byte) (map[string]any, error) {
	var c WrongClaim
	if err := json.Unmarshal(raw, &c); err != nil {
		return nil, err
	}
	return received(r.ReportWrong(ctx, c))
}

// received is what became of a claim, for an agent.
func received(x *Received, err error) (map[string]any, error) {
	if err != nil {
		return nil, err
	}
	out := map[string]any{"status": x.Status, "note": x.Note}
	if x.ID != "" {
		out["id"] = x.ID
	}
	if x.FactID != "" {
		out["fact_id"] = x.FactID
	}
	return out, nil
}

// statusTool answers suggestion_status.
func statusTool(ctx context.Context, r *Review, raw []byte) (map[string]any, error) {
	in := struct {
		ID, Agent string
		Limit     int
	}{Limit: suggestionPage}
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, err
	}
	var where []expr.Expr
	if in.ID != "" {
		where = append(where, expr.Eq("id", in.ID))
	}
	if in.Agent != "" {
		where = append(where, expr.Eq("agent", in.Agent))
	}
	rows, err := r.rows(r.bound(ctx), Suggestions, expr.And(where...))
	if err != nil {
		return nil, err
	}
	if in.ID != "" && len(rows) == 0 {
		return nil, invalid("no suggestion has the id %q", in.ID)
	}
	slices.Reverse(rows)
	items := []any{}
	for _, s := range shownAll(rows[:min(len(rows), min(max(in.Limit, 1), 100))]) {
		st := store.Str(s, "status")
		if st == "open" {
			st = "waiting"
		}
		items = append(items, map[string]any{"id": s["id"], "kind": s["kind"], "status": st, "agent": s["agent"],
			"why": s["why"], "note": s["note"], "fact_id": s["result_id"], "created_at": s["created_at"],
			"decided_at": s["decided_at"]})
	}
	return map[string]any{"total": len(rows), "items": items}, nil
}
