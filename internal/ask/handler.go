// The argus.ask.v1.AskService handler: each call is bound to its scope (the request's, else the call's). Ask
// streams the plan, one event per read, the citations and the final answer, whose result_json is the whole answer
// in the JSON shape of the REST API; the tools are the agent tools of the MCP server.

package ask

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"time"

	"connectrpc.com/connect"

	askv1 "github.com/gstamatakis95/argus-core/gen/go/argus/ask/v1"
	"github.com/gstamatakis95/argus-core/gen/go/argus/ask/v1/askv1connect"
	commonv1 "github.com/gstamatakis95/argus-core/gen/go/argus/common/v1"
	"github.com/gstamatakis95/argus-core/internal/kit/scope"
	"github.com/gstamatakis95/argus-core/internal/kit/tool"
	"github.com/gstamatakis95/argus-core/internal/knowledge"
	"github.com/gstamatakis95/argus-core/internal/search"
	"github.com/gstamatakis95/argus-core/ports/access"
	"github.com/gstamatakis95/argus-core/ports/llmgateway"
)

// Handler serves AskService over the search domain; Gen, when set, is the model writer.
type Handler struct {
	S     *search.Service
	Gen   llmgateway.Generator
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
	return ctx, &Asker{B: b, Gen: h.Gen}, nil
}

// requestOf reads an AskRequest.
func requestOf(m *askv1.AskRequest) (Request, error) {
	w := search.WhenOf(m.GetAt())
	r := Request{Question: m.GetQuestion(), ValidAt: w.ValidAt, TxAt: w.TxAt, World: m.GetWorld(),
		KnownAt: m.GetKnownAt(), CtxEntities: m.GetCtxEntities(), CtxProperties: m.GetCtxProperties(),
		Models: m.GetModels(), Mode: "rules"}
	if m.GetUseModel() {
		r.Mode = "model"
	}
	if t := m.GetToday(); t != "" {
		d, err := time.Parse("2006-01-02", t)
		if err != nil {
			return r, invalid("today is not a day: '%s'", t)
		}
		r.Today = d
	}
	return r, nil
}

// Ask answers a question and streams how.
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
	out, err := a.Ask(ctx, req)
	if err != nil {
		return codeOf(err)
	}
	return stream(st, out)
}

// stream sends the plan, the reads, the citations and the final answer.
func stream(st *connect.ServerStream[askv1.AskEvent], out map[string]any) error {
	it := m(out["interpretation"])
	plan := fmt.Sprintf("intent %s; world %s; knowledge %s", s(it["intent"]), s(m(it["valid"])["label"]),
		s(m(it["known"])["label"]))
	events := []*askv1.AskEvent{{E: &askv1.AskEvent_Plan{Plan: plan}}}
	for _, rd := range m(out["stats"])["reads"].([]map[string]any) {
		b, _ := json.Marshal(rd)
		events = append(events, &askv1.AskEvent{E: &askv1.AskEvent_Tool{Tool: string(b)}})
	}
	cs := citationsOf(out)
	for _, c := range cs {
		events = append(events, &askv1.AskEvent{E: &askv1.AskEvent_Citation{Citation: c}})
	}
	b, err := json.Marshal(out)
	if err != nil {
		return err
	}
	spend, _ := out["cost_usd"].(float64)
	events = append(events, &askv1.AskEvent{E: &askv1.AskEvent_Final{Final: &askv1.Final{Answer: s(out["answer"]),
		Citations: cs, TimeReading: plan, SpendUsd: spend, Status: s(out["status"]), Writer: s(out["writer"]),
		ResultJson: string(b)}}})
	for _, e := range events {
		if err := st.Send(e); err != nil {
			return err
		}
	}
	return nil
}

// citationsOf are the citations of an answer, each with its first quote.
func citationsOf(out map[string]any) []*askv1.Citation {
	var cs []*askv1.Citation
	for _, c := range out["citations"].([]map[string]any) {
		pc := &askv1.Citation{Kind: s(c["kind"]), Id: s(c["id"])}
		if ev, _ := c["evidence"].([]any); len(ev) > 0 {
			e := m(ev[0])
			pc.Quote = s(e["quote"])
			pc.Span = &commonv1.Span{DocId: s(e["doc_id"]), Start: int32(intOf(e["start"])),
				End:   int32(intOf(e["end"])),
				Quote: s(e["quote"])}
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
	for _, q := range out["questions"].([]map[string]any) {
		qs = append(qs, s(q["q"]))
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

// maySuggest refuses a tool that leaves something for a person to decide to a caller without the right to suggest.
func (h *Handler) maySuggest(ctx context.Context, name string) error {
	if !slices.ContainsFunc(tool.All(nil, h.Extra), func(t tool.Tool) bool { return t.Writes && t.Name == name }) {
		return nil
	}
	s, _ := scope.From(ctx)
	ok, why, err := access.May(ctx, access.FactsSuggest, access.Resource{Tenant: s.Tenant, Namespace: s.Namespace})
	if err != nil {
		return connect.NewError(connect.CodeUnavailable, err)
	}
	if !ok {
		return connect.NewError(connect.CodePermissionDenied, errors.New(why))
	}
	return nil
}

// CallTool runs one agent tool; a tool that cannot answer as asked says so in its result.
func (h *Handler) CallTool(ctx context.Context, r *connect.Request[askv1.CallToolRequest]) (
	*connect.Response[askv1.CallToolResponse], error) {
	ctx, a, err := h.bind(ctx, r.Msg.GetScope())
	if err != nil {
		return nil, codeOf(err)
	}
	name, args := r.Msg.GetName(), []byte(r.Msg.GetArgumentsJson())
	if err := h.maySuggest(ctx, name); err != nil {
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
