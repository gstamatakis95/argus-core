// The bound on the texts a question makes. The engine counts solutions and time and bounds its numbers, not the length
// of a text, and a chain of BIND(CONCAT(?a, ?a) AS ?b) doubles one at each step. So whatever goes into a function that
// makes a text longer is counted first, over the whole question.

package sparql

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"

	rdflib "github.com/tggo/goRDFlib"
	engine "github.com/tggo/goRDFlib/sparql"
)

// maxGrown is how many bytes a question may join or repeat in all.
const maxGrown = 64 << 20

// errGrown is the answer to a question that makes more.
var errGrown = fmt.Errorf("%w: the query makes more than %d MB of text, narrow it down", ErrInvalid, maxGrown>>20)

// errReplacement is the answer to a REPLACE whose replacement is worked out inside the call. It is read twice, once to
// count it, which would double the work with each call inside another.
var errReplacement = fmt.Errorf("%w: the replacement in REPLACE must be a text or a variable, use BIND before it",
	ErrInvalid)

// growth counts what one question makes, and stops the question when that is too much.
type growth struct {
	left atomic.Int64
	stop context.CancelFunc
	err  error
}

// bound puts the count into a question that was parsed.
func bound(q *engine.ParsedQuery, stop context.CancelFunc) (*growth, error) {
	g := &growth{stop: stop}
	g.left.Store(maxGrown)
	g.query(q)
	return g, g.err
}

// spent tells whether the question was stopped.
func (g *growth) spent() bool {
	return g.left.Load() < 0
}

// size is the length of a value.
func size(t rdflib.Term) int64 {
	switch x := t.(type) {
	case nil:
		return 0
	case rdflib.Literal:
		return int64(len(x.Lexical()))
	}
	return int64(len(t.String()))
}

// counted is an expression whose value is counted, as often as the texts in times are long.
func (g *growth) counted(e engine.Expr, times ...engine.Expr) engine.Expr {
	return &engine.FuncExpr{Args: append([]engine.Expr{e}, times...), FnCtx: func(_ context.Context,
		vals []rdflib.Term) (rdflib.Term, error) {
		n := size(vals[0]) + 1
		for _, t := range vals[1:] {
			n *= size(t) + 1
		}
		if g.left.Add(-n) < 0 {
			g.stop()
			return nil, errGrown
		}
		if vals[0] == nil {
			return nil, errors.New("there is no value")
		}
		return vals[0], nil
	}}
}

// query goes through every expression of a question.
func (g *growth) query(q *engine.ParsedQuery) {
	for _, p := range q.ProjectExprs {
		g.expr(p.Expr)
	}
	for _, o := range q.OrderBy {
		g.expr(o.Expr)
	}
	for _, e := range q.GroupBy {
		g.expr(e)
	}
	g.expr(q.Having)
	g.pattern(q.Where)
}

// expr goes through an expression and counts what goes into its functions.
func (g *growth) expr(e engine.Expr) {
	switch x := e.(type) {
	case *engine.BinaryExpr:
		g.expr(x.Left)
		g.expr(x.Right)
	case *engine.UnaryExpr:
		g.expr(x.Arg)
	case *engine.FuncExpr:
		for _, a := range x.Args {
			g.expr(a)
		}
		g.call(x)
	case *engine.ExistsExpr:
		g.pattern(x.Pattern)
	}
}

// call counts what goes into a function that makes a longer text.
func (g *growth) call(f *engine.FuncExpr) {
	switch {
	case f.Name == "CONCAT":
		for i, a := range f.Args {
			f.Args[i] = g.counted(a)
		}
	case f.Name == "GROUP_CONCAT" && len(f.Args) > 0:
		f.Args[0] = g.counted(f.Args[0], &engine.LiteralExpr{Value: rdflib.NewLiteral(f.Separator)})
	case f.Name == "REPLACE" && len(f.Args) > 2:
		if _, worked := f.Args[2].(*engine.FuncExpr); worked {
			g.err = errReplacement
		}
		f.Args[0] = g.counted(f.Args[0], f.Args[2])
	}
}

// pattern goes through the expressions of a pattern and of the patterns in it.
func (g *growth) pattern(p engine.Pattern) {
	switch x := p.(type) {
	case *engine.JoinPattern:
		g.patterns(x.Left, x.Right)
	case *engine.OptionalPattern:
		g.patterns(x.Main, x.Optional)
	case *engine.UnionPattern:
		g.patterns(x.Left, x.Right)
	case *engine.MinusPattern:
		g.patterns(x.Left, x.Right)
	case *engine.GraphPattern:
		g.pattern(x.Pattern)
	case *engine.FilterPattern:
		g.pattern(x.Pattern)
		g.expr(x.Expr)
	case *engine.BindPattern:
		g.pattern(x.Pattern)
		g.expr(x.Expr)
	case *engine.SubqueryPattern:
		g.query(x.Query)
	}
}

// patterns is pattern for two.
func (g *growth) patterns(l, r engine.Pattern) {
	g.pattern(l)
	g.pattern(r)
}
