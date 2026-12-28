// The limits that people set for a workspace or a namespace, next to those of the operator, and the calls that read
// and set them.

package llmgateway

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"connectrpc.com/connect"

	gatewayv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/llmgateway/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/config"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
)

// rateLimit is the table of the limits people set.
var rateLimit = &db.Table{Name: "rate_limit", Key: "id", Serial: true, Columns: []db.Column{
	{Name: "id", Type: db.Integer}, {Name: "provider"}, {Name: "model"},
	{Name: "requests_per_minute", Type: db.Integer}, {Name: "tokens_per_minute", Type: db.Integer}, {Name: "set_by"},
	{Name: "set_at", Type: db.Time}}}

// maxLimits is how many limits a workspace or a namespace can have.
const maxLimits = 100

// fixedRules are the limits of the config.
func fixedRules(in []config.Limit, known func(string) bool) ([]rule, error) {
	by := map[gatewayv1.Reach][]*gatewayv1.Limit{}
	var out []rule
	for _, c := range in {
		r := rule{fixed: true, reach: gatewayv1.Reach_REACH_EVERYBODY, limit: &gatewayv1.Limit{Provider: c.Provider,
			Model: c.Model, RequestsPerMinute: c.RequestsPerMinute, TokensPerMinute: c.TokensPerMinute}}
		if c.EachWorkspace {
			r.reach = gatewayv1.Reach_REACH_WORKSPACE
		}
		by[r.reach] = append(by[r.reach], r.limit)
		out = append(out, r)
	}
	for _, limits := range by {
		if err := checkLimits(limits, known); err != nil {
			return nil, fmt.Errorf("models.limits: %w", err)
		}
	}
	return out, nil
}

// checkLimits refuses limits that cannot work: without a number, for a provider that does not exist, or twice for the
// same calls.
func checkLimits(limits []*gatewayv1.Limit, known func(provider string) bool) error {
	seen := map[string]bool{}
	for _, l := range limits {
		k := key(l.GetProvider(), l.GetModel())
		switch {
		case l.GetRequestsPerMinute() < 0 || l.GetTokensPerMinute() < 0:
			return fmt.Errorf("the limit for %s must not be negative", target(l))
		case l.GetRequestsPerMinute() == 0 && l.GetTokensPerMinute() == 0:
			return fmt.Errorf("the limit for %s needs requests_per_minute or tokens_per_minute", target(l))
		case l.GetProvider() != "" && !known(l.GetProvider()):
			return fmt.Errorf("there is no model provider %q", l.GetProvider())
		case seen[k]:
			return fmt.Errorf("there are two limits for %s", target(l))
		}
		seen[k] = true
	}
	return nil
}

// rules are the limits that hold in a scope: the operator's, the workspace's and the namespace's.
func (l *Limiter) rules(ctx context.Context, s scope.Scope) ([]rule, error) {
	l.mu.Lock()
	had, ok := l.saved[s]
	l.mu.Unlock()
	if ok && time.Since(had.at) < limitsTTL {
		return had.rules, nil
	}
	out := slices.Clone(l.Fixed)
	for _, reach := range []gatewayv1.Reach{gatewayv1.Reach_REACH_WORKSPACE, gatewayv1.Reach_REACH_NAMESPACE} {
		limits, err := l.read(ctx, home(s, reach))
		if err != nil {
			return nil, err
		}
		for _, x := range limits {
			out = append(out, rule{limit: x, reach: reach})
		}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.saved == nil {
		l.saved = map[scope.Scope]savedRules{}
	}
	l.saved[s] = savedRules{rules: out, at: time.Now()}
	return out, nil
}

// home is the scope that the limits of a reach are kept in.
func home(s scope.Scope, reach gatewayv1.Reach) scope.Scope {
	if reach == gatewayv1.Reach_REACH_WORKSPACE {
		s.Namespace = all
	}
	return s
}

// read returns the stored limits of one scope, in the order they were given.
func (l *Limiter) read(ctx context.Context, at scope.Scope) ([]*gatewayv1.Limit, error) {
	var out []*gatewayv1.Limit
	err := l.DB.InTx(ctx, at, func(ctx context.Context, tx db.Tx) error {
		rows, err := tx.Select(ctx, rateLimit, db.Query{Order: []expr.Order{expr.Asc("id")}})
		for _, r := range rows {
			out = append(out, &gatewayv1.Limit{Provider: r["provider"].(string), Model: r["model"].(string),
				RequestsPerMinute: int32(r["requests_per_minute"].(int64)),
				TokensPerMinute:   int32(r["tokens_per_minute"].(int64))})
		}
		return err
	})
	return out, err
}

// Set replaces the limits of a workspace or a namespace.
func (l *Limiter) Set(ctx context.Context, s scope.Scope, reach gatewayv1.Reach, limits []*gatewayv1.Limit,
	by string) error {
	at := home(s, reach)
	rows := make([]db.Row, len(limits))
	for i, x := range limits {
		rows[i] = db.Row{"provider": x.GetProvider(), "model": x.GetModel(), "set_by": by, "set_at": time.Now(),
			"requests_per_minute": x.GetRequestsPerMinute(), "tokens_per_minute": x.GetTokensPerMinute()}
	}
	err := l.DB.InTx(ctx, at, func(ctx context.Context, tx db.Tx) error {
		if err := tx.Lock(ctx, key("llm_limits", l.DB.Schema(), at.Key()), false); err != nil {
			return err
		}
		if _, err := tx.Delete(ctx, rateLimit, nil); err != nil || len(rows) == 0 {
			return err
		}
		_, err := tx.Insert(ctx, rateLimit, rateLimit.Names()[1:], rows)
		return err
	})
	l.mu.Lock()
	defer l.mu.Unlock()
	l.saved = nil
	return err
}

// Show lists the limits that hold in a scope with how long a call would wait for each, and the models that pause.
func (l *Limiter) Show(ctx context.Context, s scope.Scope) (*gatewayv1.LimitsResponse, error) {
	rules, err := l.rules(ctx, s)
	if err != nil {
		return nil, err
	}
	var rows []db.Row
	err = l.DB.InTx(ctx, everybody, func(ctx context.Context, tx db.Tx) error {
		var err error
		rows, err = tx.Select(ctx, turn, db.Query{Order: []expr.Order{expr.Asc("name")}})
		return err
	})
	now, busy, out := time.Now(), map[string]moment{}, &gatewayv1.LimitsResponse{}
	for _, r := range rows {
		name, m := r["name"].(string), momentOf(r)
		busy[name] = m
		if parts := strings.Split(name, "\x1f"); parts[0] == "pause" && m.paused.After(now) {
			out.Pauses = append(out.Pauses, &gatewayv1.Pause{Provider: parts[1], Model: parts[2],
				Seconds: m.paused.Sub(now).Seconds()})
		}
	}
	for _, r := range rules {
		x := &gatewayv1.LimitState{Limit: r.limit, Reach: r.reach, Fixed: r.fixed}
		for _, g := range r.gatesOf(s) {
			x.WaitSeconds = max(x.WaitSeconds, g.rate.Next(busy[g.name].full, now, 1).Sub(now).Seconds())
		}
		out.Limits = append(out.Limits, x)
	}
	return out, err
}

// Limits lists the limits that hold in the caller's scope.
func (h *Handler) Limits(ctx context.Context, r *connect.Request[gatewayv1.LimitsRequest]) (
	*connect.Response[gatewayv1.LimitsResponse], error) {
	if h.Limiter == nil {
		return connect.NewResponse(&gatewayv1.LimitsResponse{}), nil
	}
	ctx, cc := withScope(ctx, &gatewayv1.CallContext{Scope: r.Msg.GetScope()})
	out, err := h.Limiter.Show(ctx, scopeOf(ctx, cc))
	if err != nil {
		return nil, codeOf(err)
	}
	return connect.NewResponse(out), nil
}

// SetLimits replaces the limits of the caller's workspace or namespace. Whoever manages the settings of one namespace
// only cannot set those of the workspace.
func (h *Handler) SetLimits(ctx context.Context, r *connect.Request[gatewayv1.SetLimitsRequest]) (
	*connect.Response[gatewayv1.LimitsResponse], error) {
	if h.Limiter == nil {
		return nil, connect.NewError(connect.CodeUnimplemented, errors.New("this gateway keeps no limits"))
	}
	ctx, cc := withScope(ctx, &gatewayv1.CallContext{Scope: r.Msg.GetScope()})
	s, reach := scopeOf(ctx, cc), cmp.Or(r.Msg.GetReach(), gatewayv1.Reach_REACH_WORKSPACE)
	switch reach {
	case gatewayv1.Reach_REACH_NAMESPACE:
	case gatewayv1.Reach_REACH_WORKSPACE:
		ok, why, err := access.May(ctx, access.SettingsManage, access.Resource{Tenant: s.Tenant})
		if err != nil {
			return nil, codeOf(err)
		}
		if !ok {
			return nil, connect.NewError(connect.CodePermissionDenied, errors.New(cmp.Or(why, "not allowed")))
		}
	default:
		return nil, connect.NewError(connect.CodeInvalidArgument,
			errors.New("the limits of everybody are in argus.yaml, under models.limits"))
	}
	limits := r.Msg.GetLimits()
	err := checkLimits(limits, h.Gateway.Has)
	if err == nil && len(limits) > maxLimits {
		err = fmt.Errorf("at most %d limits", maxLimits)
	}
	if err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, err)
	}
	by, _ := access.PrincipalOf(ctx)
	if err := h.Limiter.Set(ctx, s, reach, limits, by.Subject); err != nil {
		return nil, codeOf(err)
	}
	return h.Limits(ctx, connect.NewRequest(&gatewayv1.LimitsRequest{Scope: r.Msg.GetScope()}))
}
