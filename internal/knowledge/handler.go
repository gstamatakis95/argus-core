// The argus.knowledge.v1.KnowledgeService handler: each call is bound to its scope (the request's, else the
// call's), read at its time point and answered from the domain. Calls that may reach a model take the request's
// Models.

package knowledge

import (
	"cmp"
	"context"
	"errors"
	"sort"
	"strings"

	"connectrpc.com/connect"

	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	knowledgev1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/knowledge/v1"
	"github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/knowledge/v1/knowledgev1connect"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
)

// Handler serves KnowledgeService over a Knowledge.
type Handler struct {
	K *Knowledge
}

var _ knowledgev1connect.KnowledgeServiceHandler = (*Handler)(nil)

// codeOf maps domain errors to Connect codes.
func codeOf(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, ErrNotFound):
		return connect.NewError(connect.CodeNotFound, err)
	case errors.Is(err, ErrInvalid):
		return connect.NewError(connect.CodeInvalidArgument, err)
	case errors.Is(err, store.ErrReadOnlyView):
		return connect.NewError(connect.CodeFailedPrecondition, err)
	}
	return err
}

// bind returns the domain for the request's scope, else the call's, else its own.
func (h *Handler) bind(ctx context.Context, sc *commonv1.Scope) (*Knowledge, error) {
	s, ok := scope.From(ctx)
	if sc.GetTenant() != "" || sc.GetNamespace() != "" {
		var err error
		if s, err = scope.New(sc.GetTenant(), sc.GetNamespace()); err != nil {
			return nil, connect.NewError(connect.CodeInvalidArgument, err)
		}
		ok = true
	}
	if !ok {
		return h.K, nil
	}
	return h.K.For(ctx, s)
}

// at binds the domain and looks at a time point.
func (h *Handler) at(ctx context.Context, sc *commonv1.Scope, t *commonv1.TimePoint) (*Knowledge, context.Context,
	error) {
	k, err := h.bind(ctx, sc)
	if err != nil {
		return nil, ctx, err
	}
	return k, store.WithView(ctx, pointOf(t)), nil
}

// reply wraps a message, or maps the error.
func reply[T any](m *T, err error) (*connect.Response[T], error) {
	if err != nil {
		return nil, codeOf(err)
	}
	return connect.NewResponse(m), nil
}

// WriteFacts resolves the entities, writes the facts and runs the passes after population.
func (h *Handler) WriteFacts(ctx context.Context, r *connect.Request[knowledgev1.WriteFactsRequest]) (
	*connect.Response[knowledgev1.WriteFactsResponse], error) {
	k, err := h.bind(ctx, r.Msg.GetScope())
	if err != nil {
		return nil, err
	}
	return reply(k.writeFacts(ctx, r.Msg))
}

// writeFacts carries out WriteFacts.
func (k *Knowledge) writeFacts(ctx context.Context, m *knowledgev1.WriteFactsRequest) (
	*knowledgev1.WriteFactsResponse, error) {
	origin, author := originOf(m.GetAuthor(), "pipeline")
	origin = handOf(ctx, origin)
	out := &knowledgev1.WriteFactsResponse{}
	ids := map[string]string{}
	for _, e := range m.GetEntities() {
		id, _, err := k.ResolveEntity(ctx, NewEntity{ID: e.GetId(), ClassID: e.GetClassIri(), Name: e.GetName(),
			Aliases: e.GetAliases(), Origin: origin, Author: author, ValidFrom: dateOf(e.GetValidity().GetFrom()),
			ValidTo: dateOf(e.GetValidity().GetTo())})
		if err != nil {
			return nil, err
		}
		if e.GetId() != "" {
			ids[e.GetId()] = id
		}
		out.EntityIds = append(out.EntityIds, id)
	}
	stats := WriteStats{}
	for _, f := range m.GetFacts() {
		id, err := k.WriteFact(ctx, factIn(f, ids, origin, cmp.Or(f.GetProvenance().GetRunId(),
			m.GetRunId())), stats)
		if err != nil {
			return nil, err
		}
		out.FactIds = append(out.FactIds, id)
	}
	res, err := k.AfterPopulation(ctx, m.GetModels())
	if err != nil {
		return nil, err
	}
	out.MergedDuplicates = int32(res["resolution"]["merged"])
	out.Contradictions = int32(res["contradiction"]["retired"] + res["contradiction"]["asked"])
	return out, nil
}

// factIn reads a fact message as a fact to write, its entities mapped to the resolved ids.
func factIn(f *knowledgev1.Fact, ids map[string]string, origin, runID string) FactIn {
	pick := func(id string) string { return cmp.Or(ids[id], id) }
	obj, val, _ := valueIn(f.GetObject())
	st := "asserted"
	if f.GetNegated() {
		st = "negated"
	}
	in := FactIn{SubjectID: pick(f.GetSubjectId()), PropertyID: f.GetPropertyIri(), ObjectID: pick(obj),
		Value: val, AssertionStatus: st, ValidFrom: dateOf(f.GetValidity().GetFrom()),
		ValidTo: dateOf(f.GetValidity().GetTo()), Confidence: f.GetProvenance().GetConfidence(),
		Status: f.GetStatus(), Origin: origin, Locked: f.GetLocked(), RunID: runID, Features: map[string]any{}}
	if obj == "" {
		in.ObjectID = ""
	}
	for _, s := range f.GetProvenance().GetEvidence() {
		in.Evidence = append(in.Evidence, Span{DocID: s.GetDocId(), Start: int(s.GetStart()), End: int(s.GetEnd()),
			Quote: s.GetQuote()})
	}
	return in
}

// GetEntity returns an entity with its facts, the facts pointing at it and its summary.
func (h *Handler) GetEntity(ctx context.Context, r *connect.Request[knowledgev1.GetEntityRequest]) (
	*connect.Response[knowledgev1.EntityView], error) {
	k, ctx, err := h.at(ctx, r.Msg.GetScope(), r.Msg.GetAt())
	if err != nil {
		return nil, err
	}
	return reply(k.entityView(ctx, r.Msg.GetId()))
}

// entityView carries out GetEntity.
func (k *Knowledge) entityView(ctx context.Context, id string) (*knowledgev1.EntityView, error) {
	e, err := k.Entity(ctx, id)
	if err != nil {
		return nil, err
	}
	if e == nil {
		return nil, notFound(id)
	}
	c, err := k.newConv(ctx)
	if err != nil {
		return nil, err
	}
	eid := store.Str(e, "id")
	out := &knowledgev1.EntityView{Entity: c.entity(e)}
	if out.Facts, err = k.liveFacts(ctx, c, expr.Eq("subject_id", eid)); err != nil {
		return nil, err
	}
	if out.Incoming, err = k.liveFacts(ctx, c, expr.Eq("object_id", eid)); err != nil {
		return nil, err
	}
	s, err := k.NewSummaries(ctx, nil).Get(ctx, eid)
	if err != nil {
		return nil, err
	}
	out.Summary = store.Str(s, "text")
	return out, nil
}

// liveFacts reads the live facts matching a filter, true at the viewed valid time.
func (k *Knowledge) liveFacts(ctx context.Context, c *conv, where expr.Expr) ([]*knowledgev1.Fact, error) {
	rows, err := k.rows(ctx, Assertions, expr.And(where, expr.In("status", LiveFactStates...)))
	if err != nil {
		return nil, err
	}
	return c.facts(ctx, holding(ctx, rows))
}

// holding keeps the rows true at the viewed valid time. All of them when none is viewed.
func holding(ctx context.Context, rows []store.Row) []store.Row {
	v := store.ViewOf(ctx)
	if v == nil || v.ValidAt == "" {
		return rows
	}
	out := rows[:0:0]
	for _, r := range rows {
		if store.Holds(ctx, r, "") {
			out = append(out, r)
		}
	}
	return out
}

// ListEntities lists the active entities of a class (and its subclasses) whose name or alias contains the query,
// by name.
func (h *Handler) ListEntities(ctx context.Context, r *connect.Request[knowledgev1.ListEntitiesRequest]) (
	*connect.Response[knowledgev1.ListEntitiesResponse], error) {
	k, ctx, err := h.at(ctx, r.Msg.GetScope(), r.Msg.GetAt())
	if err != nil {
		return nil, err
	}
	return reply(k.listEntities(ctx, r.Msg))
}

// listEntities carries out ListEntities.
func (k *Knowledge) listEntities(ctx context.Context, m *knowledgev1.ListEntitiesRequest) (
	*knowledgev1.ListEntitiesResponse, error) {
	rows, err := k.rows(ctx, Entities, expr.Ne("status", "merged"))
	if err != nil {
		return nil, err
	}
	o, err := k.onto(ctx)
	if err != nil {
		return nil, err
	}
	var classes map[string]bool
	if m.GetClassIri() != "" {
		classes = map[string]bool{m.GetClassIri(): true}
		for _, d := range o.Descendants(m.GetClassIri()) {
			classes[d] = true
		}
	}
	q := strings.ToLower(strings.TrimSpace(m.GetQuery()))
	var keep []store.Row
	for _, e := range rows {
		if (classes == nil || classes[store.Str(e, "class_id")]) && matchesName(e, q) {
			keep = append(keep, e)
		}
	}
	sort.SliceStable(keep, func(i, j int) bool {
		return strings.ToLower(store.Str(keep[i], "name")) < strings.ToLower(store.Str(keep[j], "name"))
	})
	c, err := k.newConv(ctx)
	if err != nil {
		return nil, err
	}
	off, size := pageOf(m.GetPage())
	lo, hi, page := window(len(keep), off, size)
	out := &knowledgev1.ListEntitiesResponse{Page: page}
	for _, e := range keep[lo:hi] {
		out.Entities = append(out.Entities, c.entity(e))
	}
	return out, nil
}

// matchesName tells whether an entity's name or an alias contains a lower-cased query.
func matchesName(e store.Row, q string) bool {
	if q == "" {
		return true
	}
	for _, n := range namesOf(e) {
		if strings.Contains(strings.ToLower(n), q) {
			return true
		}
	}
	return false
}

// ListFacts lists live facts by subject, property and review tag. Asking for REJECTED lists the rejected ones.
func (h *Handler) ListFacts(ctx context.Context, r *connect.Request[knowledgev1.ListFactsRequest]) (
	*connect.Response[knowledgev1.ListFactsResponse], error) {
	k, ctx, err := h.at(ctx, r.Msg.GetScope(), r.Msg.GetAt())
	if err != nil {
		return nil, err
	}
	w := []expr.Expr{}
	if s := r.Msg.GetSubjectId(); s != "" {
		w = append(w, expr.Eq("subject_id", s))
	}
	if p := r.Msg.GetPropertyIri(); p != "" {
		w = append(w, expr.Eq("property_id", p))
	}
	tag := tagFromReview(r.Msg.GetReview())
	if tag != "REJECTED" {
		w = append(w, expr.In("status", LiveFactStates...))
	}
	return reply(k.pageFacts(ctx, expr.And(w...), tag, r.Msg.GetPage()))
}

// pageFacts reads one page of the facts matching a filter and, when given, a review tag.
func (k *Knowledge) pageFacts(ctx context.Context, where expr.Expr, tag string, p *commonv1.PageRequest) (
	*knowledgev1.ListFactsResponse, error) {
	rows, err := k.rows(ctx, Assertions, where)
	if err != nil {
		return nil, err
	}
	c, err := k.newConv(ctx)
	if err != nil {
		return nil, err
	}
	var keep []store.Row
	for _, a := range holding(ctx, rows) {
		if tag == "" || ReviewTag(a, c.tags) == tag {
			keep = append(keep, a)
		}
	}
	off, size := pageOf(p)
	lo, hi, page := window(len(keep), off, size)
	facts, err := c.facts(ctx, keep[lo:hi])
	if err != nil {
		return nil, err
	}
	return &knowledgev1.ListFactsResponse{Facts: facts, Page: page}, nil
}

// FactHistory returns every version of a fact, oldest belief first.
func (h *Handler) FactHistory(ctx context.Context, r *connect.Request[knowledgev1.FactHistoryRequest]) (
	*connect.Response[knowledgev1.FactHistoryResponse], error) {
	k, err := h.bind(ctx, r.Msg.GetScope())
	if err != nil {
		return nil, err
	}
	vs, err := k.st.VersionsOf(ctx, Assertions.Name, r.Msg.GetFactId())
	if err != nil {
		return nil, err
	}
	if len(vs) == 0 {
		return nil, codeOf(notFound(r.Msg.GetFactId()))
	}
	c, err := k.newConv(ctx)
	if err != nil {
		return nil, err
	}
	out := &knowledgev1.FactHistoryResponse{}
	for _, v := range vs {
		out.Versions = append(out.Versions, c.version(v))
	}
	return connect.NewResponse(out), nil
}

// EditFact corrects a fact's object on a person's word and returns the fact that replaces it.
func (h *Handler) EditFact(ctx context.Context, r *connect.Request[knowledgev1.EditFactRequest]) (
	*connect.Response[knowledgev1.Fact], error) {
	k, err := h.bind(ctx, r.Msg.GetScope())
	if err != nil {
		return nil, err
	}
	obj, val, has := valueIn(r.Msg.GetObject())
	_, who := originOf(r.Msg.GetAuthor(), "human")
	id, err := k.EditFact(ctx, r.Msg.GetFactId(), FactEdit{ObjectID: obj, Value: val, HasValue: has}, who,
		r.Msg.GetReason())
	if err != nil {
		return nil, codeOf(err)
	}
	return reply(k.factByID(ctx, id))
}

// factByID reads one fact as a message.
func (k *Knowledge) factByID(ctx context.Context, id string) (*knowledgev1.Fact, error) {
	a, err := k.get(ctx, Assertions, id)
	if err != nil {
		return nil, err
	}
	if a == nil {
		return nil, notFound(id)
	}
	c, err := k.newConv(ctx)
	if err != nil {
		return nil, err
	}
	return c.fact(ctx, a)
}

// SetValidity sets when a fact held, on a person's word.
func (h *Handler) SetValidity(ctx context.Context, r *connect.Request[knowledgev1.SetValidityRequest]) (
	*connect.Response[knowledgev1.Fact], error) {
	k, err := h.bind(ctx, r.Msg.GetScope())
	if err != nil {
		return nil, err
	}
	_, who := originOf(r.Msg.GetAuthor(), "human")
	v := r.Msg.GetValidity()
	if _, err := k.SetValidity(ctx, r.Msg.GetFactId(), dateOf(v.GetFrom()), dateOf(v.GetTo()), who,
		""); err != nil {
		return nil, codeOf(err)
	}
	return reply(k.factByID(ctx, r.Msg.GetFactId()))
}

// Retype moves an entity to another class on a person's word.
func (h *Handler) Retype(ctx context.Context, r *connect.Request[knowledgev1.RetypeRequest]) (
	*connect.Response[knowledgev1.Entity], error) {
	k, err := h.bind(ctx, r.Msg.GetScope())
	if err != nil {
		return nil, err
	}
	_, who := originOf(r.Msg.GetAuthor(), "human")
	e, err := k.Retype(ctx, r.Msg.GetEntityId(), r.Msg.GetClassIri(), who)
	if err != nil {
		return nil, codeOf(err)
	}
	c, err := k.newConv(ctx)
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(c.entity(e)), nil
}

// Neighbours returns the entities around one and the live facts between them.
func (h *Handler) Neighbours(ctx context.Context, r *connect.Request[knowledgev1.NeighboursRequest]) (
	*connect.Response[knowledgev1.NeighboursResponse], error) {
	k, ctx, err := h.at(ctx, r.Msg.GetScope(), r.Msg.GetAt())
	if err != nil {
		return nil, err
	}
	ents, edges, err := k.Neighbours(ctx, r.Msg.GetEntityId(), int(r.Msg.GetDepth()), int(r.Msg.GetLimit()))
	if err != nil {
		return nil, codeOf(err)
	}
	c, err := k.newConv(ctx)
	if err != nil {
		return nil, err
	}
	out := &knowledgev1.NeighboursResponse{Edges: edgesOf(edges)}
	for _, e := range ents {
		out.Entities = append(out.Entities, c.entity(e))
	}
	return connect.NewResponse(out), nil
}

// edgesOf converts edges to messages.
func edgesOf(es []Edge) []*knowledgev1.Edge {
	out := make([]*knowledgev1.Edge, 0, len(es))
	for _, e := range es {
		out = append(out, &knowledgev1.Edge{From: e.From, To: e.To, PropertyIri: e.PropertyID, FactId: e.FactID,
			AssertionStatus: e.Status})
	}
	return out
}

// Paths returns the shortest chains of live facts between two entities.
func (h *Handler) Paths(ctx context.Context, r *connect.Request[knowledgev1.PathsRequest]) (
	*connect.Response[knowledgev1.PathsResponse], error) {
	k, ctx, err := h.at(ctx, r.Msg.GetScope(), r.Msg.GetAt())
	if err != nil {
		return nil, err
	}
	ps, err := k.Paths(ctx, r.Msg.GetFrom(), r.Msg.GetTo(), int(r.Msg.GetMaxLength()), 0)
	if err != nil {
		return nil, codeOf(err)
	}
	out := &knowledgev1.PathsResponse{}
	for _, p := range ps {
		out.Paths = append(out.Paths, &knowledgev1.PathsResponse_P{Edges: edgesOf(p)})
	}
	return connect.NewResponse(out), nil
}
