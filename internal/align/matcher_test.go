// matcher parity: on the demo ontologies the first version's heuristic agents learned, every candidate (term,
// relation, confidence, signals and evidence) equals what the first version's matcher put up, and the behaviour
// tests of tests/test_align.py hold.

package align

import (
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/gstamatakis95/argus-core/internal/kit/basic"
	"github.com/gstamatakis95/argus-core/internal/registry"
)

// demo reads the ontology the first version's heuristic agents learned from a demo corpus.
func demo(t *testing.T, domain string) *registry.Ontology {
	t.Helper()
	b, err := os.ReadFile("testdata/ontology_" + domain + ".json")
	if err != nil {
		t.Fatal(err)
	}
	o, err := registry.FromDict(b)
	if err != nil {
		t.Fatal(err)
	}
	return o
}

// index returns the lexical index of the shipped vocabularies.
func index(t *testing.T) *Index {
	t.Helper()
	ix, err := GetIndex("none")
	if err != nil {
		t.Fatal(err)
	}
	return ix
}

// candDict is a candidate as the first version's to_dict writes it.
func candDict(c *candidate) map[string]any {
	sig := map[string]any{}
	for _, k := range c.Signals.Keys {
		sig[k] = basic.Round(c.Signals.Vals[k], 3)
	}
	why := []any{}
	for _, w := range c.Why {
		why = append(why, w)
	}
	return map[string]any{"term": c.Term.ID, "vocab": c.Term.Vocab, "confidence": basic.Round(c.Confidence, 3),
		"relation": c.Relation, "signals": sig, "why": why}
}

// TestMatcherMatchesTheRecording compares every candidate of both demo ontologies with the first version's.
func TestMatcherMatchesTheRecording(t *testing.T) {
	var want map[string]map[string]map[string][]map[string]any
	b, err := os.ReadFile("testdata/matches.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &want); err != nil {
		t.Fatal(err)
	}
	ix := index(t)
	for dom, elems := range want {
		o := demo(t, dom)
		got := newMatcher(o, ix, nil, 10).Run()
		bad := 0
		for eid, byv := range elems {
			for vid, cands := range byv {
				var g []map[string]any
				for _, c := range got[eid].Get(vid) {
					g = append(g, candDict(c))
				}
				for i := range cands {
					delete(cands[i], "raw")
				}
				gj, _ := json.Marshal(g)
				wj, _ := json.Marshal(cands)
				var gn, wn any
				_ = json.Unmarshal(gj, &gn)
				_ = json.Unmarshal(wj, &wn)
				if !reflect.DeepEqual(gn, wn) {
					bad++
					if bad < 4 {
						t.Errorf("%s %s %s (%s):\n got %s\nwant %s", dom, eid, vid, label(o, eid), gj, wj)
					}
				}
			}
		}
		if bad > 0 {
			t.Errorf("%s: %d slots differ", dom, bad)
		}
	}
}

// label is the label of an element.
func label(o *registry.Ontology, id string) string {
	if c, ok := o.Classes[id]; ok {
		return c.Label
	}
	if p, ok := o.Properties[id]; ok {
		return p.Label
	}
	return "?"
}

// byLabel finds an active element by kind and label.
func byLabel(t *testing.T, o *registry.Ontology, kind, lab string) string {
	t.Helper()
	if kind == "class" {
		for _, c := range o.ActiveClasses() {
			if c.Label == lab {
				return c.ID
			}
		}
	}
	for _, p := range o.ActiveProperties("") {
		if kind == "property" && p.Label == lab {
			return p.ID
		}
	}
	t.Fatalf("no %s %q", kind, lab)
	return ""
}

// TestMatcherRanksReadsRelationsAndResistsHomonyms ports test_matcher_ranks_reads_relations_and_resists_homonyms.
func TestMatcherRanksReadsRelationsAndResistsHomonyms(t *testing.T) {
	o := demo(t, "saas_support")
	res := newMatcher(o, index(t), nil, 5).Run()
	top := func(kind, lab, vid string) *candidate { return res[byLabel(t, o, kind, lab)].Get(vid)[0] }
	acc := top("class", "account", "schema")
	if acc.Term.ID != "schema:Organization" || acc.Relation != "closeMatch" || acc.Confidence <= 0.9 {
		t.Errorf("account: %+v", acc)
	}
	if top("class", "person", "schema").Relation != "exactMatch" {
		t.Error("person is not an exact match")
	}
	child := top("class", "support agent", "schema")
	if child.Term.ID != "schema:Person" || child.Relation != "broadMatch" || child.Signals.Get("inherited") == 0 ||
		child.Confidence >= top("class", "person", "schema").Confidence {
		t.Errorf("support agent: %+v", child)
	}
	works := top("property", "from", "schema")
	if works.Term.ID != "schema:worksFor" || works.Signals.Get("structure") != 1.0 {
		t.Errorf("from: %+v", works)
	}
	checkHomonyms(t, o, res)
}

// checkHomonyms checks that a ledger account is not a customer and that an outage has no counterpart.
func checkHomonyms(t *testing.T, o *registry.Ontology, res map[string]*byVocab) {
	fibo := res[byLabel(t, o, "class", "account")].Get("fibo")
	if fibo[0].Term.ID != "cmns-org:Organization" {
		t.Errorf("fibo account: %s", fibo[0].Term.ID)
	}
	for _, c := range fibo {
		if c.Term.ID == "fibo-fbc-pas-caa:Account" && c.Confidence >= fibo[0].Confidence-0.2 {
			t.Error("the ledger account is too close")
		}
	}
	outage := res[byLabel(t, o, "class", "outage")]
	for _, v := range outage.Order {
		for _, c := range outage.Get(v) {
			if c.Confidence >= suggestAt {
				t.Errorf("outage suggests %s", c.Term.ID)
			}
		}
	}
}

// TestMatcherIsDeterministic runs the matcher twice.
func TestMatcherIsDeterministic(t *testing.T) {
	o := demo(t, "saas_support")
	run := func() string {
		var b strings.Builder
		res := newMatcher(o, index(t), nil, 5).Run()
		for _, c := range o.ActiveClasses() {
			for _, v := range res[c.ID].Order {
				for _, x := range res[c.ID].Get(v) {
					fmt.Fprintf(&b, "%v\n", candDict(x))
				}
			}
		}
		return b.String()
	}
	if a, b := run(), run(); a != b {
		t.Error("two runs differ")
	}
}

// TestVocabulariesAndSearch ports test_vocabularies_are_shipped_and_the_labelled_set_names_real_terms.
func TestVocabulariesAndSearch(t *testing.T) {
	reg, err := Vocabularies()
	if err != nil {
		t.Fatal(err)
	}
	if reg.Order[0] != "schema" || reg.ByID["fibo"] == nil {
		t.Fatalf("order %v", reg.Order)
	}
	if reg.ByID["schema"].Meta().Classes <= 800 || reg.ByID["fibo"].Meta().Properties <= 800 {
		t.Error("too few terms")
	}
	if p := reg.Find("schema:Organization").Parents; !reflect.DeepEqual(p, []string{"schema:Thing"}) {
		t.Errorf("parents %v", p)
	}
	anc := reg.ByID["fibo"].Ancestors("fibo-fbc-dae-gty:InsurancePolicy", 12)
	if !slices.Contains(anc, "fibo-fnd-agr-ctr:WrittenContract") {
		t.Error("insurance policy is not a written contract")
	}
	if m := CheckGold(reg); len(m) > 0 {
		t.Errorf("missing terms %v", m)
	}
	var want map[string][]string
	b, _ := os.ReadFile("testdata/search.json")
	_ = json.Unmarshal(b, &want)
	ix := index(t)
	for q, ids := range map[string][3]string{"works for": {"works for", "property", "schema"},
		"insurance policy": {"insurance policy", "class", ""}, "organisation": {"organisation", "", ""},
		"email": {"email", "", "fibo"}} {
		var got []string
		for _, x := range ix.SearchTerms(ids[0], ids[1], ids[2], 12) {
			got = append(got, x.ID)
		}
		if fmt.Sprint(got) != fmt.Sprint(want[q]) {
			t.Errorf("search %q: got %v want %v", q, got, want[q])
		}
	}
}

// TestAVocabularyCanBeAdded reads a vocabulary an operator put into the state folder.
func TestAVocabularyCanBeAdded(t *testing.T) {
	t.Setenv("ARGUS_STATE_DIR", t.TempDir())
	addVocabulary(t, "crm.json.gz", fileVocab{ID: "crm", Name: "CRM",
		Prefixes: map[string]string{"crm": "https://example.org/crm#"},
		Terms: []fileTerm{
			{ID: "crm:SupportTicket", IRI: "https://example.org/crm#SupportTicket", K: "c", L: "support ticket",
				D: "A record of a customer problem handled by support."},
			{ID: "crm:assignedTo", IRI: "https://example.org/crm#assignedTo", K: "p", L: "assigned to",
				Dom: []string{"crm:SupportTicket"}},
		}})
	reg, err := Vocabularies()
	if err != nil {
		t.Fatal(err)
	}
	if reg.Find("crm:SupportTicket") == nil || reg.Find("crm:SupportTicket").Label != "support ticket" {
		t.Fatal("the added vocabulary is not loaded")
	}
	o := demo(t, "saas_support")
	ix, err := GetIndex("none")
	if err != nil {
		t.Fatal(err)
	}
	top := newMatcher(o, ix, nil, 5).Run()[byLabel(t, o, "property", "owner")].Get("crm")
	if len(top) == 0 || top[0].Term.ID != "crm:assignedTo" || top[0].Confidence < suggestAt {
		t.Errorf("owner in crm: %v", top)
	}
}

// addVocabulary writes a vocabulary into the state folder, in the format of the ones that ship with the program.
func addVocabulary(t *testing.T, name string, v fileVocab) {
	t.Helper()
	if err := os.MkdirAll(userDir(), 0o750); err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(filepath.Join(userDir(), name))
	if err != nil {
		t.Fatal(err)
	}
	z := gzip.NewWriter(f)
	if err := errors.Join(json.NewEncoder(z).Encode(v), z.Close(), f.Close()); err != nil {
		t.Fatal(err)
	}
}
