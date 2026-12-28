// The argus.ask.v1.AskService handler: each call is bound to its scope (the request's, else the call's). Ask
// streams the plan, one event per read, the citations and the final answer, whose result_json is the whole answer
// in the JSON shape of the REST API. The tools are the agent tools of the MCP server.

package ask

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"connectrpc.com/connect"

	askv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/ask/v1"
	"github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/ask/v1/askv1connect"
	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/agentloop"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/guidance"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	kset "github.com/gstamatakis95/argus-knowledge-base/internal/kit/settings"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/tool"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/internal/search"
	"github.com/gstamatakis95/argus-knowledge-base/ports/llmgateway"
)

// Handler serves AskService over the search domain. Gen, when set, is the model writer, Loop runs Reflect, Infer
// adds what follows by logic and Docs are the live documents.
type Handler struct {
	S     *search.Service
	Gen   llmgateway.Generator
	Loop  agentloop.Runner
	Infer Inferrer
	Docs  Documents
	Extra []tool.Set
}

var _ askv1connect.AskServiceHandler = (*Handler)(nil)

// Mount returns the service's path and handler.
func (h *Handler) Mount(opts ...connect.HandlerOption) (string, http.Handler) {
	return askv1connect.NewAskServiceHandler(h, opts...)
}

// codeOf maps domain errors to Connect codes.
func codeOf(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, ErrInvalid), errors.Is(err, search.ErrInvalid):
		return connect.NewError(connect.CodeInvalidArgument, errors.New(Message(err)))
	case errors.Is(err, ErrNoTool), errors.Is(err, knowledge.ErrNotFound):
		return connect.NewError(connect.CodeNotFound, err)
	}
	return err
}

// bind returns an asker for the request's scope, else the call's.
func (h *Handler) bind(ctx context.Context, sc *commonv1.Scope) (context.Context, *Asker, error) {
	if sc.GetTenant() != "" || sc.GetNamespace() != "" {
		s, err := scope.New(sc.GetTenant(), sc.GetNamespace())
		if err != nil {
			return ctx, nil, connect.NewError(connect.CodeInvalidArgument, err)
		}
		ctx = scope.With(ctx, s)
	}
	b, err := h.S.For(ctx)
	if err != nil {
		return ctx, nil, err
	}
	return ctx, &Asker{B: b, Gen: h.Gen, Loop: h.Loop, Infer: h.Infer, Docs: h.Docs}, nil
}

// requestOf reads an AskRequest.
func requestOf(m *askv1.AskRequest) (Request, error) {
	w := search.WhenOf(m.GetAt())
	r := Request{Question: m.GetQuestion(), ValidAt: w.ValidAt, TxAt: w.TxAt, World: m.GetWorld(),
		KnownAt: m.GetKnownAt(), CtxEntities: m.GetCtxEntities(), CtxProperties: m.GetCtxProperties(),
		Models: m.GetModels(), Mode: "rules", Options: OptionsOf(m), BudgetUSD: m.GetLimits().GetBudgetUsd()}
	if m.GetUseModel() {
		r.Mode = "model"
	}
	var err error
	r.Today, err = DayOf(m.GetToday())
	return r, err
}

// DayOf reads the day that counts as today, the zero time when none is given.
func DayOf(today string) (time.Time, error) {
	if today == "" {
		return time.Time{}, nil
	}
	d, err := time.Parse(time.DateOnly, today)
	if err != nil {
		return d, invalid("today is not a day: '%s'", today)
	}
	return d, nil
}

// OptionsOf reads the options of a request.
func OptionsOf(m *askv1.AskRequest) Options {
	l, k := m.GetLimits(), m.GetRanking()
	o := Included(m.GetInclude())
	o.Reflect = m.GetMode() == askv1.AnswerMode_ANSWER_MODE_REFLECT
	o.MaxFacts, o.MaxPassages, o.Rounds = int(l.GetFacts()), int(l.GetPassages()), int(l.GetRounds())
	o.EvidenceTokens, o.Tokens = int(l.GetEvidenceTokens()), int(l.GetTokens())
	o.Recipe, o.Reranker = k.GetRecipe(), k.GetReranker()
	return o
}

// Included are the options that say what an answer may rest on.
func Included(in *askv1.Include) Options {
	if in == nil {
		return Options{}
	}
	return Options{Facts: in.Facts, Passages: in.Passages, Summaries: in.Summaries, Inferred: in.Inferred,
		Documents: in.Documents, Pending: in.Pending, ReviewedOnly: in.ReviewedOnly, MinConfidence: in.MinConfidence}
}

// Ask answers a question and streams how, each step as soon as it is done.
func (h *Handler) Ask(ctx context.Context, r *connect.Request[askv1.AskRequest],
	st *connect.ServerStream[askv1.AskEvent]) error {
	ctx, a, err := h.bind(ctx, r.Msg.GetScope())
	if err != nil {
		return codeOf(err)
	}
	req, err := requestOf(r.Msg)
	if err != nil {
		return codeOf(err)
	}
	if err := kset.Validate(guidance.OfAnswer(r.Msg.GetGuidance())); err != nil {
		return connect.NewError(connect.CodeInvalidArgument, err)
	}
	ctx, stop := context.WithCancel(guidance.ForAnswer(ctx, r.Msg.GetGuidance()))
	defer stop()
	send := func(e *askv1.AskEvent) {
		if err := st.Send(e); err != nil {
			stop()
		}
	}
	req.Watch = Watch{
		Plan: func(it Interpretation) { send(&askv1.AskEvent{E: &askv1.AskEvent_Plan{Plan: planOf(it)}}) },
		Read: func(rd Read) {
			b, _ := json.Marshal(rd)
			send(&askv1.AskEvent{E: &askv1.AskEvent_Tool{Tool: string(b)}})
		}}
	out, err := a.Ask(ctx, req)
	if err != nil {
		return codeOf(err)
	}
	return conclude(st, out)
}

// planOf says how a question was read.
func planOf(it Interpretation) string {
	return fmt.Sprintf("intent %s, world %s, knowledge %s", it.Intent, it.Valid.Label, it.Known.Label)
}

// conclude sends the citations and the final answer.
func conclude(st *connect.ServerStream[askv1.AskEvent], out *Answer) error {
	cs := citationsOf(out)
	for _, c := range cs {
		if err := st.Send(&askv1.AskEvent{E: &askv1.AskEvent_Citation{Citation: c}}); err != nil {
			return err
		}
	}
	b, err := json.Marshal(out)
	if err != nil {
		return err
	}
	return st.Send(&askv1.AskEvent{E: &askv1.AskEvent_Final{Final: &askv1.Final{Answer: out.Answer, Citations: cs,
		TimeReading: planOf(out.Interpretation), SpendUsd: out.CostUSD, Status: out.Status, Writer: out.Writer,
		ResultJson: string(b), Statements: StatementsOf(out.Statements), Rounds: int32(out.Rounds), Model: out.Model,
		WriterNote: out.WriterNote, InputTokens: int32(out.InputTokens), OutputTokens: int32(out.OutputTokens)}}})
}

// StatementsOf are statements as messages carry them.
func StatementsOf(in []Statement) []*askv1.Statement {
	kinds := map[string]askv1.StatementKind{kindStated: askv1.StatementKind_STATEMENT_KIND_STATED,
		kindConcluded: askv1.StatementKind_STATEMENT_KIND_CONCLUDED,
		kindMissing:   askv1.StatementKind_STATEMENT_KIND_MISSING}
	var list []*askv1.Statement
	for _, x := range in {
		p := &askv1.Statement{Text: x.Text, Kind: kinds[x.Kind]}
		for _, n := range x.Sources {
			p.Citations = append(p.Citations, int32(n))
		}
		list = append(list, p)
	}
	return list
}

// citationsOf are the citations of an answer, each with its first quote.
func citationsOf(out *Answer) []*askv1.Citation {
	var cs []*askv1.Citation
	for _, c := range out.Citations {
		pc := &askv1.Citation{Kind: c.Kind, Id: c.ID, N: int32(c.N), Text: c.Text}
		if len(c.Evidence) > 0 {
			q := c.Evidence[0]
			pc.Quote = q.Quote
			pc.Span = &commonv1.Span{DocId: q.DocID, Start: int32(q.Start), End: int32(q.End), Quote: q.Quote}
		}
		cs = append(cs, pc)
	}
	return cs
}

// Suggest writes starter questions that have an answer.
func (h *Handler) Suggest(ctx context.Context, r *connect.Request[askv1.SuggestRequest]) (
	*connect.Response[askv1.SuggestResponse], error) {
	ctx, a, err := h.bind(ctx, r.Msg.GetScope())
	if err != nil {
		return nil, codeOf(err)
	}
	out, err := a.Suggestions(ctx)
	if err != nil {
		return nil, codeOf(err)
	}
	var qs []string
	for _, q := range out.Questions {
		qs = append(qs, q.Q)
	}
	b, err := json.Marshal(out)
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(&askv1.SuggestResponse{Questions: qs, ResultJson: string(b)}), nil
}

// ListTools lists the agent tools with their input schemas.
func (h *Handler) ListTools(_ context.Context, _ *connect.Request[askv1.ListToolsRequest]) (
	*connect.Response[askv1.ListToolsResponse], error) {
	out := &askv1.ListToolsResponse{}
	for _, t := range tool.All(Tools(), h.Extra) {
		b, err := json.Marshal(t.InputSchema)
		if err != nil {
			return nil, err
		}
		out.Tools = append(out.Tools, &askv1.Tool{Name: t.Name, Description: t.Description,
			InputSchemaJson: string(b)})
	}
	return connect.NewResponse(out), nil
}

// allowed refuses a tool that the caller has no right to.
func allowed(ctx context.Context, extra []tool.Set, name string) error {
	err := tool.Allow(ctx, tool.All(Tools(), extra), name)
	if errors.Is(err, tool.ErrRefused) {
		return connect.NewError(connect.CodePermissionDenied, err)
	}
	if err != nil {
		return connect.NewError(connect.CodeUnavailable, err)
	}
	return nil
}

// CallTool runs one agent tool. A tool that cannot answer as asked says so in its result.
func (h *Handler) CallTool(ctx context.Context, r *connect.Request[askv1.CallToolRequest]) (
	*connect.Response[askv1.CallToolResponse], error) {
	ctx, a, err := h.bind(ctx, r.Msg.GetScope())
	if err != nil {
		return nil, codeOf(err)
	}
	name, args := r.Msg.GetName(), []byte(r.Msg.GetArgumentsJson())
	if err := allowed(ctx, h.Extra, name); err != nil {
		return nil, err
	}
	out, err := a.Call(ctx, name, args, r.Msg.GetModels())
	if errors.Is(err, ErrNoTool) {
		out, err = tool.CallIn(ctx, h.Extra, name, args)
	}
	if err != nil {
		return nil, codeOf(err)
	}
	b, err := json.Marshal(out)
	if err != nil {
		return nil, err
	}
	isErr := false
	if mm, ok := out.(map[string]any); ok {
		_, isErr = mm["error"]
	}
	return connect.NewResponse(&askv1.CallToolResponse{ResultJson: string(b), IsError: isErr}), nil
}
