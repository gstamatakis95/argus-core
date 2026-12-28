// The W3C test cases for OWL 2: documents that must have a contradiction or must not, and documents from which another
// one must follow or must not.

package owl

import (
	"compress/gzip"
	"io"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	reasonerv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/reasoner/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rdf"
	"github.com/gstamatakis95/argus-knowledge-base/internal/reasoner/engine"
)

// vocabulary is the namespace of the terms that describe the tests.
const vocabulary = "http://www.w3.org/2007/OWL/testOntology#"

// The ways a test can end. A wrong answer is never allowed. The others say how much of OWL 2 is covered.
const (
	right   = "right"
	wrong   = "wrong"
	missed  = "missed"
	refused = "refused"
)

// w3c is one test case of the suite.
type w3c struct {
	name     string
	kinds    []string
	about    []string
	profiles []string
	premise  string
	says     string
	saysNot  string
}

// cases reads the test cases that are written in RDF/XML. Rejected ones are not in the file.
func cases(t *testing.T) []w3c {
	t.Helper()
	f, err := os.Open("testdata/w3c-owl2.rdf.gz")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	z, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	text, err := io.ReadAll(z)
	if err != nil {
		t.Fatal(err)
	}
	g, err := rdf.ReadRDFXML(plain(string(text)), "http://owl.semanticweb.org/")
	if err != nil {
		t.Fatal(err)
	}
	var out []w3c
	for _, s := range g.Subjects(rdfType, rdf.I(vocabulary+"TestCase")) {
		c := w3c{name: one(g, s, "identifier"), premise: one(g, s, "rdfXmlPremiseOntology"),
			says: one(g, s, "rdfXmlConclusionOntology"), saysNot: one(g, s, "rdfXmlNonConclusionOntology")}
		for _, p := range []string{"species", "semantics"} {
			for _, o := range g.Objects(s, rdf.I(vocabulary+p)) {
				c.about = append(c.about, strings.TrimPrefix(o.Value, vocabulary))
			}
		}
		for _, k := range g.Objects(s, rdfType) {
			c.kinds = append(c.kinds, strings.TrimPrefix(k.Value, vocabulary))
		}
		for _, p := range g.Objects(s, rdf.I(vocabulary+"profile")) {
			c.profiles = append(c.profiles, strings.TrimPrefix(p.Value, vocabulary))
		}
		if c.premise != "" {
			out = append(out, c)
		}
	}
	slices.SortFunc(out, func(a, b w3c) int { return strings.Compare(a.name, b.name) })
	return out
}

// plain replaces the entities a document declares for itself, which the reader does not know.
func plain(text string) string {
	for _, m := range regexp.MustCompile(`<!ENTITY\s+(\S+)\s+["']([^"']*)["']\s*>`).FindAllStringSubmatch(text, -1) {
		text = strings.ReplaceAll(text, "&"+m[1]+";", m[2])
	}
	return text
}

// one is the first value a test case has for a term of the vocabulary.
func one(g *rdf.Graph, s rdf.Term, name string) string {
	v, _ := g.Value(s, rdf.I(vocabulary+name))
	return v.Value
}

// named gives the things of a graph that have no name one. What follows about the others stays the same.
func named(g *rdf.Graph) *rdf.Graph {
	things := map[rdf.Term]bool{}
	for _, t := range g.Triples() {
		if t.P == rdfType && (!builtin(t.O) || t.O == owl("Thing") || t.O == owl("Nothing")) || !builtin(t.P) {
			things[t.S], things[t.O] = true, t.P != rdfType
		}
	}
	name := func(t rdf.Term) rdf.Term {
		if t.Kind == rdf.BNode && things[t] {
			return rdf.I("http://example.org/unnamed/" + t.Value)
		}
		return t
	}
	out := rdf.NewGraph()
	for _, t := range g.Triples() {
		out.Add(name(t.S), t.P, name(t.O))
	}
	return out
}

// conclusion reads what a test asks about. The second result tells whether statements can ask all of it: they cannot
// ask for annotations, the datatypes of a property, or nothing at all. What kind of property a word is can be said in
// the premise alone.
func (c w3c) conclusion(t *testing.T, text string) ([]*reasonerv1.Statement, bool) {
	t.Helper()
	doc := read(t, c.name, text, func(g *rdf.Graph) *rdf.Graph {
		from, err := rdf.ReadRDFXML(plain(c.premise), "http://example.org/"+c.name)
		if err != nil {
			t.Fatal(err)
		}
		for _, k := range []string{"ObjectProperty", "DatatypeProperty"} {
			for _, p := range from.Subjects(rdfType, owl(k)) {
				g.Add(p, rdfType, owl(k))
			}
		}
		return g
	})
	for _, x := range doc.Terms {
		if len(x.Datatypes) > 0 {
			return nil, false
		}
	}
	return doc.Statements, len(doc.Skipped)+doc.Annotations == 0 && len(doc.Statements) > 0
}

// read reads one document of a test case after a change to its graph.
func read(t *testing.T, name, text string, change func(*rdf.Graph) *rdf.Graph) *Document {
	t.Helper()
	g, err := rdf.ReadRDFXML(plain(text), "http://example.org/"+name)
	if err != nil {
		t.Logf("%s: %v", name, err)
		return &Document{Skipped: []Skipped{{Text: name, Reason: err.Error()}}}
	}
	return Read(change(g))
}

// ends runs a test case as one kind of test. Statements the rules cannot use are left out, as an import does.
func (c w3c) ends(t *testing.T, kind string) string {
	t.Helper()
	doc := read(t, c.name, c.premise, named)
	sts, bad := doc.Statements, engine.Refused(doc.Statements)
	for _, b := range slices.Backward(bad) {
		sts = slices.Delete(sts, b.Index, b.Index+1)
	}
	whole := len(doc.Skipped)+len(bad) == 0
	b, err := engine.NewBase(sts)
	if err != nil {
		t.Fatalf("%s: %v", c.name, err)
	}
	switch kind {
	case "ConsistencyTest":
		return denies(!b.Model.Consistent(), whole)
	case "InconsistencyTest":
		return asserts(!b.Model.Consistent(), whole)
	case "PositiveEntailmentTest":
		goals, all := c.conclusion(t, c.says)
		return asserts(all && follows(b, goals), whole && all)
	}
	goals, all := c.conclusion(t, c.saysNot)
	return denies(all && follows(b, goals), whole && all)
}

// asserts is how a test ends that expects a conclusion.
func asserts(got, whole bool) string {
	switch {
	case got:
		return right
	case whole:
		return missed
	}
	return refused
}

// denies is how a test ends that expects that there is no conclusion.
func denies(got, whole bool) string {
	switch {
	case got:
		return wrong
	case whole:
		return right
	}
	return refused
}

// follows tells whether every statement follows. Everything follows from a contradiction.
func follows(b *engine.Base, sts []*reasonerv1.Statement) bool {
	for _, st := range sts {
		v, err := b.Ask(st)
		if b.Model.Consistent() && (err != nil || v.Truth != reasonerv1.Truth_TRUTH_YES) {
			return false
		}
	}
	return true
}

// disputed is a test that the reasoner answers against the suite. Its status in the suite is "proposed", not
// "approved": it says that a car is not an automobile right after the two classes are said to be the same.
const disputed = "WebOnt-Ontology-003"

// results are how many tests of each set and kind end right, missed and refused. A change that moves a number has to
// change it here, and in docs/pages/reasoner.html.
var results = map[string][3]int{
	"DL ConsistencyTest":            {108, 0, 91},
	"DL InconsistencyTest":          {18, 1, 70},
	"DL PositiveEntailmentTest":     {41, 2, 43},
	"DL NegativeEntailmentTest":     {4, 0, 7},
	"EL ConsistencyTest":            {61, 0, 7},
	"EL InconsistencyTest":          {9, 0, 2},
	"EL PositiveEntailmentTest":     {15, 0, 13},
	"EL NegativeEntailmentTest":     {2, 0, 1},
	"RL ConsistencyTest":            {67, 0, 5},
	"RL InconsistencyTest":          {11, 0, 0},
	"RL PositiveEntailmentTest":     {17, 0, 11},
	"RL NegativeEntailmentTest":     {3, 0, 1},
	"beyond ConsistencyTest":        {112, 0, 27},
	"beyond InconsistencyTest":      {19, 2, 3},
	"beyond PositiveEntailmentTest": {53, 10, 53},
	"beyond NegativeEntailmentTest": {3, 0, 3},
}

// sets lists the sets of results a test case counts in.
func (c w3c) sets() []string {
	if !slices.Contains(c.about, "DL") {
		return []string{"beyond"}
	}
	out := []string{"DL"}
	for _, p := range []string{"EL", "RL"} {
		if slices.Contains(c.profiles, p) {
			out = append(out, p)
		}
	}
	return out
}

// TestW3C runs every test case that counts under the direct semantics of OWL 2, which this reasoner follows. The sets
// are the documents within OWL 2 DL, the two profiles the rules are made for, and the documents outside of OWL 2 DL.
func TestW3C(t *testing.T) {
	kinds := []string{"ConsistencyTest", "InconsistencyTest", "PositiveEntailmentTest", "NegativeEntailmentTest"}
	got := map[string]map[string]int{}
	for _, c := range cases(t) {
		for _, k := range c.kinds {
			if !slices.Contains(c.about, "DIRECT") || !slices.Contains(kinds, k) {
				continue
			}
			end := c.ends(t, k)
			switch {
			case end == wrong && c.name != disputed:
				t.Errorf("%s: %s is answered wrongly", c.name, k)
			case end != right:
				t.Logf("%s: %s %s", end, k, c.name)
			}
			for _, s := range c.sets() {
				if got[s+" "+k] == nil {
					got[s+" "+k] = map[string]int{}
				}
				got[s+" "+k][end]++
			}
		}
	}
	for s, want := range results {
		if n := [3]int{got[s][right], got[s][missed], got[s][refused]}; n != want {
			t.Errorf("%s: right, missed, refused are %v, want %v", s, n, want)
		}
	}
	if len(got) != len(results) {
		t.Errorf("%d sets of results, want %d", len(got), len(results))
	}
}
