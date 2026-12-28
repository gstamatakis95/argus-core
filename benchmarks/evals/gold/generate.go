// Table pages, glossaries, briefs and the whole set with its split.

package gold

import (
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/benchmarks/evals/seeded"
)

// plural is the English plural of a label.
func plural(w string) string {
	if strings.HasSuffix(w, "y") && !strings.ContainsRune("aeiou", rune(w[len(w)-2])) {
		return w[:len(w)-1] + "ies"
	}
	for _, s := range []string{"s", "x", "ch", "sh"} {
		if strings.HasSuffix(w, s) {
			return w + "es"
		}
	}
	return w + "s"
}

// article is a or an.
func article(w string) string {
	if strings.ContainsRune("aeiou", rune(strings.ToLower(w[:1])[0])) {
		return "an"
	}
	return "a"
}

// makeTablePage writes a reference table of up to eight instances of a class.
func makeTablePage(kb *KB, rng *seeded.Rand, pid string, spec TableSpec, date string) *Document {
	c := kb.cls[spec.Cls]
	head0 := c.Label
	if len(c.Aliases) > 0 && rng.Random() < 0.25 {
		head0 = seeded.Choice(rng, c.Aliases)
	}
	cols := make([]*PropSpec, len(spec.Cols))
	header := []string{capitalize(head0)}
	for i, x := range spec.Cols {
		cols[i] = kb.prop(x)
		header = append(header, cols[i].Header)
	}
	inst := kb.instances(spec.Cls)
	var rows []Piece
	for _, s := range seeded.Sample(rng, inst, min(8, len(inst))) {
		rows = append(rows, tableRow(kb, rng, s, cols, date))
	}
	intro := plain(fmt.Sprintf("This page lists every %s we track, updated on %s.", c.Label, date))
	return page(pid, spec.Title, date, []block{{kind: "p", pieces: []Piece{intro}},
		{kind: "table", pieces: rows, header: header}})
}

// tableRow writes one row of a table page.
func tableRow(kb *KB, rng *seeded.Rand, s string, cols []*PropSpec, date string) Piece {
	cells, facts, ments := []string{kb.entities[s].Name}, []Fact{}, []Mention{}
	for _, x := range cols {
		var fs []*Fact
		for _, f := range kb.about(s, date) {
			if f.S == s && f.P == x.ID {
				fs = append(fs, f)
			}
		}
		if len(fs) == 0 {
			cells = append(cells, "")
			continue
		}
		f := fs[0]
		if f.HasO() {
			cells = append(cells, kb.entities[f.O].Name)
		} else {
			cells = append(cells, newWriter(kb, rng, false).valueText(x, *f.V))
		}
		facts = append(facts, stated(f, "asserted"))
	}
	pos := 2
	for ci, cell := range cells {
		ent := s
		if ci > 0 {
			ent = ""
			for _, f := range facts {
				if f.P == cols[ci-1].ID && f.HasO() {
					ent = f.O
					break
				}
			}
		}
		if ent != "" && cell != "" {
			ments = append(ments, Mention{Start: pos, End: pos + len(cell), Entity: ent, Kind: "name"})
		}
		pos += len(cell) + 3
	}
	return Piece{Text: "| " + strings.Join(cells, " | ") + " |", Cells: cells, Mentions: ments, Facts: facts}
}

// makeGlossary writes a glossary page of class definitions, subclass notes and synonyms.
func makeGlossary(kb *KB, rng *seeded.Rand, pid string, classes []*ClassSpec, date string) *Document {
	var items, notes []Piece
	for _, c := range classes {
		it := plain(capitalize(c.Label) + ": " + c.Definition)
		it.Tbox = map[string]any{"define": c.ID}
		items = append(items, it)
		if c.Parent != "" && rng.Random() < 0.7 {
			pl := kb.cls[c.Parent].Label
			n := plain(seeded.Choice(rng, []string{
				fmt.Sprintf("%s %s is a kind of %s.", capitalize(article(c.Label)), c.Label, pl),
				fmt.Sprintf("Every %s is %s %s.", c.Label, article(pl), pl),
				fmt.Sprintf("%s are a type of %s.", capitalize(plural(c.Label)), pl)}))
			n.Tbox = map[string]any{"subclass": []any{c.ID, c.Parent}}
			notes = append(notes, n)
		}
		for _, al := range c.Aliases {
			if rng.Random() >= 0.6 {
				continue
			}
			n := plain(seeded.Choice(rng, []string{
				fmt.Sprintf("%s are also called %s.", capitalize(plural(c.Label)), plural(al)),
				fmt.Sprintf("%s %s is also known as %s %s.", capitalize(article(c.Label)), c.Label, article(al), al)}))
			n.Tbox = map[string]any{"synonym": []any{c.ID, al}}
			notes = append(notes, n)
		}
	}
	seeded.Shuffle(rng, notes)
	return page(pid, "Glossary part "+pid[len(pid)-1:], date, []block{{kind: "h2", text: "Terms"},
		{kind: "ul", pieces: items}, {kind: "h2", text: "Notes"}, {kind: "p", pieces: notes}})
}

// makeBrief writes an account brief: facts about a focus, and a few statements that are not true.
func makeBrief(kb *KB, rng *seeded.Rand, pid, focus, date string) *Document {
	w := newWriter(kb, rng, false)
	facts := neighbourhood(kb, focus, date, rng, rng.RandInt(7, 11))
	var pieces []Piece
	for _, f := range facts {
		if p := w.sentence(f, "asserted", "", "", true); p != nil {
			pieces = append(pieces, *p)
		}
	}
	var extra []Piece
	for _, status := range []string{"negated", "hypothetical"} {
		var cands []*Fact
		for _, f := range facts {
			if len(kb.prop(f.P).templates(status)) > 0 {
				cands = append(cands, f)
			}
		}
		if len(cands) == 0 {
			continue
		}
		if cf := counterfactual(kb, seeded.Choice(rng, cands), rng); cf != nil {
			if p := w.sentence(cf, status, "", "", true); p != nil {
				extra = append(extra, *p)
			}
		}
	}
	half := len(pieces) / 2
	name := kb.entities[focus].Name
	return page(pid, "Brief: "+name, date, []block{{kind: "h2", text: "Summary"}, {kind: "p", pieces: pieces[:half]},
		{kind: "h2", text: "Details"}, {kind: "ul", pieces: pieces[half:]}, {kind: "h2", text: "Open questions"},
		{kind: "p", pieces: extra}})
}

// Seed is the one that the committed sets in benchmarks/gold are made from.
const Seed = 7

// Generate makes the gold set of a domain from a seed, with 48 calls and 14 briefs.
func Generate(domain string, seed int) (*Set, error) {
	s := loadSeeds()
	var d *Domain
	for _, x := range s.Domains {
		if x.Name == domain {
			d = x
		}
	}
	if d == nil {
		return nil, fmt.Errorf("unknown gold domain %q", domain)
	}
	rng := seeded.NewString(fmt.Sprintf("%s-%d", domain, seed))
	kb := newKB(d, s, rng)
	docs := writeDocs(kb, rng, 48, 14)
	split(docs, domain, rng)
	out := &Set{GoldVersion: fmt.Sprintf("synthetic-%s-seed%d-v2", domain, seed), Domain: domain,
		Ontology: ontologyOf(d), Facts: kb.facts, Questions: d.Questions, Documents: docs}
	for _, id := range kb.order {
		out.Entities = append(out.Entities, kb.entities[id])
	}
	return out, nil
}

// writeDocs writes every document of the set.
func writeDocs(kb *KB, rng *seeded.Rand, nCalls, nBriefs int) []*Document {
	var docs []*Document
	focuses := kb.instances(kb.d.Call.Focus)
	start := time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)
	for i := range nCalls {
		date := start.AddDate(0, 0, i*300/nCalls).Format("2006-01-02")
		docs = append(docs, makeTranscript(kb, rng, i, focuses[i%len(focuses)], date))
	}
	for pi, spec := range kb.d.Tables {
		docs = append(docs, makeTablePage(kb, rng, fmt.Sprintf("page-table-%d", pi), spec, "2026-10-15"),
			makeTablePage(kb, rng, fmt.Sprintf("page-tableb-%d", pi), spec, "2026-11-20"))
	}
	cl := append([]*ClassSpec{}, kb.d.Classes...)
	seeded.Shuffle(rng, cl)
	for k := range 2 {
		var part []*ClassSpec
		for i := k; i < len(cl); i += 2 {
			part = append(part, cl[i])
		}
		docs = append(docs, makeGlossary(kb, rng, fmt.Sprintf("page-glossary-%d", k+1), part, "2026-01-10"))
	}
	var pool []string
	for _, c := range kb.d.Classes {
		if c.Names != nil {
			inst := kb.instances(c.ID)
			pool = append(pool, inst[:min(3, len(inst))]...)
		}
	}
	for k, focus := range seeded.Sample(rng, pool, min(nBriefs, len(pool))) {
		date := "2026-11-01"
		if k%3 == 0 {
			date = "2026-03-01"
		}
		docs = append(docs, makeBrief(kb, rng, fmt.Sprintf("page-brief-%02d", k), focus, date))
	}
	return docs
}

// lastDash cuts the last "-" part of a document id.
var lastDash = regexp.MustCompile(`-[^-]*$`)

// split assigns train, test and holdout: glossaries and first table copies are train, the later table snapshots
// alternate between test and holdout, the rest is 60/20/20 by type.
func split(docs []*Document, domain string, rng *seeded.Rand) {
	var types []string
	by := map[string][]*Document{}
	for _, d := range docs {
		d.Domain = domain
		t := lastDash.ReplaceAllString(d.ID, "")
		if strings.Contains(d.ID, "glossary") {
			t = "glossary"
		}
		if _, ok := by[t]; !ok {
			types = append(types, t)
		}
		by[t] = append(by[t], d)
	}
	for _, t := range types {
		order := append([]*Document{}, by[t]...)
		seeded.Shuffle(rng, order)
		for j, d := range order {
			frac := float64(j) / float64(len(order))
			switch {
			case t == "glossary" || t == "page-table" || frac < 0.6:
				d.Split = "train"
			case frac < 0.8:
				d.Split = "test"
			default:
				d.Split = "holdout"
			}
			if t == "page-tableb" {
				d.Split = map[bool]string{true: "test", false: "holdout"}[j%2 == 0]
			}
		}
	}
}

// aliasRe drops the slots and the inverse mark of a phrasing.
var aliasRe = regexp.MustCompile(`\{.\}|~`)

// ontologyOf is the gold ontology of a domain.
func ontologyOf(d *Domain) Ontology {
	var o Ontology
	for _, c := range d.Classes {
		oc := &OClass{ID: c.ID, Label: c.Label, Definition: c.Definition, Aliases: c.Aliases}
		if c.Parent != "" {
			p := c.Parent
			oc.Parent = &p
		}
		if c.HighStakes {
			t := true
			oc.HighStakes = &t
		}
		o.Classes = append(o.Classes, oc)
	}
	for _, r := range d.Relations {
		al := []string{}
		for _, t := range r.T[:min(2, len(r.T))] {
			mark := ""
			if strings.HasPrefix(t, "~") {
				mark = "~"
			}
			al = append(al, mark+strings.TrimSpace(aliasRe.ReplaceAllString(t, "")))
		}
		if r.Header != "" {
			al = append(al, strings.ToLower(r.Header))
		}
		o.Relations = append(o.Relations, &ORelation{ID: r.ID, Label: r.Label, Definition: r.Definition,
			Domain: r.Domain, Range: r.Range, Cardinality: r.Card, Temporal: r.Temporal, Aliases: al})
	}
	for _, a := range d.Attributes {
		kind, _, _, enum := a.gen()
		ev := []string{}
		if kind == "enum" {
			for _, v := range enum {
				ev = append(ev, strings.ToLower(v))
			}
		}
		al := []string{}
		if strings.ToLower(a.Header) != a.Label {
			al = append(al, strings.ToLower(a.Header))
		}
		o.Attributes = append(o.Attributes, &OAttribute{ID: a.ID, Label: a.Label, Definition: a.Definition,
			Domain: a.Domain, Datatype: a.Datatype, Key: a.Key, EnumValues: ev, Aliases: al})
	}
	o.Disjoint = d.Disjoint
	return o
}
