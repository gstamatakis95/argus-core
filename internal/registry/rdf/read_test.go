// The W3C test suites of Turtle and RDF/XML, and relative IRIs.

package rdf

import (
	"archive/tar"
	"compress/gzip"
	"errors"
	"io"
	"os"
	"path"
	"slices"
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

// TestResolveIRI checks the examples of RFC 3986, section 5.4.
func TestResolveIRI(t *testing.T) {
	for ref, want := range map[string]string{"g:h": "g:h", "g": "http://a/b/c/g", "./g": "http://a/b/c/g",
		"g/": "http://a/b/c/g/", "/g": "http://a/g", "//g": "http://g", "?y": "http://a/b/c/d;p?y",
		"g?y": "http://a/b/c/g?y", "#s": "http://a/b/c/d;p?q#s", "": "http://a/b/c/d;p?q", ".": "http://a/b/c/",
		"..": "http://a/b/", "../g": "http://a/b/g", "../..": "http://a/", "../../../g": "http://a/g",
		"g;x=1/../y": "http://a/b/c/y"} {
		if got := ResolveIRI("http://a/b/c/d;p?q", ref); got != want {
			t.Errorf("%q: got %s, want %s", ref, got, want)
		}
	}
}
