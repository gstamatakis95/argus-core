// Tests of when a change is judged: statements of other times, together only when they hold together.

package reasoner

import (
	"context"
	"fmt"
	"testing"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/types/known/timestamppb"

	commonv1 "github.com/gstamatakis95/argus-core/gen/go/argus/common/v1"
	reasonerv1 "github.com/gstamatakis95/argus-core/gen/go/argus/reasoner/v1"
	"github.com/gstamatakis95/argus-core/internal/reasoner/engine"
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
