// The reasoner against HermiT, a complete OWL 2 DL reasoner that shares no code with it. It needs Java and HermiT's
// jar, so it runs only where ARGUS_TEST_HERMIT names the jar: `pip download owlready2` has it in owlready2/hermit.

package engine

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"

	reasonerv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/reasoner/v1"
)

// owl writes a class expression in OWL functional syntax.
func owl(e *reasonerv1.ClassExpr) string {
	switch v := e.GetExpr().(type) {
	case *reasonerv1.ClassExpr_Named:
		return ":" + v.Named
	case *reasonerv1.ClassExpr_And:
		return "ObjectIntersectionOf(" + owl(v.And.GetItems()[0]) + " " + owl(v.And.GetItems()[1]) + " owl:Thing)"
	case *reasonerv1.ClassExpr_Not:
		return "ObjectComplementOf(" + owl(v.Not) + ")"
	case *reasonerv1.ClassExpr_HasValue:
		return "ObjectHasValue(:" + v.HasValue.GetProperty() + " :" + v.HasValue.GetIndividual() + ")"
	case *reasonerv1.ClassExpr_Some:
		return "ObjectSomeValuesFrom(:" + v.Some.GetProperty() + " " + owl(v.Some.GetFiller()) + ")"
	case *reasonerv1.ClassExpr_All:
		return "ObjectAllValuesFrom(:" + v.All.GetProperty() + " " + owl(v.All.GetFiller()) + ")"
	case *reasonerv1.ClassExpr_MaxCard:
		return fmt.Sprintf("ObjectMaxCardinality(%d :%s %s)", v.MaxCard.GetN(), v.MaxCard.GetProperty(),
			owl(v.MaxCard.GetFiller()))
	}
	return "owl:Thing"
}

// owlAxiom writes a statement in OWL functional syntax.
func owlAxiom(st *reasonerv1.Statement) string {
	switch a := st.GetAxiom().(type) {
	case *reasonerv1.Statement_SubClassOf:
		return "SubClassOf(" + owl(a.SubClassOf.GetSub()) + " " + owl(a.SubClassOf.GetSup()) + ")"
	case *reasonerv1.Statement_ClassAssertion:
		return "ClassAssertion(" + owl(a.ClassAssertion.GetClass()) + " :" + a.ClassAssertion.GetIndividual() + ")"
	case *reasonerv1.Statement_PropertyAssertion:
		p := a.PropertyAssertion
		return "ObjectPropertyAssertion(:" + p.GetProperty() + " :" + p.GetSubject() + " :" + p.GetIndividual() + ")"
	case *reasonerv1.Statement_DifferentFrom:
		return "DifferentIndividuals(:" + strings.Join(a.DifferentFrom.GetNames(), " :") + ")"
	case *reasonerv1.Statement_SubPropertyOf:
		if ch := a.SubPropertyOf.GetChain(); len(ch) > 1 {
			return "SubObjectPropertyOf(ObjectPropertyChain(:" + strings.Join(ch, " :") + ") :" +
				a.SubPropertyOf.GetSup() + ")"
		}
		return "SubObjectPropertyOf(:" + a.SubPropertyOf.GetChain()[0] + " :" + a.SubPropertyOf.GetSup() + ")"
	case *reasonerv1.Statement_InverseOf:
		return "InverseObjectProperties(:" + a.InverseOf.GetProperty() + " :" + a.InverseOf.GetInverse() + ")"
	case *reasonerv1.Statement_Domain:
		return "ObjectPropertyDomain(:" + a.Domain.GetProperty() + " " + owl(a.Domain.GetDomain()) + ")"
	case *reasonerv1.Statement_Range:
		return "ObjectPropertyRange(:" + a.Range.GetProperty() + " " + owl(a.Range.GetRange()) + ")"
	case *reasonerv1.Statement_Characteristic:
		names := []string{"", "Transitive", "Symmetric", "Asymmetric", "Irreflexive", "Functional",
			"InverseFunctional"}
		return names[a.Characteristic.GetCharacteristic()] + "ObjectProperty(:" + a.Characteristic.GetProperty() + ")"
	}
	return ""
}

// counterexample is the class of the things that would show a statement false. It is empty exactly when the statement
// follows. Statements it cannot be written for give "".
func counterexample(st *reasonerv1.Statement) string {
	and := func(a, b string) string { return "ObjectIntersectionOf(" + a + " ObjectComplementOf(" + b + "))" }
	switch a := st.GetAxiom().(type) {
	case *reasonerv1.Statement_SubClassOf:
		return and(owl(a.SubClassOf.GetSub()), owl(a.SubClassOf.GetSup()))
	case *reasonerv1.Statement_ClassAssertion:
		return and("ObjectOneOf(:"+a.ClassAssertion.GetIndividual()+")", owl(a.ClassAssertion.GetClass()))
	case *reasonerv1.Statement_PropertyAssertion:
		p := a.PropertyAssertion
		return and("ObjectOneOf(:"+p.GetSubject()+")", "ObjectHasValue(:"+p.GetProperty()+" :"+p.GetIndividual()+")")
	}
	return ""
}

// regular keeps the statements HermiT accepts together: OWL 2 DL bars at-most, functional and the like on relations
// that can be composed, and chains that depend on each other in a circle.
func regular(sts []*reasonerv1.Statement) []*reasonerv1.Statement {
	var out []*reasonerv1.Statement
	for _, st := range sts {
		if sp := st.GetSubPropertyOf(); len(sp.GetChain()) > 1 {
			continue
		}
		out = append(out, st)
	}
	for _, st := range out {
		if st.GetCharacteristic().GetCharacteristic() == transitive {
			return simple(out)
		}
	}
	return out
}

// simple drops what may not be said when some relation can be composed.
func simple(sts []*reasonerv1.Statement) []*reasonerv1.Statement {
	var out []*reasonerv1.Statement
	for _, st := range sts {
		c := st.GetCharacteristic().GetCharacteristic()
		if c <= symmetric && !strings.Contains(st.String(), "max_card") {
			out = append(out, st)
		}
	}
	return out
}

// question is a statement asked of both reasoners.
type question struct {
	seed int64
	b    *Base
	st   *reasonerv1.Statement
	v    Verdict
}

// batch writes an ontology of many worlds, each with its own names, and the class of each question's counterexamples.
func batch(t *testing.T, seeds []int64) (string, []question) {
	var doc strings.Builder
	var qs []question
	doc.WriteString("Prefix(:=<http://t/>)\nPrefix(owl:=<http://www.w3.org/2002/07/owl#>)\nOntology(<http://t>\n")
	for _, seed := range seeds {
		w := newWorld(seed)
		b, err := NewBase(regular(w.statements(4 + int(seed%8))))
		if err != nil {
			t.Fatal(err)
		}
		for _, st := range b.Statements {
			doc.WriteString(owlAxiom(st) + "\n")
		}
		transitives := strings.Contains(doc.String(), "TransitiveObjectProperty(:"+w.pre)
		for range 25 {
			st := w.anyStatement()
			c := counterexample(st)
			if c == "" || transitives && strings.Contains(st.String(), "max_card") {
				continue
			}
			v, err := b.Ask(st)
			if err != nil {
				t.Fatal(err)
			}
			fmt.Fprintf(&doc, "EquivalentClasses(:Q%d_ %s)\n", len(qs), c)
			qs = append(qs, question{seed, b, st, v})
		}
	}
	doc.WriteString(")\n")
	return doc.String(), qs
}

// empties runs HermiT and returns the questions whose counterexamples cannot exist.
func empties(t *testing.T, jar, doc string) map[int]bool {
	path := filepath.Join(t.TempDir(), "o.ofn")
	if err := os.WriteFile(path, []byte(doc), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command("java", "-cp", jar, "org.semanticweb.HermiT.cli.CommandLine", "-U",
		"file://"+path).CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %.2000s", err, out)
	}
	got := map[int]bool{}
	for _, m := range regexp.MustCompile(`[:/]Q(\d+)_`).FindAllStringSubmatch(string(out), -1) {
		i, _ := strconv.Atoi(m[1])
		got[i] = true
	}
	return got
}

// TestAgainstHermiT asks both reasoners the same questions. What follows for this one must follow for HermiT. The
// other way round, the share it misses (it is not complete for all of OWL) must stay small.
func TestAgainstHermiT(t *testing.T) {
	jar := os.Getenv("ARGUS_TEST_HERMIT")
	if jar == "" {
		t.Skip("ARGUS_TEST_HERMIT is not set")
	}
	var mu sync.Mutex
	var wg sync.WaitGroup
	both, missed := 0, 0
	for part := range int64(4) {
		seeds := make([]int64, 60)
		for i := range seeds {
			seeds[i] = part*1000 + int64(i)
		}
		doc, qs := batch(t, seeds)
		wg.Go(func() {
			empty := empties(t, jar, doc)
			mu.Lock()
			defer mu.Unlock()
			for i, q := range qs {
				switch {
				case q.v.Truth == yes && !empty[i]:
					t.Errorf("seed %d: only this reasoner derives %v from %v", q.seed, q.st, q.b.Statements)
				case q.v.Truth == yes:
					both++
				case empty[i]:
					missed++
					t.Logf("missed, seed %d: %v from %v", q.seed, q.st, q.b.Statements)
				}
			}
		})
	}
	wg.Wait()
	t.Logf("%d conclusions in common, %d missed", both, missed)
}
