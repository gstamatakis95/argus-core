// Tests of when a change is judged: statements of other times, together only when they hold together.

package reasoner

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/types/known/timestamppb"

	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	reasonerv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/reasoner/v1"
	registryv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/registry/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rpc"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/reasoner/engine"
	"github.com/gstamatakis95/argus-knowledge-base/internal/registry"
)

// during is a statement that holds from the start of one year to the start of another. 0 leaves an end open.
func during(st *reasonerv1.Statement, from, to int) *reasonerv1.Statement {
	day := func(y int) *timestamppb.Timestamp {
		if y == 0 {
			return nil
		}
		return timestamppb.New(time.Date(y, 1, 1, 0, 0, 0, 0, time.UTC))
	}
	st.Validity = &commonv1.Validity{From: day(from), To: day(to)}
	return st
}

// TestMomentsOf checks which statements are judged together.
func TestMomentsOf(t *testing.T) {
	now := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		years [][2]int
		want  string
	}{
		{[][2]int{{0, 0}, {2000, 0}, {2001, 2100}}, "now [0 1 2]"},
		{[][2]int{{0, 2000}}, "1999 [0]"},
		{[][2]int{{0, 0}, {0, 2000}}, "now [0], 1999 [0 1]"},
		{[][2]int{{2000, 2005}, {2003, 0}, {2005, 2010}}, "now [1], 2003 [0 1], 2005 [1 2]"},
		{[][2]int{{2030, 0}, {2040, 0}}, "2040 [0 1]"},
		{[][2]int{{2000, 2001}, {2001, 2002}}, "2000 [0], 2001 [1]"},
	} {
		var sts []*reasonerv1.Statement
		for _, y := range c.years {
			sts = append(sts, during(&reasonerv1.Statement{}, y[0], y[1]))
		}
		got := ""
		for i, m := range momentsOf(sts, now) {
			if i > 0 {
				got += ", "
			}
			if m.at == nil {
				got += fmt.Sprint("now ", m.in)
			} else {
				got += fmt.Sprint(m.at.GetValidAt().AsTime().Year(), " ", m.in)
			}
		}
		if got != c.want {
			t.Errorf("%v: %s, want %s", c.years, got, c.want)
		}
	}
}

// TestOtherTimesDoNotContradict accepts statements that contradict only when they hold together.
func TestOtherTimesDoNotContradict(t *testing.T) {
	s := newService(t)
	ctx := context.Background()
	is := func(class string, from, to int) *reasonerv1.Statement {
		return during(engine.Typed("Rex", engine.Named(class)), from, to)
	}
	try := func(sts ...*reasonerv1.Statement) *reasonerv1.ChangeResponse {
		r, err := s.Assert(ctx, connect.NewRequest(&reasonerv1.AssertRequest{Scope: acme, Statements: sts}))
		if err != nil {
			t.Fatal(err)
		}
		return r.Msg
	}
	if r := try(is("Car", 2000, 2006), is("Person", 2005, 2010)); r.GetCommitted() || len(r.GetContradictions()) != 1 {
		t.Fatalf("one year of both was accepted: %v", r)
	}
	r := try(is("Car", 2000, 2005), is("person", 2005, 2010))
	if !r.GetCommitted() || len(r.GetStatements()) != 2 || len(r.GetNewTerms()) != 1 || len(r.GetGained()) != 3 {
		t.Fatalf("one after the other: %v", r)
	}
	if a := r.GetStatements()[1].GetClassAssertion(); a.GetClass().GetNamed() != "c_person" {
		t.Fatalf("the statements are out of order: %v", r.GetStatements())
	}
	ids := []string{r.GetStatements()[0].GetId(), r.GetStatements()[1].GetId()}
	gone, err := s.Retract(ctx, connect.NewRequest(&reasonerv1.RetractRequest{Scope: acme, Ids: ids}))
	if err != nil || len(gone.Msg.GetLost()) != 3 {
		t.Fatalf("both are taken back: %v %v", gone, err)
	}
}

// TestExpiredStatementOnce finds a statement that has already ended when it is added again, and judges it when it held.
func TestExpiredStatementOnce(t *testing.T) {
	s := newService(t)
	st := during(engine.Typed("Rex", engine.Named("Car")), 0, 2000)
	first := assert(t, s, st)
	if len(first.GetGained()) != 2 {
		t.Fatalf("nothing followed when it held: %v", first)
	}
	if again := assert(t, s, st); again.GetStatements()[0].GetId() != first.GetStatements()[0].GetId() {
		t.Fatalf("a second copy was written: %v", again)
	}
}

// TestSpellingAcrossTimes keeps the first spelling of a new name in statements of different times.
func TestSpellingAcrossTimes(t *testing.T) {
	r := assert(t, newService(t), during(engine.Typed("Rex", engine.Named("Robot")), 2000, 2001),
		during(engine.Typed("rex", engine.Named("robot")), 2001, 2002))
	a := r.GetStatements()[1].GetClassAssertion()
	if a.GetIndividual() != "Rex" || a.GetClass().GetNamed() != "Robot" || len(r.GetNewTerms()) != 2 {
		t.Fatalf("the names are written twice: %v", r)
	}
}

// counting is a registry that counts how often its ontology is read.
type counting struct {
	noData
	reads int
}

// GetOntology counts and answers.
func (c *counting) GetOntology(ctx context.Context, r *connect.Request[registryv1.GetOntologyRequest]) (
	*connect.Response[registryv1.GetOntologyResponse], error) {
	c.reads++
	return c.noData.GetOntology(ctx, r)
}

// events makes statements that hold one after the other, each for a year.
func events(n int) []*reasonerv1.Statement {
	out := make([]*reasonerv1.Statement, n)
	for i := range out {
		out[i] = during(engine.Typed("Rex", engine.Named("Car")), 1900+i, 1901+i)
	}
	return out
}

// TestMomentsShareWhatIsTheSame judges statements of many times with one read of the ontology, one model of what was
// known before and one model for each moment, and refuses more moments than that is good for.
func TestMomentsShareWhatIsTheSame(t *testing.T) {
	s, ctx := withRegistry(t), context.Background()
	reg := &counting{noData: s.Registry.(noData)}
	s.Registry = reg
	r := assert(t, s, events(maxMoments)...)
	if len(r.GetStatements()) != maxMoments || reg.reads != 1 || len(s.cache.order) != 1+maxMoments {
		t.Fatalf("%d statements, %d reads, %d models", len(r.GetStatements()), reg.reads, len(s.cache.order))
	}
	_, err := s.Assert(ctx, connect.NewRequest(&reasonerv1.AssertRequest{Scope: acme,
		Statements: events(maxMoments + 1)}))
	if rpc.CodeOf(err) != connect.CodeInvalidArgument || !strings.Contains(err.Error(), "split it") {
		t.Fatalf("too many moments: %v", err)
	}
	more := assert(t, s, during(engine.Typed("Tom", engine.Named("Car")), 1880, 1881))
	reg.reads = 0
	ids := []string{more.GetStatements()[0].GetId()}
	for _, st := range r.GetStatements() {
		ids = append(ids, st.GetId())
	}
	_, err = s.Retract(ctx, connect.NewRequest(&reasonerv1.RetractRequest{Scope: acme, Ids: ids}))
	if rpc.CodeOf(err) != connect.CodeInvalidArgument || reg.reads != 0 {
		t.Fatalf("retracting at too many moments: %v after %d reads", err, reg.reads)
	}
	gone, err := s.Retract(ctx, connect.NewRequest(&reasonerv1.RetractRequest{Scope: acme, Ids: ids[1:]}))
	if err != nil || !gone.Msg.GetCommitted() || reg.reads != 1 {
		t.Fatalf("%v %v after %d reads", gone, err, reg.reads)
	}
	var one []*reasonerv1.Statement
	for i := range 50 {
		one = append(one, during(engine.Typed(fmt.Sprint("car ", i), engine.Named("Car")), 1950, 1951))
	}
	before := len(s.cache.order)
	if assert(t, s, one...); len(s.cache.order) > before+2 {
		t.Fatalf("%d models for one period", len(s.cache.order)-before)
	}
}

// TestMomentsReadTheOntologyOfTheirTime judges two statements at times with different ontologies: only in the second
// one the classes are disjoint.
func TestMomentsReadTheOntologyOfTheirTime(t *testing.T) {
	s, ctx := withRegistry(t), context.Background()
	reg := s.Registry.(noData).Service
	st, err := reg.St.For(ctx, scope.Scope{Tenant: acme.GetTenant(), Namespace: acme.GetNamespace()})
	if err != nil {
		t.Fatal(err)
	}
	made, err := registry.NewStore(st).Change(ctx, []registry.Op{{"op": "add_class", "id": "c_car", "label": "Car"},
		{"op": "add_class", "id": "c_person", "label": "Person"},
		{"op": "set_disjoint", "a": "c_car", "b": "c_person", "effective": "2010-01-01"}}, "human", "m1", "")
	if err != nil || len(made.Failed) > 0 {
		t.Fatal(made, err)
	}
	both := func(from, to int) []*reasonerv1.Statement {
		return []*reasonerv1.Statement{during(engine.Typed("Rex", engine.Named("Car")), from, to),
			during(engine.Typed("Rex", engine.Named("Person")), from, to)}
	}
	assert(t, s, both(2000, 2001)...)
	r, err := s.Assert(ctx, connect.NewRequest(&reasonerv1.AssertRequest{Scope: acme,
		Statements: append(both(2002, 2003), both(2012, 2013)...)}))
	if err != nil || r.Msg.GetCommitted() || len(r.Msg.GetContradictions()) != 1 {
		t.Fatalf("%v %v", r, err)
	}
}
