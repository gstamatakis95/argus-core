// Tests of SPARQL: the answers against what rdflib gave to the same questions over the same graph
// (testdata/record.py), and what is refused.

package sparql_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/gstamatakis95/argus-core/internal/kit/rdf"
	"github.com/gstamatakis95/argus-core/internal/kit/rdf/sparql"
)

// recorded is testdata/cases.json.
type recorded struct {
	Prefixes string `json:"prefixes"`
	Cases    []struct {
		Name  string      `json:"name"`
		Query string      `json:"query"`
		Ask   *bool       `json:"ask"`
		Vars  []string    `json:"vars"`
		Rows  [][]*string `json:"rows"`
	} `json:"cases"`
}

// load reads the fixture graph.
func load(t *testing.T) *sparql.Data {
	t.Helper()
	b, err := os.ReadFile("testdata/graph.ttl")
	if err != nil {
		t.Fatal(err)
	}
	g, err := rdf.ReadTurtle(string(b), "")
	if err != nil {
		t.Fatal(err)
	}
	d, err := sparql.Load(t.Context(), g)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// cell writes a value for comparing: a fraction to ten digits, because the engines cut long fractions differently.
func cell(v *string) string {
	if v == nil {
		return "-"
	}
	if f, err := strconv.ParseFloat(*v, 64); err == nil && strings.Contains(*v, ".") && !math.IsInf(f, 0) {
		return strconv.FormatFloat(f, 'g', 10, 64)
	}
	return *v
}

// table writes an answer for comparing: rows in order when the question orders them, else sorted, columns by name.
func table(vars []string, rows [][]*string, ordered bool) string {
	cols := make([]int, len(vars))
	for i := range cols {
		cols[i] = i
	}
	slices.SortFunc(cols, func(a, b int) int { return strings.Compare(vars[a], vars[b]) })
	out := make([]string, 0, len(rows))
	for _, r := range rows {
		var cells []string
		for _, i := range cols {
			cells = append(cells, vars[i]+"="+cell(r[i]))
		}
		out = append(out, strings.Join(cells, "  "))
	}
	if !ordered {
		slices.Sort(out)
	}
	return strings.Join(out, "\n")
}

// TestAnswersAsRdflib asks every recorded question.
func TestAnswersAsRdflib(t *testing.T) {
	b, err := os.ReadFile("testdata/cases.json")
	if err != nil {
		t.Fatal(err)
	}
	var doc recorded
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	d := load(t)
	for _, c := range doc.Cases {
		t.Run(c.Name, func(t *testing.T) {
			a, err := d.Query(t.Context(), doc.Prefixes+c.Query)
			if err != nil {
				t.Fatal(err)
			}
			if c.Ask != nil {
				if !a.Ask || a.Yes != *c.Ask {
					t.Errorf("got %v, want %v", a.Yes, *c.Ask)
				}
				return
			}
			ordered := strings.Contains(c.Query, "ORDER BY")
			got, want := table(a.Vars, a.Rows, ordered), table(c.Vars, c.Rows, ordered)
			if got != want {
				t.Errorf("got %d rows, want %d\n%.1500s\n--- want\n%.1500s", len(a.Rows), len(c.Rows), got, want)
			}
		})
	}
}

// TestSubquery checks a grouped subquery joined to a pattern. It is not among the recorded questions: rdflib runs the
// subquery once per outer row and keeps the rows it has no group for, while the standard joins the two (5 rows).
func TestSubquery(t *testing.T) {
	a, err := load(t).Query(t.Context(), `PREFIX rdfs: <http://www.w3.org/2000/01/rdf-schema#>
		PREFIX ont: <https://argus.example/ont/>
		SELECT ?l ?n WHERE { ?s rdfs:label ?l { SELECT ?s (COUNT(?x) AS ?n) WHERE { ?s ont:uses ?x } GROUP BY ?s } }`)
	if err != nil {
		t.Fatal(err)
	}
	want := "l=Brightwater Energy  n=1\nl=Juniper Retail  n=1\nl=Lumen Freight  n=1\nl=Saffron Labs  n=2\n" +
		"l=Vantage Foods  n=1"
	if got := table(a.Vars, a.Rows, false); got != want {
		t.Errorf("got\n%s", got)
	}
}

// TestRefuses checks what is not a read of the knowledge base, or costs too much.
func TestRefuses(t *testing.T) {
	d := load(t)
	for query, want := range map[string]string{
		"INSERT DATA { <x:a> <x:b> <x:c> }":                           "only SELECT and ASK",
		"DELETE WHERE { ?s ?p ?o }":                                   "only SELECT and ASK",
		"LOAD <http://127.0.0.1/x>":                                   "only SELECT and ASK",
		"CONSTRUCT { ?s ?p ?o } WHERE { ?s ?p ?o }":                   "only SELECT and ASK",
		"DESCRIBE <x:a>":                                              "only SELECT and ASK",
		"SELECT ?s FROM <http://127.0.0.1/x> WHERE { ?s ?p ?o }":      "FROM is not allowed",
		"SELECT ?s WHERE { SERVICE <http://127.0.0.1/> {?s ?p ?o}}":   "SERVICE is not allowed",
		"SELECT ?s WHERE { ?s ?p }":                                   "",
		"SELECT ?s WHERE { ?s nope:p ?o }":                            "nope",
		"":                                                            "",
		"SELECT ?s WHERE { ?s ?p ?o } " + strings.Repeat(" ", 70_000): "longer than",
		"SELECT (COUNT(*) AS ?n) WHERE { ?a ?b ?c . ?d ?e ?f . ?g ?h ?i FILTER(?a != ?g) }": "narrow it down",
	} {
		_, err := d.Query(t.Context(), query)
		if !errors.Is(err, sparql.ErrInvalid) || !strings.Contains(sparql.Message(err, 400), want) {
			t.Errorf("%.60q: %v", query, err)
		}
	}
}

// TestCallerGone checks that a question whose caller has gone is not reported as a wrong question.
func TestCallerGone(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := load(t).Query(ctx, "SELECT (COUNT(*) AS ?n) WHERE { ?a ?b ?c . ?d ?e ?f }")
	if !errors.Is(err, context.Canceled) || errors.Is(err, sparql.ErrInvalid) {
		t.Errorf("got %v", err)
	}
}

// TestTerms checks that every kind of term survives the copy, and that a literal is no subject.
func TestTerms(t *testing.T) {
	g, p := rdf.NewGraph(), rdf.I("x:p")
	b := rdf.B("n1")
	g.Add(b, p, rdf.Term{Kind: rdf.Literal, Value: "bonjour", Lang: "fr"})
	g.Add(b, p, rdf.L(`a "quoted" line`+"\n"))
	g.Add(b, p, rdf.Int(7))
	d, err := sparql.Load(t.Context(), g)
	if err != nil {
		t.Fatal(err)
	}
	a, err := d.Query(t.Context(), `SELECT ?o (LANG(?o) AS ?l) (isBlank(?s) AS ?b) WHERE { ?s <x:p> ?o } ORDER BY ?o`)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, r := range a.Rows {
		got = append(got, fmt.Sprintf("%q %s %s", *r[0], *r[1], *r[2]))
	}
	slices.Sort(got)
	want := []string{`"7"  true`, `"a \"quoted\" line\n"  true`, `"bonjour" fr true`}
	if !slices.Equal(got, want) {
		t.Errorf("got %q", got)
	}
	g.Add(rdf.L("x"), p, b)
	if _, err := sparql.Load(t.Context(), g); err == nil {
		t.Error("a literal subject was taken")
	}
}

// TestBlankNodesOfTwoGraphsStayApart loads two graphs that both number their blank nodes from one.
func TestBlankNodesOfTwoGraphsStayApart(t *testing.T) {
	var graphs []*rdf.Graph
	for _, p := range []string{"http://x/p", "http://x/q"} {
		g := rdf.NewGraph()
		n := g.NewBNode()
		g.Add(rdf.I("http://x/s"), rdf.I("http://x/has"), n)
		g.Add(n, rdf.I(p), rdf.L("v"))
		graphs = append(graphs, g)
	}
	d, err := sparql.Load(t.Context(), graphs...)
	if err != nil {
		t.Fatal(err)
	}
	for query, want := range map[string]bool{"ASK { ?n <http://x/p> ?v ; <http://x/q> ?w }": false,
		"ASK { <http://x/s> <http://x/has>/<http://x/p> ?v ; <http://x/has>/<http://x/q> ?w }": true} {
		a, err := d.Query(t.Context(), query)
		if err != nil || a.Yes != want {
			t.Errorf("%s: %+v %v, want %v", query, a, err, want)
		}
	}
}

// doubling is a question that joins a value with itself n times over, with an operation of two operands.
func doubling(n int, operation string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "SELECT ?v%d { BIND(12345 AS ?n) BIND(STR(?n) AS ?s) BIND(%s AS ?v0) ", n,
		map[bool]string{true: "?n", false: "?s"}[strings.Contains(operation, "*")])
	for i := range n {
		v := fmt.Sprintf("?v%d", i)
		fmt.Fprintf(&b, "BIND(%s AS ?v%d) ", strings.ReplaceAll(operation, "?v", v), i+1)
	}
	return b.String() + "}"
}

// TestLongValues: a question whose texts double at each step is refused before it takes much memory, and a short
// chain of the same is answered.
func TestLongValues(t *testing.T) {
	d := load(t)
	for _, operation := range []string{"CONCAT(?v, ?v)", `REPLACE(?v, "(.)", "$1$1")`,
		"COALESCE(CONCAT(?v, ?v), ?v)"} {
		a, err := d.Query(t.Context(), doubling(4, operation))
		if err != nil || len(a.Rows) != 1 || a.Rows[0][0] == nil || len(*a.Rows[0][0]) < 60 {
			t.Errorf("%s, 4 times: %+v, %v", operation, a, err)
		}
		_, err = d.Query(t.Context(), doubling(40, operation))
		if !errors.Is(err, sparql.ErrInvalid) || !strings.Contains(err.Error(), "MB of text") {
			t.Errorf("%s, 40 times: %v", operation, err)
		}
	}
	joined := `SELECT (GROUP_CONCAT(?a; SEPARATOR="` + strings.Repeat("x", 60000) + `") AS ?all) {
		VALUES ?a { 1 2 3 4 5 6 7 8 9 10 11 12 } VALUES ?b { 1 2 3 4 5 6 7 8 9 10 11 12 }
		VALUES ?c { 1 2 3 4 5 6 7 8 9 10 11 12 } }`
	if _, err := d.Query(t.Context(), joined); !errors.Is(err, sparql.ErrInvalid) {
		t.Errorf("a long separator: %v", err)
	}
	if _, err := d.Query(t.Context(), `SELECT ?x { BIND(REPLACE("a", "a", CONCAT("b", "c")) AS ?x) }`); !errors.Is(err,
		sparql.ErrInvalid) {
		t.Errorf("a replacement that is worked out: %v", err)
	}
}
