// Export parity: from the same mapping rows, the mapping axioms equal rdflib's graph, and the sssom table and the
// JSON-LD context equal the first version's byte for byte.

package align

import (
	"encoding/json"
	"os"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rdf"
	"github.com/gstamatakis95/argus-knowledge-base/internal/registry"
)

// mappingRows reads the rows the first version's Aligner.mappings returned.
func mappingRows(t *testing.T, mode string) []Mapping {
	t.Helper()
	b, err := os.ReadFile("testdata/mappings_" + mode + ".json")
	if err != nil {
		t.Fatal(err)
	}
	var rows []Mapping
	if err := json.Unmarshal(b, &rows); err != nil {
		t.Fatal(err)
	}
	return rows
}

// read reads a testdata file.
func read(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// TestMappingExportsMatchTheRecording compares the three outputs for accepted and all mappings.
func TestMappingExportsMatchTheRecording(t *testing.T) {
	o := demo(t, "saas_support")
	reg, err := Vocabularies()
	if err != nil {
		t.Fatal(err)
	}
	dateRe := regexp.MustCompile(`# mapping_date: "([0-9-]+)"`)
	for _, mode := range []string{"accepted", "all"} {
		rows := mappingRows(t, mode)
		g := rdf.NewGraph()
		g.Bind("ont", rdf.ONT)
		addMappings(g, o, reg, rows)
		want, err := rdf.ReadTurtle(read(t, "mappings_"+mode+".nt"), "")
		if err != nil {
			t.Fatal(err)
		}
		if got, exp := g.Canonical(), want.Canonical(); !reflect.DeepEqual(got, exp) {
			t.Errorf("%s: OWL mappings differ\n got:\n%s\nwant:\n%s", mode, strings.Join(got, "\n"),
				strings.Join(exp, "\n"))
		}
		tsv := read(t, "sssom_"+mode+".tsv")
		if got := sssom(o, reg, rows, rdf.ONT, dateRe.FindStringSubmatch(tsv)[1]); got != tsv {
			t.Errorf("%s: sssom differs\n got:\n%s\nwant:\n%s", mode, got, tsv)
		}
		ctx, err := jsonldContext(o, rows, rdf.ONT)
		if want := read(t, "context_"+mode+".jsonld"); err != nil || ctx != want {
			t.Errorf("%s: context differs (%v)\n got:\n%s\nwant:\n%s", mode, err, ctx, want)
		}
	}
}

// TestOddIDsHaveOneIRI exports an element whose id needs encoding: every format names it by the same IRI.
func TestOddIDsHaveOneIRI(t *testing.T) {
	o := registry.New()
	for _, op := range []registry.Op{{"op": "add_class", "id": "my c%", "label": "c"},
		{"op": "add_property", "id": "my p", "kind": "data", "label": "p", "domain": "my c%", "range": "string"}} {
		if _, err := o.Apply(op, "seed"); err != nil {
			t.Fatal(err)
		}
	}
	reg, err := Vocabularies()
	if err != nil {
		t.Fatal(err)
	}
	ctx, err := jsonldContext(o, nil, rdf.ONT)
	if err != nil {
		t.Fatal(err)
	}
	row := Mapping{ElementID: "my c%", ElementKind: "class", SlotTerm: SlotTerm{Term: "schema:Thing",
		Relation: "exactMatch", Status: "accepted"}}
	for text, want := range map[string]string{ctx: `"ont:my%20c%25"`, ctx + " ": `"ont:my%20p"`,
		sssom(o, reg, []Mapping{row}, rdf.ONT, "2026-01-01"): "ont:my%20c%25\t",
		registry.ToOWL(o, nil).Turtle():                      "<" + rdf.ONT + "my%20c%25>",
		registry.ToSHACL(o).Turtle():                         "<" + rdf.ONT + "my%20c%25>"} {
		if !strings.Contains(text, want) {
			t.Errorf("no %s in\n%s", want, text)
		}
	}
}

// TestTermInfoMatchesTheRecording compares the term lookups of the screen.
func TestTermInfoMatchesTheRecording(t *testing.T) {
	reg, err := Vocabularies()
	if err != nil {
		t.Fatal(err)
	}
	var want map[string]any
	if err := json.Unmarshal([]byte(read(t, "terms.json")), &want); err != nil {
		t.Fatal(err)
	}
	for id, w := range want {
		d, err := TermInfo(reg, id)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := json.Marshal(d)
		var got any
		_ = json.Unmarshal(b, &got)
		if !reflect.DeepEqual(got, w) {
			t.Errorf("%s:\n got %s\nwant %v", id, b, w)
		}
	}
	if _, err := TermInfo(reg, "schema:Nope"); err == nil || err.Error() != "not found: 'schema:Nope'" {
		t.Errorf("unknown term: %v", err)
	}
}

// TestContextKeysStayApart names properties that share a label, also when their class is missing or the same.
func TestContextKeysStayApart(t *testing.T) {
	o := demo(t, "saas_support")
	class := o.ActiveClasses()[0]
	for i, p := range o.ActiveProperties("")[:4] {
		p.Label, p.Domain = "shared name", class.ID
		if i == 3 {
			p.Domain = "gone"
		}
	}
	want := 1 + len(o.ActiveClasses()) + len(o.ActiveProperties(""))
	s, err := jsonldContext(o, nil, "x:")
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Context map[string]any `json:"@context"`
	}
	if err := json.Unmarshal([]byte(s), &got); err != nil {
		t.Fatal(err)
	}
	of := "sharedNameOf" + contextKey(class.Label, true)
	if len(got.Context) != want || got.Context["sharedName"] == nil || got.Context[of] == nil ||
		got.Context[of+"2"] == nil {
		t.Fatalf("%d keys for %d elements in %s", len(got.Context), want, s)
	}
}

// TestCheckGoldIsSorted lists the missing terms in one order.
func TestCheckGoldIsSorted(t *testing.T) {
	missing := CheckGold(&Registry{})
	if len(missing) < 10 || !sort.StringsAreSorted(missing) {
		t.Fatalf("%d missing terms, in no order", len(missing))
	}
}
