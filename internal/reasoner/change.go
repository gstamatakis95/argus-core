// Changing: adding and retracting statements, with what each change adds to and takes from what follows.

package reasoner

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	commonv1 "github.com/gstamatakis95/argus-core/gen/go/argus/common/v1"
	reasonerv1 "github.com/gstamatakis95/argus-core/gen/go/argus/reasoner/v1"
	"github.com/gstamatakis95/argus-core/internal/kit/rpc"
	"github.com/gstamatakis95/argus-core/internal/kit/scope"
	"github.com/gstamatakis95/argus-core/internal/kit/textutil"
	"github.com/gstamatakis95/argus-core/internal/reasoner/engine"
)

const (
	maxStatements = 1000
	maxChanges    = 200
)

// cloned copies a statement.
func cloned(st *reasonerv1.Statement) *reasonerv1.Statement {
	return proto.CloneOf(st)
}

// authorOf is the author a request names, else the caller.
func authorOf(ctx context.Context, by *commonv1.Author) *commonv1.Author {
	if p, ok := rpc.PrincipalOf(ctx); ok && by.GetId() == "" {
		return &commonv1.Author{Kind: commonv1.AuthorKind_AUTHOR_KIND_HUMAN, Id: p.Subject}
	}
	return by
}

// checkAt is the day a change is judged at: today when the statements hold today, else the day the first one starts.
func checkAt(sts []*reasonerv1.Statement) *commonv1.TimePoint {
	now := time.Now()
	for _, st := range sts {
		from, to := st.GetValidity().GetFrom(), st.GetValidity().GetTo()
		if from != nil && (from.AsTime().After(now) || to != nil && !to.AsTime().After(now)) {
			return &commonv1.TimePoint{ValidAt: from}
		}
	}
	return nil
}

// checkValidity refuses an interval that ends before it starts.
func checkValidity(v *commonv1.Validity) error {
	if v.GetFrom() != nil && v.GetTo() != nil && !v.GetTo().AsTime().After(v.GetFrom().AsTime()) {
		return errors.New("the validity ends before it starts")
	}
	return nil
}

// Assert adds statements, all or none.
func (s *Service) Assert(ctx context.Context, r *connect.Request[reasonerv1.AssertRequest]) (
	*connect.Response[reasonerv1.ChangeResponse], error) {
	m := r.Msg
	if n := len(m.GetStatements()); n == 0 || n > maxStatements {
		return nil, connect.NewError(connect.CodeInvalidArgument,
			fmt.Errorf("between 1 and %d statements are needed, not %d", maxStatements, n))
	}
	sc, err := scopeFor(ctx, m.GetScope())
	if err != nil {
		return nil, err
	}
	var out *reasonerv1.ChangeResponse
	err = s.Store.Change(ctx, sc, func(ctx context.Context) error {
		out, err = s.assert(ctx, sc, m)
		return err
	})
	return respond(out, err)
}

// assert judges the statements and writes them when they may be.
func (s *Service) assert(ctx context.Context, sc scope.Scope, m *reasonerv1.AssertRequest) (
	*reasonerv1.ChangeResponse, error) {
	v, err := s.open(ctx, sc, checkAt(m.GetStatements()))
	if err != nil {
		return nil, err
	}
	out := &reasonerv1.ChangeResponse{}
	var add, all []*reasonerv1.Statement
	for i, in := range m.GetStatements() {
		sts, fresh, err := v.resolve(ctx, in)
		if err == nil {
			err = checkValidity(in.GetValidity())
		}
		if err != nil {
			return nil, invalid(fmt.Errorf("statement %d: %w", i, err))
		}
		out.NewTerms = append(out.NewTerms, fresh...)
		for _, st := range sts {
			if old := sameAs(append(slices.Clone(v.sts), add...), st); old != nil {
				all = append(all, old)
				continue
			}
			st.Id, st.RecordedAt, st.RetractedAt, st.Text = textutil.NewID("st"), nil, nil, ""
			add, all = append(add, st), append(all, st)
		}
	}
	if err := v.judge(out, append(slices.Clone(v.sts), add...)); err != nil {
		return nil, err
	}
	refused := len(out.GetContradictions()) > 0 && m.GetPolicy() != reasonerv1.Policy_POLICY_ACCEPT_ALL
	if !m.GetDryRun() && !refused {
		if err := s.Store.Add(ctx, sc, add, authorOf(ctx, m.GetAuthor())); err != nil {
			return nil, err
		}
		out.Committed = true
	}
	for _, st := range all {
		out.Statements = append(out.Statements, v.worded(st))
	}
	return out, nil
}

// sameAs finds a statement that says the same for the same time.
func sameAs(sts []*reasonerv1.Statement, st *reasonerv1.Statement) *reasonerv1.Statement {
	said := func(x *reasonerv1.Statement) *reasonerv1.Statement {
		return &reasonerv1.Statement{Axiom: x.GetAxiom(), Validity: x.GetValidity()}
	}
	want := said(st)
	if v := want.GetValidity(); v.GetFrom() == nil && v.GetTo() == nil {
		want.Validity = nil
	}
	for _, x := range sts {
		if proto.Equal(said(x), want) {
			return x
		}
	}
	return nil
}

// judge fills in what follows after a change and did not before, what no longer does, and the contradictions it
// brings.
func (v *view) judge(out *reasonerv1.ChangeResponse, after []*reasonerv1.Statement) error {
	old, err := v.base()
	if err != nil {
		return invalid(err)
	}
	next, err := v.s.cache.base(after)
	if err != nil {
		return invalid(err)
	}
	was, is := old.Model.Facts(), next.Model.Facts()
	gained, lost := engine.Missing(is, was), engine.Missing(was, is)
	out.Truncated = len(gained) > maxChanges || len(lost) > maxChanges
	out.Gained = v.entailments(gained[:min(len(gained), maxChanges)])
	out.Lost = v.entailments(lost[:min(len(lost), maxChanges)])
	had := map[string]bool{}
	for _, c := range v.contradictions(old.Conflicts()) {
		had[c.GetSubject()+c.GetText()] = true
	}
	w := *v
	w.sts = after
	for _, c := range w.contradictions(next.Conflicts()) {
		if !had[c.GetSubject()+c.GetText()] {
			out.Contradictions = append(out.Contradictions, c)
		}
	}
	return nil
}

// Retract ends statements that were added here.
func (s *Service) Retract(ctx context.Context, r *connect.Request[reasonerv1.RetractRequest]) (
	*connect.Response[reasonerv1.ChangeResponse], error) {
	sc, err := scopeFor(ctx, r.Msg.GetScope())
	if err != nil {
		return nil, err
	}
	var out *reasonerv1.ChangeResponse
	err = s.Store.Change(ctx, sc, func(ctx context.Context) error {
		out, err = s.retract(ctx, sc, r.Msg)
		return err
	})
	return respond(out, err)
}

// retract judges the loss of the statements and ends them.
func (s *Service) retract(ctx context.Context, sc scope.Scope, m *reasonerv1.RetractRequest) (
	*reasonerv1.ChangeResponse, error) {
	live, err := s.Store.Live(ctx, sc, m.GetIds())
	if err != nil {
		return nil, err
	}
	gone := map[string]*reasonerv1.Statement{}
	for _, st := range live {
		gone[st.GetId()] = st
	}
	if len(m.GetIds()) == 0 {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("ids are needed"))
	}
	for _, id := range m.GetIds() {
		if gone[id] == nil {
			return nil, connect.NewError(connect.CodeNotFound, errors.New(missing(id)))
		}
	}
	v, err := s.open(ctx, sc, checkAt(live))
	if err != nil {
		return nil, err
	}
	out := &reasonerv1.ChangeResponse{}
	after := slices.DeleteFunc(slices.Clone(v.sts), func(st *reasonerv1.Statement) bool {
		return gone[st.GetId()] != nil
	})
	if err := v.judge(out, after); err != nil {
		return nil, err
	}
	if !m.GetDryRun() {
		if _, err := s.Store.Retract(ctx, sc, m.GetIds(), authorOf(ctx, m.GetAuthor())); err != nil {
			return nil, err
		}
		out.Committed = true
	}
	for _, st := range live {
		w := v.worded(st)
		if out.GetCommitted() {
			w.RetractedAt = timestamppb.Now()
		}
		out.Statements = append(out.Statements, w)
	}
	return out, nil
}

// missing says why there is no statement to retract with an id.
func missing(id string) string {
	where, _, ok := strings.Cut(id, ":")
	switch {
	case ok && where == "registry":
		return id + " is read from the ontology, change it there"
	case ok && (where == "entity" || where == "fact"):
		return id + " is read from the knowledge graph, change it there"
	case ok:
		return id + " is always there"
	}
	return id + " is not a live statement"
}

// ListStatements lists the statements that hold at a point, oldest first.
func (s *Service) ListStatements(ctx context.Context, r *connect.Request[reasonerv1.ListStatementsRequest]) (
	*connect.Response[reasonerv1.ListStatementsResponse], error) {
	m := r.Msg
	v, err := s.viewOf(ctx, m.GetScope(), m.GetAt())
	if err != nil {
		return nil, err
	}
	start, err := strconv.Atoi(orElse(m.GetPage().GetCursor(), "0"))
	if err != nil || start < 0 {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("bad cursor"))
	}
	about, err := v.idsOf(m.GetAbout())
	if err != nil {
		return nil, invalid(err)
	}
	var keep []*reasonerv1.Statement
	for _, st := range v.sts {
		added := !strings.Contains(st.GetId(), ":")
		if (added || m.GetIncludeOntology()) && (m.GetAbout() == "" || mentions(st, about)) {
			keep = append(keep, st)
		}
	}
	size := limitOf(m.GetPage().GetSize(), 100)
	out := &reasonerv1.ListStatementsResponse{Page: &commonv1.PageResponse{Total: int64(len(keep))}}
	end := min(start+size, len(keep))
	for _, st := range keep[min(start, end):end] {
		out.Statements = append(out.Statements, v.worded(st))
	}
	if end < len(keep) {
		out.Page.Next = strconv.Itoa(end)
	}
	return connect.NewResponse(out), nil
}

// idsOf lists what a name may stand for, of any kind.
func (v *view) idsOf(name string) ([]string, error) {
	ids := []string{name}
	for _, k := range []reasonerv1.TermKind{classTerm, relationTerm, nodeTerm} {
		id, err := v.names.find(k, name)
		if err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, nil
}

// mentions tells whether a statement names one of the ids.
func mentions(st *reasonerv1.Statement, ids []string) bool {
	found := false
	_ = visit(cloned(st), func(_ reasonerv1.TermKind, name *string) error {
		found = found || slices.Contains(ids, *name)
		return nil
	})
	return found
}
