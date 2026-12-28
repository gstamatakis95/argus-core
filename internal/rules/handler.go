// The argus.rules.v1.RulesService handler. The messages have the fields of the types of this package under the same
// names, so each is carried over as JSON.

package rules

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	rulesv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/rules/v1"
	"github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/rules/v1/rulesv1connect"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
)

// Handler serves RulesService.
type Handler struct {
	R *Rules
}

var _ rulesv1connect.RulesServiceHandler = (*Handler)(nil)

// scopedMessage is a request that names its scope.
type scopedMessage interface {
	GetScope() *commonv1.Scope
}

// codeOf maps refusals to Connect codes.
func codeOf(err error) error {
	switch {
	case errors.Is(err, ErrNotFound):
		return connect.NewError(connect.CodeNotFound, err)
	case errors.Is(err, ErrInvalid):
		return connect.NewError(connect.CodeInvalidArgument, err)
	case errors.Is(err, ErrConflict):
		return connect.NewError(connect.CodeFailedPrecondition, err)
	}
	return err
}

// bind returns the service for the request's scope, else the call's, else its own.
func (h *Handler) bind(ctx context.Context, m scopedMessage) (*Rules, error) {
	s, ok := scope.From(ctx)
	if sc := m.GetScope(); sc.GetTenant() != "" || sc.GetNamespace() != "" {
		var err error
		if s, err = scope.New(sc.GetTenant(), sc.GetNamespace()); err != nil {
			return nil, connect.NewError(connect.CodeInvalidArgument, err)
		}
		ok = true
	}
	if !ok {
		return h.R, nil
	}
	return h.R.For(ctx, s)
}

// who is the caller.
func who(ctx context.Context) string {
	if p, ok := access.PrincipalOf(ctx); ok && p.Subject != "" {
		return p.Subject
	}
	return "reviewer"
}

// answer runs fn for a request and carries what it gives over into a message.
func answer[Q any, P interface {
	*Q
	scopedMessage
}, A any, M interface {
	*A
	proto.Message
}](ctx context.Context, h *Handler, q *connect.Request[Q], fn func(r *Rules, m P) (any, error)) (*connect.Response[A],
	error) {
	r, err := h.bind(ctx, P(q.Msg))
	if err != nil {
		return nil, err
	}
	v, err := fn(r, P(q.Msg))
	if err != nil {
		return nil, codeOf(err)
	}
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	out := new(A)
	if err := (protojson.UnmarshalOptions{DiscardUnknown: true}).Unmarshal(b, M(out)); err != nil {
		return nil, err
	}
	return connect.NewResponse(out), nil
}

// fields is a message under the names of its fields.
type fields map[string]any

// ListRules lists the rules.
func (h *Handler) ListRules(ctx context.Context, q *connect.Request[rulesv1.ListRulesRequest]) (
	*connect.Response[rulesv1.ListRulesResponse], error) {
	return answer[rulesv1.ListRulesRequest, *rulesv1.ListRulesRequest, rulesv1.ListRulesResponse](ctx, h, q,
		func(r *Rules, _ *rulesv1.ListRulesRequest) (any, error) {
			all, err := r.List(ctx)
			return fields{"rules": all}, err
		})
}

// GetRule reads a rule.
func (h *Handler) GetRule(ctx context.Context, q *connect.Request[rulesv1.GetRuleRequest]) (
	*connect.Response[rulesv1.Rule], error) {
	return answer[rulesv1.GetRuleRequest, *rulesv1.GetRuleRequest, rulesv1.Rule](ctx, h, q,
		func(r *Rules, m *rulesv1.GetRuleRequest) (any, error) { return r.Get(ctx, m.GetId()) })
}

// seenAt reads when a person last saw a rule change, the zero time when they do not say.
func seenAt(t *timestamppb.Timestamp) time.Time {
	if t == nil {
		return time.Time{}
	}
	return t.AsTime()
}

// SaveRule keeps a draft.
func (h *Handler) SaveRule(ctx context.Context, q *connect.Request[rulesv1.SaveRuleRequest]) (
	*connect.Response[rulesv1.Rule], error) {
	return answer[rulesv1.SaveRuleRequest, *rulesv1.SaveRuleRequest, rulesv1.Rule](ctx, h, q,
		func(r *Rules, m *rulesv1.SaveRuleRequest) (any, error) {
			return r.Save(ctx, who(ctx), m.GetId(), m.GetSource(), seenAt(m.GetSeen()))
		})
}

// PublishRule makes a draft live.
func (h *Handler) PublishRule(ctx context.Context, q *connect.Request[rulesv1.PublishRuleRequest]) (
	*connect.Response[rulesv1.PublishRuleResponse], error) {
	return answer[rulesv1.PublishRuleRequest, *rulesv1.PublishRuleRequest, rulesv1.PublishRuleResponse](ctx, h, q,
		func(r *Rules, m *rulesv1.PublishRuleRequest) (any, error) {
			rule, n, err := r.Publish(ctx, who(ctx), m.GetId(), Publishing{Now: m.GetNow(), Drop: m.GetDrop(),
				Seen: seenAt(m.GetSeen())})
			return fields{"rule": rule, "started": n}, err
		})
}

// PauseRule stops a rule.
func (h *Handler) PauseRule(ctx context.Context, q *connect.Request[rulesv1.PauseRuleRequest]) (
	*connect.Response[rulesv1.Rule], error) {
	return answer[rulesv1.PauseRuleRequest, *rulesv1.PauseRuleRequest, rulesv1.Rule](ctx, h, q,
		func(r *Rules, m *rulesv1.PauseRuleRequest) (any, error) {
			return r.Pause(ctx, who(ctx), m.GetId(), m.GetWhy())
		})
}

// DeleteRule takes a rule away.
func (h *Handler) DeleteRule(ctx context.Context, q *connect.Request[rulesv1.DeleteRuleRequest]) (
	*connect.Response[rulesv1.DeleteRuleResponse], error) {
	return answer[rulesv1.DeleteRuleRequest, *rulesv1.DeleteRuleRequest, rulesv1.DeleteRuleResponse](ctx, h, q,
		func(r *Rules, m *rulesv1.DeleteRuleRequest) (any, error) {
			return fields{"removed": m.GetId()}, r.Delete(ctx, who(ctx), m.GetId())
		})
}

// RestoreRule makes an earlier version the draft.
func (h *Handler) RestoreRule(ctx context.Context, q *connect.Request[rulesv1.RestoreRuleRequest]) (
	*connect.Response[rulesv1.Rule], error) {
	return answer[rulesv1.RestoreRuleRequest, *rulesv1.RestoreRuleRequest, rulesv1.Rule](ctx, h, q,
		func(r *Rules, m *rulesv1.RestoreRuleRequest) (any, error) {
			return r.Restore(ctx, who(ctx), m.GetId(), int(m.GetVersion()))
		})
}

// GetHistory reads the versions and the history.
func (h *Handler) GetHistory(ctx context.Context, q *connect.Request[rulesv1.GetHistoryRequest]) (
	*connect.Response[rulesv1.GetHistoryResponse], error) {
	return answer[rulesv1.GetHistoryRequest, *rulesv1.GetHistoryRequest, rulesv1.GetHistoryResponse](ctx, h, q,
		func(r *Rules, m *rulesv1.GetHistoryRequest) (any, error) {
			vs, es, err := r.History(ctx, m.GetId())
			return fields{"versions": vs, "entries": es}, err
		})
}

// TryRule plays a text on past changes.
func (h *Handler) TryRule(ctx context.Context, q *connect.Request[rulesv1.TryRuleRequest]) (
	*connect.Response[rulesv1.TryRuleResponse], error) {
	return answer[rulesv1.TryRuleRequest, *rulesv1.TryRuleRequest, rulesv1.TryRuleResponse](ctx, h, q,
		func(r *Rules, m *rulesv1.TryRuleRequest) (any, error) {
			return r.Try(ctx, m.GetSource(), m.GetEntity())
		})
}

// Why explains the last changes of an entity.
func (h *Handler) Why(ctx context.Context, q *connect.Request[rulesv1.WhyRequest]) (
	*connect.Response[rulesv1.WhyResponse], error) {
	return answer[rulesv1.WhyRequest, *rulesv1.WhyRequest, rulesv1.WhyResponse](ctx, h, q,
		func(r *Rules, m *rulesv1.WhyRequest) (any, error) {
			out, err := r.Why(ctx, m.GetEntity())
			return fields{"changes": out}, err
		})
}

// GetCatalog lists what rules can wait for and do.
func (h *Handler) GetCatalog(ctx context.Context, q *connect.Request[rulesv1.GetCatalogRequest]) (
	*connect.Response[rulesv1.Catalog], error) {
	return answer[rulesv1.GetCatalogRequest, *rulesv1.GetCatalogRequest, rulesv1.Catalog](ctx, h, q,
		func(r *Rules, _ *rulesv1.GetCatalogRequest) (any, error) { return r.Catalog(ctx) })
}

// ListRuns lists runs.
func (h *Handler) ListRuns(ctx context.Context, q *connect.Request[rulesv1.ListRunsRequest]) (
	*connect.Response[rulesv1.ListRunsResponse], error) {
	return answer[rulesv1.ListRunsRequest, *rulesv1.ListRunsRequest, rulesv1.ListRunsResponse](ctx, h, q,
		func(r *Rules, m *rulesv1.ListRunsRequest) (any, error) {
			runs, err := r.Runs(ctx, RunFilter{Rule: m.GetRule(), State: m.GetState(), Before: m.GetBefore(),
				Limit: int(m.GetLimit())})
			return fields{"runs": runs}, err
		})
}

// GetRun reads a run with its steps.
func (h *Handler) GetRun(ctx context.Context, q *connect.Request[rulesv1.GetRunRequest]) (
	*connect.Response[rulesv1.GetRunResponse], error) {
	return answer[rulesv1.GetRunRequest, *rulesv1.GetRunRequest, rulesv1.GetRunResponse](ctx, h, q,
		func(r *Rules, m *rulesv1.GetRunRequest) (any, error) {
			run, steps, err := r.Run(ctx, m.GetId())
			return fields{"run": run, "steps": steps}, err
		})
}

// AnswerRun goes on with a run.
func (h *Handler) AnswerRun(ctx context.Context, q *connect.Request[rulesv1.AnswerRunRequest]) (
	*connect.Response[rulesv1.GetRunResponse], error) {
	return answer[rulesv1.AnswerRunRequest, *rulesv1.AnswerRunRequest, rulesv1.GetRunResponse](ctx, h, q,
		func(r *Rules, m *rulesv1.AnswerRunRequest) (any, error) {
			run, steps, err := r.Answer(ctx, who(ctx), m.GetId(), m.GetAnswer())
			return fields{"run": run, "steps": steps}, err
		})
}

// ListConnections lists the connections.
func (h *Handler) ListConnections(ctx context.Context, q *connect.Request[rulesv1.ListConnectionsRequest]) (
	*connect.Response[rulesv1.ListConnectionsResponse], error) {
	return answer[rulesv1.ListConnectionsRequest, *rulesv1.ListConnectionsRequest, rulesv1.ListConnectionsResponse](ctx,
		h, q, func(r *Rules, _ *rulesv1.ListConnectionsRequest) (any, error) {
			all, err := r.Connections(ctx)
			return fields{"connections": all}, err
		})
}

// connectionIn reads a connection to save.
func connectionIn(m *rulesv1.PutConnectionRequest) ConnectionIn {
	return ConnectionIn{Name: m.GetName(), Kind: m.GetKind(), URL: m.GetUrl(), Secret: m.Secret, Tools: m.GetTools()}
}

// OfferTools asks a server for its tools.
func (h *Handler) OfferTools(ctx context.Context, q *connect.Request[rulesv1.PutConnectionRequest]) (
	*connect.Response[rulesv1.OfferToolsResponse], error) {
	return answer[rulesv1.PutConnectionRequest, *rulesv1.PutConnectionRequest, rulesv1.OfferToolsResponse](ctx, h, q,
		func(r *Rules, m *rulesv1.PutConnectionRequest) (any, error) {
			tools, err := r.Offer(ctx, connectionIn(m))
			return fields{"tools": tools}, err
		})
}

// PutConnection saves a connection.
func (h *Handler) PutConnection(ctx context.Context, q *connect.Request[rulesv1.PutConnectionRequest]) (
	*connect.Response[rulesv1.Connection], error) {
	return answer[rulesv1.PutConnectionRequest, *rulesv1.PutConnectionRequest, rulesv1.Connection](ctx, h, q,
		func(r *Rules, m *rulesv1.PutConnectionRequest) (any, error) {
			return r.Connect(ctx, who(ctx), connectionIn(m))
		})
}

// DeleteConnection takes a connection away.
func (h *Handler) DeleteConnection(ctx context.Context, q *connect.Request[rulesv1.DeleteConnectionRequest]) (
	*connect.Response[rulesv1.DeleteConnectionResponse], error) {
	return answer[rulesv1.DeleteConnectionRequest, *rulesv1.DeleteConnectionRequest, rulesv1.DeleteConnectionResponse](
		ctx, h, q, func(r *Rules, m *rulesv1.DeleteConnectionRequest) (any, error) {
			return fields{"removed": m.GetName()}, r.Disconnect(ctx, who(ctx), m.GetName())
		})
}
