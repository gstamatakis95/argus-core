// The ReviewService handler: every call is bound to the request's scope (else the caller's) and answered by the
// review domain.

package review

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"connectrpc.com/connect"

	commonv1 "github.com/gstamatakis95/argus-core/gen/go/argus/common/v1"
	reviewv1 "github.com/gstamatakis95/argus-core/gen/go/argus/review/v1"
	"github.com/gstamatakis95/argus-core/gen/go/argus/review/v1/reviewv1connect"
	"github.com/gstamatakis95/argus-core/internal/kit/rpc"
	"github.com/gstamatakis95/argus-core/internal/kit/scope"
	"github.com/gstamatakis95/argus-core/internal/kit/store"
	"github.com/gstamatakis95/argus-core/internal/knowledge"
	"github.com/gstamatakis95/argus-core/internal/registry"
)

// Handler serves ReviewService over a Review.
type Handler struct {
	R *Review
}

var _ reviewv1connect.ReviewServiceHandler = (*Handler)(nil)

// Mount returns the service's route for rpc.Server.
func (h *Handler) Mount() rpc.Mount {
	return func(opts ...connect.HandlerOption) (string, http.Handler) {
		return reviewv1connect.NewReviewServiceHandler(h, opts...)
	}
}

// codeOf maps domain errors to Connect codes.
func codeOf(err error) error {
	var ce *connect.Error
	var ke *registry.KeyError
	switch {
	case err == nil:
		return nil
	case errors.As(err, &ce):
		return err
	case errors.Is(err, ErrNotFound), errors.Is(err, knowledge.ErrNotFound), errors.As(err, &ke):
		return connect.NewError(connect.CodeNotFound, err)
	case errors.Is(err, ErrForbidden):
		return connect.NewError(connect.CodePermissionDenied, err)
	case errors.Is(err, store.ErrReadOnlyView):
		return connect.NewError(connect.CodeFailedPrecondition, err)
	case isUserError(err):
		return connect.NewError(connect.CodeInvalidArgument, err)
	}
	return err
}

// bind returns the domain for the request's scope, else the call's, else its own, with the scope on the context.
func (h *Handler) bind(ctx context.Context, sc *commonv1.Scope) (*Review, context.Context, error) {
	s, ok := scope.From(ctx)
	if sc.GetTenant() != "" || sc.GetNamespace() != "" {
		var err error
		if s, err = scope.New(sc.GetTenant(), sc.GetNamespace()); err != nil {
			return nil, ctx, connect.NewError(connect.CodeInvalidArgument, err)
		}
		if p, pok := rpc.PrincipalOf(ctx); pok && p.Tenant != "" && p.Tenant != s.Tenant {
			return nil, ctx, connect.NewError(connect.CodePermissionDenied, errors.New("tenant is not the caller's"))
		}
		ok = true
	}
	if !ok {
		return h.R, h.R.bound(ctx), nil
	}
	r, err := h.R.For(ctx, s)
	if err != nil {
		return nil, ctx, err
	}
	return r, r.bound(ctx), nil
}

// reply wraps a message, or maps the error.
func reply[T any](m *T, err error) (*connect.Response[T], error) {
	if err != nil {
		return nil, codeOf(err)
	}
	return connect.NewResponse(m), nil
}

// who is the person acting: the author's id, else "reviewer".
func who(a *commonv1.Author) string {
	if a.GetId() != "" {
		return a.GetId()
	}
	return "reviewer"
}

// Queue reads a page of the work queue.
func (h *Handler) Queue(ctx context.Context, req *connect.Request[reviewv1.QueueRequest]) (
	*connect.Response[reviewv1.QueueResponse], error) {
	m := req.Msg
	r, ctx, err := h.bind(ctx, m.GetScope())
	if err != nil {
		return nil, err
	}
	q := QueueQuery{Actor: m.GetMemberId(), Scope: m.GetScopeFilter(), Kind: m.GetKind(), Offset: int(m.GetOffset()),
		Limit: int(m.GetLimit()), Order: m.GetOrder()}
	res, err := r.WorkQueue(ctx, q)
	if err != nil {
		return nil, codeOf(err)
	}
	out := &reviewv1.QueueResponse{ExpectedErrorsLeft: res.WrongLeft, Total: int32(res.Total), Order: res.Order,
		Facets: map[string]int32{}, Learned: toStruct(res.Learned)}
	for k, n := range res.Facets {
		out.Facets[k] = int32(n)
	}
	for _, it := range res.Items {
		out.Items = append(out.Items, queueItemMsg(it))
	}
	return connect.NewResponse(out), nil
}

// editOf reads a reviewer's edit.
func editOf(e *reviewv1.Edit) EditIn {
	out := EditIn{SubjectClass: e.GetSubjectClass(), ClassID: e.GetClassId(), ValidTo: e.GetValidTo(),
		Fact: knowledge.FactEdit{PropertyID: e.GetPropertyId(), ObjectID: e.GetObjectId(),
			AssertionStatus: e.GetAssertionStatus()}}
	if e.GetValue() != nil {
		out.Fact.Value, out.Fact.HasValue = e.GetValue().AsInterface(), true
	}
	return out
}

// Decide decides a review item.
func (h *Handler) Decide(ctx context.Context, req *connect.Request[reviewv1.DecideRequest]) (
	*connect.Response[reviewv1.DecideResponse], error) {
	m := req.Msg
	r, ctx, err := h.bind(ctx, m.GetScope())
	if err != nil {
		return nil, err
	}
	action, ok := actions[m.GetVerdict()]
	if !ok {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("a verdict is required"))
	}
	status, result, err := r.DecideItem(ctx, m.GetItemId(), action, who(m.GetAuthor()), m.GetReason(),
		editOf(m.GetEdit()))
	if err != nil {
		return nil, codeOf(err)
	}
	out := &reviewv1.DecideResponse{Status: status, Result: toStruct(result)}
	if r.graph != nil {
		delta, err := r.active().Sync(ctx, r, false)
		if err != nil {
			return nil, codeOf(err)
		}
		if n, ok := delta["moved"].(int); ok {
			out.Rescored = int32(n)
		}
	}
	it, err := r.Item(ctx, m.GetItemId())
	out.Item = reviewItemMsg(it)
	return reply(out, err)
}

// Tag tags targets. Each succeeds or fails on its own.
func (h *Handler) Tag(ctx context.Context, req *connect.Request[reviewv1.TagRequest]) (
	*connect.Response[reviewv1.TagResponse], error) {
	m := req.Msg
	r, ctx, err := h.bind(ctx, m.GetScope())
	if err != nil {
		return nil, err
	}
	tag, ok := tagNames[m.GetStatus()]
	if !ok {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("a review status is required"))
	}
	ts := make([]TagTarget, 0, len(m.GetTargets()))
	for _, t := range m.GetTargets() {
		ts = append(ts, TagTarget{Kind: kindNames[t.GetKind()], ID: t.GetId()})
	}
	n, failed, err := r.TagMany(ctx, ts, tag, who(m.GetAuthor()))
	out := &reviewv1.TagResponse{Tagged: int32(n)}
	for _, f := range failed {
		out.Failed = append(out.Failed, &reviewv1.TagFailure{Target: targetMsg(f.Kind, f.ID), Error: f.Error})
	}
	return reply(out, err)
}

// Calibrate refits the calibrator on the decided review items.
func (h *Handler) Calibrate(ctx context.Context, req *connect.Request[reviewv1.CalibrateRequest]) (
	*connect.Response[reviewv1.CalibrateResponse], error) {
	r, ctx, err := h.bind(ctx, req.Msg.GetScope())
	if err != nil {
		return nil, err
	}
	res, err := r.Calibrate(ctx)
	if err != nil {
		return nil, codeOf(err)
	}
	out := &reviewv1.CalibrateResponse{Verdicts: int32(res["verdicts"].(int)), Fitted: res["fitted"].(bool)}
	if p, ok := res["ece_before"].(*float64); ok && p != nil {
		out.EceBefore = *p
	}
	if p, ok := res["ece_after"].(*float64); ok && p != nil {
		out.EceAfter = *p
	}
	if w, ok := res["weights"].([]float64); ok {
		out.Weights = w
	}
	return connect.NewResponse(out), nil
}

// Learning returns what the learner learned, with the whole Learning screen.
func (h *Handler) Learning(ctx context.Context, req *connect.Request[reviewv1.LearningRequest]) (
	*connect.Response[reviewv1.LearningResponse], error) {
	r, ctx, err := h.bind(ctx, req.Msg.GetScope())
	if err != nil {
		return nil, err
	}
	if err := r.needGraph(); err != nil {
		return nil, codeOf(err)
	}
	ov, err := r.Overview(ctx)
	if err != nil {
		return nil, codeOf(err)
	}
	lessons, rates := Lessons(ov)
	n, _ := ov["labels"].(int)
	return connect.NewResponse(&reviewv1.LearningResponse{Lessons: lessons, ErrorRateByReason: rates,
		Verdicts: int32(n), Overview: toStruct(ov)}), nil
}

// ListMembers lists the team.
func (h *Handler) ListMembers(ctx context.Context, req *connect.Request[reviewv1.ListMembersRequest]) (
	*connect.Response[reviewv1.ListMembersResponse], error) {
	r, ctx, err := h.bind(ctx, req.Msg.GetScope())
	if err != nil {
		return nil, err
	}
	rows, err := r.Members(ctx)
	out := &reviewv1.ListMembersResponse{}
	for _, m := range rows {
		out.Members = append(out.Members, memberMsg(m))
	}
	return reply(out, err)
}

// PutMember adds a member (no id) or changes one.
func (h *Handler) PutMember(ctx context.Context, req *connect.Request[reviewv1.Member]) (
	*connect.Response[reviewv1.Member], error) {
	m := req.Msg
	r, ctx, err := h.bind(ctx, m.GetScope())
	if err != nil {
		return nil, err
	}
	actor := who(m.GetAuthor())
	if m.GetId() == "" {
		row, err := r.AddMember(ctx, m.GetName(), m.GetRole(), m.GetEmail(), actor)
		if err != nil {
			return nil, codeOf(err)
		}
		return connect.NewResponse(memberMsg(row)), nil
	}
	p := MemberPatch{Active: m.Active}
	if m.GetRole() != "" {
		role := m.GetRole()
		p.Role = &role
	}
	if m.GetEmail() != "" {
		email := m.GetEmail()
		p.Email = &email
	}
	if _, err := r.PatchMember(ctx, m.GetId(), p, actor); err != nil {
		return nil, codeOf(err)
	}
	row, err := r.st.Get(ctx, Members, m.GetId())
	return reply(memberMsg(row), err)
}

// AddComment adds a comment.
func (h *Handler) AddComment(ctx context.Context, req *connect.Request[reviewv1.CommentRequest]) (
	*connect.Response[reviewv1.Comment], error) {
	m := req.Msg
	r, ctx, err := h.bind(ctx, m.GetScope())
	if err != nil {
		return nil, err
	}
	c, err := r.Comment(ctx, kindNames[m.GetTarget().GetKind()], m.GetTarget().GetId(), m.GetBody(),
		m.GetThreadId(), who(m.GetAuthor()))
	if err != nil {
		return nil, codeOf(err)
	}
	return connect.NewResponse(commentMsg(c)), nil
}

// ListComments lists the comments about a target, thread by thread.
func (h *Handler) ListComments(ctx context.Context, req *connect.Request[reviewv1.ListCommentsRequest]) (
	*connect.Response[reviewv1.ListCommentsResponse], error) {
	m := req.Msg
	r, ctx, err := h.bind(ctx, m.GetScope())
	if err != nil {
		return nil, err
	}
	ts, err := r.Threads(ctx, m.GetTarget().GetId())
	out := &reviewv1.ListCommentsResponse{}
	for _, t := range ts {
		if m.GetOpenOnly() && t.Resolved {
			continue
		}
		for _, c := range t.Comments {
			out.Comments = append(out.Comments, commentMsg(c))
		}
	}
	return reply(out, err)
}

// Propose opens a schema change proposal, registry_statements are the ops as JSON.
func (h *Handler) Propose(ctx context.Context, req *connect.Request[reviewv1.ProposeRequest]) (
	*connect.Response[reviewv1.Proposal], error) {
	m := req.Msg
	r, ctx, err := h.bind(ctx, m.GetScope())
	if err != nil {
		return nil, err
	}
	var ops []registry.Op
	if b := m.GetRegistryStatements(); len(b) > 0 {
		if err := json.Unmarshal(b, &ops); err != nil {
			return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("registry_statements: "+err.Error()))
		}
	}
	p, problems, err := r.Propose(ctx, m.GetTitle(), m.GetBody(), ops, who(m.GetAuthor()))
	if err != nil {
		return nil, codeOf(err)
	}
	return connect.NewResponse(proposalMsg(p, problems)), nil
}

// Vote records a vote on a proposal.
func (h *Handler) Vote(ctx context.Context, req *connect.Request[reviewv1.VoteRequest]) (
	*connect.Response[reviewv1.Proposal], error) {
	m := req.Msg
	r, ctx, err := h.bind(ctx, m.GetScope())
	if err != nil {
		return nil, err
	}
	p, err := r.Vote(ctx, m.GetProposalId(), m.GetVote(), who(m.GetAuthor()))
	if err != nil {
		return nil, codeOf(err)
	}
	return connect.NewResponse(proposalMsg(p, nil)), nil
}

// ListProposals lists proposals, newest first.
func (h *Handler) ListProposals(ctx context.Context, req *connect.Request[reviewv1.ListProposalsRequest]) (
	*connect.Response[reviewv1.ListProposalsResponse], error) {
	m := req.Msg
	r, ctx, err := h.bind(ctx, m.GetScope())
	if err != nil {
		return nil, err
	}
	rows, err := r.ProposalsList(ctx, m.GetState())
	out := &reviewv1.ListProposalsResponse{}
	for _, p := range rows {
		out.Proposals = append(out.Proposals, proposalMsg(p, nil))
	}
	return reply(out, err)
}

// Assign hands targets to a member.
func (h *Handler) Assign(ctx context.Context, req *connect.Request[reviewv1.AssignRequest]) (
	*connect.Response[reviewv1.AssignResponse], error) {
	m := req.Msg
	r, ctx, err := h.bind(ctx, m.GetScope())
	if err != nil {
		return nil, err
	}
	ts := make([]TagTarget, 0, len(m.GetTargets()))
	for _, t := range m.GetTargets() {
		ts = append(ts, TagTarget{Kind: kindNames[t.GetKind()], ID: t.GetId()})
	}
	n, err := r.Assign(ctx, ts, m.GetMemberId(), m.GetNote(), who(m.GetAuthor()))
	return reply(&reviewv1.AssignResponse{Assigned: int32(n)}, err)
}

// Quality returns the quality report.
func (h *Handler) Quality(ctx context.Context, req *connect.Request[reviewv1.QualityRequest]) (
	*connect.Response[reviewv1.QualityResponse], error) {
	r, ctx, err := h.bind(ctx, req.Msg.GetScope())
	if err != nil {
		return nil, err
	}
	q, err := r.Quality(ctx)
	if err != nil {
		return nil, codeOf(err)
	}
	return connect.NewResponse(&reviewv1.QualityResponse{Metrics: qualityMetrics(q), Report: toStruct(q)}), nil
}

// ResolveThread resolves or reopens a discussion.
func (h *Handler) ResolveThread(ctx context.Context, req *connect.Request[reviewv1.ResolveThreadRequest]) (
	*connect.Response[reviewv1.Comment], error) {
	m := req.Msg
	r, ctx, err := h.bind(ctx, m.GetScope())
	if err != nil {
		return nil, err
	}
	c, err := r.Resolve(ctx, m.GetThreadId(), m.GetResolved(), who(m.GetAuthor()))
	if err != nil {
		return nil, codeOf(err)
	}
	return connect.NewResponse(commentMsg(c)), nil
}

// DecideProposal applies, declines or withdraws a proposal.
func (h *Handler) DecideProposal(ctx context.Context, req *connect.Request[reviewv1.DecideProposalRequest]) (
	*connect.Response[reviewv1.Proposal], error) {
	m := req.Msg
	r, ctx, err := h.bind(ctx, m.GetScope())
	if err != nil {
		return nil, err
	}
	p, err := r.DecideProposal(ctx, m.GetProposalId(), m.GetAction(), m.GetNote(), who(m.GetAuthor()))
	if err != nil {
		return nil, codeOf(err)
	}
	return connect.NewResponse(proposalMsg(p, nil)), nil
}
