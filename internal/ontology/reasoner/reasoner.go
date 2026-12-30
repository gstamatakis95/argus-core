// Package reasoner is the reasoner domain: statements people and agents add beside the ontology, and the
// ReasonerService that answers what follows from them, from the registry's ontology and from the knowledge graph. The
// rules are in the engine package. This file is the persistence: a statement is written once and retracted once, inside
// the scope wall of the caller's tenant and namespace.
package reasoner

import (
	"cmp"
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	knowledgev1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/knowledge/v1"
	"github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/knowledge/v1/knowledgev1connect"
	reasonerv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/reasoner/v1"
	"github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/reasoner/v1/reasonerv1connect"
	registryv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/registry/v1"
	"github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/registry/v1/registryv1connect"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rdf"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rpc"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/tool"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
)

// Schema is the reasoner's Postgres schema.
const Schema = "reasoner"

//go:embed migrations/*.sql
var migrationFiles embed.FS

// Migrations returns what makes the tables of the schema, with scope_wall() before them.
func Migrations() []fs.FS {
	return []fs.FS{store.Wall(), store.Files(migrationFiles)}
}

// statements is the table: seq numbers the rows in the order they were written.
var statements = &db.Table{Name: "statements", Key: "id", Index: []string{"seq"}, Columns: []db.Column{
	{Name: "id"}, {Name: "seq", Type: db.Integer}, {Name: "body", Type: db.JSON}, {Name: "valid_from", Type: db.Time},
	{Name: "valid_to", Type: db.Time}, {Name: "recorded_at", Type: db.Time}, {Name: "retracted_at", Type: db.Time},
	{Name: "author_kind"}, {Name: "author"}, {Name: "retracted_by"}}}

// Store keeps statements.
type Store struct {
	DB db.DB
}

// read returns the statements a filter keeps, in the order they were written.
func (s *Store) read(ctx context.Context, sc scope.Scope, where expr.Expr) ([]*reasonerv1.Statement, error) {
	var out []*reasonerv1.Statement
	err := s.DB.InTx(ctx, sc, func(ctx context.Context, tx db.Tx) error {
		rows, err := tx.Select(ctx, statements, db.Query{Where: where, Order: []expr.Order{expr.Asc("seq")}})
		if err != nil {
			return err
		}
		for _, r := range rows {
			st, err := fromRow(r)
			if err != nil {
				return err
			}
			out = append(out, st)
		}
		return nil
	})
	return out, err
}

// At returns the statements that hold at a point: valid at valid_at (now when unset) and known at known_at (what is
// known by now when unset).
func (s *Store) At(ctx context.Context, sc scope.Scope, at *commonv1.TimePoint) ([]*reasonerv1.Statement, error) {
	valid := time.Now()
	if v := at.GetValidAt(); v != nil {
		valid = v.AsTime()
	}
	known := expr.IsNull("retracted_at")
	if k := at.GetKnownAt(); k != nil {
		known = expr.And(expr.Le("recorded_at", k.AsTime()),
			expr.Or(expr.IsNull("retracted_at"), expr.Gt("retracted_at", k.AsTime())))
	}
	return s.read(ctx, sc, expr.And(validAt(valid), known))
}

// AtAny returns the statements that are not retracted and are valid at one of some times.
func (s *Store) AtAny(ctx context.Context, sc scope.Scope, times []time.Time) ([]*reasonerv1.Statement, error) {
	any := make([]expr.Expr, len(times))
	for i, t := range times {
		any[i] = validAt(t)
	}
	return s.read(ctx, sc, expr.And(expr.Or(any...), expr.IsNull("retracted_at")))
}

// validAt keeps the statements that are valid at a time.
func validAt(t time.Time) expr.Expr {
	return expr.And(expr.Or(expr.IsNull("valid_from"), expr.Le("valid_from", t)),
		expr.Or(expr.IsNull("valid_to"), expr.Gt("valid_to", t)))
}

// Live returns the statements with these ids that are not retracted, whatever their valid time.
func (s *Store) Live(ctx context.Context, sc scope.Scope, ids []string) ([]*reasonerv1.Statement, error) {
	return s.read(ctx, sc, expr.And(expr.In("id", ids...), expr.IsNull("retracted_at")))
}

// instant is a timestamp as a value of a time column, nil when unset.
func instant(ts *timestamppb.Timestamp) any {
	if ts == nil {
		return nil
	}
	return ts.AsTime()
}

// fromRow reads one row of statements.
func fromRow(r db.Row) (*reasonerv1.Statement, error) {
	body, err := json.Marshal(r["body"])
	if err != nil {
		return nil, err
	}
	st := &reasonerv1.Statement{}
	if err := protojson.Unmarshal(body, st); err != nil {
		return nil, err
	}
	st.Id, st.RecordedAt, st.RetractedAt = basic.String(r["id"]), bitemporal.Stamp(r["recorded_at"]),
		bitemporal.Stamp(r["retracted_at"])
	if r["valid_from"] != nil || r["valid_to"] != nil {
		st.Validity = &commonv1.Validity{From: bitemporal.Stamp(r["valid_from"]), To: bitemporal.Stamp(r["valid_to"])}
	}
	if st.Provenance == nil {
		st.Provenance = &commonv1.Provenance{}
	}
	st.Provenance.Author = &commonv1.Author{Kind: commonv1.AuthorKind(
		commonv1.AuthorKind_value[basic.String(r["author_kind"])]), Id: basic.String(r["author"])}
	return st, nil
}

// Change runs fn alone among the changes of a scope, in one transaction.
func (s *Store) Change(ctx context.Context, sc scope.Scope, fn func(ctx context.Context) error) error {
	return s.DB.InTx(ctx, sc, func(ctx context.Context, tx db.Tx) error {
		if err := tx.Lock(ctx, "reasoner\x1f"+sc.Key(), false); err != nil {
			return err
		}
		return fn(ctx)
	})
}

// Add writes statements, which must have ids, and stamps them with the time they were recorded.
func (s *Store) Add(ctx context.Context, sc scope.Scope, sts []*reasonerv1.Statement, by *commonv1.Author) error {
	return s.Change(ctx, sc, func(ctx context.Context) error {
		return s.DB.InTx(ctx, sc, func(ctx context.Context, tx db.Tx) error {
			last, err := tx.Aggregate(ctx, statements, nil, nil, db.Agg{Fn: "max", Col: "seq"})
			if err != nil {
				return err
			}
			seq, _ := last[0].Aggs[0].(int64)
			rows := make([]db.Row, len(sts))
			for i, st := range sts {
				if rows[i], err = rowOf(st, by); err != nil {
					return err
				}
				rows[i]["seq"] = seq + int64(i) + 1
			}
			_, err = tx.Insert(ctx, statements, statements.Names(), rows)
			return err
		})
	})
}

// rowOf makes the row of a new statement and stamps the statement.
func rowOf(st *reasonerv1.Statement, by *commonv1.Author) (db.Row, error) {
	raw, err := protojson.Marshal(&reasonerv1.Statement{Axiom: st.GetAxiom(), Provenance: st.GetProvenance()})
	if err != nil {
		return nil, err
	}
	at := time.Now().UTC().Truncate(time.Microsecond)
	st.RecordedAt = timestamppb.New(at)
	return db.Row{"id": st.GetId(), "body": json.RawMessage(raw), "valid_from": instant(st.GetValidity().GetFrom()),
		"valid_to": instant(st.GetValidity().GetTo()), "recorded_at": at, "author_kind": by.GetKind().String(),
		"author": by.GetId()}, nil
}

// Retract ends live statements now and returns the ids it ended.
func (s *Store) Retract(ctx context.Context, sc scope.Scope, ids []string, by *commonv1.Author) ([]string, error) {
	var out []string
	err := s.DB.InTx(ctx, sc, func(ctx context.Context, tx db.Tx) error {
		rows, err := tx.Update(ctx, statements, expr.And(expr.In("id", ids...), expr.IsNull("retracted_at")),
			db.Row{"retracted_at": time.Now().UTC().Truncate(time.Microsecond), "retracted_by": by.GetId()})
		for _, r := range rows {
			out = append(out, basic.String(r["id"]))
		}
		return err
	})
	return out, err
}

// The access actions of ReasonerService: questions read the ontology, statements edit it.

// init registers the actions of the service's procedures.
func init() {
	r := access.OntologyRead
	access.Register(map[string]string{
		reasonerv1connect.ReasonerServiceAskProcedure:            r,
		reasonerv1connect.ReasonerServiceIsAProcedure:            r,
		reasonerv1connect.ReasonerServiceIsPartOfProcedure:       r,
		reasonerv1connect.ReasonerServiceExplainProcedure:        r,
		reasonerv1connect.ReasonerServiceWhyNotProcedure:         r,
		reasonerv1connect.ReasonerServiceDescribeProcedure:       r,
		reasonerv1connect.ReasonerServiceConsistencyProcedure:    r,
		reasonerv1connect.ReasonerServiceValidateProcedure:       r,
		reasonerv1connect.ReasonerServiceListStatementsProcedure: r,
		reasonerv1connect.ReasonerServiceAssertProcedure:         access.OntologyEdit,
		reasonerv1connect.ReasonerServiceImportProcedure:         access.OntologyEdit,
		reasonerv1connect.ReasonerServiceRetractProcedure:        access.OntologyEdit,
	})
}

// Changing: adding and retracting statements, with what each change adds to and takes from what follows.

const (
	maxStatements = 1000
	maxChanges    = 200
)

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
		return nil, fault.Invalid("between 1 and %d statements are needed, not %d", maxStatements, n)
	}
	sc, err := rpc.ScopeOf(ctx, m.GetScope())
	if err != nil {
		return nil, err
	}
	var out *reasonerv1.ChangeResponse
	err = s.Store.Change(ctx, sc, func(ctx context.Context) error {
		out, err = s.assert(ctx, sc, m)
		return err
	})
	return rpc.Reply(out, err)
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
		if err := s.Store.Add(ctx, sc, c.fresh(), rpc.By(ctx, m.GetAuthor())); err != nil {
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
	gained, lost := Missing(is, was), Missing(was, is)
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
func (v *view) changes(listed []*reasonerv1.Entailment, facts []Fact) ([]*reasonerv1.Entailment, bool) {
	has := map[string]bool{}
	for _, e := range listed {
		has[e.GetSubject()+"\x00"+e.GetText()] = true
	}
	for _, f := range facts {
		e := v.entailments([]Fact{f})[0]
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
	sc, err := rpc.ScopeOf(ctx, r.Msg.GetScope())
	if err != nil {
		return nil, err
	}
	var out *reasonerv1.ChangeResponse
	err = s.Store.Change(ctx, sc, func(ctx context.Context) error {
		out, err = s.retract(ctx, sc, r.Msg)
		return err
	})
	return rpc.Reply(out, err)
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
		if _, err := s.Store.Retract(ctx, sc, m.GetIds(), rpc.By(ctx, m.GetAuthor())); err != nil {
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
		return fault.Invalid("ids are needed")
	}
	for _, id := range ids {
		if !slices.ContainsFunc(live, func(st *reasonerv1.Statement) bool { return st.GetId() == id }) {
			return fault.NotFound("%s", missing(id))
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
		return nil, fault.Invalid("bad cursor")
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
	_ = visit(proto.CloneOf(st), func(_ reasonerv1.TermKind, name *string) error {
		found = found || slices.Contains(ids, *name)
		return nil
	})
	return found
}

// Copying statements into another namespace, as they were recorded up to a moment, and erasing those of one.

// Clone replaces the statements of a scope by those another scope had recorded by asOf. One retracted later is live in
// the clone.
func (s *Store) Clone(ctx context.Context, from, to scope.Scope, asOf time.Time) (int, error) {
	var rows []db.Row
	err := s.DB.InTx(ctx, from, func(ctx context.Context, tx db.Tx) error {
		var err error
		rows, err = tx.Select(ctx, statements, db.Query{Where: expr.Le("recorded_at", asOf),
			Order: []expr.Order{expr.Asc("seq")}})
		return err
	})
	if err != nil {
		return 0, err
	}
	for _, r := range rows {
		if at, ok := r["retracted_at"].(time.Time); ok && at.After(asOf) {
			r["retracted_at"], r["retracted_by"] = nil, nil
		}
	}
	return len(rows), s.Change(ctx, to, func(ctx context.Context) error {
		return s.DB.InTx(ctx, to, func(ctx context.Context, tx db.Tx) error {
			if _, err := tx.Delete(ctx, statements, nil); err != nil {
				return err
			}
			_, err := tx.Insert(ctx, statements, statements.Names(), rows)
			return err
		})
	})
}

// Erase deletes every statement of a scope, retracted ones included.
func (s *Store) Erase(ctx context.Context, sc scope.Scope) error {
	return s.Change(ctx, sc, func(ctx context.Context) error {
		return s.DB.InTx(ctx, sc, func(ctx context.Context, tx db.Tx) error {
			_, err := tx.Delete(ctx, statements, nil)
			return err
		})
	})
}

// First is when the first statement of a scope was recorded, zero when there is none.
func (s *Store) First(ctx context.Context, sc scope.Scope) (time.Time, error) {
	return db.Earliest(ctx, s.DB, sc, statements, "recorded_at")
}

// What follows about one individual that no source says itself, each with the facts it rests on. Ask shows it as
// evidence of its own kind.

// Derived is something that follows about an individual and that nothing states.
type Derived struct {
	Subject  string
	Relation string
	Object   string
	Text     string
	Reason   string   // the last step of the proof in plain words
	FactIDs  []string // the facts of the graph it rests on
}

// ErrTooMuch is the error when more follows from the statements around an entity than the reasoner takes on.
var ErrTooMuch = errTooMuch

// factPrefix marks the statements a view reads from the facts of the graph.
const factPrefix = "fact:"

// statedRule is the rule of a proof whose conclusion a statement says itself.
const statedRule = "stated"

// Derived lists up to limit things that follow about an entity of the graph at a point, relations before kinds. What
// rests on the ontology alone, and what is stated, is left out. It is empty for an entity nobody knows.
func (s *Service) Derived(ctx context.Context, sc scope.Scope, entity string, at *commonv1.TimePoint, limit int) (
	[]Derived, error) {
	v, err := s.open(ctx, sc, at)
	if err != nil {
		return nil, err
	}
	id, err := v.around(ctx, entity)
	if err != nil || id == "" {
		return nil, err
	}
	b, err := v.base()
	if err != nil {
		return nil, err
	}
	var facts []Fact
	for f := range b.Model.Facts() {
		if !f.Every && f.Relation != SameAs && (f.Subject == id || f.Object == id) {
			facts = append(facts, f)
		}
	}
	Sort(facts)
	slices.SortStableFunc(facts, func(a, b Fact) int {
		return cmp.Compare(kindRank(a), kindRank(b))
	})
	var out []Derived
	for _, f := range facts {
		if len(out) == limit {
			break
		}
		if d, ok := v.derived(b, f); ok {
			out = append(out, d)
		}
	}
	return out, nil
}

// kindRank puts relations before memberships of a class.
func kindRank(f Fact) int {
	if f.Relation == InstanceOf {
		return 1
	}
	return 0
}

// derived proves a fact again to learn what it rests on. It is not ok when something states the fact, or when no fact
// of the graph is behind it.
func (v *view) derived(b *Base, f Fact) (Derived, bool) {
	st := Linked(f.Subject, f.Relation, f.Object)
	if f.Relation == InstanceOf {
		st = Typed(f.Subject, Named(f.Object))
	}
	got, err := b.Ask(st)
	if err != nil || got.Truth != reasonerv1.Truth_TRUTH_YES || got.Proof == nil || got.Proof.Rule == statedRule {
		return Derived{}, false
	}
	d := Derived{Subject: f.Subject, Relation: f.Relation, Object: f.Object, Text: v.names.say(FactWords(f)),
		Reason: ReasonOf(got.Proof.Rule)}
	for _, i := range got.Proof.Leaves() {
		if id, ok := strings.CutPrefix(v.sts[i].GetId(), factPrefix); ok {
			d.FactIDs = append(d.FactIDs, id)
		}
	}
	return d, len(d.FactIDs) > 0
}

// Importing: an OWL document into the registry and the statements. What the registry can hold goes there: classes with
// one parent, relations with one domain and one range. Everything else becomes statements about those ids.

const (
	maxDocument = 16 << 20
	maxAxioms   = 20_000
	maxListed   = 500
)

// Import reads an OWL document and writes what it says.
func (s *Service) Import(ctx context.Context, r *connect.Request[reasonerv1.ImportRequest]) (
	*connect.Response[reasonerv1.ImportResponse], error) {
	doc, err := readOWL(r.Msg)
	if err != nil {
		return nil, invalid(err)
	}
	sc, err := rpc.ScopeOf(ctx, r.Msg.GetScope())
	if err != nil {
		return nil, err
	}
	var out *reasonerv1.ImportResponse
	err = s.Store.Change(ctx, sc, func(ctx context.Context) error {
		out, err = s.imported(ctx, sc, r.Msg, doc)
		return err
	})
	return rpc.Reply(out, err)
}

// readOWL reads the document of a request.
func readOWL(m *reasonerv1.ImportRequest) (*OWLDocument, error) {
	text := m.GetDocument()
	if strings.TrimSpace(text) == "" {
		return nil, errors.New("the document is empty")
	}
	if len(text) > maxDocument {
		return nil, fmt.Errorf("the document is larger than %d MB", maxDocument>>20)
	}
	read := rdf.ReadTurtle
	xml := strings.HasPrefix(strings.TrimSpace(strings.TrimPrefix(text, "\ufeff")), "<?xml") ||
		strings.Contains(text[:min(len(text), 4096)], "<rdf:RDF")
	if m.GetFormat() == reasonerv1.ImportFormat_IMPORT_FORMAT_RDF_XML ||
		m.GetFormat() == reasonerv1.ImportFormat_IMPORT_FORMAT_UNSPECIFIED && xml {
		read = rdf.ReadRDFXML
	}
	g, err := read(text, "")
	if err != nil {
		return nil, fmt.Errorf("the document cannot be read: %w", err)
	}
	doc := ReadOWL(g)
	if n := len(doc.Terms) + len(doc.Statements); n > maxAxioms {
		return nil, fmt.Errorf("the document has %d terms and axioms, and at most %d can be imported at once",
			n, maxAxioms)
	}
	if len(doc.Terms)+len(doc.Statements)+len(doc.Skipped) == 0 {
		return nil, errors.New("the document says nothing in OWL")
	}
	return doc, nil
}

// imported plans the import, judges it and writes it when it may be.
func (s *Service) imported(ctx context.Context, sc scope.Scope, m *reasonerv1.ImportRequest, doc *OWLDocument) (
	_ *reasonerv1.ImportResponse, err error) {
	ctx, done := telemetry.Work(ctx, "reasoner", "import")
	defer func() { done(err) }()
	v, err := s.open(ctx, sc, nil)
	if err != nil {
		return nil, err
	}
	data, err := v.export(ctx, "instances")
	if err != nil {
		return nil, err
	}
	v.meet(data)
	p := newPlan(v, doc)
	p.make()
	p.sts = p.usable(p.sts)
	add := p.fresh()
	out := p.report(add)
	w := *v
	w.names = p.names
	judged := &reasonerv1.ChangeResponse{}
	after := append(append(append([]*reasonerv1.Statement{}, v.sts...), ontologyStatements(p.added)...), add...)
	if err := w.judge(judged, after); err != nil {
		return nil, err
	}
	out.Contradictions, out.Warnings = judged.GetContradictions(), judged.GetWarnings()
	for _, st := range add[:min(len(add), maxListed)] {
		out.Statements = append(out.Statements, w.worded(st))
	}
	refused := len(out.GetContradictions()) > 0 && m.GetPolicy() != reasonerv1.Policy_POLICY_ACCEPT_ALL
	if out.ChangeSetId, err = s.register(ctx, v, m, p.ops, m.GetDryRun() || refused); err != nil {
		return nil, err
	}
	if m.GetDryRun() || refused {
		return out, nil
	}
	out.Committed = true
	return out, s.Store.Add(ctx, sc, add, importer(ctx, m))
}

// importer is who imports: the author of the request, marked as an import so that nothing is locked by it.
func importer(ctx context.Context, m *reasonerv1.ImportRequest) *commonv1.Author {
	return &commonv1.Author{Kind: commonv1.AuthorKind_AUTHOR_KIND_IMPORT, Id: rpc.By(ctx, m.GetAuthor()).GetId()}
}

// register applies the plan's ops to the registry. They are tried first, so that they are written all or none.
func (s *Service) register(ctx context.Context, v *view, m *reasonerv1.ImportRequest, ops []*registryv1.Op,
	dry bool) (string, error) {
	if len(ops) == 0 {
		return "", nil
	}
	req := &registryv1.ApplyRequest{Scope: v.scope(), Ops: ops, Author: importer(ctx, m), DryRun: true,
		Reason: strings.TrimSpace("OWL import " + m.GetSource())}
	for _, trial := range []bool{true, false} {
		if !trial && dry {
			break
		}
		req.DryRun = trial
		r, err := s.Registry.Apply(ctx, connect.NewRequest(req))
		if err != nil {
			return "", err
		}
		if f := r.Msg.GetFailures(); len(f) > 0 {
			return "", fault.Conflict("the ontology refuses %d of %d changes, first: %s", len(f), len(ops),
				f[0].GetMessage())
		}
		if !trial {
			return r.Msg.GetChangeSet().GetId(), nil
		}
	}
	return "", nil
}

// fresh lists the plan's statements that are not known yet, each once, with ids.
func (p *plan) fresh() []*reasonerv1.Statement {
	known := map[string]bool{}
	for _, st := range append(append([]*reasonerv1.Statement{}, p.v.sts...), ontologyStatements(p.added)...) {
		known[saying(st)] = true
	}
	var out []*reasonerv1.Statement
	for _, st := range p.sts {
		if key := saying(st); !known[key] {
			known[key] = true
			st.Id = textutil.NewID("st")
			out = append(out, st)
		}
	}
	return out
}

// saying is what a statement says and for when, as a key.
func saying(st *reasonerv1.Statement) string {
	x := &reasonerv1.Statement{Axiom: st.GetAxiom()}
	if v := st.GetValidity(); v.GetFrom() != nil || v.GetTo() != nil {
		x.Validity = v
	}
	b, err := proto.MarshalOptions{Deterministic: true}.Marshal(x)
	if err != nil {
		return st.GetId()
	}
	return string(b)
}

// usable drops the statements the rules cannot use and lists them as skipped. Of two classes that mean the same, the
// half that can be used stays.
func (p *plan) usable(sts []*reasonerv1.Statement) []*reasonerv1.Statement {
	bad := map[int]string{}
	for _, u := range Refused(sts) {
		bad[u.Index] = u.Msg
	}
	var out, halves []*reasonerv1.Statement
	for i, st := range sts {
		why, refused := bad[i]
		items := st.GetEquivalentClasses().GetItems()
		switch {
		case !refused:
			out = append(out, st)
		case len(items) == 2:
			halves = append(halves, SubClass(items[0], items[1]), SubClass(items[1], items[0]))
		default:
			p.skipped = append(p.skipped, &reasonerv1.SkippedAxiom{Text: p.names.say(StatementWords(st)),
				Reason: why})
		}
	}
	if len(halves) > 0 {
		out = append(out, p.usable(halves)...)
	}
	return out
}

// report writes what became of the document's terms and axioms.
func (p *plan) report(add []*reasonerv1.Statement) *reasonerv1.ImportResponse {
	out := &reasonerv1.ImportResponse{TermCount: int32(len(p.terms)), StatementCount: int32(len(add)),
		SkippedCount: int32(len(p.skipped)), Annotations: int32(p.doc.Annotations),
		AddedCount: int32(len(p.added.GetClasses()) + len(p.added.GetProperties()))}
	out.Terms = p.terms[:min(len(p.terms), maxListed)]
	out.Skipped = p.skipped[:min(len(p.skipped), maxListed)]
	return out
}

// Moments: when a change is judged. Statements that hold at different times cannot contradict each other, so they are
// looked at together only when there is a moment at which they all hold.

// maxMoments is at how many moments the statements of one request are judged. Each needs a model of its own, and other
// changes of the scope wait meanwhile.
const maxMoments = 20

// moment is a point in time, now when at is nil, and the positions of the statements that hold then.
type moment struct {
	at *commonv1.TimePoint
	in []int
}

// momentsOf picks the moments to judge statements at. Every statement holds at one of them, and any statements that
// hold at some time together do so at one of them. Now comes first when a statement holds now,
// then the moments at which the most do. A moment is left out when all that holds then holds at one before it.
func momentsOf(sts []*reasonerv1.Statement, now time.Time) []*moment {
	var past []*moment
	seen := map[time.Time]bool{}
	for _, st := range sts {
		from, to := st.GetValidity().GetFrom(), st.GetValidity().GetTo()
		var at time.Time
		switch {
		case from != nil:
			at = from.AsTime()
		case to != nil && !to.AsTime().After(now):
			at = to.AsTime().Add(-time.Microsecond)
		default:
			continue
		}
		if !seen[at] {
			seen[at] = true
			past = append(past, &moment{at: &commonv1.TimePoint{ValidAt: timestamppb.New(at)}, in: holding(sts, at)})
		}
	}
	slices.SortStableFunc(past, func(a, b *moment) int { return len(b.in) - len(a.in) })
	var out []*moment
	if in := holding(sts, now); len(in) > 0 {
		out = append(out, &moment{in: in})
	}
	for _, m := range past {
		if !slices.ContainsFunc(out, func(o *moment) bool { return within(m.in, o.in) }) {
			out = append(out, m)
		}
	}
	return out
}

// holding lists the positions of the statements that hold at a time.
func holding(sts []*reasonerv1.Statement, at time.Time) []int {
	var out []int
	for i, st := range sts {
		if holds(st, at) {
			out = append(out, i)
		}
	}
	return out
}

// holds tells whether a statement holds at a time.
func holds(st *reasonerv1.Statement, at time.Time) bool {
	from, to := st.GetValidity().GetFrom(), st.GetValidity().GetTo()
	return (from == nil || !from.AsTime().After(at)) && (to == nil || to.AsTime().After(at))
}

// within tells whether every position of a sorted list is in another one.
func within(a, b []int) bool {
	for _, i := range a {
		if _, ok := slices.BinarySearch(b, i); !ok {
			return false
		}
	}
	return true
}

// steady is a registry that can tell when its ontology reads the same: two times with one key do.
type steady interface {
	OntologyKeys(ctx context.Context, sc *commonv1.Scope, at []*commonv1.TimePoint) ([]string, error)
}

// judging opens the views of the moments of one change. What does not differ between them is read once: the added
// statements, and the ontology for all moments at which it is the same. Views with the same statements share the model
// too, see cache. What the knowledge graph says around an individual is read at each moment, since facts have a
// validity of their own that the graph does not tell.
type judging struct {
	s     *Service
	sc    scope.Scope
	now   time.Time
	keys  map[*moment]string
	ontos map[string]*registryv1.Ontology
	added []*reasonerv1.Statement
}

// judging prepares the views of the moments of some statements. Too many moments are refused.
func (s *Service) judging(ctx context.Context, sc scope.Scope, sts []*reasonerv1.Statement) (*judging, []*moment,
	error) {
	j := &judging{s: s, sc: sc, now: time.Now(), keys: map[*moment]string{}, ontos: map[string]*registryv1.Ontology{}}
	ms := momentsOf(sts, j.now)
	if len(ms) > maxMoments {
		return nil, nil, fault.Invalid("the statements hold at %d times "+
			"that have to be looked at one by one, and one request may have %d: split it", len(ms), maxMoments)
	}
	times, points := make([]time.Time, len(ms)), make([]*commonv1.TimePoint, len(ms))
	for i, m := range ms {
		times[i], points[i], j.keys[m] = j.timeOf(m), m.at, fmt.Sprint(i)
	}
	if r, ok := s.Registry.(steady); ok {
		keys, err := r.OntologyKeys(ctx, scopeMsg(sc), points)
		if err != nil {
			return nil, nil, err
		}
		for i, m := range ms {
			j.keys[m] = keys[i]
		}
	}
	var err error
	j.added, err = s.Store.AtAny(ctx, sc, times)
	return j, ms, err
}

// timeOf is the time of a moment.
func (j *judging) timeOf(m *moment) time.Time {
	if m.at == nil {
		return j.now
	}
	return m.at.GetValidAt().AsTime()
}

// open opens the view of a moment.
func (j *judging) open(ctx context.Context, m *moment) (*view, error) {
	o := j.ontos[j.keys[m]]
	if o == nil {
		var err error
		if o, err = j.s.ontology(ctx, j.sc, m.at); err != nil {
			return nil, err
		}
		j.ontos[j.keys[m]] = o
	}
	var added []*reasonerv1.Statement
	for _, i := range holding(j.added, j.timeOf(m)) {
		added = append(added, j.added[i])
	}
	return j.s.viewFrom(ctx, j.sc, m.at, o, added)
}

// Names: callers write ids, labels or aliases. The engine works on one spelling of each. A name that is neither in the
// ontology nor in the knowledge graph is a term of its own, spelled as it was first written.

const (
	classTerm    = reasonerv1.TermKind_TERM_KIND_CLASS
	relationTerm = reasonerv1.TermKind_TERM_KIND_OBJECT_PROPERTY
	nodeTerm     = reasonerv1.TermKind_TERM_KIND_INDIVIDUAL
	anyTerm      = reasonerv1.TermKind_TERM_KIND_UNSPECIFIED
)

// errName marks a name that is missing or means several things.
var errName = errors.New("name")

// names knows every term of one view: its kind, its label and what else it is called. lookup may name an individual
// that has no label yet, and is asked once for each.
type names struct {
	lookup func(id string) string
	labels map[reasonerv1.TermKind]map[string]string
	called map[reasonerv1.TermKind]map[string][]string
}

// newNames starts with the ontology's elements and the built-in relations.
func newNames(o *registryv1.Ontology) *names {
	n := &names{labels: map[reasonerv1.TermKind]map[string]string{},
		called: map[reasonerv1.TermKind]map[string][]string{}}
	for _, k := range []reasonerv1.TermKind{classTerm, relationTerm, nodeTerm} {
		n.labels[k], n.called[k] = map[string]string{}, map[string][]string{}
	}
	n.add(relationTerm, PartOf, "part of")
	n.add(relationTerm, HasPart, "has part")
	for _, c := range o.GetClasses() {
		n.add(classTerm, c.GetId(), c.GetLabel(), c.GetAliases()...)
	}
	for _, p := range o.GetProperties() {
		n.add(relationTerm, p.GetId(), p.GetLabel(), p.GetAliases()...)
	}
	return n
}

// spoken is a name without the differences that do not matter: case, underscores and extra spaces.
func spoken(s string) string {
	return strings.Join(strings.Fields(strings.ReplaceAll(strings.ToLower(s), "_", " ")), " ")
}

// add makes a term known. A term that was known without a label gets one.
func (n *names) add(k reasonerv1.TermKind, id, label string, aliases ...string) {
	if old, ok := n.labels[k][id]; ok && (old != "" || label == "") {
		return
	}
	n.labels[k][id] = label
	for _, a := range append([]string{id, label}, aliases...) {
		if key := spoken(a); key != "" && !slices.Contains(n.called[k][key], id) {
			n.called[k][key] = append(n.called[k][key], id)
		}
	}
}

// known tells whether an id is a term of the kind.
func (n *names) known(k reasonerv1.TermKind, id string) bool {
	_, ok := n.labels[k][id]
	return ok
}

// find looks a name up among the terms of a kind, empty when there is none. The built-in relations win over an
// element with the same label.
func (n *names) find(k reasonerv1.TermKind, name string) (string, error) {
	if n.known(k, name) {
		return name, nil
	}
	ids := n.called[k][spoken(name)]
	if len(ids) > 1 && ids[0] != PartOf && ids[0] != HasPart {
		return "", fmt.Errorf("%w: %q means %s, use the id", errName, name, strings.Join(ids, " or "))
	}
	if len(ids) == 0 {
		return "", nil
	}
	return ids[0], nil
}

// element is the id of the element with a name in our namespace. The exports encode ids there. An id that was read from
// a document as it stands may have a percent sign of its own.
func (n *names) element(name string, kinds ...reasonerv1.TermKind) string {
	id := rdf.ElementID(name)
	for _, x := range []string{id, name} {
		if slices.ContainsFunc(kinds, func(k reasonerv1.TermKind) bool { return n.known(k, x) }) {
			return x
		}
	}
	return id
}

// kindOf says whether a name that may be either is a class or an individual, anyTerm when it is neither yet.
func (n *names) kindOf(name string) (reasonerv1.TermKind, string, error) {
	for _, k := range []reasonerv1.TermKind{classTerm, nodeTerm} {
		id, err := n.find(k, name)
		if err != nil || id != "" {
			return k, id, err
		}
	}
	return anyTerm, name, nil
}

// label is what a reader knows a term by.
func (n *names) label(k WordKind, id string) string {
	if l, known := n.labels[nodeTerm][id]; known && l == "" && k == Individual && n.lookup != nil {
		n.labels[nodeTerm][id] = cmp.Or(n.lookup(id), id)
	}
	kinds := map[WordKind]reasonerv1.TermKind{Class: classTerm, Property: relationTerm,
		Individual: nodeTerm}
	if l := n.labels[kinds[k]][id]; l != "" {
		return l
	}
	return id
}

// say writes a sentence with labels. A relation called "part of" is said "is part of".
func (n *names) say(ws []Word) string {
	var b strings.Builder
	for i, w := range ws {
		text := w.Text
		if i+1 < len(ws) && strings.HasSuffix(text, " a ") && vowel(n.label(ws[i+1].Kind, ws[i+1].Text)) {
			text = strings.TrimSuffix(text, "a ") + "an "
		}
		if w.Kind != Plain {
			text = n.label(w.Kind, w.Text)
		}
		if w.Kind == Property {
			text = verb(text)
		}
		b.WriteString(text)
	}
	return strings.Join(strings.Fields(b.String()), " ")
}

// vowel tells whether a word starts with a vowel, so that "a" before it becomes "an".
func vowel(word string) bool {
	return word != "" && strings.ContainsRune("aeiouAEIOU", rune(word[0]))
}

// verb turns a relation's label into a verb when it is a noun or an adjective with a preposition.
func verb(label string) string {
	text := spoken(label)
	first, _, _ := strings.Cut(text, " ")
	if slices.Contains([]string{"is", "are", "was", "has", "have"}, first) {
		return text
	}
	for _, end := range []string{" of", " by", " in", " to", " at", " on", " from", " with", " for"} {
		if strings.HasSuffix(text, end) && !strings.HasSuffix(first, "s") {
			return "is " + text
		}
	}
	return text
}

// visit calls f for every name in a statement, with the kind of term it stands for (anyTerm for the two ends of a
// PartOf).
func visit(st *reasonerv1.Statement, f func(k reasonerv1.TermKind, name *string) error) error {
	v := &visitor{f: f}
	switch a := st.GetAxiom().(type) {
	case *reasonerv1.Statement_Declare:
		k := a.Declare.GetKind()
		if k == reasonerv1.TermKind_TERM_KIND_DATA_PROPERTY {
			k = relationTerm
		}
		v.name(k, &a.Declare.Name)
	case *reasonerv1.Statement_SubClassOf:
		v.exprs(a.SubClassOf.GetSub(), a.SubClassOf.GetSup())
	case *reasonerv1.Statement_EquivalentClasses:
		v.classList(a.EquivalentClasses, 2)
	case *reasonerv1.Statement_DisjointClasses:
		v.classList(a.DisjointClasses, 2)
	case *reasonerv1.Statement_PartOf:
		v.name(anyTerm, &a.PartOf.Part)
		v.name(anyTerm, &a.PartOf.Whole)
		if a.PartOf.GetRelation() == "" {
			a.PartOf.Relation = PartOf
		}
		v.name(relationTerm, &a.PartOf.Relation)
	case nil:
		return errors.New("the statement is empty")
	default:
		v.relations(st)
		v.individuals(st)
	}
	return v.err
}

// visitor visits names until one is refused.
type visitor struct {
	f   func(k reasonerv1.TermKind, name *string) error
	err error
}

// name visits one name. It writes only what changes, since known statements are shared by the readers of a model.
func (v *visitor) name(k reasonerv1.TermKind, name *string) {
	if bare := strings.TrimSpace(*name); bare != *name {
		*name = bare
	}
	switch {
	case v.err != nil:
	case *name == "":
		v.err = fmt.Errorf("%w: one is missing", errName)
	case strings.HasPrefix(*name, "_:") || strings.HasPrefix(*name, "{"):
		v.err = fmt.Errorf("%w: %q starts with a reserved character", errName, *name)
	default:
		v.err = v.f(k, name)
	}
}

// list visits a list of names of at least two.
func (v *visitor) list(k reasonerv1.TermKind, l *reasonerv1.Names) {
	if len(l.GetNames()) < 2 {
		v.fail("two names are needed")
	}
	for i := range l.GetNames() {
		v.name(k, &l.Names[i])
	}
}

// fail keeps the first error.
func (v *visitor) fail(msg string) {
	if v.err == nil {
		v.err = errors.New(msg)
	}
}

// classList visits a list of classes of at least n.
func (v *visitor) classList(l *reasonerv1.ClassList, n int) {
	if len(l.GetItems()) < n {
		v.fail("more classes are needed")
	}
	v.exprs(l.GetItems()...)
}

// relations visits the names of the statements about relations.
func (v *visitor) relations(st *reasonerv1.Statement) {
	switch a := st.GetAxiom().(type) {
	case *reasonerv1.Statement_SubPropertyOf:
		if len(a.SubPropertyOf.GetChain()) == 0 {
			v.fail("sub_property_of needs a chain")
		}
		for i := range a.SubPropertyOf.GetChain() {
			v.name(relationTerm, &a.SubPropertyOf.Chain[i])
		}
		v.name(relationTerm, &a.SubPropertyOf.Sup)
	case *reasonerv1.Statement_InverseOf:
		v.name(relationTerm, &a.InverseOf.Property)
		v.name(relationTerm, &a.InverseOf.Inverse)
	case *reasonerv1.Statement_Characteristic:
		if a.Characteristic.GetCharacteristic() == 0 {
			v.fail("a characteristic is needed")
		}
		v.name(relationTerm, &a.Characteristic.Property)
	case *reasonerv1.Statement_Domain:
		v.name(relationTerm, &a.Domain.Property)
		v.exprs(a.Domain.GetDomain())
	case *reasonerv1.Statement_Range:
		v.name(relationTerm, &a.Range.Property)
		v.exprs(a.Range.GetRange())
	case *reasonerv1.Statement_HasKey:
		v.name(classTerm, &a.HasKey.Class)
		for i := range a.HasKey.GetProperties() {
			v.name(relationTerm, &a.HasKey.Properties[i])
		}
	case *reasonerv1.Statement_DisjointProperties:
		v.list(relationTerm, a.DisjointProperties)
	}
}

// individuals visits the names of the statements about individuals.
func (v *visitor) individuals(st *reasonerv1.Statement) {
	switch a := st.GetAxiom().(type) {
	case *reasonerv1.Statement_ClassAssertion:
		v.name(nodeTerm, &a.ClassAssertion.Individual)
		v.exprs(a.ClassAssertion.GetClass())
	case *reasonerv1.Statement_PropertyAssertion:
		v.link(a.PropertyAssertion)
	case *reasonerv1.Statement_NegativePropertyAssertion:
		v.link(a.NegativePropertyAssertion)
	case *reasonerv1.Statement_SameAs:
		v.list(nodeTerm, a.SameAs)
	case *reasonerv1.Statement_DifferentFrom:
		v.list(nodeTerm, a.DifferentFrom)
	}
}

// link visits the names of a link.
func (v *visitor) link(p *reasonerv1.PropertyAssertion) {
	v.name(nodeTerm, &p.Subject)
	v.name(relationTerm, &p.Property)
	switch o := p.GetObject().(type) {
	case *reasonerv1.PropertyAssertion_Individual:
		v.name(nodeTerm, &o.Individual)
	case nil:
		v.fail("a link needs an object")
	}
}

// exprs visits the names of class expressions, all of which must be there.
func (v *visitor) exprs(es ...*reasonerv1.ClassExpr) {
	for _, e := range es {
		v.expr(e)
	}
}

// expr visits the names of a class expression.
func (v *visitor) expr(e *reasonerv1.ClassExpr) {
	switch x := e.GetExpr().(type) {
	case *reasonerv1.ClassExpr_Named:
		v.name(classTerm, &x.Named)
	case *reasonerv1.ClassExpr_Some:
		v.restriction(&x.Some.Property, x.Some.GetFiller())
	case *reasonerv1.ClassExpr_All:
		v.restriction(&x.All.Property, x.All.GetFiller())
	case *reasonerv1.ClassExpr_MaxCard:
		v.restriction(&x.MaxCard.Property, x.MaxCard.GetFiller())
	case *reasonerv1.ClassExpr_And:
		v.classList(x.And, 1)
	case *reasonerv1.ClassExpr_Or:
		v.classList(x.Or, 1)
	case *reasonerv1.ClassExpr_HasValue:
		v.name(relationTerm, &x.HasValue.Property)
		v.name(nodeTerm, &x.HasValue.Individual)
	case *reasonerv1.ClassExpr_Not:
		v.expr(x.Not)
	default:
		v.fail("a class is missing")
	}
}

// restriction visits a property and the class it leads to, which may be left out.
func (v *visitor) restriction(property *string, filler *reasonerv1.ClassExpr) {
	v.name(relationTerm, property)
	if filler != nil {
		v.expr(filler)
	}
}

// The plan of an import: which terms the registry already has, which it gets, and what is left to say in statements.

const dataTerm = reasonerv1.TermKind_TERM_KIND_DATA_PROPERTY

// plan is an import being worked out. name maps the IRIs of each kind to final names. had are the names that were
// there before, by label, without the registry's relations, whose labels need not differ. taken are all labels in use,
// held the ids the registry has or gets, and owned those of them that a term of the document has by its IRI.
type plan struct {
	v          *view
	doc        *OWLDocument
	names      *names
	sts        []*reasonerv1.Statement
	ops        []*registryv1.Op
	added      *registryv1.Ontology
	terms      []*reasonerv1.ImportedTerm
	skipped    []*reasonerv1.SkippedAxiom
	name       map[reasonerv1.TermKind]map[string]string
	had        map[string]string
	taken      map[string]bool
	held       map[string]bool
	owned      map[string]bool
	claimed    map[string]bool
	parent     map[string]string
	functional map[string]bool
}

// newPlan starts a plan with the document's statements.
func newPlan(v *view, doc *OWLDocument) *plan {
	p := &plan{v: v, doc: doc, names: newNames(v.onto), added: &registryv1.Ontology{},
		name: map[reasonerv1.TermKind]map[string]string{}, had: map[string]string{}, taken: map[string]bool{},
		held: map[string]bool{}, owned: map[string]bool{}, claimed: map[string]bool{}, parent: map[string]string{},
		functional: map[string]bool{}, sts: slices.Clone(doc.Statements)}
	p.names.lookup = v.names.lookup
	for _, q := range v.onto.GetProperties() {
		p.held[q.GetId()] = true
	}
	for _, k := range []reasonerv1.TermKind{classTerm, relationTerm, nodeTerm} {
		p.name[k] = map[string]string{}
		for _, id := range slices.Sorted(maps.Keys(v.names.labels[k])) {
			l := v.names.labels[k][id]
			p.names.add(k, id, l)
			key := labelKey(k, cmp.Or(l, id))
			p.taken[key] = true
			if k != relationTerm || !p.held[id] {
				p.had[key] = id
			}
		}
	}
	for _, c := range v.onto.GetClasses() {
		p.had[labelKey(classTerm, c.GetLabel())], p.held[c.GetId()] = c.GetId(), true
	}
	for _, t := range doc.Terms {
		for _, prefix := range []string{"cls", "prp"} {
			if id := p.newID(t, prefix); p.held[id] {
				p.owned[id] = true
			}
		}
	}
	for _, s := range doc.Skipped {
		p.skip(s.Text, s.Reason)
	}
	return p
}

// labelKey is what makes two labels of a kind the same: the registry's rule for classes and relations, the spelling
// for individuals.
func labelKey(k reasonerv1.TermKind, label string) string {
	key := spoken(label)
	if n := textutil.NormLabel(label); n != "" && k != nodeTerm {
		key = n
	}
	return k.String() + " " + key
}

// kindKey is the kind names are kept under: data properties are relations too.
func kindKey(k reasonerv1.TermKind) reasonerv1.TermKind {
	if k == dataTerm {
		return relationTerm
	}
	return k
}

// make works the plan out.
func (p *plan) make() {
	var classes, relations []*OWLTerm
	for _, t := range p.doc.Terms {
		switch kindKey(t.Kind) {
		case classTerm:
			if id := p.class(t); id != "" {
				p.matched(t, id)
			} else {
				classes = append(classes, t)
				p.settle(t, p.newID(t, "cls"), p.free(t), reasonerv1.ImportOutcome_IMPORT_OUTCOME_ADDED)
			}
		case relationTerm:
			relations = append(relations, t)
		default:
			p.individual(t)
		}
	}
	p.addClasses(classes)
	p.addRelations(relations)
	p.rename()
}

// newID is the id a term gets in the registry. It depends on the IRI only, so the same term keeps it when its document
// is imported again. One of our own IRIs keeps its id, unless that is a new one that the registry would refuse.
func (p *plan) newID(t *OWLTerm, prefix string) string {
	if name, ok := strings.CutPrefix(t.IRI, rdf.ONT); ok && name != "" {
		id := p.names.element(name, classTerm, relationTerm)
		if !strings.ContainsFunc(id, rdf.NotInID) || p.names.known(classTerm, id) || p.names.known(relationTerm, id) {
			return id
		}
	}
	sum := sha256.Sum256([]byte(t.IRI))
	return prefix + "_" + hex.EncodeToString(sum[:8])
}

// class finds the class a document means by its id or its label. Two classes of a document are never one here.
func (p *plan) class(t *OWLTerm) string {
	if id := p.newID(t, "cls"); p.names.known(classTerm, id) {
		return id
	}
	return p.byLabel(t)
}

// byLabel finds a name that was there before by the labels an import may have given the term, in the order in which
// it tries them. A name that another term of the document has is passed over.
func (p *plan) byLabel(t *OWLTerm) string {
	for _, l := range labelsFor(t) {
		id := p.had[labelKey(kindKey(t.Kind), l)]
		if id != "" && !p.claimed[id] && !p.owned[id] {
			return id
		}
	}
	return ""
}

// labelsFor lists the labels to try for a term. The last one is of its IRI alone, so that a document gives the same
// names each time.
func labelsFor(t *OWLTerm) []string {
	label, sum := titled(t), sha256.Sum256([]byte(t.IRI))
	return []string{label, fmt.Sprintf("%s (%s)", label, LocalName(t.IRI)),
		fmt.Sprintf("%s (%s %s)", label, LocalName(t.IRI), hex.EncodeToString(sum[:4]))}
}

// titled is what a term is called: its label, or the last part of its IRI in words, in lower case for a relation.
func titled(t *OWLTerm) string {
	if l := strings.TrimSpace(t.Label); l != "" {
		return strings.Join(strings.Fields(l), " ")
	}
	var b strings.Builder
	last := rune(0)
	for _, c := range LocalName(t.IRI) {
		if c == '_' || c == '-' {
			c = ' '
		}
		upper := unicode.IsUpper(c)
		if upper && unicode.IsLower(last) {
			b.WriteRune(' ')
			if kindKey(t.Kind) == relationTerm {
				c = unicode.ToLower(c)
			}
		}
		b.WriteRune(c)
		last = c
	}
	return strings.Join(strings.Fields(b.String()), " ")
}

// free makes a label nothing else of the kind has.
func (p *plan) free(t *OWLTerm) string {
	labels := labelsFor(t)
	for _, l := range labels {
		if l != "" && !p.taken[labelKey(kindKey(t.Kind), l)] {
			return l
		}
	}
	return labels[len(labels)-1]
}

// matched fixes the name of a term that is already there.
func (p *plan) matched(t *OWLTerm, id string) {
	p.settle(t, id, cmp.Or(p.names.labels[kindKey(t.Kind)][id], id), reasonerv1.ImportOutcome_IMPORT_OUTCOME_MATCHED)
}

// settle fixes the name of a term and reports it.
func (p *plan) settle(t *OWLTerm, name, label string, what reasonerv1.ImportOutcome) {
	k := kindKey(t.Kind)
	p.names.add(k, name, label)
	p.taken[labelKey(k, label)] = true
	p.claimed[name] = true
	if what == reasonerv1.ImportOutcome_IMPORT_OUTCOME_ADDED {
		p.held[name] = true
	}
	p.name[k][t.IRI] = name
	p.terms = append(p.terms, &reasonerv1.ImportedTerm{Iri: t.IRI, Name: name, Label: label, Kind: t.Kind,
		Outcome: what})
}

// termOnly gives a term that the registry does not hold a name of its own.
func (p *plan) termOnly(t *OWLTerm) {
	label := p.free(t)
	p.settle(t, label, label, reasonerv1.ImportOutcome_IMPORT_OUTCOME_TERM_ONLY)
}

// individual finds an individual among the entities of the graph, by id or name, or gives it a name.
func (p *plan) individual(t *OWLTerm) {
	id := strings.TrimPrefix(t.IRI, rdf.RES)
	if !p.names.known(nodeTerm, id) || p.claimed[id] {
		id = p.byLabel(t)
	}
	if id != "" {
		p.matched(t, id)
		return
	}
	p.termOnly(t)
}

// addClasses gives the registry the new classes, parents first. The first parent that makes no circle is the class's
// parent there.
func (p *plan) addClasses(classes []*OWLTerm) {
	isNew := map[string]bool{}
	for _, t := range classes {
		isNew[t.IRI] = true
	}
	for _, st := range p.sts {
		sub, sup := st.GetSubClassOf().GetSub().GetNamed(), st.GetSubClassOf().GetSup().GetNamed()
		if isNew[sub] && p.parent[sub] == "" && p.held[p.name[classTerm][sup]] && !p.under(sup, sub) {
			p.parent[sub] = sup
		}
	}
	done := map[string]bool{}
	byIRI := map[string]*OWLTerm{}
	for _, t := range classes {
		byIRI[t.IRI] = t
	}
	var add func(t *OWLTerm)
	add = func(t *OWLTerm) {
		if t == nil || done[t.IRI] {
			return
		}
		done[t.IRI] = true
		add(byIRI[p.parent[t.IRI]])
		p.addClass(t)
	}
	for _, t := range classes {
		add(t)
	}
	p.separate(isNew)
}

// under tells whether a class is another one or has it above it in the plan.
func (p *plan) under(iri, above string) bool {
	for ; iri != ""; iri = p.parent[iri] {
		if iri == above {
			return true
		}
	}
	return false
}

// addClass adds one class to the plan's ops and to the ontology as it will be.
func (p *plan) addClass(t *OWLTerm) {
	id := p.name[classTerm][t.IRI]
	c := &registryv1.AddClass{Id: id, Label: p.names.labels[classTerm][id], Definition: t.Definition,
		Aliases: t.Aliases, Parent: p.name[classTerm][p.parent[t.IRI]]}
	p.ops = append(p.ops, &registryv1.Op{Op: &registryv1.Op_AddClass{AddClass: c}})
	p.added.Classes = append(p.added.Classes, &registryv1.ClassDef{Id: id, Label: c.GetLabel(), Parent: c.GetParent()})
}

// separate tells the registry which pairs of new classes have nothing in common, except a class and one above it.
func (p *plan) separate(isNew map[string]bool) {
	defs := map[string]*registryv1.ClassDef{}
	for _, c := range p.added.GetClasses() {
		defs[c.GetId()] = c
	}
	for _, st := range p.sts {
		items := st.GetDisjointClasses().GetItems()
		if len(items) != 2 {
			continue
		}
		a, b := items[0].GetNamed(), items[1].GetNamed()
		if !isNew[a] || !isNew[b] || p.under(a, b) || p.under(b, a) {
			continue
		}
		x, y := p.name[classTerm][a], p.name[classTerm][b]
		p.ops = append(p.ops, &registryv1.Op{Op: &registryv1.Op_SetDisjoint{
			SetDisjoint: &registryv1.SetDisjoint{A: x, B: y, Value: true}}})
		defs[x].DisjointWith = append(defs[x].DisjointWith, y)
		defs[y].DisjointWith = append(defs[y].DisjointWith, x)
	}
}

// rename puts the final names into the statements. A name that is of no term of the document is built in.
func (p *plan) rename() {
	for i, st := range p.sts {
		p.sts[i] = proto.CloneOf(st)
		_ = visit(p.sts[i], func(k reasonerv1.TermKind, name *string) error {
			if n, ok := p.name[kindKey(k)][*name]; ok {
				*name = n
			}
			return nil
		})
	}
	mentioned := map[string]bool{}
	for _, st := range p.sts {
		_ = visit(st, func(k reasonerv1.TermKind, name *string) error {
			mentioned[fmt.Sprint(kindKey(k), *name)] = true
			return nil
		})
	}
	for _, t := range p.terms {
		if t.GetOutcome() == reasonerv1.ImportOutcome_IMPORT_OUTCOME_TERM_ONLY &&
			!mentioned[fmt.Sprint(kindKey(t.GetKind()), t.GetName())] {
			p.sts = append(p.sts, &reasonerv1.Statement{Axiom: &reasonerv1.Statement_Declare{
				Declare: &reasonerv1.Term{Name: t.GetName(), Kind: t.GetKind()}}})
		}
	}
}

// named is the id of an expression that is just a class the registry has, empty for any other.
func (p *plan) named(e *reasonerv1.ClassExpr) string {
	if id := p.name[classTerm][e.GetNamed()]; p.held[id] {
		return id
	}
	return ""
}

// The relations of an import. The registry holds a relation with one domain and one range, how many values it may have
// and its opposite. A relation without them is known to the reasoner only.

// ends are the domain and range a document gives a relation, as ids, single says that the relation leads to one
// value at most.
type ends struct {
	domain, rng string
	single      bool
	opposite    string
}

// datatypeOf gives the registry's datatype for one of XSD or RDF, by the last part of its IRI. Any literal at
// all is text.
var datatypeOf = map[string]string{"string": "string", "normalizedString": "string", "token": "string",
	"anyURI": "string", "language": "string", "integer": "integer", "int": "integer", "long": "integer",
	"short": "integer", "byte": "integer", "nonNegativeInteger": "integer", "positiveInteger": "integer",
	"unsignedInt": "integer", "unsignedLong": "integer", "decimal": "number", "double": "number", "float": "number",
	"date": "date", "dateTime": "date", "boolean": "boolean", "Literal": "string", "PlainLiteral": "string",
	"langString": "string", "money": "money", Enum: "enum"}

// addRelations gives the registry the new relations it can hold.
func (p *plan) addRelations(relations []*OWLTerm) {
	found := p.ends()
	added := map[string]*registryv1.AddProperty{}
	for _, t := range relations {
		e := found[t.IRI]
		if e == nil {
			e = &ends{}
		}
		if t.Kind == dataTerm && len(t.Datatypes) == 1 {
			e.rng = datatypeOf[LocalName(t.Datatypes[0])]
		}
		switch id := p.relation(t, e); {
		case id != "":
			p.matched(t, id)
			p.counts(t, id, e)
		case e.domain != "" && e.rng != "":
			added[t.IRI] = p.addRelation(t, e)
		default:
			p.termOnly(t)
			if len(t.Datatypes) > 0 && t.Datatypes[0] != rdf.RDFS+"Literal" {
				p.skip(titled(t)+" holds "+LocalName(t.Datatypes[0]),
					"only the ontology keeps datatypes, and it needs a domain and one datatype it knows")
			}
		}
	}
	p.dropFunctional()
	p.opposites(added, found)
	p.keys()
}

// relation finds the relation a document means: by its id, or by its label among those of the same kind. In the
// registry several relations may share a label, so the domain has to agree when the document gives one.
func (p *plan) relation(t *OWLTerm, e *ends) string {
	if id := p.newID(t, "prp"); p.held[id] {
		return id
	}
	kind, key := registryKind(t.Kind), labelKey(relationTerm, titled(t))
	var ids []string
	for _, q := range p.v.onto.GetProperties() {
		if q.GetKind() == kind && labelKey(relationTerm, q.GetLabel()) == key && !p.claimed[q.GetId()] &&
			!p.owned[q.GetId()] &&
			(e.domain == "" || e.domain == q.GetDomain()) {
			ids = append(ids, q.GetId())
		}
	}
	if len(ids) == 1 {
		return ids[0]
	}
	return p.byLabel(t)
}

// registryKind is the registry's word for a kind of relation.
func registryKind(k reasonerv1.TermKind) registryv1.PropertyKind {
	if k == dataTerm {
		return registryv1.PropertyKind_PROPERTY_KIND_DATA
	}
	return registryv1.PropertyKind_PROPERTY_KIND_OBJECT
}

// skip lists an axiom that is left out.
func (p *plan) skip(text, reason string) {
	p.skipped = append(p.skipped, &reasonerv1.SkippedAxiom{Text: text, Reason: reason})
}

// ends reads what the document says about the ends of its relations. The first named domain and range count.
func (p *plan) ends() map[string]*ends {
	out := map[string]*ends{}
	of := func(iri string) *ends {
		if out[iri] == nil {
			out[iri] = &ends{}
		}
		return out[iri]
	}
	for _, st := range p.sts {
		switch a := st.GetAxiom().(type) {
		case *reasonerv1.Statement_Domain:
			if e := of(a.Domain.GetProperty()); e.domain == "" {
				e.domain = p.named(a.Domain.GetDomain())
			}
		case *reasonerv1.Statement_Range:
			if e := of(a.Range.GetProperty()); e.rng == "" {
				e.rng = p.named(a.Range.GetRange())
			}
		case *reasonerv1.Statement_Characteristic:
			if a.Characteristic.GetCharacteristic() == reasonerv1.Characteristic_CHARACTERISTIC_FUNCTIONAL {
				of(a.Characteristic.GetProperty()).single = true
			}
		case *reasonerv1.Statement_InverseOf:
			of(a.InverseOf.GetProperty()).opposite = a.InverseOf.GetInverse()
		}
	}
	return out
}

// addRelation adds one relation to the plan's ops and to the ontology as it will be.
func (p *plan) addRelation(t *OWLTerm, e *ends) *registryv1.AddProperty {
	label := titled(t)
	for _, q := range append(p.v.onto.GetProperties(), p.added.GetProperties()...) {
		if q.GetDomain() == e.domain && labelKey(relationTerm, q.GetLabel()) == labelKey(relationTerm, label) {
			label = p.free(t)
			break
		}
	}
	id, many := p.newID(t, "prp"), registryv1.Cardinality_CARDINALITY_MANY
	p.settle(t, id, label, reasonerv1.ImportOutcome_IMPORT_OUTCOME_ADDED)
	if e.single {
		many = registryv1.Cardinality_CARDINALITY_ONE
		p.functional[t.IRI] = true
	}
	add := &registryv1.AddProperty{Id: id, Kind: registryKind(t.Kind), Label: label, Domain: e.domain, Range: e.rng,
		Definition: t.Definition, Aliases: t.Aliases, Cardinality: many, EnumValues: t.Values}
	p.ops = append(p.ops, &registryv1.Op{Op: &registryv1.Op_AddProperty{AddProperty: add}})
	p.added.Properties = append(p.added.Properties, &registryv1.PropertyDef{Id: id, Kind: add.GetKind(), Label: label,
		Domain: e.domain, Range: e.rng})
	return add
}

// opposites fills in the opposite of new relations when both are new.
func (p *plan) opposites(added map[string]*registryv1.AddProperty, found map[string]*ends) {
	defs := map[string]*registryv1.PropertyDef{}
	for _, d := range p.added.GetProperties() {
		defs[d.GetId()] = d
	}
	for iri, a := range added {
		if e := found[iri]; e != nil && added[e.opposite] != nil {
			a.Inverse = added[e.opposite].GetId()
			defs[a.GetId()].Inverse = a.GetInverse()
		}
	}
}

// counts lists what a document says about how many values a relation of the registry has: the registry keeps that,
// and an import does not change what is there.
func (p *plan) counts(t *OWLTerm, id string, e *ends) {
	if !e.single || !p.held[id] {
		return
	}
	p.functional[t.IRI] = true
	for _, q := range p.v.onto.GetProperties() {
		if q.GetId() == id && q.GetCardinality() == registryv1.Cardinality_CARDINALITY_ONE {
			return
		}
	}
	p.skip(titled(t)+" has one value at most", "the ontology says how many values its relations have, change it there")
}

// keys gives the registry the keys it can hold: one data property it has. As a statement such a key would make two
// entities one wherever a source has a wrong value. A class that was there before keeps the key it has.
func (p *plan) keys() {
	p.sts = slices.DeleteFunc(p.sts, func(st *reasonerv1.Statement) bool {
		k := st.GetHasKey()
		if len(k.GetProperties()) != 1 {
			return false
		}
		id, key := p.name[classTerm][k.GetClass()], p.name[relationTerm][k.GetProperties()[0]]
		if !p.held[id] || !p.isData(key) {
			return false
		}
		p.key(id, key)
		return true
	})
}

// key sets the key of a new class, and lists one that differs from what a class of the registry has.
func (p *plan) key(id, key string) {
	i := slices.IndexFunc(p.v.onto.GetClasses(), func(c *registryv1.ClassDef) bool { return c.GetId() == id })
	switch {
	case i < 0:
		p.ops = append(p.ops, &registryv1.Op{Op: &registryv1.Op_SetKey{
			SetKey: &registryv1.SetKey{Target: id, Property: key}}})
	case p.v.onto.GetClasses()[i].GetKey() != key:
		p.skip(fmt.Sprintf("%s has the key %s", p.names.labels[classTerm][id], p.names.labels[relationTerm][key]),
			"the ontology says what the key of its classes is, change it there")
	}
}

// isData tells whether an id is of a data property the registry has or gets.
func (p *plan) isData(id string) bool {
	for _, q := range slices.Concat(p.v.onto.GetProperties(), p.added.GetProperties()) {
		if q.GetId() == id {
			return q.GetKind() == registryv1.PropertyKind_PROPERTY_KIND_DATA
		}
	}
	return false
}

// dropFunctional removes the statements that a relation of the registry leads to one thing at most, which as a rule
// would make two entities one wherever extraction found a value too many.
func (p *plan) dropFunctional() {
	p.sts = slices.DeleteFunc(p.sts, func(st *reasonerv1.Statement) bool {
		c := st.GetCharacteristic()
		return p.functional[c.GetProperty()] &&
			c.GetCharacteristic() == reasonerv1.Characteristic_CHARACTERISTIC_FUNCTIONAL
	})
}

// The ReasonerService handler: questions. Each one opens a view of the scope at the asked point, finds what the names
// stand for and asks the engine. No model is called.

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

// viewOf opens the view of a request.
func (s *Service) viewOf(ctx context.Context, m *commonv1.Scope, at *commonv1.TimePoint) (_ *view, err error) {
	ctx, done := telemetry.Work(ctx, "reasoner", "open")
	defer func() { done(err) }()
	sc, err := rpc.ScopeOf(ctx, m)
	if err != nil {
		return nil, err
	}
	return s.open(ctx, sc, at)
}

// invalid makes every error of a request that has no kind one of what the caller has to change.
func invalid(err error) error { return fault.As(fault.ErrInvalid, err) }

// asked is a question ready for the engine.
type asked struct {
	v    *view
	b    *Base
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
		return nil, fault.Invalid("a statement is needed")
	}
	sts, _, err := v.resolve(ctx, st)
	if err != nil {
		return nil, invalid(err)
	}
	b, err := v.base()
	if err != nil {
		return nil, invalid(err)
	}
	return &asked{v: v, b: b, st: sts[0], text: v.names.say(StatementWords(sts[0]))}, nil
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
func (v *view) proof(p *Proof) *reasonerv1.Proof {
	left := maxProofSteps
	return v.proofPart(p, &left)
}

// proofPart writes a proof while steps are left.
func (v *view) proofPart(p *Proof, left *int) *reasonerv1.Proof {
	*left--
	out := &reasonerv1.Proof{Conclusion: v.names.say(p.Conclusion), Rule: p.Rule, Reason: ReasonOf(p.Rule)}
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
func (v *view) because(p *Proof) []*reasonerv1.Statement {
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
	c := proto.CloneOf(st)
	c.Text = v.names.say(StatementWords(st))
	return c
}

// Ask says whether a statement follows.
func (s *Service) Ask(ctx context.Context, r *connect.Request[reasonerv1.AskRequest]) (
	*connect.Response[reasonerv1.Answer], error) {
	q, err := s.prepare(ctx, r.Msg.GetScope(), r.Msg.GetAt(), r.Msg.GetStatement())
	if err != nil {
		return nil, err
	}
	return rpc.Reply(q.answer())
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
	return rpc.Reply(q.answer())
}

// isA states that something is a member of a class, or every member of it when it is a class itself.
func (v *view) isA(ctx context.Context, sub, sup string) (*reasonerv1.Statement, error) {
	kind, id, err := v.term(ctx, anyTerm, strings.TrimSpace(sub))
	if err != nil {
		return nil, invalid(err)
	}
	if kind == nodeTerm {
		return Typed(id, Named(sup)), nil
	}
	return SubClass(Named(id), Named(sup)), nil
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
	if p != nil && out.GetTruth() == reasonerv1.Truth_TRUTH_UNKNOWN && RelationOf(p) == PartOf {
		q.st = SubClass(Named(p.GetWhole()), SomeExpr(HasPart, Named(p.GetPart())))
		q.text = v.names.say(StatementWords(q.st))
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
		return nil, fault.NotFound("%s", r.Msg.GetName()+" is not known")
	}
	b, err := v.base()
	if err != nil {
		return nil, invalid(err)
	}
	var facts []Fact
	for f := range b.Model.Facts() {
		if f.Subject == id && (kind == classTerm) == (f.Relation == IsA || f.Every) {
			facts = append(facts, f)
		}
	}
	Sort(facts)
	return connect.NewResponse(&reasonerv1.DescribeResponse{Name: id, Kind: kind,
		Label: v.names.labels[kind][id], Entailments: v.entailments(facts)}), nil
}

// entailments writes facts as messages.
func (v *view) entailments(facts []Fact) []*reasonerv1.Entailment {
	out := make([]*reasonerv1.Entailment, len(facts))
	for i, f := range facts {
		out[i] = &reasonerv1.Entailment{Subject: f.Subject, Relation: f.Relation, Object: f.Object,
			Text: v.names.say(FactWords(f))}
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
func (v *view) contradictions(cs []Conflict) []*reasonerv1.Contradiction {
	out := make([]*reasonerv1.Contradiction, len(cs))
	for i, c := range cs {
		out[i] = &reasonerv1.Contradiction{Subject: c.Subject, Text: v.names.say(c.Proof.Conclusion),
			Proof: v.proof(c.Proof), Because: v.because(c.Proof)}
	}
	return out
}

// The agent tools of the reasoner, for MCP and AskService: questions with proofs, reasons, repairs and the SHACL check.
// They only read. Names, descriptions and input schemas are in tools.json.

//go:embed tools.json
var toolsJSON []byte

var _ tool.Set = Toolset{}

// Toolset offers the reasoner's questions to agents.
type Toolset struct{ S *Service }

// toolArgs are the arguments of every tool here. Each tool reads its own.
type toolArgs struct {
	Thing, Kind, Part, Whole, Relation, Subject, Object, Name, Shapes string
	Names                                                             []string
	Limit                                                             int32
	ValidAt                                                           string `json:"valid_at"`
	TxAt                                                              string `json:"tx_at"`
}

// Tools lists the tools.
func (Toolset) Tools() []tool.Tool {
	return tool.Parse(toolsJSON)
}

// Call runs one tool. A question that cannot be answered as asked is answered with its error.
func (t Toolset) Call(ctx context.Context, name string, raw []byte) (any, error) {
	run, ok := map[string]func(context.Context, *view, toolArgs) (map[string]any, error){"is_a": t.isA,
		"is_part_of": t.isPartOf, "why": t.why, "why_not": t.whyNot, "describe_term": t.describe,
		"check_data": t.check}[name]
	if !ok {
		return nil, tool.Unknown(name)
	}
	var in toolArgs
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &in); err != nil {
			return map[string]any{"error": "the arguments do not fit the tool: " + err.Error()}, nil
		}
	}
	return tool.Answer(t.run(ctx, in, run))
}

// run opens the view of a call and runs its tool.
func (t Toolset) run(ctx context.Context, in toolArgs,
	run func(context.Context, *view, toolArgs) (map[string]any, error)) (map[string]any, error) {
	at, err := in.at()
	if err != nil {
		return nil, invalid(err)
	}
	v, err := t.S.open(ctx, scope.Of(ctx), at)
	if err != nil {
		return nil, err
	}
	out, err := run(ctx, v, in)
	return out, invalid(err)
}

// at is the point in time a call asks about, nil for now.
func (in toolArgs) at() (*commonv1.TimePoint, error) {
	return PointOf(in.ValidAt, in.TxAt)
}

// PointOf reads a point in time from its two days or instants, nil when both are empty, which is now.
func PointOf(validAt, txAt string) (*commonv1.TimePoint, error) {
	valid, err := timeOf(validAt)
	if err != nil {
		return nil, err
	}
	known, err := timeOf(txAt)
	if err != nil || valid == nil && known == nil {
		return nil, err
	}
	return &commonv1.TimePoint{ValidAt: valid, KnownAt: known}, nil
}

// timeOf reads a day or an instant.
func timeOf(s string) (*timestamppb.Timestamp, error) {
	n, err := bitemporal.NormTime(s)
	if err != nil || n == "" {
		return nil, err
	}
	for _, layout := range []string{time.RFC3339Nano, time.DateOnly} {
		if at, err := time.Parse(layout, n); err == nil {
			return timestamppb.New(at), nil
		}
	}
	return nil, fmt.Errorf("%s is not a day or an instant", s)
}

// known refuses names that nothing has: an agent that misspells a name should not read "unknown" as the answer.
func (v *view) known(ctx context.Context, names ...string) error {
	for _, n := range names {
		n = strings.TrimSpace(n)
		if n == "" {
			return errors.New("a name is empty")
		}
		kind, id, err := v.term(ctx, anyTerm, n)
		if err != nil {
			return err
		}
		if !v.names.known(kind, id) {
			return fmt.Errorf("nothing is called %q", n)
		}
	}
	return nil
}

// question is the statement "subject relation object" of a call.
func (v *view) question(ctx context.Context, in toolArgs) (*reasonerv1.Statement, error) {
	if err := v.known(ctx, in.Subject, in.Object); err != nil {
		return nil, err
	}
	relation := strings.TrimSpace(in.Relation)
	if key := spoken(relation); key == "" || key == "is a" {
		return v.isA(ctx, in.Subject, in.Object)
	}
	if err := v.relation(relation); err != nil {
		return nil, err
	}
	return partOf(in.Subject, in.Object, relation), nil
}

// relation refuses a relation nobody knows. No relation is fine.
func (v *view) relation(name string) error {
	if name == "" {
		return nil
	}
	id, err := v.names.find(relationTerm, name)
	if err == nil && id == "" {
		err = fmt.Errorf("no relation is called %q", name)
	}
	return err
}

// partOf states that something is part of something, by one relation or any.
func partOf(part, whole, relation string) *reasonerv1.Statement {
	return &reasonerv1.Statement{Axiom: &reasonerv1.Statement_PartOf{PartOf: &reasonerv1.PartOf{Part: part,
		Whole: whole, Relation: relation}}}
}

// isA answers is_a.
func (t Toolset) isA(ctx context.Context, v *view, in toolArgs) (map[string]any, error) {
	if err := v.known(ctx, in.Thing, in.Kind); err != nil {
		return nil, err
	}
	r, err := t.S.IsA(ctx, connect.NewRequest(&reasonerv1.IsARequest{Scope: v.scope(), Sub: in.Thing, Sup: in.Kind,
		At: v.at}))
	if err != nil {
		return nil, err
	}
	return answerOf(r.Msg), nil
}

// isPartOf answers is_part_of.
func (t Toolset) isPartOf(ctx context.Context, v *view, in toolArgs) (map[string]any, error) {
	if err := errors.Join(v.known(ctx, in.Part, in.Whole), v.relation(in.Relation)); err != nil {
		return nil, err
	}
	r, err := t.S.IsPartOf(ctx, connect.NewRequest(&reasonerv1.IsPartOfRequest{Scope: v.scope(), Part: in.Part,
		Whole: in.Whole, Relation: in.Relation, At: v.at}))
	if err != nil {
		return nil, err
	}
	out := answerOf(r.Msg)
	out["reading"] = r.Msg.GetReading()
	return out, nil
}

// why answers why.
func (t Toolset) why(ctx context.Context, v *view, in toolArgs) (map[string]any, error) {
	st, err := v.question(ctx, in)
	if err != nil {
		return nil, err
	}
	r, err := t.S.Explain(ctx, connect.NewRequest(&reasonerv1.ExplainRequest{Scope: v.scope(), Statement: st,
		Limit: in.Limit, At: v.at}))
	if err != nil {
		return nil, err
	}
	reasons := []any{}
	for _, x := range r.Msg.GetReasons() {
		reasons = append(reasons, statementsOf(x.GetStatements()))
	}
	return map[string]any{"truth": truthWord(r.Msg.GetTruth()), "reasons": reasons,
		"complete": r.Msg.GetComplete()}, nil
}

// whyNot answers why_not.
func (t Toolset) whyNot(ctx context.Context, v *view, in toolArgs) (map[string]any, error) {
	st, err := v.question(ctx, in)
	if err != nil {
		return nil, err
	}
	r, err := t.S.WhyNot(ctx, connect.NewRequest(&reasonerv1.WhyNotRequest{Scope: v.scope(), Statement: st,
		Limit: in.Limit, At: v.at}))
	if err != nil {
		return nil, err
	}
	would := []any{}
	for _, x := range r.Msg.GetRepairs() {
		would = append(would, map[string]any{"statement": x.GetAdd().GetText(), "side_effects": x.GetSideEffects()})
	}
	out := map[string]any{"truth": truthWord(r.Msg.GetTruth()), "would_follow_with": would}
	if b := r.Msg.GetBlocker(); b != nil {
		out["ruled_out_by"] = proofLines(nil, b, 0)
	}
	return out, nil
}

// describe answers describe_term.
func (t Toolset) describe(ctx context.Context, v *view, in toolArgs) (map[string]any, error) {
	if err := v.known(ctx, in.Name); err != nil {
		return nil, err
	}
	r, err := t.S.Describe(ctx, connect.NewRequest(&reasonerv1.DescribeRequest{Scope: v.scope(), Name: in.Name,
		At: v.at}))
	if err != nil {
		return nil, err
	}
	follows := []any{}
	for _, e := range r.Msg.GetEntailments() {
		follows = append(follows, map[string]any{"text": e.GetText(), "relation": e.GetRelation(),
			"object": e.GetObject()})
	}
	kind := strings.ToLower(strings.TrimPrefix(r.Msg.GetKind().String(), "TERM_KIND_"))
	return map[string]any{"id": r.Msg.GetName(), "label": r.Msg.GetLabel(), "kind": kind, "follows": follows}, nil
}

// check answers check_data.
func (t Toolset) check(ctx context.Context, v *view, in toolArgs) (map[string]any, error) {
	limit := in.Limit
	if limit <= 0 {
		limit = 50
	}
	r, err := t.S.Validate(ctx, connect.NewRequest(&reasonerv1.ValidateRequest{Scope: v.scope(), Shapes: in.Shapes,
		Names: in.Names, Limit: limit, At: v.at}))
	if err != nil {
		return nil, err
	}
	results := []any{}
	for _, x := range r.Msg.GetResults() {
		results = append(results, map[string]any{"entity": x.GetFocus(), "text": x.GetText(),
			"severity": x.GetSeverity(), "only_after_reasoning": x.GetAfterReasoning()})
	}
	return map[string]any{"conforms": r.Msg.GetConforms(), "total": r.Msg.GetTotal(), "results": results}, nil
}

// answerOf shapes an answer: the verdict, the proof as indented lines and the statements it rests on.
func answerOf(a *reasonerv1.Answer) map[string]any {
	out := map[string]any{"truth": truthWord(a.GetTruth()), "answer": a.GetText(),
		"because": statementsOf(a.GetBecause())}
	if a.GetProof() != nil {
		out["proof"] = proofLines(nil, a.GetProof(), 0)
	}
	if a.GetContradictory() {
		out["warning"] = "the statements contradict each other somewhere, so read this with care"
	}
	return out
}

// truthWord is a truth in one word.
func truthWord(t reasonerv1.Truth) string {
	return strings.ToLower(strings.TrimPrefix(t.String(), "TRUTH_"))
}

// statementsOf lists statements by id and words.
func statementsOf(sts []*reasonerv1.Statement) []any {
	out := make([]any, len(sts))
	for i, st := range sts {
		out[i] = map[string]any{"id": st.GetId(), "text": st.GetText()}
	}
	return out
}

// proofLines writes a proof as lines, each premise further in than its conclusion.
func proofLines(out []string, p *reasonerv1.Proof, depth int) []string {
	line := strings.Repeat("  ", depth) + p.GetConclusion()
	if p.GetReason() != "" {
		line += " (" + p.GetReason() + ")"
	}
	out = append(out, line)
	for _, q := range p.GetPremises() {
		out = proofLines(out, q, depth+1)
	}
	return out
}

// Validating: the instance data of a scope, with everything that follows from it, against SHACL shapes. The data and
// the ontology's shapes come from the registry's exports. Domains and ranges of the ontology are not used to derive
// types here, because an entity would then get the very class the shapes ask it to have.

const (
	maxTriples = 200_000
	maxShapes  = 1 << 20
	maxResults = 1000
	rdfType    = rdf.RDF + "type"
	rdfsLabel  = rdf.RDFS + "label"
)

// shapePrefixes are known in the caller's shapes without declaring them. They stay on one line, so that the lines in
// messages are the caller's.
const shapePrefixes = "@prefix sh: <" + rdf.SH + "> . @prefix ont: <" + rdf.ONT + "> . @prefix id: <" + rdf.RES +
	"> . @prefix xsd: <" + rdf.XSD + "> . @prefix rdf: <" + rdf.RDF + "> . @prefix rdfs: <" + rdf.RDFS +
	"> . @prefix owl: <" + rdf.OWL + "> . "

// Validate checks the instance data against the ontology's shapes and the caller's own.
func (s *Service) Validate(ctx context.Context, r *connect.Request[reasonerv1.ValidateRequest]) (
	*connect.Response[reasonerv1.ValidateResponse], error) {
	v, err := s.viewOf(ctx, r.Msg.GetScope(), r.Msg.GetAt())
	if err != nil {
		return nil, err
	}
	stated, err := v.export(ctx, "instances")
	if err != nil {
		return nil, err
	}
	if stated.Len() > maxTriples {
		return nil, fault.TooLarge("the namespace has %d triples, and at most %d can be validated at once",
			stated.Len(),
			maxTriples)
	}
	v.meet(stated)
	c := &checking{v: v, m: r.Msg, stated: stated}
	return rpc.Reply(c.run(ctx))
}

// export reads one of the registry's exports as a graph.
func (v *view) export(ctx context.Context, format string) (*rdf.Graph, error) {
	plain := false
	r, err := v.s.Registry.Export(ctx, connect.NewRequest(&registryv1.ExportRequest{Scope: v.scope(), At: v.at,
		Format: format, Mappings: "none", Review: &plain}))
	if err != nil {
		return nil, err
	}
	return rdf.ReadTurtle(string(r.Msg.GetBody()), "")
}

// checking is one validation: the view, the request, the data as stated and the data with what follows.
type checking struct {
	v             *view
	m             *reasonerv1.ValidateRequest
	stated        *rdf.Graph
	full          *rdf.Graph
	contradictory bool
}

// meet makes the entities of the data known by name.
func (v *view) meet(data *rdf.Graph) {
	for _, t := range data.Triples() {
		if id, ok := strings.CutPrefix(t.S.Value, rdf.RES); ok && t.P.Value == rdfsLabel {
			v.names.add(nodeTerm, id, t.O.Value)
		}
	}
}

// run validates and writes the answer.
func (c *checking) run(ctx context.Context) (_ *reasonerv1.ValidateResponse, err error) {
	ctx, done := telemetry.Work(ctx, "reasoner", "validate")
	defer func() { done(err) }()
	shapes, err := c.shapes(ctx)
	if err != nil {
		return nil, invalid(err)
	}
	only, err := c.only()
	if err != nil {
		return nil, invalid(err)
	}
	c.full = c.stated
	if !c.m.GetStatedOnly() {
		if err := c.reason(); err != nil {
			return nil, invalid(err)
		}
	}
	rep, err := rdf.ValidateShapes(ctx, c.full, shapes, only)
	if err != nil {
		return nil, invalid(err)
	}
	before := map[string]bool{}
	if !c.m.GetStatedOnly() && !rep.Conforms() {
		old, err := rdf.ValidateShapes(ctx, c.stated, shapes, only)
		if err != nil {
			return nil, invalid(err)
		}
		for _, r := range old.Results {
			before[faultOf(r)] = true
		}
	}
	out := &reasonerv1.ValidateResponse{Conforms: rep.Conforms(), Total: int32(len(rep.Results)),
		Shapes: int32(shapes.Len()), Checked: int32(rep.Focused), Inferred: int32(c.full.Len() - c.stated.Len()),
		Contradictory: c.contradictory}
	limit := min(limitOf(c.m.GetLimit(), 200), maxResults)
	for _, r := range rep.Results[:min(limit, len(rep.Results))] {
		w := c.result(r)
		w.AfterReasoning = !c.m.GetStatedOnly() && !before[faultOf(r)]
		out.Results = append(out.Results, w)
	}
	return out, nil
}

// faultOf says what a result is about, to find the same one in another report.
func faultOf(r rdf.ShapeResult) string {
	value := ""
	if r.Value != nil {
		value = fmt.Sprint(*r.Value)
	}
	return strings.Join([]string{r.Focus.Value, r.Path.String(), value, r.Component, r.Shape.Value}, "\x00")
}

// shapes reads the shapes to check: the ontology's, unless they are left out, and the caller's.
func (c *checking) shapes(ctx context.Context) (*rdf.Shapes, error) {
	g := rdf.NewGraph()
	if !c.m.GetOwnShapesOnly() {
		var err error
		if g, err = c.v.export(ctx, "shacl"); err != nil {
			return nil, err
		}
	}
	if text := c.m.GetShapes(); text != "" {
		if len(text) > maxShapes {
			return nil, fmt.Errorf("the shapes are longer than %d bytes", maxShapes)
		}
		own, err := rdf.ReadTurtle(shapePrefixes+text, "")
		if err != nil {
			return nil, fmt.Errorf("the shapes cannot be read: %w", err)
		}
		if err := c.adopt(g, own); err != nil {
			return nil, err
		}
	}
	return rdf.ParseShapes(g)
}

// classPlaces and relationPlaces are the predicates whose objects are classes, and those whose objects are relations or
// paths of relations.
var (
	classPlaces = map[string]bool{rdf.SH + "class": true, rdf.SH + "targetClass": true, rdfType: true,
		rdf.RDFS + "subClassOf": true}
	relationPlaces = map[string]bool{rdf.SH + "path": true, rdf.SH + "inversePath": true,
		rdf.SH + "alternativePath": true, rdf.SH + "zeroOrMorePath": true, rdf.SH + "oneOrMorePath": true,
		rdf.SH + "zeroOrOnePath": true, rdf.SH + "equals": true, rdf.SH + "disjoint": true, rdf.SH + "lessThan": true,
		rdf.SH + "lessThanOrEquals": true, rdf.SH + "ignoredProperties": true, rdf.SH + "targetSubjectsOf": true,
		rdf.SH + "targetObjectsOf": true}
)

// relationLists finds the blank nodes of the lists whose members are relations or paths.
func relationLists(g *rdf.Graph) map[rdf.Term]bool {
	out := map[rdf.Term]bool{}
	var walk func(n rdf.Term)
	walk = func(n rdf.Term) {
		if n.Kind != rdf.BNode || out[n] {
			return
		}
		out[n] = true
		for _, t := range g.About(n) {
			walk(t.O)
		}
	}
	for _, t := range g.Triples() {
		if relationPlaces[t.P.Value] {
			walk(t.O)
		}
	}
	return out
}

// adopt adds the caller's shapes to the others, with every name replaced by the id it stands for. Blank nodes get
// names of their own.
func (c *checking) adopt(g, own *rdf.Graph) error {
	blank, lists := map[rdf.Term]rdf.Term{}, relationLists(own)
	resolve := func(t rdf.Term, kinds ...reasonerv1.TermKind) (rdf.Term, error) {
		if t.Kind == rdf.BNode {
			if _, ok := blank[t]; !ok {
				blank[t] = g.NewBNode()
			}
			return blank[t], nil
		}
		if t.Kind == rdf.Literal || len(own.About(t)) > 0 {
			return t, nil
		}
		return c.known(t, kinds)
	}
	for _, t := range own.Triples() {
		s, err := resolve(t.S)
		if err != nil {
			return err
		}
		kinds := []reasonerv1.TermKind{classTerm, relationTerm}
		switch {
		case classPlaces[t.P.Value]:
			kinds = kinds[:1]
		case relationPlaces[t.P.Value] || lists[t.S] && t.P.Value == rdf.RDF+"first":
			kinds = kinds[1:]
		}
		o, err := resolve(t.O, kinds...)
		if err != nil {
			return err
		}
		g.Add(s, t.P, o)
	}
	return nil
}

// known finds the element or entity an IRI of this scope names, other IRIs stay as they are. kinds are the kinds of
// element that its place in the shapes allows.
func (c *checking) known(t rdf.Term, kinds []reasonerv1.TermKind) (rdf.Term, error) {
	if name, ok := strings.CutPrefix(t.Value, rdf.RES); ok {
		id, err := c.v.names.find(nodeTerm, name)
		if err == nil && id == "" {
			err = fmt.Errorf("%w: nothing is called %q", errName, name)
		}
		return rdf.I(rdf.RES + id), err
	}
	name, ok := strings.CutPrefix(t.Value, rdf.ONT)
	if !ok {
		return t, nil
	}
	id, err := c.element(c.v.names.element(name, kinds...), kinds)
	return rdf.I(rdf.ONT + id), err
}

// element finds the class or relation of a name. An id wins over a label, and a label that a class and a relation share
// is an error where both could be meant.
func (c *checking) element(name string, kinds []reasonerv1.TermKind) (string, error) {
	for _, k := range kinds {
		if c.v.names.known(k, name) {
			return name, nil
		}
	}
	var ids []string
	for _, k := range kinds {
		id, err := c.v.names.find(k, name)
		if err != nil {
			return "", err
		}
		if id != "" {
			ids = append(ids, id)
		}
	}
	switch {
	case len(ids) == 1:
		return ids[0], nil
	case len(ids) > 1:
		return "", fmt.Errorf("%w: %q is the class %s and the relation %s, use the id", errName, name, ids[0], ids[1])
	case len(kinds) > 1:
		return "", fmt.Errorf("%w: nothing is called %q", errName, name)
	}
	among := map[reasonerv1.TermKind]string{classTerm: "classes", relationTerm: "relations"}[kinds[0]]
	return "", fmt.Errorf("%w: nothing is called %q among the %s", errName, name, among)
}

// only is the filter for the entities the request names, nil when it names none.
func (c *checking) only() (func(rdf.Term) bool, error) {
	if len(c.m.GetNames()) == 0 {
		return nil, nil
	}
	keep := map[rdf.Term]bool{}
	for _, n := range c.m.GetNames() {
		id, err := c.v.names.find(nodeTerm, n)
		if err != nil {
			return nil, err
		}
		if id == "" {
			return nil, fmt.Errorf("%w: no entity is called %q", errName, n)
		}
		keep[rdf.I(rdf.RES+id)] = true
	}
	return func(t rdf.Term) bool { return keep[t] }, nil
}

// reason adds what follows to the data.
func (c *checking) reason() error {
	sts := make([]*reasonerv1.Statement, 0, len(c.v.sts)+c.stated.Len())
	for _, st := range c.v.sts {
		read := strings.HasPrefix(st.GetId(), "registry:")
		if read && (st.GetDomain() != nil || st.GetRange() != nil) {
			continue
		}
		sts = append(sts, st)
	}
	w := &written{terms: map[string]rdf.Term{}, value: map[string]string{}, own: map[[2]string]rdf.Term{},
		said: map[[3]string]bool{}}
	for _, t := range c.stated.Triples() {
		if st := w.statementOf(t); st != nil {
			sts = append(sts, st)
		}
	}
	for _, st := range c.v.sts {
		if p := st.GetPropertyAssertion(); p.GetLiteral() != nil {
			w.literal(p.GetLiteral(), literalTerm(p.GetLiteral()))
		}
	}
	m, err := BuildModel(sts)
	if err != nil {
		return err
	}
	c.contradictory = !m.Consistent()
	c.full = rdf.NewGraph()
	for _, t := range c.stated.Triples() {
		c.full.Add(t.S, t.P, t.O)
	}
	for f := range m.Facts() {
		w.addFact(c.full, f)
	}
	return nil
}

// written remembers how the data writes what the engine only knows by name: the terms that are no entities, and for the
// literals, by subject and value, how a subject writes a value and which of its links to values are stated.
type written struct {
	terms map[string]rdf.Term
	value map[string]string
	own   map[[2]string]rdf.Term
	said  map[[3]string]bool
}

// literal remembers a literal's term and value and returns the value.
func (w *written) literal(l *reasonerv1.Literal, t rdf.Term) string {
	name, value := LiteralKey(l), ValueKey(l)
	if _, ok := w.terms[name]; !ok {
		w.terms[name], w.value[name] = t, value
	}
	return value
}

// name is what the engine calls a node: the id of an entity, else a name that no id is.
func (w *written) name(t rdf.Term) string {
	if id, ok := strings.CutPrefix(t.Value, rdf.RES); ok && t.Kind == rdf.IRI {
		return id
	}
	name := "<" + t.Value + ">"
	if t.Kind == rdf.BNode {
		name = "_:" + name
	}
	w.terms[name] = t
	return name
}

// term is the term of a name.
func (w *written) term(name string) rdf.Term {
	if t, ok := w.terms[name]; ok {
		return t
	}
	return rdf.I(rdf.RES + name)
}

// statementOf writes a triple of the data as a statement, nil for triples that say nothing about how entities relate.
func (w *written) statementOf(t rdf.Triple) *reasonerv1.Statement {
	s, entity := strings.CutPrefix(t.S.Value, rdf.RES)
	if !entity {
		return nil
	}
	if t.P.Value == rdfType {
		if class, ok := strings.CutPrefix(t.O.Value, rdf.ONT); ok {
			return Typed(s, Named(class))
		}
		return nil
	}
	p, ours := strings.CutPrefix(t.P.Value, rdf.ONT)
	if !ours {
		return nil
	}
	if t.O.Kind != rdf.Literal {
		return Linked(s, p, w.name(t.O))
	}
	l := &reasonerv1.Literal{Lexical: t.O.Value, Datatype: t.O.Datatype, Lang: t.O.Lang}
	if short, ok := strings.CutPrefix(l.GetDatatype(), rdf.XSD); ok {
		l.Datatype = "xsd:" + short
	}
	value := w.literal(l, t.O)
	w.said[[3]string{s, p, value}] = true
	if _, ok := w.own[[2]string{s, value}]; !ok {
		w.own[[2]string{s, value}] = t.O
	}
	return &reasonerv1.Statement{Axiom: &reasonerv1.Statement_PropertyAssertion{
		PropertyAssertion: &reasonerv1.PropertyAssertion{Subject: s, Property: p,
			Object: &reasonerv1.PropertyAssertion_Literal{Literal: l}}}}
}

// literalTerm writes a literal of a statement as a term. Its datatype may be short, as in xsd:date.
func literalTerm(l *reasonerv1.Literal) rdf.Term {
	t := rdf.Term{Kind: rdf.Literal, Value: l.GetLexical(), Lang: l.GetLang(), Datatype: l.GetDatatype()}
	if short, ok := strings.CutPrefix(t.Datatype, "xsd:"); ok {
		t.Datatype = rdf.XSD + short
	}
	if t.Datatype == rdf.XSD+"string" {
		t.Datatype = ""
	}
	return t
}

// addFact adds what follows between named terms to the data.
func (w *written) addFact(g *rdf.Graph, f Fact) {
	switch {
	case f.Relation == IsA:
		g.Add(rdf.I(rdf.ONT+f.Subject), rdf.I(rdf.RDFS+"subClassOf"), rdf.I(rdf.ONT+f.Object))
	case f.Relation == InstanceOf:
		g.Add(w.term(f.Subject), rdf.I(rdfType), rdf.I(rdf.ONT+f.Object))
	case f.Every || f.Relation == SameAs:
	default:
		w.addLink(g, f)
	}
}

// addLink adds a link that follows. A value that the subject has already is not added again in another spelling, and a
// new one is spelled as the subject spells it elsewhere.
func (w *written) addLink(g *rdf.Graph, f Fact) {
	o := w.term(f.Object)
	if value, ok := w.value[f.Object]; ok {
		if w.said[[3]string{f.Subject, f.Relation, value}] {
			return
		}
		if own, ok := w.own[[2]string{f.Subject, value}]; ok {
			o = own
		}
	}
	g.Add(w.term(f.Subject), rdf.I(rdf.ONT+f.Relation), o)
}

// iriRef finds the IRIs in a message.
var iriRef = regexp.MustCompile(`<([^<>]*)>`)

// result writes a result with the names people know.
func (c *checking) result(r rdf.ShapeResult) *reasonerv1.ValidationResult {
	component := strings.TrimSuffix(strings.TrimPrefix(r.Component, rdf.SH), "ConstraintComponent")
	out := &reasonerv1.ValidationResult{Focus: shortTerm(r.Focus), FocusLabel: c.label(r.Focus.Value),
		Path: r.Path.Words(shortTerm), Component: component, Severity: r.Severity}
	if short, ok := strings.CutPrefix(r.Severity, rdf.SH); ok {
		out.Severity = strings.ToLower(short)
	}
	if r.Shape.Kind == rdf.IRI {
		out.Shape = shortTerm(r.Shape)
	}
	said := iriRef.ReplaceAllStringFunc(r.Message, func(m string) string { return c.label(m[1 : len(m)-1]) })
	if r.Path != nil {
		said = r.Path.Words(func(t rdf.Term) string { return c.label(t.Value) }) + ": " + said
	}
	if r.Value != nil {
		out.Value = shortTerm(*r.Value)
		shown := out.Value
		if r.Value.Kind == rdf.Literal {
			shown = strconv.Quote(shown)
		} else {
			shown = c.label(r.Value.Value)
		}
		if *r.Value != r.Focus {
			said += " (" + shown + ")"
		}
	}
	out.Text = out.FocusLabel + ": " + said
	return out
}

// shortTerm writes a term as an id where it has one.
func shortTerm(t rdf.Term) string {
	for _, space := range []string{rdf.RES, rdf.ONT} {
		if id, ok := strings.CutPrefix(t.Value, space); ok && t.Kind == rdf.IRI {
			return id
		}
	}
	return t.Value
}

// label is what people call the term of an IRI.
func (c *checking) label(iri string) string {
	id := shortTerm(rdf.I(iri))
	for _, k := range []reasonerv1.TermKind{classTerm, relationTerm, nodeTerm} {
		if l := c.v.names.labels[k][id]; l != "" {
			return l
		}
	}
	return id
}

// Views: everything known in one scope at one point in time, as statements: the ontology read from the registry, the
// statements added here and, for questions about individuals, the part of the knowledge graph around them.

const (
	graphDepth = 3
	graphLimit = 500
)

// view is what is known in a scope at a point.
type view struct {
	s     *Service
	sc    scope.Scope
	at    *commonv1.TimePoint
	names *names
	onto  *registryv1.Ontology
	sts   []*reasonerv1.Statement
	seen  map[string]bool
}

// open reads the ontology and the added statements of a scope at a point.
func (s *Service) open(ctx context.Context, sc scope.Scope, at *commonv1.TimePoint) (*view, error) {
	o, err := s.ontology(ctx, sc, at)
	if err != nil {
		return nil, err
	}
	added, err := s.Store.At(ctx, sc, at)
	if err != nil {
		return nil, err
	}
	return s.viewFrom(ctx, sc, at, o, added)
}

// ontology reads the ontology of a scope at a point.
func (s *Service) ontology(ctx context.Context, sc scope.Scope, at *commonv1.TimePoint) (*registryv1.Ontology,
	error) {
	r, err := s.Registry.GetOntology(ctx, connect.NewRequest(&registryv1.GetOntologyRequest{Scope: scopeMsg(sc),
		At: at}))
	if err != nil {
		return nil, err
	}
	return r.Msg.GetOntology(), nil
}

// viewFrom makes a view of an ontology and the added statements that hold with it.
func (s *Service) viewFrom(ctx context.Context, sc scope.Scope, at *commonv1.TimePoint, o *registryv1.Ontology,
	added []*reasonerv1.Statement) (*view, error) {
	v := &view{s: s, sc: sc, at: at, names: newNames(o), onto: o, seen: map[string]bool{}}
	v.names.lookup = func(id string) string { return v.nameOf(ctx, id) }
	v.sts = append(Axioms(), ontologyStatements(o)...)
	v.sts = append(v.sts, added...)
	for _, st := range added {
		if err := v.learn(st); err != nil {
			return nil, err
		}
	}
	return v, nil
}

// nameOf is the name of an entity that only an added statement speaks of, so that nothing around it was read. Empty
// when the graph has no such entity.
func (v *view) nameOf(ctx context.Context, id string) string {
	if v.s.Knowledge == nil {
		return ""
	}
	r, err := v.s.Knowledge.GetEntity(ctx, connect.NewRequest(&knowledgev1.GetEntityRequest{Scope: v.scope(), Id: id,
		At: v.at}))
	if err != nil {
		return ""
	}
	return r.Msg.GetEntity().GetName()
}

// learn makes the names of a statement known.
func (v *view) learn(st *reasonerv1.Statement) error {
	return visit(st, func(k reasonerv1.TermKind, name *string) error {
		if k == anyTerm {
			k = classTerm
		}
		v.names.add(k, *name, "")
		return nil
	})
}

// ontologyStatements says an ontology: its classes and properties, the hierarchy, disjointness, domains, ranges and
// opposites. Cardinalities and keys are left to validation, because as axioms they would make two entities one
// wherever extraction found a value too many.
func ontologyStatements(o *registryv1.Ontology) []*reasonerv1.Statement {
	var out []*reasonerv1.Statement
	add := func(id string, st *reasonerv1.Statement) {
		st.Id = "registry:" + id
		out = append(out, st)
	}
	declare := func(id string, k reasonerv1.TermKind) {
		add(id, &reasonerv1.Statement{Axiom: &reasonerv1.Statement_Declare{
			Declare: &reasonerv1.Term{Name: id, Kind: k}}})
	}
	for _, c := range o.GetClasses() {
		declare(c.GetId(), classTerm)
		if c.GetParent() != "" {
			add(c.GetId()+"/parent", SubClass(Named(c.GetId()), Named(c.GetParent())))
		}
		for _, d := range c.GetDisjointWith() {
			add(c.GetId()+"/disjoint/"+d, &reasonerv1.Statement{Axiom: &reasonerv1.Statement_DisjointClasses{
				DisjointClasses: &reasonerv1.ClassList{Items: []*reasonerv1.ClassExpr{Named(c.GetId()),
					Named(d)}}}})
		}
	}
	for _, p := range o.GetProperties() {
		declare(p.GetId(), relationTerm)
		if p.GetDomain() != "" {
			add(p.GetId()+"/domain", &reasonerv1.Statement{Axiom: &reasonerv1.Statement_Domain{
				Domain: &reasonerv1.PropertyDomain{Property: p.GetId(), Domain: Named(p.GetDomain())}}})
		}
		if p.GetKind() != registryv1.PropertyKind_PROPERTY_KIND_OBJECT {
			continue
		}
		if p.GetRange() != "" {
			add(p.GetId()+"/range", &reasonerv1.Statement{Axiom: &reasonerv1.Statement_Range{
				Range: &reasonerv1.PropertyRange{Property: p.GetId(), Range: Named(p.GetRange())}}})
		}
		if p.GetInverse() != "" {
			add(p.GetId()+"/inverse", &reasonerv1.Statement{Axiom: &reasonerv1.Statement_InverseOf{
				InverseOf: &reasonerv1.InverseOf{Property: p.GetId(), Inverse: p.GetInverse()}}})
		}
	}
	return out
}

// term finds the id a caller's name stands for. Individuals are also looked up in the knowledge graph, by id and by
// name, and what the graph knows around them is added to the view.
func (v *view) term(ctx context.Context, k reasonerv1.TermKind, name string) (reasonerv1.TermKind, string, error) {
	id, err := "", error(nil)
	if k == anyTerm {
		k, id, err = v.names.kindOf(name)
	} else {
		id, err = v.names.find(k, name)
	}
	if err != nil || k == classTerm || k == relationTerm {
		return k, cmp.Or(id, name), err
	}
	entity, err := v.around(ctx, cmp.Or(id, name))
	if err != nil {
		return k, "", err
	}
	if entity != "" {
		return nodeTerm, entity, nil
	}
	return k, cmp.Or(id, name), nil
}

// around adds an entity and the facts around it to the view, once, and returns its id. Empty when the graph has no
// such entity. What a source denies, plans or asks for is no link, so only stated facts count.
func (v *view) around(ctx context.Context, name string) (string, error) {
	if v.s.Knowledge == nil {
		return "", nil
	}
	id, err := v.entity(ctx, name)
	if err != nil || id == "" || v.seen["around:"+id] {
		return id, err
	}
	v.seen["around:"+id] = true
	r, err := v.s.Knowledge.Neighbours(ctx, connect.NewRequest(&knowledgev1.NeighboursRequest{Scope: v.scope(),
		EntityId: id, Depth: graphDepth, Limit: graphLimit, At: v.at}))
	if err != nil {
		return "", err
	}
	for _, e := range r.Msg.GetEntities() {
		v.names.add(nodeTerm, e.GetId(), e.GetName(), e.GetAliases()...)
		if e.GetClassIri() != "" {
			v.extra("entity:"+e.GetId(), Typed(e.GetId(), Named(e.GetClassIri())))
		}
	}
	for _, e := range r.Msg.GetEdges() {
		if cmp.Or(e.GetAssertionStatus(), "asserted") != "asserted" {
			continue
		}
		v.extra("fact:"+e.GetFactId(), Linked(e.GetFrom(), e.GetPropertyIri(), e.GetTo()))
	}
	return id, nil
}

// extra adds a statement read from the graph, once.
func (v *view) extra(id string, st *reasonerv1.Statement) {
	if !v.seen[id] {
		v.seen[id] = true
		st.Id = id
		v.sts = append(v.sts, st)
	}
}

// scope is the view's scope as a message.
func (v *view) scope() *commonv1.Scope {
	return scopeMsg(v.sc)
}

// scopeMsg is a scope as a message.
func scopeMsg(sc scope.Scope) *commonv1.Scope {
	return &commonv1.Scope{Tenant: sc.Tenant, Namespace: sc.Namespace}
}

// entity finds an entity by id, or by its exact name or alias when only one has it.
func (v *view) entity(ctx context.Context, name string) (string, error) {
	if v.names.known(nodeTerm, name) && v.seen["entity:"+name] {
		return name, nil
	}
	got, err := v.s.Knowledge.GetEntity(ctx, connect.NewRequest(&knowledgev1.GetEntityRequest{Scope: v.scope(),
		Id: name, At: v.at}))
	if err == nil {
		return got.Msg.GetEntity().GetId(), nil
	}
	if !errors.Is(err, fault.ErrNotFound) {
		return "", err
	}
	list, err := v.s.Knowledge.ListEntities(ctx, connect.NewRequest(&knowledgev1.ListEntitiesRequest{Scope: v.scope(),
		Query: name, At: v.at, Page: &commonv1.PageRequest{Size: 50}}))
	if err != nil {
		return "", err
	}
	var ids []string
	for _, e := range list.Msg.GetEntities() {
		if slices.ContainsFunc(append([]string{e.GetName()}, e.GetAliases()...), func(s string) bool {
			return spoken(s) == spoken(name)
		}) {
			ids = append(ids, e.GetId())
		}
	}
	if len(ids) > 1 {
		return "", errors.Join(errName, errors.New(name+" is the name of "+strings.Join(ids, " and ")+", use the id"))
	}
	return strings.Join(ids, ""), nil
}

// resolve rewrites a statement's names to ids and a part-whole statement about individuals to the links it means.
// Names that are in neither the ontology nor the graph nor an earlier statement are returned.
func (v *view) resolve(ctx context.Context, in *reasonerv1.Statement) ([]*reasonerv1.Statement, []string, error) {
	st := proto.CloneOf(in)
	var fresh []string
	kinds := map[*string]reasonerv1.TermKind{}
	err := visit(st, func(k reasonerv1.TermKind, name *string) error {
		found, id, err := v.term(ctx, k, *name)
		if err != nil {
			return err
		}
		if found == anyTerm {
			found = classTerm
		}
		if !v.names.known(found, id) {
			fresh = append(fresh, id)
			v.names.add(found, id, "")
		}
		*name = id
		kinds[name] = found
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	if p := st.GetPartOf(); p != nil {
		return partStatements(st, kinds[&p.Part], kinds[&p.Whole]), fresh, nil
	}
	return []*reasonerv1.Statement{st}, fresh, nil
}

// partStatements writes "A is part of B" for what A and B are: every member of a class, or one individual.
func partStatements(st *reasonerv1.Statement, part, whole reasonerv1.TermKind) []*reasonerv1.Statement {
	p := st.GetPartOf()
	if part == classTerm && whole == classTerm {
		return []*reasonerv1.Statement{st}
	}
	relation := RelationOf(p)
	target := SomeExpr(relation, Named(p.GetWhole()))
	if whole == nodeTerm {
		target = &reasonerv1.ClassExpr{Expr: &reasonerv1.ClassExpr_HasValue{
			HasValue: &reasonerv1.HasValue{Property: relation, Individual: p.GetWhole()}}}
	}
	switch {
	case part == nodeTerm && whole == nodeTerm:
		st.Axiom = Linked(p.GetPart(), relation, p.GetWhole()).Axiom
	case part == nodeTerm:
		st.Axiom = Typed(p.GetPart(), target).Axiom
	default:
		st.Axiom = SubClass(Named(p.GetPart()), target).Axiom
	}
	out := []*reasonerv1.Statement{st}
	if relation != PartOf {
		kind := KindOf(relation, PartOf)
		kind.Validity, kind.Provenance = st.GetValidity(), st.GetProvenance()
		out = append(out, kind)
	}
	return out
}

// base is the model of the view's statements, from the cache when the same statements were asked about before.
func (v *view) base() (*Base, error) {
	return v.s.cache.base(v.sts)
}

const cachedModels = 64

// cache keeps the models of the last views, by their statements.
type cache struct {
	mu    sync.Mutex
	bases map[[32]byte]*Base
	order [][32]byte
}

// base returns the model of some statements, building it when it is not kept.
func (c *cache) base(sts []*reasonerv1.Statement) (*Base, error) {
	h := sha256.New()
	for _, st := range sts {
		b, err := proto.MarshalOptions{Deterministic: true}.Marshal(st)
		if err != nil {
			return nil, err
		}
		_, _ = h.Write(append(b, 0xff, 0x00))
	}
	var key [32]byte
	h.Sum(key[:0])
	c.mu.Lock()
	b := c.bases[key]
	c.mu.Unlock()
	if b != nil {
		return b, nil
	}
	b, err := NewBase(slices.Clone(sts))
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.bases == nil {
		c.bases = map[[32]byte]*Base{}
	}
	if len(c.order) >= cachedModels {
		delete(c.bases, c.order[0])
		c.order = c.order[1:]
	}
	c.bases[key] = b
	c.order = append(c.order, key)
	return b, nil
}

// Warnings about rules that do not go together. Each rule is fine by itself and nothing contradicts yet, but using the
// property as intended would make different things one, or contradict itself.

const (
	transitive  = reasonerv1.Characteristic_CHARACTERISTIC_TRANSITIVE
	symmetric   = reasonerv1.Characteristic_CHARACTERISTIC_SYMMETRIC
	asymmetric  = reasonerv1.Characteristic_CHARACTERISTIC_ASYMMETRIC
	irreflexive = reasonerv1.Characteristic_CHARACTERISTIC_IRREFLEXIVE
	oneTarget   = reasonerv1.Characteristic_CHARACTERISTIC_FUNCTIONAL
	oneSource   = reasonerv1.Characteristic_CHARACTERISTIC_INVERSE_FUNCTIONAL
)

// clash is a set of characteristics that do not go together, and what comes of them, said after the property.
type clash struct {
	of   []reasonerv1.Characteristic
	text string
}

// clashes are the sets of characteristics that no property should have.
var clashes = []clash{
	{[]reasonerv1.Characteristic{symmetric, asymmetric},
		" goes both ways and never goes both ways, so any use of it is a contradiction"},
	{[]reasonerv1.Characteristic{transitive, oneTarget}, " can be followed step by step but leads to one thing at " +
		"most, so whatever comes after the first step counts as the same thing"},
	{[]reasonerv1.Characteristic{transitive, oneSource}, " can be followed step by step but starts from one thing " +
		"at most, so whatever comes before the last step counts as the same thing"},
	{[]reasonerv1.Characteristic{symmetric, transitive, irreflexive}, " goes both ways and can be followed step by " +
		"step, which links a thing to itself, but it never does that, so any use of it is a contradiction"},
}

// warnings lists the properties of the view whose characteristics do not go together, in the order they came up.
func (v *view) warnings() []*reasonerv1.Warning {
	at := map[string]map[reasonerv1.Characteristic]int{}
	var order []string
	for i, st := range v.sts {
		c := st.GetCharacteristic()
		if c == nil {
			continue
		}
		p := c.GetProperty()
		if at[p] == nil {
			at[p] = map[reasonerv1.Characteristic]int{}
			order = append(order, p)
		}
		if _, ok := at[p][c.GetCharacteristic()]; !ok {
			at[p][c.GetCharacteristic()] = i
		}
	}
	var out []*reasonerv1.Warning
	for _, p := range order {
		for _, c := range clashes {
			if because := c.among(at[p]); because != nil {
				words := []Word{{Text: `"`}, {Kind: Property, Text: p}, {Text: `"` + c.text}}
				out = append(out, &reasonerv1.Warning{Subject: p, Text: v.names.say(words), Because: v.told(because)})
			}
		}
	}
	return out
}

// among gives the positions of the statements that make up the clash, nil when one is missing.
func (c clash) among(have map[reasonerv1.Characteristic]int) []int {
	var out []int
	for _, want := range c.of {
		i, ok := have[want]
		if !ok {
			return nil
		}
		out = append(out, i)
	}
	return out
}

// newWarnings adds the warnings of a view that neither were there before nor are listed already.
func newWarnings(listed, before, now []*reasonerv1.Warning) []*reasonerv1.Warning {
	had := map[string]bool{}
	for _, l := range [][]*reasonerv1.Warning{listed, before} {
		for _, w := range l {
			had[w.GetSubject()+w.GetText()] = true
		}
	}
	for _, w := range now {
		if !had[w.GetSubject()+w.GetText()] {
			listed = append(listed, w)
		}
	}
	return listed
}
