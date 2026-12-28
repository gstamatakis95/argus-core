// What the access domain reports: a count, a latency and a trace span for each of its calls, and every decision with
// who made it and how it went. The tags never name a person, a workspace or an address.

package service

import (
	"context"
	"path"
	"time"

	"connectrpc.com/connect"

	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
)

// Observe reports every call.
func Observe() connect.UnaryInterceptorFunc {
	return func(next connect.UnaryFunc) connect.UnaryFunc {
		return func(ctx context.Context, req connect.AnyRequest) (connect.AnyResponse, error) {
			start, method, code := time.Now(), path.Base(req.Spec().Procedure), "ok"
			ctx, end := telemetry.Span(ctx, "access.request", method, nil)
			res, err := next(ctx, req)
			if err != nil {
				code = connect.CodeOf(err).String()
			}
			end(fault(err))
			telemetry.Count("argus.access.requests", 1, map[string]string{"method": method, "code": code})
			telemetry.Timed("argus.access.latency", start, map[string]string{"method": method})
			return res, err
		}
	}
}

// fault keeps the errors that are the service's own: a refused or mistaken call is a good answer.
func fault(err error) error {
	switch connect.CodeOf(err) {
	case connect.CodeInternal, connect.CodeUnknown, connect.CodeUnavailable, connect.CodeDeadlineExceeded,
		connect.CodeDataLoss:
		return err
	}
	return nil
}

// ask puts a question to the engine and reports the answer.
func (s *Service) ask(ctx context.Context, q access.Question) (access.Decision, error) {
	start, outcome := time.Now(), "deny"
	d, err := s.Engine.Decide(ctx, q)
	if d.Allowed {
		outcome = "allow"
	}
	if err != nil {
		outcome = "error"
	}
	telemetry.Count("argus.access.decisions", 1, map[string]string{"engine": d.Engine, "outcome": outcome})
	telemetry.Timed("argus.access.decision.latency", start, map[string]string{"engine": d.Engine})
	return d, err
}
