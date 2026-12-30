// The W3C test suites of Turtle and RDF/XML, and relative IRIs.

package rdf

import (
	"archive/tar"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// unpack reads the files of a .tar.gz.
func unpack(t *testing.T, name string) map[string]string {
	t.Helper()
	f, err := os.Open(name)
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

// w3c runs the tests of a manifest: what must be read, what it says, and what must be refused.
func w3c(t *testing.T, archive, base string, read func(text, base string) (*Graph, error)) {
	files := unpack(t, archive)
	m, err := ReadTurtle(files["manifest.ttl"], base)
	if err != nil {
		t.Fatal(err)
	}
	mf := func(s string) Term { return I("http://www.w3.org/2001/sw/DataAccess/tests/test-manifest#" + s) }
	n := 0
	for _, x := range m.Triples() {
		if x.P != mf("action") {
			continue
		}
		n++
		file := x.O.Value[len(base):]
		text, ok := files[file]
		if !ok {
			t.Fatalf("%s is missing", file)
		}
		g, err := read(text, x.O.Value)
		kind, _ := m.Value(x.S, I(RDF+"type"))
		if strings.Contains(kind.Value, "Negative") {
			if err == nil {
				t.Errorf("%s has to be refused", file)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: %v", file, err)
			continue
		}
		if res, ok := m.Value(x.S, mf("result")); ok {
			want, err := ReadTurtle(files[res.Value[len(base):]], "")
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(g.Canonical(), want.Canonical()) {
				t.Errorf("%s:\n got %q\nwant %q", file, g.Canonical(), want.Canonical())
			}
		}
	}
	t.Logf("%d tests", n)
	if n < 100 {
		t.Fatalf("only %d tests", n)
	}
}

// TestTurtleSuite runs the W3C Turtle tests.
func TestTurtleSuite(t *testing.T) {
	w3c(t, "testdata/w3c-turtle.tar.gz", "http://www.w3.org/2013/TurtleTests/", ReadTurtle)
}

// TestRDFXMLSuite runs the W3C RDF/XML tests.
func TestRDFXMLSuite(t *testing.T) {
	w3c(t, "testdata/w3c-rdfxml.tar.gz", "https://w3c.github.io/rdf-tests/rdf/rdf11/rdf-xml/", ReadRDFXML)
}

// TestEntities checks that the entities of a document type are used, as many OWL files need.
func TestEntities(t *testing.T) {
	g, err := ReadRDFXML(`<?xml version="1.0"?>
<!DOCTYPE rdf:RDF [ <!ENTITY owl "http://www.w3.org/2002/07/owl#" > ]>
<rdf:RDF xmlns:rdf="http://www.w3.org/1999/02/22-rdf-syntax-ns#">
<rdf:Description rdf:about="http://x/A"><rdf:type rdf:resource="&owl;Class"/></rdf:Description></rdf:RDF>`, "")
	if err != nil || !g.Has(I("http://x/A"), I(RDF+"type"), I(OWL+"Class")) {
		t.Fatal(err, g)
	}
	if _, err := ReadRDFXML(`<!DOCTYPE a [ <!ENTITY b "&c;&c;"> ]><a/>`, ""); err == nil {
		t.Fatal("entities inside entities have to be refused")
	}
}

// rdfxml is an RDF/XML document around some elements.
func rdfxml(attrs, in string) string {
	return `<rdf:RDF xmlns:rdf="` + RDF + `" xmlns:e="http://e/"` + attrs + ">" + in + "</rdf:RDF>"
}

// TestLongNamespace: a namespace may be used any number of times, in names, references and XML literals, without taking
// its length in memory for each.
func TestLongNamespace(t *testing.T) {
	ns := "http://x/" + strings.Repeat("a", 1900) + "/"
	times := func(n int, text string) string {
		var b strings.Builder
		for i := range n {
			b.WriteString(strings.ReplaceAll(text, "#", strconv.Itoa(i)))
		}
		return b.String()
	}
	declared := ` xmlns:p="` + ns + `" xml:base="` + ns + `"`
	in := func(tag, text string) string { return rdfxml(declared, "<"+tag+">"+text+"</"+tag+">") }
	literal := `<e:p rdf:parseType="Literal">` + times(40000, "<p:a/>") + "</e:p>"
	turtle := "@prefix p: <" + ns + "> .\n@base <" + ns + "> .\n"
	for name, c := range map[string]struct {
		read func(text, base string) (*Graph, error)
		doc  string
		fits bool
	}{
		"elements":          {ReadRDFXML, in("rdf:Description", times(40000, "<p:a#/>")), false},
		"references":        {ReadRDFXML, rdfxml(declared, times(40000, `<e:T rdf:about="a#"/>`)), false},
		"XML literal":       {ReadRDFXML, in("e:T", literal), false},
		"one name":          {ReadRDFXML, rdfxml(declared, times(40000, `<p:T rdf:about="http://y/#"/>`)), true},
		"turtle names":      {ReadTurtle, turtle + times(40000, "p:a# p:b 1 .\n"), false},
		"turtle references": {ReadTurtle, turtle + times(40000, "<a#> p:b 1 .\n"), false},
		"turtle, one name":  {ReadTurtle, turtle + times(40000, "<http://y/#> p:b p:c .\n"), true},
	} {
		var before, after runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&before)
		g, err := c.read(c.doc, "")
		runtime.GC()
		runtime.ReadMemStats(&after)
		if (err == nil) != c.fits || err != nil && !strings.Contains(err.Error(), "names of the document") {
			t.Errorf("%s: %v", name, err)
		}
		if held := (int64(after.HeapAlloc) - int64(before.HeapAlloc)) >> 20; held > 60 {
			t.Errorf("%s: %d MB held for %d KB", name, held, len(c.doc)>>10)
		}
		runtime.KeepAlive(g)
	}
	for _, line := range []string{"@prefix p: <http://" + ns + ns + "> .", "@base <http://" + ns + ns + "> ."} {
		if _, err := ReadTurtle(line, ""); err == nil || !strings.Contains(err.Error(), "longer than") {
			t.Errorf("a namespace of 3800 letters: %v", err)
		}
	}
}

// TestGrowingDocuments: a small document that would take hundreds of times its size in memory is refused or read
// without that.
func TestGrowingDocuments(t *testing.T) {
	entity := func(size, uses int) string {
		return `<!DOCTYPE r [<!ENTITY a "` + strings.Repeat("x", size) + `">]>` + rdfxml("",
			`<e:T rdf:about="http://x/a"><e:p>`+strings.Repeat("&a;", uses)+`</e:p></e:T>`)
	}
	if _, err := ReadRDFXML(entity(20000, 10000), ""); err == nil || !strings.Contains(err.Error(), "entities") {
		t.Errorf("a long entity used often: %v", err)
	}
	if g, err := ReadRDFXML(entity(20000, 10), ""); err != nil || g.Len() != 2 {
		t.Errorf("a long entity: %v", err)
	}
	long := strings.Repeat("x", 5000)
	for _, attr := range []string{` xmlns:l="` + long + `"`, ` xml:base="http://` + long + `"`} {
		if _, err := ReadRDFXML(rdfxml(attr, ""), ""); err == nil || !strings.Contains(err.Error(), "longer than") {
			t.Errorf("a long name: %v", err)
		}
	}
	var attrs, in strings.Builder
	for i := range 2000 {
		fmt.Fprintf(&attrs, ` xmlns:p%d="h%d"`, i, i)
		fmt.Fprintf(&in, `<f:T xmlns:f="h/%d"/>`, i)
	}
	doc := rdfxml(attrs.String(), in.String())
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	g, err := ReadRDFXML(doc, "")
	runtime.ReadMemStats(&after)
	if err != nil || g.Len() != 2000 {
		t.Fatal(err)
	}
	if used := (after.TotalAlloc - before.TotalAlloc) >> 20; used > 50 {
		t.Errorf("many namespaces: a document of %d KB took %d MB", len(doc)>>10, used)
	}
}

// TestLanguage: xml:lang holds a language and nothing that could be read as another statement in an export.
func TestLanguage(t *testing.T) {
	doc := func(lang string) string {
		return rdfxml("", `<rdf:Description rdf:about="http://x/a" xml:lang="fr"><e:p xml:lang="`+lang+
			`">z</e:p></rdf:Description>`)
	}
	for lang, want := range map[string]string{"en-GB": "en-gb", "": ""} {
		g, err := ReadRDFXML(doc(lang), "")
		if err != nil || !g.Has(I("http://x/a"), I("http://e/p"), Term{Kind: Literal, Value: "z", Lang: want}) {
			t.Errorf("%q: %v, %v", lang, g, err)
		}
	}
	if _, err := ReadRDFXML(doc("en . &lt;http://evil/s&gt; &lt;http://evil/p&gt; 1 "), ""); err == nil {
		t.Error("a statement in a language has to be refused")
	}
}

// TestCircles: blank nodes that point at each other are all written, also the ones that hang on a circle.
func TestCircles(t *testing.T) {
	for _, doc := range []string{
		`_:a <http://x/p> _:b . _:b <http://x/p> _:a . <http://x/s> <http://x/p> "z" .`,
		`_:a <http://x/p> _:a, [ <http://x/q> ( 1 2 ) ] .`,
		`_:a <` + RDF + `first> 1 ; <` + RDF + `rest> _:a .`,
		`<http://x/s> <http://x/p> [ <http://x/q> [ <http://x/r> 1 ] ] .`,
	} {
		g, err := ReadTurtle(doc, "")
		if err != nil {
			t.Fatal(err)
		}
		back, err := ReadTurtle(g.Turtle(), "")
		if err != nil || back.Len() != g.Len() {
			t.Errorf("%s came back as %s, %v", doc, g.Turtle(), err)
		}
	}
}

// TestResolveIRI checks the examples of RFC 3986, section 5.4.
func TestResolveIRI(t *testing.T) {
	for ref, want := range map[string]string{"g:h": "g:h", "g": "http://a/b/c/g", "./g": "http://a/b/c/g",
		"g/": "http://a/b/c/g/", "/g": "http://a/g", "//g": "http://g", "?y": "http://a/b/c/d;p?y",
		"g?y": "http://a/b/c/g?y", "#s": "http://a/b/c/d;p?q#s", "": "http://a/b/c/d;p?q", ".": "http://a/b/c/",
		"..": "http://a/b/", "../g": "http://a/b/g", "../..": "http://a/", "../../../g": "http://a/g",
		"g;x=1/../y": "http://a/b/c/y"} {
		if got := resolveIRI("http://a/b/c/d;p?q", ref); got != want {
			t.Errorf("%q: got %s, want %s", ref, got, want)
		}
	}
}

// Tests of the datatypes: which texts have the same value, and the order of dates outside the years 1 to 9999.

// TestValue compares pairs of literals by value.
func TestValue(t *testing.T) {
	for _, c := range []struct {
		aType, a, bType, b string
		same               bool
	}{
		{"integer", "1", "integer", "01", true},
		{"integer", "1", "int", "+1", true},
		{"integer", "1", "decimal", "1.00", true},
		{"decimal", ".5", "decimal", "0.50", true},
		{"integer", "1", "integer", "2", false},
		{"integer", "1", "double", "1", false},
		{"double", "1e2", "double", "100.0", true},
		{"double", "-0", "double", "0", true},
		{"float", "0.1", "float", "0.10000000149", true},
		{"boolean", "1", "boolean", "true", true},
		{"boolean", "0", "boolean", "true", false},
		{"dateTime", "2020-01-01T00:00:00Z", "dateTime", "2020-01-01T02:00:00.0+02:00", true},
		{"dateTime", "2020-01-01T00:00:00Z", "dateTime", "2020-01-01T00:00:00", false},
		{"dateTime", "2019-12-31T24:00:00", "dateTime", "2020-01-01T00:00:00", true},
		{"dateTimeStamp", "2020-01-01T00:00:00Z", "dateTime", "2020-01-01T00:00:00Z", true},
		{"date", "2020-01-01Z", "date", "2020-01-01+00:00", true},
		{"date", "2020-01-01", "dateTime", "2020-01-01T00:00:00", false},
	} {
		x, okX := XSDValue(c.aType, c.a)
		y, okY := XSDValue(c.bType, c.b)
		if !okX || !okY || (x == y) != c.same {
			t.Errorf("%s %q is %q, %s %q is %q, the same: want %v", c.aType, c.a, x, c.bType, c.b, y, c.same)
		}
	}
	for _, text := range []string{"integer 1.0", "boolean yes", "decimal 1e3", "string 1", "date 2021-02-29"} {
		kind, v, _ := strings.Cut(text, " ")
		if got, ok := XSDValue(kind, v); ok {
			t.Errorf("%s has the value %q", text, got)
		}
	}
}

// TestTimeOrder reads dates in their order, from long before year 1 to long after year 9999.
func TestTimeOrder(t *testing.T) {
	days := []string{"-123456789012345678901-01-01", "-0401-02-28", "-0044-03-15", "0000-02-29", "0001-01-01",
		"1969-12-31", "2000-02-29", "2020-01-01", "9999-12-31", "12020-01-01", "123456789012345678901-01-01"}
	for i := 1; i < len(days); i++ {
		x, _, okX := XSDTime("date", days[i-1])
		y, _, okY := XSDTime("date", days[i])
		if !okX || !okY || x.Cmp(y) >= 0 {
			t.Errorf("%s does not come before %s", days[i-1], days[i])
		}
	}
	for _, bad := range []string{"02020-01-01", "202-01-01", "2020-13-01", "2021-02-29", "1900-02-29", "2020-1-1",
		"2020-01-01+15:00", "+2020-01-01"} {
		if _, _, ok := XSDTime("date", bad); ok {
			t.Errorf("%s is no date", bad)
		}
	}
	for _, bad := range []string{"2020-01-01T24:00:01", "2020-01-01T24:00:00.5", "2020-01-01T10:00:00,5",
		"2020-01-01T25:00:00", "2020-01-01"} {
		if _, _, ok := XSDTime("dateTime", bad); ok {
			t.Errorf("%s is no moment", bad)
		}
	}
}

// The W3C SHACL Core tests, and what the suite does not cover.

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
func graph(t *testing.T, files map[string]string, iri string) *Graph {
	t.Helper()
	text, ok := files[strings.TrimPrefix(iri, base)]
	if !ok {
		t.Fatalf("%s is missing", iri)
	}
	g, err := ReadTurtle(text, iri)
	if err != nil {
		t.Fatalf("%s: %v", iri, err)
	}
	return g
}

// line writes one result for comparison. Blank nodes have no name to compare.
func line(focus Term, p *ShapePath, value *Term, severity, component string, shape Term) string {
	show := func(t Term) string {
		if t.Kind == BNode {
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
func expected(t *testing.T, g *Graph, report Term) []string {
	t.Helper()
	var out []string
	for _, r := range g.Objects(report, sh("result")) {
		one := func(n string) Term {
			v, _ := g.Value(r, sh(n))
			return v
		}
		var p *ShapePath
		if n, ok := g.Value(r, sh("resultPath")); ok {
			var err error
			if p, err = readPath(g, n, 0); err != nil {
				t.Fatal(err)
			}
		}
		var value *Term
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
		for _, x := range g.Subjects(rdfType, I(sht+"Validate")) {
			n++
			action, _ := g.Value(x, I(mf+"action"))
			result, _ := g.Value(x, I(mf+"result"))
			data, _ := g.Value(action, I(sht+"dataGraph"))
			shapes, _ := g.Value(action, I(sht+"shapesGraph"))
			parsed, err := ParseShapes(graph(t, files, shapes.Value))
			if err != nil {
				t.Errorf("%s: %v", file, err)
				continue
			}
			rep, err := ValidateShapes(t.Context(), graph(t, files, data.Value), parsed, nil)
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
	g, err := ReadTurtle(prefixes+text, "")
	if err != nil {
		t.Fatal(err)
	}
	return ParseShapes(g)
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
	data, _ := ReadTurtle("<http://x/n> <http://x/p> <http://x/n> .", "")
	if _, err := ValidateShapes(t.Context(), data, shapes, nil); !errors.Is(err, ErrTooMuch) {
		t.Fatal(err)
	}
}

// TestCompare checks the order of literals.
func TestCompare(t *testing.T) {
	lit := func(s string) Term {
		v, dt, _ := strings.Cut(s, "^")
		return Typed(v, XSD+dt)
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
