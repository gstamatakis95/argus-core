// The team gate in front of every route (team.TeamGate): it works out who is acting, refuses a write the person's
// role does not allow, refuses a write over something another person changed since the caller last loaded it
// (unless forced), and afterwards tells the owner and the assignee of what changed. The body is only looked at, in the
// types the routes read it into, and never rewritten. call.decode puts the member's name on the write.

package rest

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"github.com/gstamatakis95/argus-core/internal/kit/basic"
	"github.com/gstamatakis95/argus-core/internal/kit/expr"
	"github.com/gstamatakis95/argus-core/internal/kit/loose"
	"github.com/gstamatakis95/argus-core/internal/kit/store"
	"github.com/gstamatakis95/argus-core/internal/knowledge"
	"github.com/gstamatakis95/argus-core/internal/registry"
	"github.com/gstamatakis95/argus-core/internal/review"
)

// gateOpen are the paths the gate lets through untouched.
var gateOpen = []string{"/app/", "/docs", "/llms.txt", "/openapi.json", "/redoc", "/health", "/classic"}

// idSeg matches a path segment that is an id.
var idSeg = regexp.MustCompile(`^[a-z]{3}_[0-9a-f]{16}$`)

// decideRe matches the proposal decisions only a steward may take.
var decideRe = regexp.MustCompile(`^proposals/.+/(apply|decline)$`)

// tagsRole is the least role that may set the tags of a body: a tag on a class or a property changes the ontology.
func tagsRole(path string, raw []byte) string {
	items := make([]tagIn, 1)
	if path == tagsPath {
		_ = json.Unmarshal(raw, &items[0])
	} else {
		var in tagsIn
		_ = json.Unmarshal(raw, &in)
		items = in.Items
	}
	for _, it := range items {
		if it.Kind == "class" || it.Kind == "property" {
			return "steward"
		}
	}
	return "curator"
}

// requiredRole is the least role that may make a write.
func requiredRole(path string, raw []byte) string {
	if rest, ok := strings.CutPrefix(path, "/ui/team/"); ok {
		switch {
		case strings.HasPrefix(rest, "members"):
			return "admin"
		case strings.HasPrefix(rest, "owners") || decideRe.MatchString(rest):
			return "steward"
		case strings.HasPrefix(rest, "assign"):
			return "curator"
		}
		return "viewer"
	}
	if strings.HasPrefix(path, changesPath) {
		return "viewer"
	}
	if strings.HasPrefix(path, tagsPath) {
		return tagsRole(path, raw)
	}
	if strings.HasPrefix(path, "/ui/automations/connections") {
		return "admin"
	}
	for _, p := range []string{"/ui/entities", "/ui/facts", "/review/items", "/review/suggestions", "/entities",
		"/ui/uploads"} {
		if strings.HasPrefix(path, p) {
			return "curator"
		}
	}
	return "steward"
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

// gated is what the gate settled about a request. The member is empty for a caller who is not on the team, and
// the role for one whose role does not count.
type gated struct {
	r       *http.Request
	actor   string
	member  string
	role    string
	targets map[string]bool
}

// refuse401 is the refusal without a personal token.
const refuse401 = "A personal access token is required. Ask an admin of this workbench for one."

// unchecked refuses a request because the store failed while the gate looked at it. The cause goes to the log.
func unchecked(w http.ResponseWriter, err error) *gated {
	slog.Error("gateway: the caller could not be checked", "err", err)
	writeJSON(w, http.StatusInternalServerError, detail("the caller could not be checked"))
	return nil
}

// gate runs the team gate. It writes the refusal and returns nil when the request may not go on.
func (g *API) gate(w http.ResponseWriter, r *http.Request) *gated {
	path := r.URL.Path
	if path == "/" || hasAnyPrefix(path, gateOpen) {
		return &gated{r: r}
	}
	rv, err := g.d.ReviewIn(r.Context())
	if err != nil {
		return unchecked(w, err)
	}
	member, enforce, err := g.whoIs(r, rv)
	if errors.Is(err, errNoPerson) {
		writeJSON(w, http.StatusUnauthorized, detail(refuse401))
		return nil
	}
	if err == nil && hasAnyPrefix(path, ownPaths) {
		member, err = g.ownCaller(r, rv, member)
	}
	if he := new(httpError); errors.As(err, &he) {
		refuse(w, err)
		return nil
	}
	if err != nil {
		return unchecked(w, err)
	}
	actor := actorOf(r)
	if member != nil {
		actor = store.Str(member, "name")
	}
	r.Header.Set(actorHeader, url.PathEscape(actor))
	role := ""
	if enforce {
		role = store.Str(member, "role")
	}
	if r.Method == http.MethodGet || r.Method == http.MethodHead || r.Method == http.MethodOptions {
		return &gated{r: r, member: store.Str(member, "name"), role: role}
	}
	gt := g.gateWrite(w, r, rv, member, enforce, actor)
	if gt != nil {
		gt.role = role
	}
	return gt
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

// whoIs finds the member acting, by personal token in members mode and by declared name otherwise, and tells whether
// the role counts. For a person the host signed in it does not: the host says what they may do, and somebody could give
// its owner a lesser role. A machine and a visitor only declare a name, and for them it counts. It returns errNoPerson
// when members mode needs a token the request lacks.
func (g *API) whoIs(r *http.Request, rv *review.Review) (store.Row, bool, error) {
	ctx := r.Context()
	if accessMode() != "members" {
		m, err := rv.Member(ctx, actorOf(r))
		if err != nil || m == nil || g.Auth == nil {
			return m, m != nil, err
		}
		p, err := g.principal(r)
		return m, !p.IsPerson() || p.Subject == "", err
	}
	bearer, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	m, err := rv.MemberByToken(ctx, bearer)
	if err != nil {
		return nil, false, err
	}
	service := g.Token != "" && bearer == g.Token
	if m == nil && !service {
		ms, err := rv.Members(ctx)
		if err != nil {
			return nil, false, err
		}
		if len(ms) > 0 || g.Token != "" {
			return nil, false, errNoPerson
		}
	}
	if m != nil && g.Token != "" {
		r.Header.Set("Authorization", "Bearer "+g.Token)
	}
	return m, m != nil, nil
}

// gateWrite checks the role and the stale edits of a write. The body of an upload is a file, so it is not looked at.
func (g *API) gateWrite(w http.ResponseWriter, r *http.Request, rv *review.Review, member store.Row,
	enforce bool, actor string) *gated {
	path := r.URL.Path
	var raw []byte
	if path != uploadsPath {
		var err error
		if raw, err = bodyOf(r); err != nil {
			refuse(w, err)
			return nil
		}
	}
	if enforce {
		missing, err := lacks(r.Context(), rv, path, raw, store.Str(member, "role"))
		if err != nil {
			return unchecked(w, err)
		}
		if missing != "" {
			writeJSON(w, http.StatusForbidden, detail(missing))
			return nil
		}
	}
	targets := map[string]bool{}
	if !strings.HasPrefix(path, "/ui/team/") && !strings.HasPrefix(path, "/runs") {
		targets = writeTargets(path, raw)
	}
	if seen := r.Header.Get("x-argus-seen"); seen != "" && len(targets) > 0 && actor != "" &&
		r.Header.Get("x-argus-force") != "1" {
		clash, err := g.stale(r.Context(), rv, targets, seen, actor)
		if err != nil {
			return unchecked(w, err)
		}
		if clash != nil {
			writeJSON(w, http.StatusConflict, map[string]any{"detail": loose.String(clash["by"]) +
				" changed this while you had it open.", "conflict": clash})
			return nil
		}
	}
	return &gated{r: r, actor: actor, member: store.Str(member, "name"), targets: targets}
}

// lacks says why a role does not allow a write, empty when it does. The first member of a team needs no role.
func lacks(ctx context.Context, rv *review.Review, path string, raw []byte, role string) (string, error) {
	need := requiredRole(path, raw)
	if review.Rank(role) >= review.Rank(need) {
		return "", nil
	}
	if path == "/ui/team/members" {
		if ms, err := rv.Members(ctx); err != nil || len(ms) == 0 {
			return "", err
		}
	}
	hint := ""
	if need == "steward" {
		hint = "propose the change instead, or "
	}
	return "This needs the " + need + " role. You are a " + role + ": " + hint +
		"ask an admin to change your role.", nil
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

// afterWrite tells the owner and the assignee when someone else changes what they look after.
func (g *API) afterWrite(ctx context.Context, actor string, targets map[string]bool) {
	if len(targets) == 0 || actor == "" {
		return
	}
	if err := g.tellChange(ctx, actor, targets); err != nil {
		slog.Warn("gateway: a change notification was missed", "err", err)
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
	best := last[0]
	for _, h := range last[1:] {
		if h.at > best.at {
			best = h
		}
	}
	if best.by == actor {
		return nil, nil
	}
	if best.kind == "tag" && last[0].kind == "op" && last[0].by == best.by {
		best = last[0]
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
