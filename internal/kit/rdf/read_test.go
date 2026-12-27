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
