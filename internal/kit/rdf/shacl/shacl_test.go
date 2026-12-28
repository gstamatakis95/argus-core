// The W3C SHACL Core tests, and what the suite does not cover.

package shacl

import (
	"archive/tar"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"slices"
	"strings"
	"testing"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rdf"
)

// base is where the W3C tests live.
const base = "http://w3c.github.io/data-shapes/data-shapes-test-suite/tests/core/"

// suite reads the W3C tests, by path.
func suite(t *testing.T) map[string]string {
	t.Helper()
	f, err := os.Open("testdata/w3c-shacl-core.tar.gz")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	z, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for r := tar.NewReader(z); ; {
		h, err := r.Next()
		if errors.Is(err, io.EOF) {
			return out
		}
		if err != nil {
			t.Fatal(err)
		}
		b, err := io.ReadAll(r)
		if err != nil {
			t.Fatal(err)
		}
		out[path.Clean(h.Name)] = string(b)
	}
}

// graph reads one file of the suite.
func graph(t *testing.T, files map[string]string, iri string) *rdf.Graph {
	t.Helper()
	text, ok := files[strings.TrimPrefix(iri, base)]
	if !ok {
		t.Fatalf("%s is missing", iri)
	}
	g, err := rdf.ReadTurtle(text, iri)
	if err != nil {
		t.Fatalf("%s: %v", iri, err)
	}
	return g
}

// line writes one result for comparison. Blank nodes have no name to compare.
func line(focus rdf.Term, p *Path, value *rdf.Term, severity, component string, shape rdf.Term) string {
	show := func(t rdf.Term) string {
		if t.Kind == rdf.BNode {
			return "_"
		}
		return t.Value + "^" + t.Datatype + "@" + t.Lang
	}
	v := "none"
	if value != nil {
		v = show(*value)
	}
	return strings.Join([]string{show(focus), p.String(), v, path.Base(severity), path.Base(component), show(shape)},
		" ")
}

// expected reads the results a test expects.
func expected(t *testing.T, g *rdf.Graph, report rdf.Term) []string {
	t.Helper()
	var out []string
	for _, r := range g.Objects(report, sh("result")) {
		one := func(n string) rdf.Term {
			v, _ := g.Value(r, sh(n))
			return v
		}
		var p *Path
		if n, ok := g.Value(r, sh("resultPath")); ok {
			var err error
			if p, err = readPath(g, n, 0); err != nil {
				t.Fatal(err)
			}
		}
		var value *rdf.Term
		if n, ok := g.Value(r, sh("value")); ok {
			value = &n
		}
		out = append(out, line(one("focusNode"), p, value, one("resultSeverity").Value,
			one("sourceConstraintComponent").Value, one("sourceShape")))
	}
	slices.Sort(out)
	return out
}

// TestW3C runs the W3C SHACL Core tests.
func TestW3C(t *testing.T) {
	files := suite(t)
	mf := "http://www.w3.org/2001/sw/DataAccess/tests/test-manifest#"
	sht := "http://www.w3.org/ns/shacl-test#"
	n := 0
	for file := range files {
		if !strings.HasSuffix(file, ".ttl") {
			continue
		}
		g := graph(t, files, base+file)
		for _, x := range g.Subjects(rdfType, rdf.I(sht+"Validate")) {
			n++
			action, _ := g.Value(x, rdf.I(mf+"action"))
			result, _ := g.Value(x, rdf.I(mf+"result"))
			data, _ := g.Value(action, rdf.I(sht+"dataGraph"))
			shapes, _ := g.Value(action, rdf.I(sht+"shapesGraph"))
			parsed, err := Parse(graph(t, files, shapes.Value))
			if err != nil {
				t.Errorf("%s: %v", file, err)
				continue
			}
			rep, err := Validate(t.Context(), graph(t, files, data.Value), parsed, nil)
			if err != nil {
				t.Errorf("%s: %v", file, err)
				continue
			}
			var got []string
			for _, r := range rep.Results {
				got = append(got, line(r.Focus, r.Path, r.Value, r.Severity, r.Component, r.Shape))
			}
			slices.Sort(got)
			if want := expected(t, g, result); !slices.Equal(got, want) {
				t.Errorf("%s:\n got %s\nwant %s", file, strings.Join(got, "\n     "), strings.Join(want, "\n     "))
			}
		}
	}
	t.Logf("%d tests", n)
	if n < 98 {
		t.Fatalf("only %d tests ran", n)
	}
}

// prefixes start the documents below.
const prefixes = `@prefix sh: <http://www.w3.org/ns/shacl#> . @prefix x: <http://x/> .
@prefix xsd: <http://www.w3.org/2001/XMLSchema#> .
`

// parse reads shapes written in Turtle.
func parse(t *testing.T, text string) (*Shapes, error) {
	t.Helper()
	g, err := rdf.ReadTurtle(prefixes+text, "")
	if err != nil {
		t.Fatal(err)
	}
	return Parse(g)
}

// TestRefused checks that shapes that cannot be checked in full are refused.
func TestRefused(t *testing.T) {
	for what, text := range map[string]string{
		"SPARQL constraint": `x:S a sh:NodeShape ; sh:sparql [ sh:select "x" ] .`,
		"custom component":  `x:C a sh:ConstraintComponent .`,
		"custom target":     `x:S a sh:NodeShape ; sh:target [] .`,
		"unknown word":      `x:S a sh:NodeShape ; sh:minCuont 1 .`,
		"recursion":         `x:S a sh:NodeShape ; sh:property [ sh:path x:p ; sh:node x:S ] .`,
		"no path":           `x:S a sh:PropertyShape .`,
		"two limits":        `x:S sh:path x:p ; a sh:PropertyShape ; sh:minCount 1, 2 .`,
		"count of a node":   `x:S a sh:NodeShape ; sh:minCount 1 .`,
		"bad count":         `x:S sh:path x:p ; a sh:PropertyShape ; sh:minCount "1" .`,
		"bad list":          `x:S a sh:NodeShape ; sh:in x:notAList .`,
		"bad pattern":       `x:S a sh:NodeShape ; sh:pattern "(" .`,
		"bad flag":          `x:S a sh:NodeShape ; sh:pattern "a" ; sh:flags "k" .`,
		"path in a circle":  `x:S a sh:PropertyShape ; sh:path _:p . _:p sh:inversePath _:p .`,
		"entailment":        `x:G sh:entailment x:E .`,
	} {
		if _, err := parse(t, text); !errors.Is(err, errShapes) {
			t.Errorf("%s: %v", what, err)
		}
	}
}

// TestTooMuch checks that shapes that multiply their checks are stopped.
func TestTooMuch(t *testing.T) {
	var b strings.Builder
	b.WriteString("x:p0 sh:targetNode x:n .\n")
	for i := range 40 {
		for _, p := range []string{"p", "q"} {
			fmt.Fprintf(&b, "x:%s%d sh:path x:p ; sh:minCount 1 ; sh:property x:p%d, x:q%d .\n", p, i, i+1, i+1)
		}
	}
	b.WriteString("x:p40 sh:path x:p . x:q40 sh:path x:p .")
	shapes, err := parse(t, b.String())
	if err != nil {
		t.Fatal(err)
	}
	data, _ := rdf.ReadTurtle("<http://x/n> <http://x/p> <http://x/n> .", "")
	if _, err := Validate(t.Context(), data, shapes, nil); !errors.Is(err, ErrTooMuch) {
		t.Fatal(err)
	}
}

// TestCompare checks the order of literals.
func TestCompare(t *testing.T) {
	lit := func(s string) rdf.Term {
		v, dt, _ := strings.Cut(s, "^")
		return rdf.Typed(v, rdf.XSD+dt)
	}
	for _, c := range []struct {
		a, b string
		want int
		ok   bool
	}{
		{"1^integer", "1.0^decimal", 0, true}, {"2^byte", "10^integer", -1, true},
		{"0.1^decimal", "0.10000000000000000001^decimal", -1, true}, {"1e2^double", "99^integer", 1, true},
		{"INF^double", "1e308^double", 1, true}, {"NaN^double", "1^integer", 0, false},
		{"200^byte", "1^integer", 0, false}, {"x^integer", "1^integer", 0, false},
		{"2020-01-01^date", "2020-01-02^date", -1, true}, {"2020-01-01Z^date", "2020-01-01^date", 0, false},
		{"2020-01-01T24:00:00Z^dateTime", "2020-01-02T00:00:00Z^dateTime", 0, true},
		{"2020-01-01T10:00:00+02:00^dateTime", "2020-01-01T09:00:00Z^dateTime", -1, true},
		{"12020-01-01T00:00:00Z^dateTime", "2020-01-01T00:00:00Z^dateTime", 1, true},
		{"-0044-03-15T00:00:00Z^dateTime", "2020-01-01T00:00:00Z^dateTime", -1, true},
		{"-0044-03-15^date", "12020-01-01^date", -1, true}, {"02020-01-01^date", "2020-01-01^date", 0, false},
		{"2020-02-30^date", "2020-01-01^date", 0, false}, {"true^boolean", "0^boolean", 1, true},
		{"2020-01-01^date", "2020-01-01T00:00:00^dateTime", 0, false},
	} {
		if got, ok := compare(lit(c.a), lit(c.b)); ok != c.ok || ok && got != c.want {
			t.Errorf("%s and %s: %d %v", c.a, c.b, got, ok)
		}
	}
}
