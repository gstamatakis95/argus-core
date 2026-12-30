// What happens around every route: who asks and whether they may (internal/access/guard), a refusal of a write over
// something another person changed since the caller last loaded it (unless forced), and afterwards a word to the owner
// and the assignee of what changed. The body is only looked at, in the types the routes read it into, and never
// rewritten. call.decode puts the member's name on the write.

package rest

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"regexp"
	"slices"
	"strings"

	"connectrpc.com/connect"

	"github.com/gstamatakis95/argus-knowledge-base/internal/alerts"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/loose"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/internal/operations"
	"github.com/gstamatakis95/argus-knowledge-base/internal/registry"
	"github.com/gstamatakis95/argus-knowledge-base/internal/review"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
)

// idSeg matches a path segment that is an id.
var idSeg = regexp.MustCompile(`^[a-z]{3}_[0-9a-f]{16}$`)

// ownPaths start the paths of what belongs to one person: their alerts, watches and preferences, and the bell with the
// notifications that alerts send. Whoever signed in reaches their own and nobody else's. The contract's calls have the
// same rule (internal/alerts/caller.go).
var ownPaths = []string{"/ui/team/alerts", "/ui/team/inbox", "/ui/team/notifications", "/ui/team/pulse"}

// enter lets a request in: who makes it, whether they have the right the route names in the namespace they chose, the
// point in time and the settings it names. The namespace is noted as served before anything is written into it.
func (g *API) enter(w http.ResponseWriter, r *http.Request, action string) (*call, error) {
	ctx, who, err := g.Guard.Enter(r.Context(), namespaceOf(r), action)
	if err != nil {
		return nil, waits(err)
	}
	if ctx, err = g.d.Enter(ctx, r.Pattern == pulseRoute || operations.OnlyReads(r.Pattern)); err != nil {
		return nil, err
	}
	limitBody(ctx, w, r)
	c := &call{who: who, w: w}
	if who.Signed && hasAnyPrefix(r.URL.Path, ownPaths) {
		if err := alerts.OwnOnly(who.Name, actorOf(r)); err != nil {
			return nil, alertErr(err)
		}
	}
	if ctx, err = viewOf(ctx, r); err != nil {
		return nil, asked(err)
	}
	if ctx, err = overridesOf(ctx, r); err != nil {
		return nil, asked(err)
	}
	c.r = r.WithContext(ctx)
	c.ctx = ctx
	c.body, err = bodyOf(c.r)
	return c, err
}

// Guarded lets a request through to a handler that is no route of this API, once whoever makes it has the right in the
// namespace they chose. The handler finds both in the context.
func (g *API) Guarded(action string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx, _, err := g.Guard.Enter(r.Context(), namespaceOf(r), action)
		if err != nil {
			writeError(w, r, waits(err))
			return
		}
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// waits gives somebody who tried too many passwords, or came with too many others, the status that says to try again
// later. Elsewhere the same code means that something is too large.
func waits(err error) error {
	if connect.CodeOf(err) != connect.CodeResourceExhausted {
		return err
	}
	_, says := classify(err)
	return status(http.StatusTooManyRequests, "%s", says)
}

// asked gives an error in what a request asks for the status 400, unless it has one of its own.
func asked(err error) error {
	if _, ok := errors.AsType[*httpError](err); ok {
		return err
	}
	return status(http.StatusBadRequest, "%s", err.Error())
}

// need refuses a request that turns out to need another right than its route names.
func (c *call) need(action string) error {
	s := scope.Of(c.ctx)
	ok, why, err := access.May(c.ctx, action, access.Resource{Tenant: s.Tenant, Namespace: s.Namespace})
	if err != nil {
		return err
	}
	if !ok {
		return status(http.StatusForbidden, "%s", why)
	}
	return nil
}

// write is a change somebody makes: who, and the ids of the existing things it is about.
type write struct {
	actor   string
	targets map[string]bool
}

// writeOf reads what a request changes, nil when it changes nothing that somebody looks after.
func writeOf(c *call) *write {
	path := c.r.URL.Path
	if readOnly(c.r) || path == uploadsPath || hasAnyPrefix(path, []string{"/ui/team/", "/runs"}) {
		return nil
	}
	return &write{actor: c.named(), targets: writeTargets(path, c.body)}
}

// readOnly tells whether a request changes nothing by its method.
func readOnly(r *http.Request) bool {
	return r.Method == http.MethodGet || r.Method == http.MethodHead || r.Method == http.MethodOptions
}

// refuseStale refuses a write over something that another person changed since the caller last loaded it, unless the
// caller insists. It tells whether it did.
func (g *API) refuseStale(c *call, wr *write) (bool, error) {
	seen := c.r.Header.Get("x-argus-seen")
	if seen == "" || wr == nil || len(wr.targets) == 0 || wr.actor == "" || c.r.Header.Get("x-argus-force") == "1" {
		return false, nil
	}
	rv, err := g.d.ReviewIn(c.ctx)
	if err != nil {
		return false, err
	}
	clash, err := g.stale(c.ctx, rv, wr.targets, seen, wr.actor)
	if err != nil || clash == nil {
		return false, err
	}
	writeJSON(c.w, http.StatusConflict, map[string]any{"detail": loose.String(clash["by"]) +
		" changed this while you had it open.", "conflict": clash})
	return true, nil
}

// writeIn is what the body of any write may name, under the keys the routes read.
type writeIn struct {
	ID      any `json:"id"`
	Target  any `json:"target"`
	Source  any `json:"source"`
	A       any `json:"a"`
	B       any `json:"b"`
	IDs     any `json:"ids"`
	Sources any `json:"sources"`
	Items   []struct {
		ID any `json:"id"`
	} `json:"items"`
	Ops []registry.Op `json:"ops"`
}

// writeTargets are the ids of the existing things a write is about.
func writeTargets(path string, raw []byte) map[string]bool {
	var in writeIn
	_ = json.Unmarshal(raw, &in)
	out := map[string]bool{}
	for seg := range strings.SplitSeq(path, "/") {
		if idSeg.MatchString(seg) {
			out[seg] = true
		}
	}
	names := []any{in.ID, in.Target, in.Source, in.A, in.B}
	for _, xs := range []any{in.IDs, in.Sources} {
		list, _ := xs.([]any)
		names = append(names, list...)
	}
	for _, it := range in.Items {
		names = append(names, it.ID)
	}
	for _, x := range names {
		if s, ok := x.(string); ok {
			out[s] = true
		}
	}
	opTargets(in.Ops, out)
	return out
}

// opTargets adds the existing elements the ops of a write name.
func opTargets(ops []registry.Op, out map[string]bool) {
	for _, op := range ops {
		if op["op"] == "add_class" || op["op"] == "add_property" {
			continue
		}
		for _, k := range []string{"target", "source"} {
			if s, ok := op[k].(string); ok {
				out[s] = true
			}
		}
	}
}

// hasAnyPrefix tells whether s starts with one of the prefixes.
func hasAnyPrefix(s string, prefixes []string) bool {
	for _, p := range prefixes {
		if strings.HasPrefix(s, p) {
			return true
		}
	}
	return false
}

// statusWriter remembers the status of the answer.
type statusWriter struct {
	http.ResponseWriter
	code int
}

// WriteHeader records the status.
func (s *statusWriter) WriteHeader(code int) {
	s.code = code
	s.ResponseWriter.WriteHeader(code)
}

// Unwrap lets a route that streams its answer flush it.
func (s *statusWriter) Unwrap() http.ResponseWriter {
	return s.ResponseWriter
}

// afterWrite tells the owner and the assignee when someone else changes what they look after.
func (g *API) afterWrite(ctx context.Context, actor string, targets map[string]bool) {
	if len(targets) == 0 || actor == "" {
		return
	}
	if err := g.tellChange(ctx, actor, targets); err != nil {
		slog.WarnContext(ctx, "gateway: a change notification was missed", "err", err)
	}
}

// tellChange notifies the owners and the assignees of the targets.
func (g *API) tellChange(ctx context.Context, actor string, targets map[string]bool) error {
	rv, err := g.d.ReviewIn(ctx)
	if err != nil {
		return err
	}
	reg, err := g.d.RegistryIn(ctx)
	if err != nil {
		return err
	}
	o, err := reg.Ontology(ctx, "")
	if err != nil {
		return err
	}
	own, err := rv.OwnerMap(ctx, o)
	if err != nil {
		return err
	}
	ids := basic.SortedKeys(targets)
	for _, tid := range ids[:min(20, len(ids))] {
		el := o.Get(tid)
		if el == nil || own[tid] == "" || own[tid] == actor {
			continue
		}
		if err := rv.Notify(ctx, own[tid], "change", actor+" changed “"+elementLabel(el)+"”, which you own",
			"#/ontology/"+tid, actor); err != nil {
			return err
		}
	}
	return tellAssignees(ctx, rv, actor, ids)
}

// tellAssignees notifies the people the targets are assigned to.
func tellAssignees(ctx context.Context, rv *review.Review, actor string, ids []string) error {
	as, err := rv.Store().Rows(ctx, review.Assignments, store.Query{Where: expr.And(expr.In("target_id", ids...),
		expr.Eq("status", "open"))})
	if err != nil || len(as) == 0 {
		return err
	}
	describe, err := rv.Describer(ctx)
	if err != nil {
		return err
	}
	for _, a := range as {
		if store.Str(a, "assignee") == actor {
			continue
		}
		label, link, err := describe(store.Str(a, "target_kind"), store.Str(a, "target_id"))
		if err != nil {
			return err
		}
		if err := rv.Notify(ctx, store.Str(a, "assignee"), "change", actor+" changed “"+label+
			"”, which is assigned to you", link, actor); err != nil {
			return err
		}
	}
	return nil
}

// staleHit is a change someone made since the caller loaded the thing.
type staleHit struct {
	kind, at, by string
	row          store.Row
}

// stale tells who else changed one of the targets since seen: nil when nobody did, or the newest change is the
// caller's own.
func (g *API) stale(ctx context.Context, rv *review.Review, targets map[string]bool, seen, actor string) (
	map[string]any, error) {
	ids := basic.SortedKeys(targets)
	items, err := rv.Store().Rows(ctx, review.Items, store.Query{Where: expr.In("id", ids...)})
	if err != nil {
		return nil, err
	}
	for _, it := range items {
		targets[store.Str(it, "target_id")] = true
	}
	ids = basic.SortedKeys(targets)
	last, err := g.lastOp(ctx, targets, seen)
	if err != nil {
		return nil, err
	}
	tags, err := rv.Store().Rows(ctx, review.ReviewTags, store.Query{Where: expr.And(expr.In("target_id", ids...),
		expr.Gt("at", seen))})
	if err != nil {
		return nil, err
	}
	for _, t := range tags {
		last = append(last, staleHit{"tag", store.Str(t, "at"), store.Str(t, "by"), t})
	}
	if len(last) == 0 {
		return nil, nil
	}
	best := newest(last)
	if best.by == actor {
		return nil, nil
	}
	text := "Marked it " + strings.ToLower(store.Str(best.row, "tag"))
	if best.kind == "op" {
		w, err := g.load(ctx)
		if err != nil {
			return nil, err
		}
		text = describeOp(store.Map(best.row, "op"), w.label)
	}
	return map[string]any{"by": best.by, "at": best.at, "text": text}, nil
}

// newest is the last of the changes. When the op that leads them is by the same person, it says more than a tag.
func newest(hits []staleHit) staleHit {
	best := slices.MaxFunc(hits, func(a, b staleHit) int { return strings.Compare(a.at, b.at) })
	if best.kind == "tag" && hits[0].kind == "op" && hits[0].by == best.by {
		return hits[0]
	}
	return best
}

// lastOp is the newest person's op since seen, in either log, that touches one of the targets.
func (g *API) lastOp(ctx context.Context, targets map[string]bool, seen string) ([]staleHit, error) {
	k, err := g.d.KnowledgeIn(ctx)
	if err != nil {
		return nil, err
	}
	reg, err := g.d.RegistryIn(ctx)
	if err != nil {
		return nil, err
	}
	where := expr.And(expr.Gt("created_at", seen), expr.Eq("author_kind", "human"))
	q := store.Query{Where: where, Order: []expr.Order{expr.Desc("seq")}, Limit: 400}
	a, err := k.Store().Rows(ctx, knowledge.Oplog, q)
	if err != nil {
		return nil, err
	}
	t, err := reg.St.Rows(ctx, registry.OpLog, q)
	if err != nil {
		return nil, err
	}
	var best store.Row
	for _, r := range append(a, t...) {
		op := store.Map(r, "op")
		hit := false
		for _, f := range []string{"id", "target", "source"} {
			if s, ok := op[f].(string); ok && targets[s] {
				hit = true
			}
		}
		if hit && (best == nil || store.Str(r, "created_at") > store.Str(best, "created_at")) {
			best = r
		}
	}
	if best == nil {
		return nil, nil
	}
	return []staleHit{{"op", store.Str(best, "created_at"), store.Str(best, "author"), best}}, nil
}
