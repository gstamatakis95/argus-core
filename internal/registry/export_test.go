// Export parity: the OWL and SHACL graphs equal, triple for triple, the ones rdflib made from the same ontology,
// and the JSON Schema, LinkML and JSON exports equal the first version's byte for byte.

package registry

import (
	"context"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rdf"
)

// exportOntology folds the ops the first version's exports were made from.
func exportOntology(t *testing.T) *Ontology {
	t.Helper()
	var d struct {
		Ops [][2]any `json:"ops"`
	}
	golden(t, "export_ops.json", &d)
	o := New()
	for _, pair := range d.Ops {
		if _, err := o.Apply(pair[0].(map[string]any), pair[1].(string)); err != nil {
			t.Fatal(err)
		}
	}
	o.Version = [3]int{1, 2, 3}
	return o
}

// readFile reads a testdata file.
func readFile(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// sameGraph compares a graph with rdflib's N-Triples, blank nodes aside.
func sameGraph(t *testing.T, name string, g *rdf.Graph) {
	t.Helper()
	want, err := rdf.ReadTurtle(readFile(t, name), "")
	if err != nil {
		t.Fatal(err)
	}
	if got, exp := g.Canonical(), want.Canonical(); !reflect.DeepEqual(got, exp) {
		t.Errorf("%s differs\n got:\n%s\nwant:\n%s", name, strings.Join(got, "\n"), strings.Join(exp, "\n"))
	}
	back, err := rdf.ReadTurtle(g.NTriples(), "")
	if err != nil || !reflect.DeepEqual(back.Canonical(), g.Canonical()) {
		t.Errorf("%s: N-Triples output does not read back (%v)", name, err)
	}
}

// TestGraphExportsMatchRDFLib compares the OWL and SHACL graphs with rdflib's.
func TestGraphExportsMatchRDFLib(t *testing.T) {
	o := exportOntology(t)
	sameGraph(t, "export_owl.nt", ToOWL(o, nil))
	sameGraph(t, "export_shacl.nt", ToSHACL(o))
}

// TestTextExportsMatchTheRecording compares JSON Schema, LinkML and JSON byte for byte.
func TestTextExportsMatchTheRecording(t *testing.T) {
	o := exportOntology(t)
	for format, file := range map[string]string{"jsonschema": "export_jsonschema.json",
		"linkml": "export_linkml.yaml", "json": "export_ontology.json"} {
		got, err := Export(context.Background(), o, format, ExportOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if want := readFile(t, file); got != want {
			t.Errorf("%s differs\n got:\n%s\nwant:\n%s", format, got, want)
		}
	}
	if _, err := Export(context.Background(), o, "sssom", ExportOptions{}); err == nil ||
		err.Error() != "format sssom needs the database, not only an ontology version" {
		t.Errorf("sssom without the database: %v", err)
	}
	if _, err := Export(context.Background(), o, "nope", ExportOptions{}); err == nil {
		t.Error("unknown format accepted")
	}
}

// TestExportsOfOddIDsReadBack exports ids that were stored before they were checked, and reads the exports.
func TestExportsOfOddIDsReadBack(t *testing.T) {
	want := map[string]string{"my class": "my%20class",
		"x> a <https://evil.example/I": "x%3E%20a%20%3Chttps://evil.example/I",
		"caf\u2013e":                   "caf\u2013e", "caf\u00e9": "caf\u00e9", "a\\b": "a%5Cb",
		"-a.": "-a.", "\u00b7a": "\u00b7a", "a:b": "a:b", "my%20class": "my%2520class",
		"50%": "50%25"}
	for id, local := range want {
		check(t, rdf.ElementID(local) == id, "the id read back from "+local, rdf.ElementID(local))
		o := New()
		_ = must(o.Apply(Op{"op": "add_class", "id": id, "label": "a"}, "seed"))
		for name, g := range map[string]*rdf.Graph{"owl": ToOWL(o, nil), "shacl": ToSHACL(o)} {
			for syntax, text := range map[string]string{"turtle": g.Turtle(), "ntriples": g.NTriples()} {
				back, err := rdf.ReadTurtle(text, "")
				require(t, err == nil, name+" as "+syntax+" of "+id, err)
				check(t, back.Len() == g.Len() && strings.Contains(back.NTriples(), "<"+rdf.ONT+local+">"),
					name+" as "+syntax+" of "+id, back.NTriples())
			}
		}
	}
}
