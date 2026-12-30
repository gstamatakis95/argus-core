// Sparql answers read-only SPARQL questions over an RDF graph. The engine is goRDFlib. This package is the only
// one that imports it. It turns our graph into the engine's, refuses everything but SELECT and ASK, and bounds what one
// question may cost. A question can reach nothing but the graph it is given: SERVICE has no handler and FROM is
// refused.

package rdf

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"time"

	rdflib "github.com/tggo/goRDFlib"
	engine "github.com/tggo/goRDFlib/sparql"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
)

// Limits of one question.
const (
	// maxQuery is the longest question, in bytes.
	maxQuery = 64 << 10
	// maxSolutions is how many intermediate solutions a question may produce.
	maxSolutions = 1_000_000
	// maxTime is how long a question may run.
	maxTime = 20 * time.Second
	// maxAnswer is how many bytes an answer may have. One text can stand in many rows.
	maxAnswer = 64 << 20
)

// errNotRead is the answer to anything but SELECT and ASK.
var errNotRead = fault.Invalid("only SELECT and ASK queries are allowed")

// errAnswer is the answer to a question whose answer is too long.
var errAnswer = fault.Invalid("the answer is larger than %d MB, narrow it down", maxAnswer>>20)

// QueryMessage is what a person is told about an error, cut to n characters.
func QueryMessage(err error, n int) string {
	r := []rune(err.Error())
	return string(r[:min(n, len(r))])
}

// Data is a graph ready for questions. It is safe for concurrent use.
type Data struct{ g *rdflib.Graph }

// Answer is the answer to one question: Yes for ASK, else a row of values per solution, nil where a variable has none.
type Answer struct {
	Ask  bool
	Yes  bool
	Vars []string
	Rows [][]*string
}

// LoadData copies graphs into one graph for questions. Every graph numbers its own blank nodes, so those of two
// graphs are
// never the same node, whatever their ids.
func LoadData(ctx context.Context, graphs ...*Graph) (*Data, error) {
	out := rdflib.NewGraph()
	for i, g := range graphs {
		for _, t := range g.Triples() {
			if len(graphs) > 1 {
				t.S, t.O = apart(t.S, i), apart(t.O, i)
			}
			s, ok := term(t.S).(rdflib.Subject)
			if !ok {
				return nil, fmt.Errorf("a literal cannot be a subject: %q", t.S.Value)
			}
			if err := out.Add(ctx, s, rdflib.NewURIRefUnsafe(t.P.Value), term(t.O)); err != nil {
				return nil, err
			}
		}
	}
	return &Data{g: out}, nil
}

// apart names a blank node after its graph too, and leaves any other term as it is.
func apart(t Term, graph int) Term {
	if t.Kind == BNode {
		t.Value = fmt.Sprintf("g%d_%s", graph, t.Value)
	}
	return t
}

// term turns one of our terms into the engine's.
func term(t Term) rdflib.Term {
	switch {
	case t.Kind == IRI:
		return rdflib.NewURIRefUnsafe(t.Value)
	case t.Kind == BNode:
		return rdflib.NewBNode(t.Value)
	case t.Lang != "":
		return rdflib.NewLiteral(t.Value, rdflib.WithLang(t.Lang))
	case t.Datatype != "":
		return rdflib.NewLiteral(t.Value, rdflib.WithDatatype(rdflib.NewURIRefUnsafe(t.Datatype)))
	}
	return rdflib.NewLiteral(t.Value)
}

// Query answers one question. An error of the question itself matches ErrInvalid.
func (d *Data) Query(ctx context.Context, text string) (*Answer, error) {
	if len(text) > maxQuery {
		return nil, fault.Invalid("the query is longer than %d bytes", maxQuery)
	}
	q, err := sparqlParse(text)
	if err != nil {
		return nil, err
	}
	bounded, cancel := context.WithTimeout(engine.WithMaxSolutions(ctx, maxSolutions), maxTime)
	defer cancel()
	made, err := sparqlBound(q, cancel)
	if err != nil {
		return nil, err
	}
	res, err := engine.EvalQueryContext(bounded, d.g, q, nil)
	if made.spent() {
		return nil, errGrown
	}
	if err != nil {
		return nil, refusal(ctx, err)
	}
	if res.Type == "ASK" {
		return &Answer{Ask: true, Yes: res.AskResult}, nil
	}
	return rows(res)
}

// sparqlParse reads a question and refuses what is not a read of this graph.
func sparqlParse(text string) (*engine.ParsedQuery, error) {
	q, err := engine.Parse(text)
	if err != nil {
		if _, bad := engine.ParseUpdate(text); bad == nil {
			return nil, errNotRead
		}
		return nil, fault.Invalid("%s", err.Error())
	}
	if q.Type != "SELECT" && q.Type != "ASK" {
		return nil, errNotRead
	}
	if len(q.DatasetClause) > 0 {
		return nil, fault.Invalid("FROM is not allowed, a query reads the knowledge base")
	}
	return q, nil
}

// refusal says why a question got no answer. When the caller has gone the error is the caller's, not the question's.
func refusal(ctx context.Context, err error) error {
	switch {
	case ctx.Err() != nil:
		return ctx.Err()
	case errors.Is(err, engine.ErrTooManySolutions):
		return fault.Invalid("the query needs more than %d intermediate results, narrow it down",
			maxSolutions)
	case errors.Is(err, engine.ErrQueryCancelled), errors.Is(err, context.DeadlineExceeded):
		return fault.Invalid("the query took longer than %s, narrow it down", maxTime)
	case errors.Is(err, engine.ErrServiceUnsupported):
		return fault.Invalid("SERVICE is not allowed, a query reads the knowledge base")
	}
	return fault.Invalid("%s", err.Error())
}

// rows writes the solutions as rows, in the order of the variables.
func rows(res *engine.Result) (*Answer, error) {
	left := maxAnswer
	a := &Answer{Vars: res.Vars, Rows: make([][]*string, 0, len(res.Bindings))}
	if a.Vars == nil {
		a.Vars = []string{}
	}
	for _, b := range res.Bindings {
		if left -= 8 * len(a.Vars); left < 0 {
			return nil, errAnswer
		}
		row := make([]*string, len(a.Vars))
		for i, v := range a.Vars {
			if t := b[v]; t != nil {
				s := t.String()
				row[i] = &s
				left -= len(s)
			}
		}
		a.Rows = append(a.Rows, row)
	}
	if left < 0 {
		return nil, errAnswer
	}
	return a, nil
}

// The bound on the texts of a question. The engine counts solutions and time and bounds its numbers, not the length of
// a text, and a chain of BIND(CONCAT(?a, ?a) AS ?b) doubles one at each step. So this looks at every place where a text
// goes into a function or stays in memory, whatever the function is: a single text may only be so long, and what is
// joined, repeated or kept for a solution is counted over the whole question.

// The bounds of the texts, in bytes.
const (
	// maxGrown is how much a question may join, repeat and keep in all.
	maxGrown = 64 << 20
	// maxText is the longest text that a function takes or a solution keeps.
	maxText = 1 << 20
	// maxPattern is the longest regular expression. The engine keeps those it has seen.
	maxPattern = 1000
	// valueCost is what a value costs besides its text.
	valueCost = 64
)

// rowVar is the variable of the expression that counts a row. It never has a value, and no question can name it.
const rowVar = ".row"

var (
	// errGrown is the answer to a question that makes more.
	errGrown = fault.Invalid("the query makes more than %d MB of text, or one text of more than %d MB, narrow it down",
		maxGrown>>20, maxText>>20)
	// errReplacement is the answer to a REPLACE whose replacement is worked out inside the call. It is read twice, once
	// to count it, which would double the work with each call inside another.
	errReplacement = fault.Invalid("the replacement in REPLACE must be a text or a variable, use BIND before it")
	// errNoValue makes an expression end without a value.
	errNoValue = errors.New("there is no value")
)

// growth counts what one question makes, and stops the question when that is too much.
type growth struct {
	left  atomic.Int64
	stop  context.CancelFunc
	err   error
	names map[string]bool // the variables of the patterns
	star  bool            // the query at hand compares whole solutions, all variables of them
}

// sparqlBound puts the count into a question that was parsed.
func sparqlBound(q *engine.ParsedQuery, stop context.CancelFunc) (*growth, error) {
	g := &growth{stop: stop, names: map[string]bool{}}
	g.left.Store(maxGrown)
	g.query(q)
	return g, g.err
}

// spent tells whether the question was stopped.
func (g *growth) spent() bool {
	return g.left.Load() < 0
}

// take counts n bytes, and stops the question when they are too many.
func (g *growth) take(n int64) error {
	if g.left.Add(-n) >= 0 {
		return nil
	}
	g.stop()
	return errGrown
}

// size is the length of a value, with the type or the language of a literal.
func size(t rdflib.Term) int64 {
	switch x := t.(type) {
	case nil:
		return 0
	case rdflib.Literal:
		return int64(len(x.Lexical()) + len(x.Datatype().Value()) + len(x.Language()))
	}
	return int64(len(t.String()))
}

// whole is a value that a function made with a text of its own. A function that cuts a piece out of a long text returns
// one that holds on to all of it.
func whole(t rdflib.Term) rdflib.Term {
	switch x := t.(type) {
	case rdflib.URIRef:
		return rdflib.NewURIRefUnsafe(strings.Clone(x.Value()))
	case rdflib.Literal:
		text := strings.Clone(x.Lexical())
		if x.Language() == "" {
			return rdflib.NewTransientLiteral(text, rdflib.WithDatatype(x.Datatype()))
		}
		return rdflib.NewTransientLiteral(text, rdflib.WithLang(x.Language()), rdflib.WithDir(x.Dir()))
	}
	return t
}

// limited is an expression whose value may be at most longest bytes long. What cost makes of that length and of the
// values of more is counted.
func (g *growth) limited(e engine.Expr, longest int64, cost func(n int64, more []rdflib.Term) int64,
	more ...engine.Expr) engine.Expr {
	_, made := e.(*engine.FuncExpr)
	return &engine.FuncExpr{Args: append([]engine.Expr{e}, more...), FnCtx: func(_ context.Context,
		vals []rdflib.Term) (rdflib.Term, error) {
		n := size(vals[0])
		if n > longest {
			return nil, g.take(maxGrown + 1)
		}
		if err := g.take(cost(n, vals[1:])); err != nil {
			return nil, err
		}
		if vals[0] == nil {
			return nil, errNoValue
		}
		if made {
			return whole(vals[0]), nil
		}
		return vals[0], nil
	}}
}

// free is the cost of a value that is gone after its use.
func free(int64, []rdflib.Term) int64 { return 0 }

// once is the cost of a value that stays.
func once(n int64, _ []rdflib.Term) int64 { return n }

// repeated is the cost of a value that is written as often as the values in times are long.
func repeated(n int64, times []rdflib.Term) int64 {
	n++
	for _, t := range times {
		n *= size(t) + 1
	}
	return n
}

// row is an expression that counts the values of some variables, and fixed bytes with them. Its value is result.
func (g *growth) row(vars []string, fixed int64, result rdflib.Term) engine.Expr {
	args := make([]engine.Expr, len(vars))
	for i, v := range vars {
		args[i] = &engine.VarExpr{Name: v}
	}
	return &engine.FuncExpr{Args: args, FnCtx: func(_ context.Context, vals []rdflib.Term) (rdflib.Term, error) {
		n := fixed
		for _, v := range vals {
			n += size(v)
		}
		return result, g.take(n)
	}}
}

// query goes through every expression of a question. The engine keeps a key for each solution it groups or compares
// with the others, which holds the texts of its variables.
func (g *growth) query(q *engine.ParsedQuery) {
	outer := g.star
	g.star = q.Distinct && q.Variables == nil
	for i, p := range q.ProjectExprs {
		q.ProjectExprs[i].Expr = g.kept(p.Expr)
		g.names[p.Var] = true
	}
	for _, o := range q.OrderBy {
		g.expr(o.Expr)
	}
	g.expr(q.Having)
	g.groups(q)
	g.selected(q)
	g.pattern(q.Where)
	if g.star {
		q.Where = &engine.FilterPattern{Pattern: q.Where, Expr: g.row(keys(g.names), 0, rdflib.NewLiteral(true))}
	}
	g.star = outer
}

// keys are the names of a set.
func keys(set map[string]bool) []string {
	out := make([]string, 0, len(set))
	for k := range set {
		out = append(out, k)
	}
	return out
}

// groups counts the keys of GROUP BY.
func (g *growth) groups(q *engine.ParsedQuery) {
	var vars []string
	for i, e := range q.GroupBy {
		if v, ok := e.(*engine.VarExpr); ok {
			vars = append(vars, v.Name)
		}
		q.GroupBy[i] = g.kept(e)
	}
	for _, name := range q.GroupByAliases {
		g.names[name] = true
	}
	if len(vars) > 0 {
		q.GroupBy = append(q.GroupBy, g.row(vars, 0, nil))
		q.GroupByAliases = append(q.GroupByAliases, "")
	}
}

// selected counts the values that SELECT works out, and the keys of DISTINCT. A single value without DISTINCT needs no
// count, and the engine counts facts faster when it is alone.
func (g *growth) selected(q *engine.ParsedQuery) {
	var vars []string
	if q.Distinct {
		vars = q.Variables
	}
	if n := len(q.ProjectExprs); n > 1 || len(vars) > 0 {
		q.ProjectExprs = append(q.ProjectExprs, engine.ProjectExpr{Var: rowVar,
			Expr: g.row(vars, int64(n)*valueCost, nil)})
	}
}

// kept is an expression whose value stays with a solution. Variables and texts of the question are there already, and
// the value of an aggregate must stay one for the engine: what goes into it is counted, and a number is short.
func (g *growth) kept(e engine.Expr) engine.Expr {
	g.expr(e)
	switch e.(type) {
	case nil, *engine.VarExpr, *engine.LiteralExpr, *engine.ExistsExpr:
		return e
	}
	if aggregates(e) {
		return e
	}
	return g.limited(e, maxText, once)
}

// aggregates tells whether an expression is an aggregate, or a number made of some.
func aggregates(e engine.Expr) bool {
	switch x := e.(type) {
	case *engine.FuncExpr:
		return aggregate(x.Name)
	case *engine.BinaryExpr:
		return aggregates(x.Left) || aggregates(x.Right)
	case *engine.UnaryExpr:
		return aggregates(x.Arg)
	}
	return false
}

// aggregate tells whether a function works on the solutions of a group.
func aggregate(name string) bool {
	switch name {
	case "COUNT", "SUM", "AVG", "MIN", "MAX", "GROUP_CONCAT", "SAMPLE":
		return true
	}
	return false
}

// expr goes through an expression and bounds what goes into its functions.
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
		if aggregate(x.Name) {
			g.aggregate(x)
			return
		}
		g.call(x)
	case *engine.ExistsExpr:
		g.pattern(x.Pattern)
	}
}

// aggregate counts what goes into an aggregate: the values it holds until the group is done, and the keys of DISTINCT.
func (g *growth) aggregate(f *engine.FuncExpr) {
	if len(f.Args) == 0 {
		g.star = g.star || f.Distinct
		return
	}
	_, there := f.Args[0].(*engine.VarExpr)
	switch {
	case f.Name == "GROUP_CONCAT":
		f.Args[0] = g.limited(f.Args[0], maxText, repeated,
			&engine.LiteralExpr{Value: rdflib.NewLiteral(f.Separator)})
	case f.Distinct || !there:
		f.Args[0] = g.limited(f.Args[0], maxText, once)
	}
}

// call bounds what goes into a function. No function makes much more than it is given, but for CONCAT, which takes any
// number of texts, and REPLACE, which can write its replacement for every letter. BOUND needs its variable as it is.
func (g *growth) call(f *engine.FuncExpr) {
	if f.Name == "BOUND" {
		return
	}
	given := append([]engine.Expr(nil), f.Args...)
	for i, a := range given {
		longest, cost := int64(maxText), free
		if i == 1 && (f.Name == "REGEX" || f.Name == "REPLACE") {
			longest = maxPattern
		}
		if f.Name == "CONCAT" {
			cost = once
		}
		f.Args[i] = g.limited(a, longest, cost)
	}
	if f.Name == "REPLACE" && len(given) > 2 {
		f.Args[0] = g.limited(given[0], maxText, repeated, given[2])
		switch given[2].(type) {
		case *engine.VarExpr, *engine.LiteralExpr:
		default:
			g.err = errReplacement
		}
	}
}

// pattern goes through the expressions of a pattern and of the patterns in it, and collects its variables.
func (g *growth) pattern(p engine.Pattern) {
	switch x := p.(type) {
	case *engine.BGP:
		g.facts(x)
	case *engine.ValuesPattern:
		for _, v := range x.Vars {
			g.names[v] = true
		}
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
		x.Expr = g.kept(x.Expr)
		g.names[x.Var] = true
	case *engine.SubqueryPattern:
		g.query(x.Query)
	}
}

// patterns is pattern for two.
func (g *growth) patterns(l, r engine.Pattern) {
	g.pattern(l)
	g.pattern(r)
}

// facts collects the variables of a pattern of facts.
func (g *growth) facts(b *engine.BGP) {
	for _, t := range b.Triples {
		for _, term := range []string{t.Subject, t.Predicate, t.Object} {
			if len(term) > 1 && term[0] == '?' {
				g.names[term[1:]] = true
			}
		}
	}
}
