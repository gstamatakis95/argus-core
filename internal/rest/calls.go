// What happens around every call over a contract that no contract says: the point in time it looks at, the name of the
// member who acts, the refusal of a change over something another person changed since the caller last loaded it, the
// note of what undoes a change, and a word to whoever looks after what changed.

package rest

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"strings"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	"github.com/gstamatakis95/argus-knowledge-base/internal/core"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rpc"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/operations"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
)

const (
	nowHeader      = "x-argus-now"      // on an answer: the time of the service when it read
	seenHeader     = "x-argus-seen"     // on a change: the time at which the caller last read what it changes
	forceHeader    = "x-argus-force"    // on a change: 1 goes over what somebody else changed since
	conflictHeader = "x-argus-conflict" // on a refusal: who changed what, and when, as JSON escaped for an address
)

// nobody is who changes something when the caller names nobody.
const nobody = "reviewer"

// Mount serves the domains over their contracts, to those whom the guard lets in.
func (g *API) Mount(srv *rpc.Server) {
	srv.Authorize(g.Guard)
	srv.Interceptor.Entered = func(ctx context.Context, procedure string) (context.Context, error) {
		return g.d.Enter(ctx, operations.OnlyReads(strings.TrimPrefix(procedure, "/")))
	}
	srv.Interceptor.Around = g.around
	srv.Mount(g.d.Mounts()...)
}

// around is what happens around the handler of a call.
func (g *API) around(next connect.UnaryFunc) connect.UnaryFunc {
	return func(ctx context.Context, req connect.AnyRequest) (connect.AnyResponse, error) {
		at := strings.TrimPrefix(req.Spec().Procedure, "/")
		reads, now := operations.OnlyReads(at), store.Now()
		ctx, err := viewOfCall(ctx, req.Header(), reads)
		if err != nil {
			return nil, err
		}
		if reads {
			res, err := next(ctx, req)
			if err == nil {
				res.Header().Set(nowHeader, now)
			}
			return res, err
		}
		return g.changes(ctx, next, req, at)
	}
}

// viewOfCall binds the point in time that the headers of a call name. The past is read-only.
func viewOfCall(ctx context.Context, h http.Header, reads bool) (context.Context, error) {
	va, ta := h.Get("x-valid-at"), h.Get("x-tx-at")
	if va == "" && ta == "" {
		return ctx, nil
	}
	p, err := knownPoint(va, ta)
	if err != nil {
		return ctx, connect.NewError(connect.CodeInvalidArgument, err)
	}
	if !reads {
		return ctx, connect.NewError(connect.CodeFailedPrecondition, errors.New("this call names a point in time "+
			"(x-valid-at, x-tx-at), the past is read-only"))
	}
	return store.WithView(ctx, p), nil
}

// changes runs a call that changes something.
func (g *API) changes(ctx context.Context, next connect.UnaryFunc, req connect.AnyRequest, at string) (
	connect.AnyResponse, error) {
	who, err := g.Guard.Who(ctx)
	if err != nil {
		return nil, err
	}
	name := (&call{who: who, r: &http.Request{Header: req.Header()}}).named()
	msg, ok := req.Any().(proto.Message)
	if !ok {
		return next(ctx, req)
	}
	rpc.ActFor(msg, cmp.Or(name, nobody), who.Member)
	raw, err := protojson.MarshalOptions{UseProtoNames: true}.Marshal(msg)
	if err != nil {
		return nil, err
	}
	targets := writeTargets("", raw)
	if err := g.refuseClash(ctx, req.Header(), targets, name); err != nil {
		return nil, err
	}
	res, err := g.kept(ctx, next, req, at, name)
	if err == nil {
		g.afterWrite(ctx, name, targets)
	}
	return res, err
}

// refuseClash refuses a change of something that another person changed since the caller last loaded it.
func (g *API) refuseClash(ctx context.Context, h http.Header, targets map[string]bool, name string) error {
	seen := h.Get(seenHeader)
	if seen == "" || name == "" || len(targets) == 0 || h.Get(forceHeader) == "1" {
		return nil
	}
	rv, err := g.d.ReviewIn(ctx)
	if err != nil {
		return err
	}
	clash, err := g.stale(ctx, rv, targets, seen, name)
	if err != nil || clash == nil {
		return err
	}
	b, err := json.Marshal(clash)
	if err != nil {
		return err
	}
	out := connect.NewError(connect.CodeAborted, errors.New(store.Str(clash, "by")+
		" changed this while you had it open."))
	out.Meta().Set(conflictHeader, url.PathEscape(string(b)))
	return out
}

// kept runs a change, and notes what undoes it when the caller asks for that and the change can be undone.
func (g *API) kept(ctx context.Context, next connect.UnaryFunc, req connect.AnyRequest, at, name string) (
	res connect.AnyResponse, err error) {
	if req.Header().Get(undoHeader) == "" || access.ByAgent(ctx) || !operations.Undoable(at) {
		return next(ctx, req)
	}
	id, lost := g.d.KeepChange(ctx, scope.Of(ctx), core.ByPerson, cmp.Or(name, nobody), func(kept context.Context) {
		res, err = next(kept, req)
	})
	if lost != nil {
		slog.ErrorContext(ctx, "a change was made and not kept for undoing", "call", at, "err", lost)
	}
	if id != "" && err == nil {
		res.Header().Set(undoHeader, id)
	}
	return res, err
}
