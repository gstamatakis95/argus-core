// Changing: adding and retracting statements, with what each change adds to and takes from what follows.

package reasoner

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	reasonerv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/reasoner/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rpc"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
	"github.com/gstamatakis95/argus-knowledge-base/internal/reasoner/engine"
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

// assert judges the statements and writes them when they may be. Each is judged at a moment at which it holds, together
// with the others that hold then.
func (s *Service) assert(ctx context.Context, sc scope.Scope, m *reasonerv1.AssertRequest) (
	*reasonerv1.ChangeResponse, error) {
	for i, in := range m.GetStatements() {
		if err := checkValidity(in.GetValidity()); err != nil {
			return nil, invalid(fmt.Errorf("statement %d: %w", i, err))
		}
	}
	out := &reasonerv1.ChangeResponse{}
	c := &addition{given: m.GetStatements(), resolved: make([][]*reasonerv1.Statement, len(m.GetStatements())),
		views: make([]*view, len(m.GetStatements())), isNew: map[string]bool{}}
	j, moments, err := s.judging(ctx, sc, m.GetStatements())
	if err != nil {
		return nil, err
	}
	for _, p := range moments {
		v, err := j.open(ctx, p)
		if err != nil {
			return nil, err
		}
		after, err := c.resolve(ctx, v, p, out)
		if err != nil {
			return nil, err
		}
		if err := v.judge(out, after); err != nil {
			return nil, err
		}
	}
	refused := len(out.GetContradictions()) > 0 && m.GetPolicy() != reasonerv1.Policy_POLICY_ACCEPT_ALL
	if !m.GetDryRun() && !refused {
		if err := s.Store.Add(ctx, sc, c.fresh(), authorOf(ctx, m.GetAuthor())); err != nil {
			return nil, err
		}
		out.Committed = true
	}
	for i, sts := range c.resolved {
		for _, st := range sts {
			out.Statements = append(out.Statements, c.views[i].worded(st))
		}
	}
	return out, nil
}

// addition is what becomes of the statements of a request: the statements each one is resolved to, the view that was
// done in, and the ids of those that are not known yet.
type addition struct {
	given    []*reasonerv1.Statement
	resolved [][]*reasonerv1.Statement
	views    []*view
	isNew    map[string]bool
}

// fresh lists the new statements in the order of the request.
func (c *addition) fresh() []*reasonerv1.Statement {
	var out []*reasonerv1.Statement
	seen := map[string]bool{}
	for _, st := range slices.Concat(c.resolved...) {
		if c.isNew[st.GetId()] && !seen[st.GetId()] {
			seen[st.GetId()] = true
			out = append(out, st)
		}
	}
	return out
}

// resolve resolves the statements that hold at a moment and returns what is known then with them. One that was resolved
// at an earlier moment stays as it is, only the graph around its individuals is read for this moment too.
func (c *addition) resolve(ctx context.Context, v *view, p *moment, out *reasonerv1.ChangeResponse) (
	[]*reasonerv1.Statement, error) {
	for _, st := range c.fresh() {
		if err := v.learn(st); err != nil {
			return nil, invalid(err)
		}
	}
	var add []*reasonerv1.Statement
	for _, i := range p.in {
		if c.views[i] != nil {
			for _, st := range c.resolved[i] {
				if _, _, err := v.resolve(ctx, st); err != nil {
					return nil, invalid(fmt.Errorf("statement %d: %w", i, err))
				}
				if c.isNew[st.GetId()] && !slices.Contains(add, st) {
					add = append(add, st)
				}
			}
			continue
		}
		sts, fresh, err := v.resolve(ctx, c.given[i])
		if err != nil {
			return nil, invalid(fmt.Errorf("statement %d: %w", i, err))
		}
		c.views[i] = v
		out.NewTerms = append(out.NewTerms, fresh...)
		for _, st := range sts {
			if old := sameAs(slices.Concat(v.sts, add), st); old != nil {
				c.resolved[i] = append(c.resolved[i], old)
				continue
			}
			st.Id, st.RecordedAt, st.RetractedAt, st.Text = textutil.NewID("st"), nil, nil, ""
			c.isNew[st.GetId()] = true
			c.resolved[i], add = append(c.resolved[i], st), append(add, st)
		}
	}
	return slices.Concat(v.sts, add), nil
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

// judge adds to the answer what follows after a change and did not before, what no longer does, and the contradictions
// and warnings it brings. What the answer has already, from another moment, is not added again.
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
	var cutGained, cutLost bool
	out.Gained, cutGained = v.changes(out.GetGained(), gained)
	out.Lost, cutLost = v.changes(out.GetLost(), lost)
	out.Truncated = out.GetTruncated() || cutGained || cutLost
	had := map[string]bool{}
	for _, c := range v.contradictions(old.Conflicts()) {
		had[c.GetSubject()+c.GetText()] = true
	}
	for _, c := range out.GetContradictions() {
		had[c.GetSubject()+c.GetText()] = true
	}
	w := *v
	w.sts = after
	out.Warnings = newWarnings(out.GetWarnings(), v.warnings(), w.warnings())
	for _, c := range w.contradictions(next.Conflicts()) {
		if !had[c.GetSubject()+c.GetText()] {
			out.Contradictions = append(out.Contradictions, c)
		}
	}
	return nil
}

// changes adds facts to those an answer lists already, each once, and tells whether some were left out because there
// are too many.
func (v *view) changes(listed []*reasonerv1.Entailment, facts []engine.Fact) ([]*reasonerv1.Entailment, bool) {
	has := map[string]bool{}
	for _, e := range listed {
		has[e.GetSubject()+"\x00"+e.GetText()] = true
	}
	for _, f := range facts {
		e := v.entailments([]engine.Fact{f})[0]
		if has[e.GetSubject()+"\x00"+e.GetText()] {
			continue
		}
		if len(listed) == maxChanges {
			return listed, true
		}
		listed = append(listed, e)
	}
	return listed, false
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
	if err := allThere(live, m.GetIds()); err != nil {
		return nil, err
	}
	out := &reasonerv1.ChangeResponse{}
	views := make([]*view, len(live))
	j, moments, err := s.judging(ctx, sc, live)
	if err != nil {
		return nil, err
	}
	for _, p := range moments {
		v, err := j.open(ctx, p)
		if err != nil {
			return nil, err
		}
		for _, i := range p.in {
			views[i] = v
		}
		after := slices.DeleteFunc(slices.Clone(v.sts), func(st *reasonerv1.Statement) bool {
			return slices.Contains(m.GetIds(), st.GetId())
		})
		if err := v.judge(out, after); err != nil {
			return nil, err
		}
	}
	if !m.GetDryRun() {
		if _, err := s.Store.Retract(ctx, sc, m.GetIds(), authorOf(ctx, m.GetAuthor())); err != nil {
			return nil, err
		}
		out.Committed = true
	}
	for i, st := range live {
		w := views[i].worded(st)
		if out.GetCommitted() {
			w.RetractedAt = timestamppb.Now()
		}
		out.Statements = append(out.Statements, w)
	}
	return out, nil
}

// allThere says what is wrong with the ids of statements to retract, given those that were found.
func allThere(live []*reasonerv1.Statement, ids []string) error {
	if len(ids) == 0 {
		return connect.NewError(connect.CodeInvalidArgument, errors.New("ids are needed"))
	}
	for _, id := range ids {
		if !slices.ContainsFunc(live, func(st *reasonerv1.Statement) bool { return st.GetId() == id }) {
			return connect.NewError(connect.CodeNotFound, errors.New(missing(id)))
		}
	}
	return nil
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
	start, err := strconv.Atoi(cmp.Or(m.GetPage().GetCursor(), "0"))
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
