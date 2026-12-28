// Package sparql answers read-only SPARQL questions over an RDF graph. The engine is goRDFlib. This package is the only
// one that imports it. It turns our graph into the engine's, refuses everything but SELECT and ASK, and bounds what one
// question may cost. A question can reach nothing but the graph it is given: SERVICE has no handler and FROM is
// refused.
package sparql

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	rdflib "github.com/tggo/goRDFlib"
	engine "github.com/tggo/goRDFlib/sparql"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rdf"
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

// ErrInvalid marks a question that cannot be answered as asked: it does not parse, is not SELECT or ASK, or costs too
// much.
var ErrInvalid = errors.New("invalid query")

// errNotRead is the answer to anything but SELECT and ASK.
var errNotRead = fmt.Errorf("%w: only SELECT and ASK queries are allowed", ErrInvalid)

// errAnswer is the answer to a question whose answer is too long.
var errAnswer = fmt.Errorf("%w: the answer is larger than %d MB, narrow it down", ErrInvalid, maxAnswer>>20)

// Message is what a person is told about an error: without the marker, cut to n characters.
func Message(err error, n int) string {
	r := []rune(strings.TrimPrefix(err.Error(), ErrInvalid.Error()+": "))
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

// Load copies graphs into one graph for questions. Every graph numbers its own blank nodes, so those of two graphs are
// never the same node, whatever their ids.
func Load(ctx context.Context, graphs ...*rdf.Graph) (*Data, error) {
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
func apart(t rdf.Term, graph int) rdf.Term {
	if t.Kind == rdf.BNode {
		t.Value = fmt.Sprintf("g%d_%s", graph, t.Value)
	}
	return t
}

// term turns one of our terms into the engine's.
func term(t rdf.Term) rdflib.Term {
	switch {
	case t.Kind == rdf.IRI:
		return rdflib.NewURIRefUnsafe(t.Value)
	case t.Kind == rdf.BNode:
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
		return nil, fmt.Errorf("%w: the query is longer than %d bytes", ErrInvalid, maxQuery)
	}
	q, err := parse(text)
	if err != nil {
		return nil, err
	}
	bounded, cancel := context.WithTimeout(engine.WithMaxSolutions(ctx, maxSolutions), maxTime)
	defer cancel()
	made, err := bound(q, cancel)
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

// parse reads a question and refuses what is not a read of this graph.
func parse(text string) (*engine.ParsedQuery, error) {
	q, err := engine.Parse(text)
	if err != nil {
		if _, bad := engine.ParseUpdate(text); bad == nil {
			return nil, errNotRead
		}
		return nil, fmt.Errorf("%w: %s", ErrInvalid, err.Error())
	}
	if q.Type != "SELECT" && q.Type != "ASK" {
		return nil, errNotRead
	}
	if len(q.DatasetClause) > 0 {
		return nil, fmt.Errorf("%w: FROM is not allowed, a query reads the knowledge base", ErrInvalid)
	}
	return q, nil
}

// refusal says why a question got no answer. When the caller has gone the error is the caller's, not the question's.
func refusal(ctx context.Context, err error) error {
	switch {
	case ctx.Err() != nil:
		return ctx.Err()
	case errors.Is(err, engine.ErrTooManySolutions):
		return fmt.Errorf("%w: the query needs more than %d intermediate results, narrow it down", ErrInvalid,
			maxSolutions)
	case errors.Is(err, engine.ErrQueryCancelled), errors.Is(err, context.DeadlineExceeded):
		return fmt.Errorf("%w: the query took longer than %s, narrow it down", ErrInvalid, maxTime)
	case errors.Is(err, engine.ErrServiceUnsupported):
		return fmt.Errorf("%w: SERVICE is not allowed, a query reads the knowledge base", ErrInvalid)
	}
	return fmt.Errorf("%w: %s", ErrInvalid, err.Error())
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
