// The reader and the reasoner against ELK, the reasoner that the Gene Ontology is released with, on a whole published
// ontology. It needs Java, so it runs only where ARGUS_TEST_ELK names elk.jar and ARGUS_TEST_ONTOLOGY a file in
// RDF/XML. The jar is in elk-distribution-cli on Maven Central, go.owl is at http://purl.obolibrary.org/obo/go.owl.

package owl

import (
	"bufio"
	"fmt"
	"maps"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	reasonerv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/reasoner/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rdf"
	"github.com/gstamatakis95/argus-knowledge-base/internal/reasoner/engine"
)

// asked is the start of the names of the classes that stand for a question.
const asked = "http://example.org/asked/"

// iri writes a name in functional syntax.
func iri(name string) string {
	if name == Thing || name == Nothing {
		return name
	}
	return "<" + name + ">"
}

// each writes a list of expressions.
func each(l *reasonerv1.ClassList) string {
	out := make([]string, len(l.GetItems()))
	for i, e := range l.GetItems() {
		out[i] = expression(e)
	}
	return strings.Join(out, " ")
}

// expression writes a class expression in functional syntax. Those that ELK does not know are not written.
func expression(e *reasonerv1.ClassExpr) string {
	switch v := e.GetExpr().(type) {
	case *reasonerv1.ClassExpr_Named:
		return iri(v.Named)
	case *reasonerv1.ClassExpr_And:
		return "ObjectIntersectionOf(" + each(v.And) + ")"
	case *reasonerv1.ClassExpr_Some:
		return "ObjectSomeValuesFrom(" + iri(v.Some.GetProperty()) + " " + expression(v.Some.GetFiller()) + ")"
	}
	return ""
}

// axiom writes a statement in functional syntax, empty for the kinds of statements that ELK does not know.
func axiom(st *reasonerv1.Statement) string {
	switch a := st.GetAxiom().(type) {
	case *reasonerv1.Statement_SubClassOf:
		return "SubClassOf(" + expression(a.SubClassOf.GetSub()) + " " + expression(a.SubClassOf.GetSup()) + ")"
	case *reasonerv1.Statement_EquivalentClasses:
		return "EquivalentClasses(" + each(a.EquivalentClasses) + ")"
	case *reasonerv1.Statement_DisjointClasses:
		return "DisjointClasses(" + each(a.DisjointClasses) + ")"
	case *reasonerv1.Statement_SubPropertyOf:
		var chain []string
		for _, p := range a.SubPropertyOf.GetChain() {
			chain = append(chain, iri(p))
		}
		sub := strings.Join(chain, " ")
		if len(chain) > 1 {
			sub = "ObjectPropertyChain(" + sub + ")"
		}
		return "SubObjectPropertyOf(" + sub + " " + iri(a.SubPropertyOf.GetSup()) + ")"
	case *reasonerv1.Statement_Domain:
		return "ObjectPropertyDomain(" + iri(a.Domain.GetProperty()) + " " + expression(a.Domain.GetDomain()) + ")"
	case *reasonerv1.Statement_Characteristic:
		if a.Characteristic.GetCharacteristic() == reasonerv1.Characteristic_CHARACTERISTIC_TRANSITIVE {
			return "TransitiveObjectProperty(" + iri(a.Characteristic.GetProperty()) + ")"
		}
	}
	return ""
}

// gap is what is left in an axiom where something could not be written.
var gap = regexp.MustCompile(`^$| \)|\( |  `)

// shared keeps the statements that both reasoners know. An expression that ELK does not know leaves a gap.
func shared(sts []*reasonerv1.Statement) []*reasonerv1.Statement {
	return slices.DeleteFunc(slices.Clone(sts), func(st *reasonerv1.Statement) bool {
		return gap.MatchString(axiom(st))
	})
}

// sameClasses is the statement that two expressions are the same class.
func sameClasses(a, b *reasonerv1.ClassExpr) *reasonerv1.Statement {
	return &reasonerv1.Statement{Axiom: &reasonerv1.Statement_EquivalentClasses{
		EquivalentClasses: &reasonerv1.ClassList{Items: []*reasonerv1.ClassExpr{a, b}}}}
}

// questions are classes of the form "some p of C", so that comparing the hierarchies compares what is part of what.
func questions(doc *Document, n int) []*reasonerv1.Statement {
	var classes, properties []string
	for _, t := range doc.Terms {
		switch t.Kind {
		case class:
			classes = append(classes, t.IRI)
		case object:
			properties = append(properties, t.IRI)
		}
	}
	r := rand.New(rand.NewPCG(1, 2))
	var out []*reasonerv1.Statement
	for i := range n {
		c, p := classes[r.IntN(len(classes))], properties[i%len(properties)]
		out = append(out, sameClasses(engine.Named(fmt.Sprintf("%s%d", asked, i)),
			engine.SomeExpr(p, engine.Named(c))))
	}
	return out
}

// hidden leaves out the stated parents of every class that has a definition, so that they have to be found.
func hidden(sts []*reasonerv1.Statement) []*reasonerv1.Statement {
	defined := map[string]bool{}
	for _, st := range sts {
		for _, e := range st.GetEquivalentClasses().GetItems() {
			defined[e.GetNamed()] = true
		}
	}
	return slices.DeleteFunc(slices.Clone(sts), func(st *reasonerv1.Statement) bool {
		s := st.GetSubClassOf()
		return s.GetSup().GetNamed() != "" && s.GetSub().GetNamed() != "" && defined[s.GetSub().GetNamed()]
	})
}

// elk runs ELK and returns the direct parents it finds for each class.
func elk(t *testing.T, jar string, sts []*reasonerv1.Statement) map[string][]string {
	t.Helper()
	in, out := filepath.Join(t.TempDir(), "in.ofn"), filepath.Join(t.TempDir(), "out.ofn")
	var b strings.Builder
	b.WriteString("Prefix(owl:=<http://www.w3.org/2002/07/owl#>)\nOntology(<http://example.org/o>\n")
	for _, st := range sts {
		b.WriteString(axiom(st) + "\n")
	}
	b.WriteString(")\n")
	if err := os.WriteFile(in, []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	if msg, err := exec.Command("java", "-Xmx8g", "-jar", jar, "-c", "-i", in, "-o", out).CombinedOutput(); err != nil {
		t.Fatalf("%v: %.2000s", err, msg)
	}
	f, err := os.Open(out)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	return parents(t, f)
}

// parents reads the hierarchy that ELK writes.
func parents(t *testing.T, f *os.File) map[string][]string {
	t.Helper()
	word := regexp.MustCompile(`<[^>]*>|owl:\w+`)
	up := map[string][]string{}
	lines := bufio.NewScanner(f)
	lines.Buffer(nil, 64<<20)
	for lines.Scan() {
		kind, rest, _ := strings.Cut(lines.Text(), "(")
		names := word.FindAllString(rest, -1)
		for i, n := range names {
			names[i] = strings.Replace(strings.Trim(n, "<>"), rdf.OWL, "owl:", 1)
		}
		switch kind {
		case "SubClassOf":
			up[names[0]] = append(up[names[0]], names[1])
		case "EquivalentClasses":
			for i, n := range names {
				up[n] = append(up[n], names[(i+1)%len(names)])
			}
		}
	}
	if err := lines.Err(); err != nil {
		t.Fatal(err)
	}
	return up
}

// above lists everything that can be reached from a class.
func above(up map[string][]string, from string) map[string]bool {
	seen, next := map[string]bool{}, slices.Clone(up[from])
	for len(next) > 0 {
		c := next[len(next)-1]
		next = next[:len(next)-1]
		if !seen[c] {
			seen[c] = true
			next = append(next, up[c]...)
		}
	}
	delete(seen, from)
	delete(seen, Thing)
	return seen
}

// TestAgainstELK compares the hierarchies of a published ontology, together with classes that ask what is part of what:
// as it is published, and without the parents that its authors let a reasoner add.
func TestAgainstELK(t *testing.T) {
	jar, path := os.Getenv("ARGUS_TEST_ELK"), os.Getenv("ARGUS_TEST_ONTOLOGY")
	if jar == "" || path == "" {
		t.Skip("ARGUS_TEST_ELK or ARGUS_TEST_ONTOLOGY is not set")
	}
	text, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	g, err := rdf.ReadRDFXML(string(text), "http://example.org/")
	if err != nil {
		t.Fatal(err)
	}
	doc := Read(g)
	t.Logf("%d terms, %d statements, %d skipped", len(doc.Terms), len(doc.Statements), len(doc.Skipped))
	asking := questions(doc, 2000)
	stated := shared(doc.Statements)
	for name, sts := range map[string][]*reasonerv1.Statement{"as published": stated,
		"without the parents of defined classes": hidden(stated)} {
		t.Run(name, func(t *testing.T) { compare(t, jar, slices.Concat(sts, asking)) })
	}
}

// found is what this reasoner says about a base: the classes above each class, and the classes without members.
func found(b *engine.Base) (up map[string]map[string]bool, empty map[string]bool) {
	up, empty = map[string]map[string]bool{}, map[string]bool{Nothing: true}
	for f := range b.Model.Facts() {
		if f.Relation != engine.IsA {
			continue
		}
		if up[f.Subject] == nil {
			up[f.Subject] = map[string]bool{}
		}
		up[f.Subject][f.Object] = true
	}
	for _, c := range b.Conflicts() {
		empty[c.Subject] = true
	}
	return up, empty
}

// compare asks both reasoners for everything above every class.
func compare(t *testing.T, jar string, sts []*reasonerv1.Statement) {
	t.Helper()
	start := time.Now()
	b, err := engine.NewBase(sts)
	if err != nil {
		t.Fatal(err)
	}
	took := time.Since(start)
	here, empty := found(b)
	up := elk(t, jar, sts)
	both, answers := 0, 0
	for c := range up {
		there := above(up, c)
		if none := c == Nothing || there[Nothing]; none != empty[c] {
			t.Errorf("%s can have no member: %v for ELK", c, none)
		} else if none {
			continue
		}
		for d := range there {
			if strings.HasPrefix(d, asked) {
				answers++
			}
		}
		if !maps.Equal(there, here[c]) {
			t.Errorf("above %s: %v for ELK, %v here", c, there, here[c])
		}
		both += len(there)
	}
	for c := range here {
		if up[c] == nil {
			t.Errorf("ELK knows nothing about %s", c)
		}
	}
	t.Logf("%d statements, %d classes, %d can have no member, model built in %v", len(sts), len(up), len(empty)-1,
		took.Round(time.Millisecond))
	t.Logf("%d conclusions of ELK, %d of them about relations", both, answers)
}
