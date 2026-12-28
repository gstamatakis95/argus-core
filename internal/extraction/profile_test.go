// The profile discovery on small cases: which words it joins and which it keeps apart, relations between different
// kinds, names that get their type from the draft, a second run that finds nothing new, and the reviewers' rules.

package extraction

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/internal/registry"
)

// lineReader reads facts written one a line, as "Acme:client | bought | Gold:plan", where a side may lack its type. It
// judges as the rules do.
type lineReader struct{ *Heuristic }

// NeedsLexiconPasses is false: the lines say it all.
func (lineReader) NeedsLexiconPasses() bool { return false }

// Extract reads the lines of a chunk.
func (lineReader) Extract(_ context.Context, ch Chunk, _ *SchemaView, _ map[string]any) (*Extraction, error) {
	out := &Extraction{}
	at := 0
	for line := range strings.Lines(ch.Text) {
		quote := strings.TrimSpace(line)
		parts := strings.Split(quote, " | ")
		s, st, _ := strings.Cut(parts[0], ":")
		o, ot, _ := strings.Cut(parts[2], ":")
		out.Facts = append(out.Facts, &RawFact{Subject: s, SubjectType: st, Predicate: parts[1], Object: o,
			HasObject: true, ObjectType: ot, Status: "asserted", Quote: quote, Start: at, End: at + len(quote)})
		for i, side := range []string{s, o} {
			from := at + len(quote) - len(parts[2])
			if i == 0 {
				from = at
			}
			out.Mentions = append(out.Mentions, Mention{Text: side, Start: from, End: from + len(side),
				TypeLabel: []string{st, ot}[i]})
		}
		at += len(line)
	}
	return out, nil
}

// lineDocs spreads lines over three documents.
func lineDocs(lines []string) *memDocs {
	docs, texts := newMemDocs(), make([]string, 3)
	for i, l := range lines {
		texts[i%3] += l + "\n"
	}
	for i, t := range texts {
		id := fmt.Sprintf("d%d", i)
		docs.Put(&Document{ID: id, Body: t, SourceType: "page"}, []Chunk{{ID: id, DocID: id, End: len(t), Text: t}})
	}
	return docs
}

// profiled runs the profile discovery over lines and returns the ontology and how many changes the run proposed.
func profiled(t *testing.T, reg *registry.Store, rv knowledge.Review, lines []string) (*registry.Ontology, int) {
	t.Helper()
	ctx, docs := context.Background(), lineDocs(lines)
	res, err := newProfiler(DiscoveryInput{Docs: docs, Registry: reg, Review: rv, Reader: lineReader{NewHeuristic()},
		AutoApply: true}, DefaultProfileParams()).Run(ctx, docs.Order, "", "")
	if err != nil {
		t.Fatal(err)
	}
	o, err := reg.Ontology(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	return o, res.Stats["ops"].(int)
}

// sales are clients and customers who never share a name and do the same things, sellers who do others, and two kinds
// of policy that are bought alike.
func sales() []string {
	var out []string
	for i := range 6 {
		who := []string{"client", "customer"}[i%2]
		out = append(out, fmt.Sprintf("Buyer%d:%s | subscribes to | Plan%d:plan", i, who, i%3),
			fmt.Sprintf("Buyer%d:%s | reported | Fault%d:defect", i, who, i),
			fmt.Sprintf("Seller%d:reseller | sells | Plan%d:plan", i, i%3),
			fmt.Sprintf("Seller%d:reseller | operates | Shop%d:store", i, i),
			fmt.Sprintf("Auto%d:auto policy | covers | Risk%d:risk", i, i),
			fmt.Sprintf("Auto%d:auto policy | renewed by | Seller%d:reseller", i, i),
			fmt.Sprintf("Home%d:home policy | covers | Risk%d:risk", i, i),
			fmt.Sprintf("Home%d:home policy | renewed by | Seller%d:reseller", i, i))
	}
	return out
}

// classOf is the class a word names.
func classOf(o *registry.Ontology, word string) string {
	for _, c := range o.ActiveClasses() {
		if c.Label == word || slices.Contains(c.Aliases, word) {
			return c.ID
		}
	}
	return ""
}

// TestProfileJoinsWordsThatDoTheSame joins client and customer, and keeps resellers and the two kinds of policy apart.
func TestProfileJoinsWordsThatDoTheSame(t *testing.T) {
	o, _ := profiled(t, openRegistry(t), nil, sales())
	if a, b := classOf(o, "client"), classOf(o, "customer"); a == "" || a != b {
		t.Errorf("client is %q and customer %q", a, b)
	}
	for _, p := range [][2]string{{"client", "reseller"}, {"auto policy", "home policy"}} {
		if a, b := classOf(o, p[0]), classOf(o, p[1]); a == "" || b == "" || a == b {
			t.Errorf("%s is %q and %s is %q", p[0], a, p[1], b)
		}
	}
}

// TestProfileFollowsCannotMerge keeps apart what a reviewer said is not one.
func TestProfileFollowsCannotMerge(t *testing.T) {
	rv := knowledge.NewMemReview()
	if _, err := rv.AddRule(context.Background(), "cannot_merge", map[string]any{"a": "client", "b": "customer"}, "",
		""); err != nil {
		t.Fatal(err)
	}
	o, _ := profiled(t, openRegistry(t), rv, sales())
	if a, b := classOf(o, "client"), classOf(o, "customer"); a == "" || b == "" || a == b {
		t.Fatalf("client is %q and customer %q", a, b)
	}
}

// TestProfileIgnoresPropertiesKeptApart joins two classes although two properties of the same names are kept apart.
func TestProfileIgnoresPropertiesKeptApart(t *testing.T) {
	rv := knowledge.NewMemReview()
	if _, err := rv.AddRule(context.Background(), "cannot_merge", map[string]any{"kind": "property", "a": "client",
		"b": "customer"}, "", ""); err != nil {
		t.Fatal(err)
	}
	o, _ := profiled(t, openRegistry(t), rv, sales())
	if a, b := classOf(o, "client"), classOf(o, "customer"); a == "" || a != b {
		t.Fatalf("client is %q and customer %q", a, b)
	}
}

// places are buildings and firms that are both located in a city.
func places() []string {
	var out []string
	for i := range 6 {
		out = append(out, fmt.Sprintf("Tower%d:building | located in | City%d:city", i, i%3),
			fmt.Sprintf("Tower%d:building | designed by | Draw%d:architect", i, i),
			fmt.Sprintf("Firm%d:company | located in | City%d:city", i, i%3),
			fmt.Sprintf("Firm%d:company | employs | Hand%d:worker", i, i))
	}
	return out
}

// TestProfileSplitsARelationBetweenKinds makes one "located in" for buildings and one for companies, and a second run
// over the same texts changes nothing.
func TestProfileSplitsARelationBetweenKinds(t *testing.T) {
	reg := openRegistry(t)
	o, first := profiled(t, reg, nil, places())
	domains := map[string]bool{}
	for _, p := range o.ActiveProperties("") {
		if p.Label == "located in" {
			domains[p.Domain] = true
		}
	}
	if len(domains) != 2 || !domains[classOf(o, "building")] || !domains[classOf(o, "company")] {
		t.Fatalf("located in starts from %v", domains)
	}
	if _, again := profiled(t, reg, nil, places()); first == 0 || again != 0 {
		t.Fatalf("the first run proposed %d changes and the second %d", first, again)
	}
}

// TestProfileTypesNamesFromTheDraft reads "office: Graz" as a relation to an office once office is a class.
func TestProfileTypesNamesFromTheDraft(t *testing.T) {
	var lines []string
	for i, city := range []string{"Graz", "Porto", "Leeds", "Turin", "Lyon", "Bergen"} {
		lines = append(lines, fmt.Sprintf("Agent%d:adjuster | office | %s", i, city),
			fmt.Sprintf("Agent%d:adjuster | visited | %s:office", i, []string{"Oslo", "Bern"}[i%2]))
	}
	o, _ := profiled(t, openRegistry(t), nil, lines)
	for _, p := range o.ActiveProperties("") {
		if p.Label == "office" && p.Kind == "object" && p.Range == classOf(o, "office") {
			return
		}
	}
	t.Fatal("no relation to an office")
}

// TestProfileRefusesParameters refuses values the algorithm cannot work with.
func TestProfileRefusesParameters(t *testing.T) {
	for _, change := range []func(*ProfileParams){func(p *ProfileParams) { p.SameProfile = 0 },
		func(p *ProfileParams) { p.AskProfile = 0.9 }, func(p *ProfileParams) { p.MinRelations = 0 },
		func(p *ProfileParams) { p.SharedInstances = 2 }} {
		p := DefaultProfileParams()
		change(&p)
		if p.Check() == nil {
			t.Errorf("%+v passed", p)
		}
	}
	if err := DefaultProfileParams().Check(); err != nil {
		t.Error(err)
	}
}
