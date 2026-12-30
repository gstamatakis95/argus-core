// The ReasonerService handler: questions. Each one opens a view of the scope at the asked point, finds what the names
// stand for and asks the engine. No model is called.

package reasoner

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"connectrpc.com/connect"

	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	"github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/knowledge/v1/knowledgev1connect"
	reasonerv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/reasoner/v1"
	"github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/reasoner/v1/reasonerv1connect"
	"github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/registry/v1/registryv1connect"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rdf/shacl"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rpc"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/reasoner/engine"
	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
)

// Knowledge is what the reasoner asks the knowledge domain.
type Knowledge interface {
	knowledgev1connect.KnowledgeServiceHandler
}

// Service implements ReasonerService. Registry is the ontology it reasons over. Knowledge may be nil, and then only
// individuals named in statements are known.
type Service struct {
	Store     *Store
	Registry  registryv1connect.RegistryServiceHandler
	Knowledge Knowledge
	cache     cache
}

var _ reasonerv1connect.ReasonerServiceHandler = (*Service)(nil)

// Mount returns the service's route for rpc.Server.
func (s *Service) Mount() rpc.Mount {
	return func(opts ...connect.HandlerOption) (string, http.Handler) {
		return reasonerv1connect.NewReasonerServiceHandler(s, opts...)
	}
}

// scopeFor returns the request's scope when it names one (a caller bound to a tenant may not name another), else the
// context's.
func scopeFor(ctx context.Context, sc *commonv1.Scope) (scope.Scope, error) {
	cur, ok := scope.From(ctx)
	if !ok {
		cur = scope.Default
	}
	if sc.GetTenant() == "" && sc.GetNamespace() == "" {
		return cur, nil
	}
	want, err := scope.New(sc.GetTenant(), sc.GetNamespace())
	if err != nil {
		return want, connect.NewError(connect.CodeInvalidArgument, err)
	}
	if p, ok := rpc.PrincipalOf(ctx); ok && p.Tenant != "" && p.Tenant != want.Tenant {
		return want, connect.NewError(connect.CodePermissionDenied, errors.New("tenant is not the caller's"))
	}
	return want, nil
}

// viewOf opens the view of a request.
func (s *Service) viewOf(ctx context.Context, m *commonv1.Scope, at *commonv1.TimePoint) (_ *view, err error) {
	ctx, done := telemetry.Work(ctx, "reasoner", "open")
	defer func() { done(err) }()
	sc, err := scopeFor(ctx, m)
	if err != nil {
		return nil, err
	}
	return s.open(ctx, sc, at)
}

// invalid is the error of a request the caller has to change, errors that have a code keep it.
func invalid(err error) error {
	var ce *connect.Error
	if err == nil || errors.As(err, &ce) || errors.Is(err, context.Canceled) ||
		errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	if errors.Is(err, engine.ErrTooMuch) || errors.Is(err, shacl.ErrTooMuch) {
		return connect.NewError(connect.CodeResourceExhausted, err)
	}
	return connect.NewError(connect.CodeInvalidArgument, err)
}

// asked is a question ready for the engine.
type asked struct {
	v    *view
	b    *engine.Base
	st   *reasonerv1.Statement
	text string
}

// prepare opens the view of a question and resolves its statement.
func (s *Service) prepare(ctx context.Context, m *commonv1.Scope, at *commonv1.TimePoint,
	st *reasonerv1.Statement) (*asked, error) {
	v, err := s.viewOf(ctx, m, at)
	if err != nil {
		return nil, err
	}
	return v.prepare(ctx, st)
}

// prepare resolves a question's statement in the view.
func (v *view) prepare(ctx context.Context, st *reasonerv1.Statement) (*asked, error) {
	if st == nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("a statement is needed"))
	}
	sts, _, err := v.resolve(ctx, st)
	if err != nil {
		return nil, invalid(err)
	}
	b, err := v.base()
	if err != nil {
		return nil, invalid(err)
	}
	return &asked{v: v, b: b, st: sts[0], text: v.names.say(engine.StatementWords(sts[0]))}, nil
}

// answer asks the engine and says the verdict.
func (q *asked) answer() (*reasonerv1.Answer, error) {
	got, err := q.b.Ask(q.st)
	if err != nil {
		return nil, invalid(err)
	}
	out := &reasonerv1.Answer{Truth: got.Truth, Contradictory: !q.b.Model.Consistent()}
	switch got.Truth {
	case reasonerv1.Truth_TRUTH_YES:
		out.Text = "Yes: " + q.text + "."
	case reasonerv1.Truth_TRUTH_NO:
		out.Text = "No. It cannot be that " + q.text + "."
	default:
		out.Text = "Not known: nothing says that " + q.text + ", and nothing rules it out."
	}
	if got.Proof != nil {
		out.Proof, out.Because = q.v.proof(got.Proof), q.v.because(got.Proof)
	}
	return out, nil
}

// maxProofSteps bounds a proof message. A step beyond it says only its conclusion.
const maxProofSteps = 400

// proof writes a proof as a message.
func (v *view) proof(p *engine.Proof) *reasonerv1.Proof {
	left := maxProofSteps
	return v.proofPart(p, &left)
}

// proofPart writes a proof while steps are left.
func (v *view) proofPart(p *engine.Proof, left *int) *reasonerv1.Proof {
	*left--
	out := &reasonerv1.Proof{Conclusion: v.names.say(p.Conclusion), Rule: p.Rule, Reason: engine.Reason(p.Rule)}
	for _, i := range p.Statements {
		out.StatementIds = append(out.StatementIds, v.sts[i].GetId())
	}
	for _, q := range p.Premises {
		if *left > 0 {
			out.Premises = append(out.Premises, v.proofPart(q, left))
		}
	}
	return out
}

// because lists the statements a proof rests on.
func (v *view) because(p *engine.Proof) []*reasonerv1.Statement {
	return v.told(p.Leaves())
}

// told lists statements by position, each with its words.
func (v *view) told(at []int) []*reasonerv1.Statement {
	out := make([]*reasonerv1.Statement, len(at))
	for i, j := range at {
		out[i] = v.worded(v.sts[j])
	}
	return out
}

// worded is a copy of a statement with its words.
func (v *view) worded(st *reasonerv1.Statement) *reasonerv1.Statement {
	c := cloned(st)
	c.Text = v.names.say(engine.StatementWords(st))
	return c
}

// Ask says whether a statement follows.
func (s *Service) Ask(ctx context.Context, r *connect.Request[reasonerv1.AskRequest]) (
	*connect.Response[reasonerv1.Answer], error) {
	q, err := s.prepare(ctx, r.Msg.GetScope(), r.Msg.GetAt(), r.Msg.GetStatement())
	if err != nil {
		return nil, err
	}
	return respond(q.answer())
}

// respond wraps a message.
func respond[T any](m *T, err error) (*connect.Response[T], error) {
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(m), nil
}

// IsA says whether every member of a class, or one individual, is in another class.
func (s *Service) IsA(ctx context.Context, r *connect.Request[reasonerv1.IsARequest]) (
	*connect.Response[reasonerv1.Answer], error) {
	v, err := s.viewOf(ctx, r.Msg.GetScope(), r.Msg.GetAt())
	if err != nil {
		return nil, err
	}
	st, err := v.isA(ctx, r.Msg.GetSub(), r.Msg.GetSup())
	if err != nil {
		return nil, err
	}
	q, err := v.prepare(ctx, st)
	if err != nil {
		return nil, err
	}
	return respond(q.answer())
}

// isA states that something is a member of a class, or every member of it when it is a class itself.
func (v *view) isA(ctx context.Context, sub, sup string) (*reasonerv1.Statement, error) {
	kind, id, err := v.term(ctx, anyTerm, strings.TrimSpace(sub))
	if err != nil {
		return nil, invalid(err)
	}
	if kind == nodeTerm {
		return engine.Typed(id, engine.Named(sup)), nil
	}
	return engine.SubClass(engine.Named(id), engine.Named(sup)), nil
}

// IsPartOf says whether every member of a class, or one individual, is part of a member of another class, or of
// another individual. When that does not follow for two classes, it also looks at it from the whole: whether every
// whole has such a part.
func (s *Service) IsPartOf(ctx context.Context, r *connect.Request[reasonerv1.IsPartOfRequest]) (
	*connect.Response[reasonerv1.Answer], error) {
	v, err := s.viewOf(ctx, r.Msg.GetScope(), r.Msg.GetAt())
	if err != nil {
		return nil, err
	}
	q, err := v.prepare(ctx, partOf(r.Msg.GetPart(), r.Msg.GetWhole(), r.Msg.GetRelation()))
	if err != nil {
		return nil, err
	}
	out, err := q.answer()
	if err != nil {
		return nil, err
	}
	p := q.st.GetPartOf()
	if out.Reading = "instance"; p != nil {
		out.Reading = "every"
	}
	if p != nil && out.GetTruth() == reasonerv1.Truth_TRUTH_UNKNOWN && engine.RelationOf(p) == engine.PartOf {
		q.st = engine.SubClass(engine.Named(p.GetWhole()), engine.SomeExpr(engine.HasPart, engine.Named(p.GetPart())))
		q.text = v.names.say(engine.StatementWords(q.st))
		back, err := q.answer()
		if err != nil {
			return nil, err
		}
		if back.GetTruth() == reasonerv1.Truth_TRUTH_YES {
			back.Reading = "whole_has"
			out = back
		}
	}
	return connect.NewResponse(out), nil
}

// limitOf is a request's limit, the default when unset, at most ten times the default.
func limitOf(n int32, def int) int {
	if n <= 0 {
		return def
	}
	return min(int(n), 10*def)
}

// Explain lists the smallest sets of statements a conclusion follows from.
func (s *Service) Explain(ctx context.Context, r *connect.Request[reasonerv1.ExplainRequest]) (
	*connect.Response[reasonerv1.ExplainResponse], error) {
	q, err := s.prepare(ctx, r.Msg.GetScope(), r.Msg.GetAt(), r.Msg.GetStatement())
	if err != nil {
		return nil, err
	}
	got, err := q.b.Ask(q.st)
	if err != nil {
		return nil, invalid(err)
	}
	out := &reasonerv1.ExplainResponse{Truth: got.Truth, Complete: true}
	if got.Truth != reasonerv1.Truth_TRUTH_YES {
		return connect.NewResponse(out), nil
	}
	sets, complete, err := q.b.Explain(ctx, q.st, limitOf(r.Msg.GetLimit(), 5))
	if err != nil {
		return nil, invalid(err)
	}
	out.Complete = complete
	for _, set := range sets {
		out.Reasons = append(out.Reasons, &reasonerv1.Justification{Statements: q.v.told(set)})
	}
	return connect.NewResponse(out), nil
}

// WhyNot lists single statements that would make a statement follow.
func (s *Service) WhyNot(ctx context.Context, r *connect.Request[reasonerv1.WhyNotRequest]) (
	*connect.Response[reasonerv1.WhyNotResponse], error) {
	q, err := s.prepare(ctx, r.Msg.GetScope(), r.Msg.GetAt(), r.Msg.GetStatement())
	if err != nil {
		return nil, err
	}
	got, err := q.b.Ask(q.st)
	if err != nil {
		return nil, invalid(err)
	}
	out := &reasonerv1.WhyNotResponse{Truth: got.Truth}
	switch got.Truth {
	case reasonerv1.Truth_TRUTH_NO:
		out.Blocker = q.v.proof(got.Proof)
	case reasonerv1.Truth_TRUTH_UNKNOWN:
		repairs, err := q.b.WhyNot(ctx, q.st, limitOf(r.Msg.GetLimit(), 5))
		if err != nil {
			return nil, invalid(err)
		}
		for _, x := range repairs {
			out.Repairs = append(out.Repairs, &reasonerv1.Repair{Add: q.v.worded(x.Add),
				SideEffects: int32(min(x.SideEffects, 1<<30))})
		}
	}
	return connect.NewResponse(out), nil
}

// Describe lists what follows about one term.
func (s *Service) Describe(ctx context.Context, r *connect.Request[reasonerv1.DescribeRequest]) (
	*connect.Response[reasonerv1.DescribeResponse], error) {
	v, err := s.viewOf(ctx, r.Msg.GetScope(), r.Msg.GetAt())
	if err != nil {
		return nil, err
	}
	kind, id, err := v.term(ctx, anyTerm, strings.TrimSpace(r.Msg.GetName()))
	if err != nil {
		return nil, invalid(err)
	}
	if kind == anyTerm {
		return nil, connect.NewError(connect.CodeNotFound, errors.New(r.Msg.GetName()+" is not known"))
	}
	b, err := v.base()
	if err != nil {
		return nil, invalid(err)
	}
	var facts []engine.Fact
	for f := range b.Model.Facts() {
		if f.Subject == id && (kind == classTerm) == (f.Relation == engine.IsA || f.Every) {
			facts = append(facts, f)
		}
	}
	engine.Sort(facts)
	return connect.NewResponse(&reasonerv1.DescribeResponse{Name: id, Kind: kind,
		Label: v.names.labels[kind][id], Entailments: v.entailments(facts)}), nil
}

// entailments writes facts as messages.
func (v *view) entailments(facts []engine.Fact) []*reasonerv1.Entailment {
	out := make([]*reasonerv1.Entailment, len(facts))
	for i, f := range facts {
		out[i] = &reasonerv1.Entailment{Subject: f.Subject, Relation: f.Relation, Object: f.Object,
			Text: v.names.say(engine.FactWords(f))}
	}
	return out
}

// Consistency lists the contradictions of the ontology and the added statements, and the rules that do not go together.
func (s *Service) Consistency(ctx context.Context, r *connect.Request[reasonerv1.ConsistencyRequest]) (
	*connect.Response[reasonerv1.ConsistencyResponse], error) {
	v, err := s.viewOf(ctx, r.Msg.GetScope(), r.Msg.GetAt())
	if err != nil {
		return nil, err
	}
	b, err := v.base()
	if err != nil {
		return nil, invalid(err)
	}
	cs := v.contradictions(b.Conflicts())
	return connect.NewResponse(&reasonerv1.ConsistencyResponse{Consistent: len(cs) == 0, Contradictions: cs,
		Warnings: v.warnings()}), nil
}

// contradictions writes conflicts as messages.
func (v *view) contradictions(cs []engine.Conflict) []*reasonerv1.Contradiction {
	out := make([]*reasonerv1.Contradiction, len(cs))
	for i, c := range cs {
		out[i] = &reasonerv1.Contradiction{Subject: c.Subject, Text: v.names.say(c.Proof.Conclusion),
			Proof: v.proof(c.Proof), Because: v.because(c.Proof)}
	}
	return out
}
