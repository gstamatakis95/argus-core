// ReviewService end to end over Connect, in process: the queue, tags, the team, a proposal, learning and quality.

package review

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"connectrpc.com/connect"

	commonv1 "github.com/gstamatakis95/argus-core/gen/go/argus/common/v1"
	reviewv1 "github.com/gstamatakis95/argus-core/gen/go/argus/review/v1"
	"github.com/gstamatakis95/argus-core/gen/go/argus/review/v1/reviewv1connect"
	"github.com/gstamatakis95/argus-core/internal/kit/rpc"
)

// client serves the domain and returns a client of it.
func client(t *testing.T, e *env) reviewv1connect.ReviewServiceClient {
	srv := rpc.NewServer(nil)
	srv.Mount(func(opts ...connect.HandlerOption) (string, http.Handler) {
		return reviewv1connect.NewReviewServiceHandler(&Handler{R: e.r}, opts...)
	})
	ts := httptest.NewServer(srv.Mux)
	t.Cleanup(ts.Close)
	return reviewv1connect.NewReviewServiceClient(ts.Client(), ts.URL)
}

// call runs a unary call and fails the test on an error.
func call[Req, Res any](t *testing.T, fn func(context.Context, *connect.Request[Req]) (*connect.Response[Res], error),
	req *Req) *Res {
	t.Helper()
	r, err := fn(context.Background(), connect.NewRequest(req))
	if err != nil {
		t.Fatal(err)
	}
	return r.Msg
}

// by is a human author.
func by(name string) *commonv1.Author {
	return &commonv1.Author{Kind: commonv1.AuthorKind_AUTHOR_KIND_HUMAN, Id: name}
}

// TestHandlerServesTheReviewLoop runs the review loop over the service.
func TestHandlerServesTheReviewLoop(t *testing.T) {
	e := newEnv(t)
	facts := e.world()
	c := client(t, e)
	q := call(t, c.Queue, &reviewv1.QueueRequest{Kind: "fact", Limit: 5})
	failIf(t, q.GetOrder() != "active" || len(q.GetItems()) != 5 || q.GetTotal() != int32(len(facts)),
		"queue %s %d %d", q.GetOrder(), len(q.GetItems()), q.GetTotal())
	first := q.GetItems()[0].GetTarget()
	tag := call(t, c.Tag, &reviewv1.TagRequest{Targets: []*reviewv1.Target{first,
		{Kind: reviewv1.TargetKind_TARGET_KIND_FACT, Id: "ass_nothing"}},
		Status: commonv1.ReviewStatus_REVIEW_STATUS_REJECTED, Author: by("Tom")})
	failIf(t, tag.GetTagged() != 1 || len(tag.GetFailed()) != 1, "tag %v", tag)
	l := call(t, c.Learning, &reviewv1.LearningRequest{})
	failIf(t, l.GetVerdicts() != 1 || l.GetOverview().GetFields()["labels"].GetNumberValue() != 1, "learning %v", l)

	g := call(t, c.PutMember, &reviewv1.Member{Name: "George", Role: "viewer", Author: by("George")})
	failIf(t, g.GetRole() != "admin" || g.GetToken() == "", "first member %v", g)
	call(t, c.PutMember, &reviewv1.Member{Name: "Lena", Role: "viewer", Author: by("George")})
	failIf(t, len(call(t, c.ListMembers, &reviewv1.ListMembersRequest{}).GetMembers()) != 2, "members")
	_, err := c.PutMember(context.Background(), connect.NewRequest(&reviewv1.Member{Name: "Eve", Role: "boss"}))
	var ce *connect.Error
	failIf(t, !errors.As(err, &ce) || ce.Code() != connect.CodeInvalidArgument, "a bad role: %v", err)

	p := call(t, c.Propose, &reviewv1.ProposeRequest{Title: "Clearer plan name",
		RegistryStatements: []byte(`[{"op":"rename","target":"c_plan","label":"subscription plan"}]`),
		Author:             by("Lena")})
	failIf(t, p.GetState() != "open", "proposal %v", p)
	call(t, c.Vote, &reviewv1.VoteRequest{ProposalId: p.GetId(), Vote: "approve", Author: by("George")})
	done := call(t, c.DecideProposal, &reviewv1.DecideProposalRequest{ProposalId: p.GetId(), Action: "apply",
		Author: by("George")})
	failIf(t, done.GetState() != "applied" || done.GetVersionAfter() == "", "applied %v", done)
	_, err = c.DecideProposal(context.Background(), connect.NewRequest(&reviewv1.DecideProposalRequest{
		ProposalId: "prp_nothing", Action: "apply"}))
	failIf(t, !errors.As(err, &ce) || ce.Code() != connect.CodeNotFound, "an unknown proposal: %v", err)

	cm := call(t, c.AddComment, &reviewv1.CommentRequest{Target: &reviewv1.Target{
		Kind: reviewv1.TargetKind_TARGET_KIND_ENTITY, Id: e.ids["Globex"]}, Body: "Same as Globex Inc? @Lena",
		Author: by("George")})
	failIf(t, len(cm.GetMentions()) != 1, "comment %v", cm)
	r := call(t, c.ResolveThread, &reviewv1.ResolveThreadRequest{ThreadId: cm.GetThreadId(), Resolved: true,
		Author: by("Lena")})
	failIf(t, !r.GetResolved() || r.GetResolvedBy() != "Lena", "resolved %v", r)
	qu := call(t, c.Quality, &reviewv1.QualityRequest{})
	failIf(t, qu.GetReport().GetFields()["headline"] == nil, "quality %v", qu)
}
