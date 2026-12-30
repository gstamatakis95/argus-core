// Tests of SPARQL: the answers against what rdflib gave to the same questions over the same graph, and what is refused.

package rdf_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rdf"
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
func load(t *testing.T) *rdf.Data {
	t.Helper()
	b, err := os.ReadFile("testdata/graph.ttl")
	if err != nil {
		t.Fatal(err)
	}
	g, err := rdf.ReadTurtle(string(b), "")
	if err != nil {
		t.Fatal(err)
	}
	d, err := rdf.LoadData(t.Context(), g)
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
		if !errors.Is(err, fault.ErrInvalid) || !strings.Contains(rdf.QueryMessage(err, 400), want) {
			t.Errorf("%.60q: %v", query, err)
		}
	}
}

// facts is a graph of n facts with short values.
func facts(t *testing.T, n int) *rdf.Data {
	t.Helper()
	g := rdf.NewGraph()
	for i := range n {
		g.Add(rdf.I(fmt.Sprintf("http://x/%d", i)), rdf.I("http://x/p"), rdf.L("v"))
	}
	d, err := rdf.LoadData(t.Context(), g)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// TestLongTextInAFilter: a long text that is gone after its use may be worked on for every solution, a longer one than
// a megabyte may not, and neither may a long pattern.
func TestLongTextInAFilter(t *testing.T) {
	d := facts(t, 500)
	long := `BIND("` + strings.Repeat("x", 32<<10) + `" AS ?a) BIND(CONCAT(?a, ?a, ?a, ?a, ?a, ?a, ?a, ?a) AS ?b) `
	a, err := d.Query(t.Context(), "SELECT (COUNT(*) AS ?n) { "+long+"?s ?p ?o FILTER(STRLEN(UCASE(?b)) > 5) }")
	if err != nil || *a.Rows[0][0] != "500" {
		t.Errorf("a filter over a long text: %+v, %v", a, err)
	}
	for _, f := range []string{"STRLEN(CONCAT(?b, ?b, ?b, ?b, ?b)) > 5", `REGEX("a", ?a)`,
		`REPLACE("a", ?a, "") = "a"`} {
		if _, err := d.Query(t.Context(), "ASK { "+long+"FILTER("+f+") }"); !errors.Is(err, fault.ErrInvalid) {
			t.Errorf("%s: %v", f, err)
		}
	}
}

// TestManyRows: questions with many short values are answered as before.
func TestManyRows(t *testing.T) {
	d := facts(t, 20_000)
	for query, want := range map[string]int{
		`SELECT DISTINCT * { ?s ?p ?o }`:                                                           20_000,
		`SELECT DISTINCT ?s ?o (UCASE(STR(?s)) AS ?u) (STRLEN(?u) AS ?n) { ?s ?p ?o }`:             20_000,
		`SELECT ?s (COUNT(*) AS ?n) (MAX(LCASE(?o)) AS ?m) { ?s ?p ?o } GROUP BY ?s`:               20_000,
		`SELECT (COUNT(DISTINCT *) AS ?n) (COUNT(DISTINCT ?o) AS ?m) { ?s ?p ?o }`:                 1,
		`SELECT * { { SELECT DISTINCT ?s (STR(?o) AS ?v) (1 AS ?w) { ?s ?p ?o } } }`:               20_000,
		`SELECT ?s { ?s ?p ?o FILTER(BOUND(?s) && !BOUND(?q) && REGEX(LCASE(STR(?s)), "^http")) }`: 20_000,
	} {
		a, err := d.Query(t.Context(), query)
		if err != nil {
			t.Errorf("%s: %v", query, err)
			continue
		}
		if len(a.Rows) != want || slices.Contains(a.Vars, ".row") {
			t.Errorf("%s: %d rows of %v, want %d", query, len(a.Rows), a.Vars, want)
		}
	}
}
