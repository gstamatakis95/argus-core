// Package gold is the synthetic known-answer gold set of evals/gold.py and evals/domains.py: a KB sampled from a
// hand-written seed ontology, transcripts and Confluence-style pages that mention a known subset of it with every
// mention tagged, and the split into train, test and holdout. A seed gives the same set, byte for byte in its JSON.
package gold

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/gstamatakis95/argus-knowledge-base/benchmarks/evals/seeded"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
)

// domainsJSON is evals/domains.py as data (FIRST, LAST and DOMAINS).
//
//go:embed domains.json
var domainsJSON []byte

// NameSpec says how a class's instances are named.
type NameSpec struct {
	Kind   string   `json:"kind"`
	A      []string `json:"a"`
	B      []string `json:"b"`
	Prefix string   `json:"prefix"`
	Items  []string `json:"items"`
}

// ClassSpec is one class of a seed ontology.
type ClassSpec struct {
	ID         string    `json:"id"`
	Label      string    `json:"label"`
	Definition string    `json:"definition"`
	Aliases    []string  `json:"aliases"`
	Parent     string    `json:"parent"`
	Names      *NameSpec `json:"names"`
	N          int       `json:"n"`
	HighStakes bool      `json:"high_stakes"`
	Postfix    bool      `json:"postfix"`
}

// PropSpec is a relation or an attribute with its phrasings.
type PropSpec struct {
	ID         string            `json:"id"`
	Label      string            `json:"label"`
	Domain     string            `json:"domain"`
	Range      string            `json:"range"`
	Datatype   string            `json:"datatype"`
	Card       string            `json:"card"`
	Temporal   bool              `json:"temporal"`
	Key        bool              `json:"key"`
	Definition string            `json:"definition"`
	PerSubject [2]int            `json:"per_subject"`
	Gen        []json.RawMessage `json:"gen"`
	Header     string            `json:"header"`
	T          []string          `json:"t"`
	Neg        []string          `json:"neg"`
	Hyp        []string          `json:"hyp"`
	Req        []string          `json:"req"`
}

// templates are the phrasings for a statement status.
func (p *PropSpec) templates(status string) []string {
	switch status {
	case "negated":
		return p.Neg
	case "hypothetical":
		return p.Hyp
	case "requested":
		return p.Req
	}
	return p.T
}

// gen decodes the value generator: its kind, two integer bounds and the enum values.
func (p *PropSpec) gen() (kind string, lo, hi int, enum []string) {
	_ = json.Unmarshal(p.Gen[0], &kind)
	if kind == "enum" {
		_ = json.Unmarshal(p.Gen[1], &enum)
		return kind, 0, 0, enum
	}
	if len(p.Gen) > 1 {
		_ = json.Unmarshal(p.Gen[1], &lo)
	}
	if len(p.Gen) > 2 {
		_ = json.Unmarshal(p.Gen[2], &hi)
	}
	return kind, lo, hi, nil
}

// CallSpec says who a call is about and who takes part.
type CallSpec struct {
	Focus        string `json:"focus"`
	Customer     string `json:"customer"`
	CustomerLink string `json:"customer_link"`
	Agent        string `json:"agent"`
}

// TableSpec is a reference table page.
type TableSpec struct {
	Title string   `json:"title"`
	Cls   string   `json:"cls"`
	Cols  []string `json:"cols"`
}

// Domain is one seed ontology.
type Domain struct {
	Name       string            `json:"name"`
	Classes    []*ClassSpec      `json:"classes"`
	Relations  []*PropSpec       `json:"relations"`
	Attributes []*PropSpec       `json:"attributes"`
	Disjoint   [][2]string       `json:"disjoint"`
	Call       CallSpec          `json:"call"`
	Tables     []TableSpec       `json:"tables"`
	Questions  []json.RawMessage `json:"competency_questions"`
}

// seeds is the decoded domains file.
type seeds struct {
	First   []string  `json:"first"`
	Last    []string  `json:"last"`
	Domains []*Domain `json:"domains"`
}

// loadSeeds decodes the embedded domains.
func loadSeeds() *seeds {
	var s seeds
	if err := json.Unmarshal(domainsJSON, &s); err != nil {
		panic(err)
	}
	return &s
}

// Domains lists the seed domains by name, in a fixed order.
func Domains() []string {
	var out []string
	for _, d := range loadSeeds().Domains {
		out = append(out, d.Name)
	}
	return out
}

// Value is an attribute value: an integer or a string.
type Value struct {
	S     string
	IsInt bool
	I     int
}

// IntValue makes an integer value.
func IntValue(i int) Value { return Value{IsInt: true, I: i, S: strconv.Itoa(i)} }

// StrValue makes a string value.
func StrValue(s string) Value { return Value{S: s} }

// String is str(v).
func (v Value) String() string { return v.S }

// MarshalJSON writes a number or a string.
func (v Value) MarshalJSON() ([]byte, error) {
	if v.IsInt {
		return []byte(strconv.Itoa(v.I)), nil
	}
	return json.Marshal(v.S)
}

// UnmarshalJSON reads a number or a string.
func (v *Value) UnmarshalJSON(b []byte) error {
	if len(b) > 0 && b[0] == '"' {
		v.IsInt = false
		return json.Unmarshal(b, &v.S)
	}
	i, err := strconv.Atoi(string(b))
	if err != nil {
		return fmt.Errorf("gold value %s: %w", b, err)
	}
	*v = IntValue(i)
	return nil
}

// The documents of gold.py: call transcripts around a focus entity, reference table pages, glossaries and briefs.

// counterfactual is a statement that is not true in the KB, for negated, hypothetical and requested turns.
func counterfactual(kb *KB, f *Fact, rng *seeded.Rand) *Fact {
	if f.Kind == "rel" {
		truths := map[string]bool{}
		for _, x := range kb.facts {
			if x.S == f.S && x.P == f.P {
				truths[x.O] = true
			}
		}
		var pool []string
		for _, o := range kb.instances(kb.rel[f.P].Range) {
			if !truths[o] {
				pool = append(pool, o)
			}
		}
		if len(pool) == 0 {
			return nil
		}
		return &Fact{S: f.S, P: f.P, Kind: f.Kind, O: seeded.Choice(rng, pool)}
	}
	v := kb.value(kb.att[f.P], kb.entities[f.S].Name)
	if v == *f.V {
		return nil
	}
	return &Fact{S: f.S, P: f.P, Kind: f.Kind, V: &v}
}

// neighbourhood picks up to n facts about the focus and its neighbours, valid on date.
func neighbourhood(kb *KB, focus, date string, rng *seeded.Rand, n int) []*Fact {
	first := kb.about(focus, date)
	hop := map[string]bool{}
	for _, f := range first {
		for _, x := range []string{f.S, f.O} {
			if x != "" && x != focus {
				hop[x] = true
			}
		}
	}
	var second []*Fact
	for _, e := range basic.SortedKeys(hop) {
		for _, f := range kb.about(e, date) {
			if f.S != focus && f.O != focus {
				second = append(second, f)
			}
		}
	}
	seeded.Shuffle(rng, second)
	picked := append(append([]*Fact{}, first...), second[:min(len(second), max(0, n-len(first)))]...)
	seeded.Shuffle(rng, picked)
	return picked[:min(n, len(picked))]
}

// turn is one speaker's turn of a call.
type turn struct {
	speaker string
	pieces  []Piece
}

// plain is a piece that mentions and states nothing.
func plain(text string) Piece {
	return Piece{Text: text, Mentions: []Mention{}, Facts: []Fact{}}
}

// planned is a fact to say with a status.
type planned struct {
	f      *Fact
	status string
}

// call is the state of one transcript being written.
type call struct {
	kb                    *KB
	rng                   *seeded.Rand
	w                     *Writer
	focus, customer, agnt string
	cname, aname          string
	turns                 []turn
}

// say adds a turn.
func (c *call) say(speaker string, pieces []Piece) {
	c.turns = append(c.turns, turn{speaker: speaker, pieces: pieces})
}

// makeTranscript writes one call about a focus entity.
func makeTranscript(kb *KB, rng *seeded.Rand, idx int, focus, date string) *Document {
	spec := kb.d.Call
	c := &call{kb: kb, rng: rng, w: newWriter(kb, rng, true), focus: focus}
	if spec.CustomerLink != "" {
		var custs []string
		for _, f := range kb.facts {
			if f.P == spec.CustomerLink && f.O == focus {
				custs = append(custs, f.S)
			}
		}
		if len(custs) > 0 {
			c.customer = seeded.Choice(rng, custs)
		}
	} else {
		c.customer = focus
	}
	c.agnt = seeded.Choice(rng, kb.instances(spec.Agent))
	c.cname = "Customer"
	if c.customer != "" {
		c.cname = kb.entities[c.customer].Name
	}
	c.aname = kb.entities[c.agnt].Name
	c.say(c.aname, []Piece{plain(seeded.Choice(rng, []string{"Hi, thanks for joining.",
		"Hello, thanks for making the time."}))})
	c.greet()
	c.body(c.plan(date))
	c.say(c.aname, []Piece{plain("Thanks, I think that covers everything.")})
	return c.document(idx, date)
}

// greet adds the customer's greeting.
func (c *call) greet() {
	link := c.kb.d.Call.CustomerLink
	switch {
	case c.customer != "" && link != "":
		fname := c.kb.entities[c.focus].Name
		c.w.seen[c.customer], c.w.seen[c.focus] = true, true
		c.say(c.cname, []Piece{{Text: fmt.Sprintf("Hi, this is %s from %s.", c.cname, fname), Mentions: []Mention{
			{Start: 12, End: 12 + len(c.cname), Entity: c.customer, Kind: "name"},
			{Start: 18 + len(c.cname), End: 18 + len(c.cname) + len(fname), Entity: c.focus, Kind: "name"}},
			Facts: []Fact{{S: c.customer, P: link, O: c.focus, Kind: "rel", Status: "asserted"}}}})
	case c.customer != "":
		c.w.seen[c.customer] = true
		c.say(c.cname, []Piece{{Text: fmt.Sprintf("Hi, this is %s.", c.cname), Mentions: []Mention{
			{Start: 12, End: 12 + len(c.cname), Entity: c.customer, Kind: "name"}}, Facts: []Fact{}}})
	}
}

// plan is what the call says: true facts, with counterfactual statements inserted.
func (c *call) plan(date string) []planned {
	var plan []planned
	for _, f := range neighbourhood(c.kb, c.focus, date, c.rng, c.rng.RandInt(8, 12)) {
		plan = append(plan, planned{f, "asserted"})
	}
	ks := []int{c.rng.RandInt(1, 2), c.rng.RandInt(1, 2), c.rng.RandInt(0, 1)}
	for si, status := range []string{"negated", "hypothetical", "requested"} {
		var cands []*Fact
		for _, p := range plan {
			if len(c.kb.prop(p.f.P).templates(status)) > 0 {
				cands = append(cands, p.f)
			}
		}
		for _, base := range seeded.Sample(c.rng, cands, min(ks[si], len(cands))) {
			if cf := counterfactual(c.kb, base, c.rng); cf != nil {
				at := c.rng.RandInt(1, len(plan))
				plan = append(plan[:at], append([]planned{{cf, status}}, plan[at:]...)...)
			}
		}
	}
	return plan
}

// body says the plan in turns of one to three statements.
func (c *call) body(plan []planned) {
	we := ""
	if c.kb.d.Call.CustomerLink != "" {
		we = c.focus
	}
	for i := 0; i < len(plan); {
		byCustomer := c.customer != "" && c.rng.Random() < 0.5
		speakerEnt, weEnt, speaker := c.agnt, "", c.aname
		if byCustomer {
			speakerEnt, weEnt, speaker = c.customer, we, c.cname
		}
		var pieces []Piece
		if c.rng.Random() < 0.3 {
			pieces = append(pieces, plain(seeded.Choice(c.rng, smallTalk)))
		}
		for range c.rng.RandInt(1, 3) {
			if i >= len(plan) {
				break
			}
			p := plan[i]
			i++
			if s := c.w.sentence(p.f, p.status, speakerEnt, weEnt, true); s != nil {
				pieces = append(pieces, *s)
			}
		}
		if len(pieces) > 0 {
			c.say(speaker, pieces)
		}
		if c.rng.Random() < 0.5 {
			c.w.lastSubject = ""
		}
	}
}

// document assembles the transcript.
func (c *call) document(idx int, date string) *Document {
	parts := []any{map[string]any{"name": c.aname, "role": "internal"}}
	if c.customer != "" {
		parts = append(parts, map[string]any{"name": c.cname, "role": "customer"})
	}
	id := fmt.Sprintf("call-%03d", idx)
	title := "Call with " + c.kb.entities[c.focus].Name
	turns := make([]any, len(c.turns))
	var pieces []Piece
	for k, t := range c.turns {
		texts := make([]string, len(t.pieces))
		for i, p := range t.pieces {
			texts[i] = p.Text
			p.Speaker, p.SpeakerEntity = t.speaker, c.agnt
			if t.speaker == c.cname {
				p.SpeakerEntity = c.customer
			}
			pieces = append(pieces, p)
		}
		turns[k] = map[string]any{"speaker": t.speaker, "t": fmt.Sprintf("00:%02d:00", k),
			"text": strings.Join(texts, " ")}
	}
	raw := map[string]any{"id": id, "title": title, "date": date, "participants": parts, "turns": turns}
	return &Document{ID: id, SourceType: "transcript", Title: title, Date: date, Raw: raw, Pieces: pieces}
}

// block is one block of a page: h2 text, a paragraph or list of pieces, or a table.
type block struct {
	kind   string
	text   string
	pieces []Piece
	header []string
}

// escaper makes text safe inside HTML and its quoted attributes.
var escaper = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;", "'", "&#x27;")

// esc is html.escape.
func esc(s string) string {
	return escaper.Replace(s)
}

// page writes a Confluence storage page from blocks.
func page(pid, title, date string, blocks []block) *Document {
	out := []string{"<h1>" + esc(title) + "</h1>"}
	pieces := []Piece{}
	for _, b := range blocks {
		switch b.kind {
		case "h2":
			out = append(out, "<h2>"+esc(b.text)+"</h2>")
		case "p":
			texts := make([]string, len(b.pieces))
			for i, p := range b.pieces {
				texts[i] = p.Text
			}
			out = append(out, "<p>"+esc(strings.Join(texts, " "))+"</p>")
		case "ul":
			var s strings.Builder
			for _, p := range b.pieces {
				s.WriteString("<li>" + esc(p.Text) + "</li>")
			}
			out = append(out, "<ul>"+s.String()+"</ul>")
		case "table":
			out = append(out, tableHTML(b))
		}
		pieces = append(pieces, b.pieces...)
	}
	raw := map[string]any{"id": pid, "source_type": "page", "title": title, "date": date,
		"storage": strings.Join(out, "")}
	return &Document{ID: pid, SourceType: "page", Title: title, Date: date, Raw: raw, Pieces: pieces}
}

// tableHTML writes a table block.
func tableHTML(b block) string {
	var s strings.Builder
	s.WriteString("<table><tbody><tr>")
	for _, h := range b.header {
		s.WriteString("<th>" + esc(h) + "</th>")
	}
	s.WriteString("</tr>")
	for _, r := range b.pieces {
		s.WriteString("<tr>")
		for _, c := range r.Cells {
			s.WriteString("<td>" + esc(c) + "</td>")
		}
		s.WriteString("</tr>")
	}
	s.WriteString("</tbody></table>")
	return s.String()
}

// Table pages, glossaries, briefs and the whole set with its split.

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

// The sampled KB of gold.py: named instances of the seed classes, relation facts (with planted changes over time
// for temporal relations) and attribute values.

// KB is the sampled knowledge base.
type KB struct {
	d        *Domain
	s        *seeds
	rng      *seeded.Rand
	cls      map[string]*ClassSpec
	rel      map[string]*PropSpec
	att      map[string]*PropSpec
	order    []string
	entities map[string]*Entity
	facts    []*Fact
}

// newKB samples a KB.
func newKB(d *Domain, s *seeds, rng *seeded.Rand) *KB {
	kb := &KB{d: d, s: s, rng: rng, cls: map[string]*ClassSpec{}, rel: map[string]*PropSpec{},
		att: map[string]*PropSpec{}, entities: map[string]*Entity{}}
	for _, c := range d.Classes {
		kb.cls[c.ID] = c
	}
	for _, r := range d.Relations {
		kb.rel[r.ID] = r
	}
	for _, a := range d.Attributes {
		kb.att[a.ID] = a
	}
	kb.build()
	return kb
}

// prop is a relation or attribute by id.
func (kb *KB) prop(id string) *PropSpec {
	if r, ok := kb.rel[id]; ok {
		return r
	}
	return kb.att[id]
}

// ancestors lists a class's ancestors, nearest first.
func (kb *KB) ancestors(cid string) []string {
	var out []string
	for kb.cls[cid].Parent != "" {
		cid = kb.cls[cid].Parent
		out = append(out, cid)
	}
	return out
}

// isA tells whether cid is anc or below it.
func (kb *KB) isA(cid, anc string) bool {
	if cid == anc {
		return true
	}
	return slices.Contains(kb.ancestors(cid), anc)
}

// instances lists the entities of a class and its subclasses, in creation order.
func (kb *KB) instances(cid string) []string {
	var out []string
	for _, id := range kb.order {
		if kb.isA(kb.entities[id].Cls, cid) {
			out = append(out, id)
		}
	}
	return out
}

// names draws n unused names.
func (kb *KB) names(spec *NameSpec, n int, used map[string]bool) []string {
	var out []string
	for len(out) < n {
		var name string
		switch spec.Kind {
		case "person":
			a := seeded.Choice(kb.rng, kb.s.First)
			name = a + " " + seeded.Choice(kb.rng, kb.s.Last)
		case "combo":
			a := seeded.Choice(kb.rng, spec.A)
			name = a + " " + seeded.Choice(kb.rng, spec.B)
		case "code":
			name = fmt.Sprintf("%s-%d", spec.Prefix, kb.rng.RandInt(100, 9999))
		default:
			name = spec.Items[len(out)]
		}
		if !used[name] {
			used[name] = true
			out = append(out, name)
		}
	}
	return out
}

// nonEmail drops everything but letters and dots.
var nonEmail = regexp.MustCompile(`[^a-z.]`)

// value draws an attribute value.
func (kb *KB) value(p *PropSpec, name string) Value {
	kind, lo, hi, enum := p.gen()
	switch kind {
	case "int":
		return IntValue(kb.rng.RandInt(lo, hi))
	case "date":
		m := kb.rng.RandInt(1, 12)
		return StrValue(fmt.Sprintf("%04d-%02d-%02d", lo, m, kb.rng.RandInt(1, 28)))
	case "money":
		return StrValue(fmt.Sprintf("%d.00 USD", kb.rng.RandInt(lo, hi)*1000))
	case "enum":
		return StrValue(seeded.Choice(kb.rng, enum))
	case "email":
		return StrValue(nonEmail.ReplaceAllString(strings.ReplaceAll(strings.ToLower(name), " ", "."), "") +
			"@example.org")
	}
	panic("unknown value generator " + kind)
}

// build samples entities and facts.
func (kb *KB) build() {
	used := map[string]bool{}
	for _, c := range kb.d.Classes {
		if c.Names == nil {
			continue
		}
		for _, name := range kb.names(c.Names, c.N, used) {
			id := c.ID + ":" + name
			kb.entities[id] = &Entity{ID: id, Cls: c.ID, Name: name}
			kb.order = append(kb.order, id)
		}
	}
	for _, r := range kb.d.Relations {
		kb.relationFacts(r)
	}
	for _, a := range kb.d.Attributes {
		for _, s := range kb.instances(a.Domain) {
			v := kb.value(a, kb.entities[s].Name)
			kb.facts = append(kb.facts, &Fact{S: s, P: a.ID, V: &v, Kind: "attr"})
		}
	}
}

// relationFacts samples one relation's facts, with a planted earlier value for some subjects of a temporal one.
func (kb *KB) relationFacts(r *PropSpec) {
	objs := kb.instances(r.Range)
	for _, s := range kb.instances(r.Domain) {
		k := kb.rng.RandInt(r.PerSubject[0], r.PerSubject[1])
		for _, o := range seeded.Sample(kb.rng, objs, min(len(objs), k)) {
			kb.facts = append(kb.facts, &Fact{S: s, P: r.ID, O: o, Kind: "rel"})
		}
		if !r.Temporal || kb.rng.Random() >= 0.35 || len(objs) <= 1 {
			continue
		}
		var cur *Fact
		for _, f := range kb.facts {
			if f.S == s && f.P == r.ID {
				cur = f
				break
			}
		}
		var others []string
		for _, o := range objs {
			if o != cur.O {
				others = append(others, o)
			}
		}
		old := seeded.Choice(kb.rng, others)
		m := kb.rng.RandInt(5, 8)
		change := fmt.Sprintf("2026-%02d-%02d", m, kb.rng.RandInt(1, 28))
		cur.ValidFrom = change
		kb.facts = append(kb.facts, &Fact{S: s, P: r.ID, O: old, Kind: "rel", ValidTo: change})
	}
}

// about lists the facts an entity takes part in, valid on date when one is given.
func (kb *KB) about(eid, date string) []*Fact {
	var out []*Fact
	for _, f := range kb.facts {
		if eid != f.S && (f.V != nil || eid != f.O) {
			continue
		}
		if date != "" && ((f.ValidTo != "" && date >= f.ValidTo) || (f.ValidFrom != "" && date < f.ValidFrom)) {
			continue
		}
		out = append(out, f)
	}
	return out
}

// The gold set as JSON: the gold ontology, the KB, the competency questions and the tagged documents.

// Fact is a KB fact, or a fact a piece of text states (with its status).
type Fact struct {
	S         string `json:"s"`
	P         string `json:"p"`
	O         string `json:"o,omitempty"`
	V         *Value `json:"v,omitempty"`
	Kind      string `json:"kind"`
	Status    string `json:"status,omitempty"`
	ValidFrom string `json:"valid_from,omitempty"`
	ValidTo   string `json:"valid_to,omitempty"`
}

// HasO tells a relation fact.
func (f *Fact) HasO() bool { return f.V == nil }

// Mention is a tagged span of a piece.
type Mention struct {
	Start  int    `json:"start"`
	End    int    `json:"end"`
	Entity string `json:"entity"`
	Kind   string `json:"kind"`
}

// Piece is one sentence, list item or table row, with what it mentions and states.
type Piece struct {
	Text          string         `json:"text"`
	Mentions      []Mention      `json:"mentions"`
	Facts         []Fact         `json:"facts"`
	Tbox          map[string]any `json:"tbox,omitempty"`
	Cells         []string       `json:"cells,omitempty"`
	Speaker       string         `json:"speaker,omitempty"`
	SpeakerEntity string         `json:"speaker_entity,omitempty"`
}

// Document is one generated source.
type Document struct {
	ID         string         `json:"id"`
	SourceType string         `json:"source_type"`
	Title      string         `json:"title"`
	Date       string         `json:"date"`
	Raw        map[string]any `json:"raw"`
	Pieces     []Piece        `json:"pieces"`
	Domain     string         `json:"domain"`
	Split      string         `json:"split"`
}

// Entity is a KB entity.
type Entity struct {
	ID   string `json:"id"`
	Cls  string `json:"cls"`
	Name string `json:"name"`
}

// OClass is a class of the gold ontology.
type OClass struct {
	ID         string   `json:"id"`
	Label      string   `json:"label"`
	Definition string   `json:"definition"`
	Aliases    []string `json:"aliases"`
	Parent     *string  `json:"parent"`
	HighStakes *bool    `json:"high_stakes"`
}

// ParentID is the parent's id, empty for a root.
func (c *OClass) ParentID() string {
	if c.Parent == nil {
		return ""
	}
	return *c.Parent
}

// ORelation is a relation of the gold ontology.
type ORelation struct {
	ID          string   `json:"id"`
	Label       string   `json:"label"`
	Definition  string   `json:"definition"`
	Domain      string   `json:"domain"`
	Range       string   `json:"range"`
	Cardinality string   `json:"cardinality"`
	Temporal    bool     `json:"temporal"`
	Aliases     []string `json:"aliases"`
}

// OAttribute is an attribute of the gold ontology.
type OAttribute struct {
	ID         string   `json:"id"`
	Label      string   `json:"label"`
	Definition string   `json:"definition"`
	Domain     string   `json:"domain"`
	Datatype   string   `json:"datatype"`
	Key        bool     `json:"key"`
	EnumValues []string `json:"enum_values"`
	Aliases    []string `json:"aliases"`
}

// Ontology is the gold ontology O*.
type Ontology struct {
	Classes    []*OClass     `json:"classes"`
	Relations  []*ORelation  `json:"relations"`
	Attributes []*OAttribute `json:"attributes"`
	Disjoint   [][2]string   `json:"disjoint"`
}

// Question is a competency question: a path from a subject, an optional bound variable and what to select.
type Question struct {
	Text    string      `json:"text"`
	S       string      `json:"s"`
	Path    [][2]string `json:"path"`
	Then    []string    `json:"then"`
	Bind    []string    `json:"bind"`
	BindLit []string    `json:"bindlit"`
	Cls     string      `json:"cls"`
	Select  string      `json:"select"`
}

// Set is a whole gold set.
type Set struct {
	GoldVersion string            `json:"gold_version"`
	Domain      string            `json:"domain"`
	Ontology    Ontology          `json:"ontology"`
	Entities    []*Entity         `json:"entities"`
	Facts       []*Fact           `json:"facts"`
	Questions   []json.RawMessage `json:"competency_questions"`
	Documents   []*Document       `json:"documents"`
}

// CompetencyQuestions decodes the questions.
func (s *Set) CompetencyQuestions() []Question {
	out := make([]Question, len(s.Questions))
	for i, q := range s.Questions {
		_ = json.Unmarshal(q, &out[i])
	}
	return out
}

// Load reads a gold set from a JSON file.
func Load(path string) (*Set, error) {
	b, err := os.ReadFile(filepath.Clean(path))
	if err != nil {
		return nil, err
	}
	var s Set
	if err := json.Unmarshal(b, &s); err != nil {
		return nil, err
	}
	return &s, nil
}

// The Writer of gold.py: facts realised as sentences, with mention offsets, pronouns, type words, ASR name variants,
// fillers and tails.

// fillers, tails and smallTalk are the noise of spoken calls.
var (
	fillers = []string{"", "", "", "So ", "Right, ", "Um, ", "Yeah, ", "Okay so ", "And ", "Just to confirm, ",
		"From what I can see, "}
	tails = []string{"", "", "", "", ", as far as I know", ", if I remember correctly", " at the moment",
		", by the way"}
	smallTalk = []string{"Thanks for joining today.", "Can you hear me okay?", "Let me share my screen.",
		"Sorry, my dog is barking.", "Give me one second.", "Happy Friday, by the way.",
		"I was in Lisbon last week so I am catching up.", "That makes sense.", "Okay, got it.",
		"Let me check that for you.", "Sure, go ahead.", "Thanks, that is helpful.",
		"I will follow up by email after this call."}
	months = []string{"January", "February", "March", "April", "May", "June", "July", "August", "September",
		"October", "November", "December"}
)

// Writer realises facts as text.
type Writer struct {
	kb          *KB
	rng         *seeded.Rand
	spoken      bool
	seen        map[string]bool
	lastSubject string
}

// newWriter makes a writer.
func newWriter(kb *KB, rng *seeded.Rand, spoken bool) *Writer {
	return &Writer{kb: kb, rng: rng, spoken: spoken, seen: map[string]bool{}}
}

// thousands writes n with comma separators.
func thousands(n int) string {
	s := strconv.Itoa(n)
	var b strings.Builder
	for i, c := range s {
		if i > 0 && (len(s)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteRune(c)
	}
	return b.String()
}

// valueText writes a value the way a person would.
func (w *Writer) valueText(att *PropSpec, v Value) string {
	switch att.Datatype {
	case "date":
		var y, m, d int
		_, _ = fmt.Sscanf(v.S, "%d-%d-%d", &y, &m, &d)
		return seeded.Choice(w.rng, []string{fmt.Sprintf("%s %d, %d", months[m-1], d, y),
			fmt.Sprintf("%d %s %d", d, months[m-1], y), v.S})
	case "money":
		f, _ := strconv.ParseFloat(strings.Fields(v.S)[0], 64)
		n := thousands(int(f))
		return seeded.Choice(w.rng, []string{"$" + n, n + " dollars", "USD " + n})
	}
	return v.String()
}

// variantRe splits a compound company word into an ASR-style two-word variant.
var variantRe = regexp.MustCompile(`^([A-Z][a-z]{3,}?)(wind|water|clad|haven|crest|line|bridge)$`)

// capitalize is str.capitalize.
func capitalize(s string) string {
	r := []rune(strings.ToLower(s))
	if len(r) == 0 {
		return s
	}
	r[0] = unicode.ToUpper(r[0])
	return string(r)
}

// mention writes an entity and returns the text, the mention span within it and the mention kind.
func (w *Writer) mention(eid string, allowType bool) (string, int, int, string) {
	e := w.kb.entities[eid]
	c := w.kb.cls[e.Cls]
	name, kind := e.Name, "name"
	if w.spoken && strings.Contains(name, " ") && c.Names.Kind == "combo" && w.rng.Random() < 0.06 {
		a, b, _ := strings.Cut(name, " ")
		if m := variantRe.FindStringSubmatch(a); m != nil {
			name, kind = m[1]+" "+capitalize(m[2])+" "+b, "variant"
		}
	}
	first := !w.seen[eid]
	w.seen[eid] = true
	if c.Postfix {
		word := c.Label
		if w.rng.Random() >= 0.8 {
			word = seeded.Choice(w.rng, orLabel(c.Aliases, c.Label))
		}
		if w.rng.Random() < map[bool]float64{true: 0.85, false: 0.6}[first] {
			return "the " + name + " " + word, 4, 4 + len(name), kind
		}
		return name, 0, len(name), kind
	}
	if allowType && w.rng.Random() < map[bool]float64{true: 0.6, false: 0.12}[first] {
		pre := w.typeWord(c) + " "
		return pre + name, len(pre), len(pre) + len(name), kind
	}
	return name, 0, len(name), kind
}

// orLabel is the aliases, or the label alone when there are none.
func orLabel(aliases []string, label string) []string {
	if len(aliases) > 0 {
		return aliases
	}
	return []string{label}
}

// typeWord draws the determiner and type word put before a name.
func (w *Writer) typeWord(c *ClassSpec) string {
	r := w.rng.Random()
	var word string
	switch {
	case r < 0.6:
		word = c.Label
	case len(c.Aliases) > 0 && r < 0.85:
		word = seeded.Choice(w.rng, c.Aliases)
	case c.Parent != "":
		word = w.kb.cls[c.Parent].Label
	default:
		word = c.Label
	}
	det := "the"
	if w.kb.d.Call.Focus == c.ID || w.rng.Random() < 0.3 {
		det = seeded.Choice(w.rng, []string{"the", "our"})
	}
	return det + " " + word
}

// pronoun picks a pronoun for the subject, or "" for the name.
func (w *Writer) pronoun(sEnt, speakerEnt, weEnt string) string {
	switch {
	case w.spoken && speakerEnt != "" && sEnt == speakerEnt && w.rng.Random() < 0.6:
		return "I"
	case w.spoken && weEnt != "" && sEnt == weEnt && w.rng.Random() < 0.45:
		return "we"
	case w.lastSubject == sEnt && w.rng.Random() < 0.3:
		cls := w.kb.entities[sEnt].Cls
		anc := w.kb.ancestors(cls)
		top := cls
		if len(anc) > 0 {
			top = anc[len(anc)-1]
		}
		switch top {
		case "Organization", "Person", "Party", "Vendor":
			return "they"
		}
		return "it"
	}
	return ""
}

// verbRe is the first word after the subject slot.
var verbRe = regexp.MustCompile(`^ (\w+)`)

// agree rewrites a template led by {s} for a pronoun subject and returns the pronoun word and the template.
func agree(tpl, pron string) (string, string) {
	rest := tpl[3:]
	if strings.HasPrefix(rest, "'s ") {
		return map[string]string{"I": "my", "we": "our", "they": "their", "it": "its"}[pron], "{s}" + rest[2:]
	}
	vm := verbRe.FindStringSubmatch(rest)
	if vm == nil || pron == "it" {
		return pron, tpl
	}
	v := vm[1]
	conj := map[string]string{"is": "are", "was": "were", "has": "have", "does": "do"}[v]
	if pron == "I" && v == "is" {
		conj = "am"
	}
	if pron == "I" && v == "was" {
		conj = "was"
	}
	if conj == "" && strings.HasSuffix(v, "s") && len(v) > 3 {
		if strings.HasSuffix(v, "ies") {
			conj = v[:len(v)-3] + "y"
		} else {
			conj = v[:len(v)-1]
		}
	}
	if conj == "" {
		return pron, tpl
	}
	return pron, "{s} " + conj + rest[1+len(v):]
}

// slotRe finds the slots of a template.
var slotRe = regexp.MustCompile(`\{(s|o|v)\}`)

// fill writes a template's slots and returns the text and its mentions.
func (w *Writer) fill(tpl string, f *Fact, spec *PropSpec, pword string) (string, []Mention) {
	mentions := []Mention{}
	var out strings.Builder
	pos := 0
	for _, m := range slotRe.FindAllStringSubmatchIndex(tpl, -1) {
		out.WriteString(tpl[pos:m[0]])
		pos = m[1]
		slot := tpl[m[2]:m[3]]
		switch {
		case slot == "v":
			out.WriteString(w.valueText(spec, *f.V))
		case slot == "s" && pword != "" && m[0] == 0:
			mentions = append(mentions, Mention{Start: out.Len(), End: out.Len() + len(pword), Entity: f.S,
				Kind: "pronoun"})
			out.WriteString(pword)
		default:
			eid := f.S
			if slot == "o" {
				eid = f.O
			}
			text, a, b, kind := w.mention(eid, !strings.HasPrefix(tpl[pos:], "'s"))
			mentions = append(mentions, Mention{Start: out.Len() + a, End: out.Len() + b, Entity: eid, Kind: kind})
			out.WriteString(text)
		}
	}
	out.WriteString(tpl[pos:])
	return out.String(), mentions
}

// sentence realises one fact with a status, or returns nil when the property has no phrasing for it.
func (w *Writer) sentence(f *Fact, status, speakerEnt, weEnt string, decorate bool) *Piece {
	spec := w.kb.prop(f.P)
	tpls := spec.templates(status)
	if len(tpls) == 0 {
		return nil
	}
	tpl := strings.TrimPrefix(seeded.Choice(w.rng, tpls), "~")
	pword := ""
	if pron := w.subjectPronoun(tpl, f, status, speakerEnt, weEnt); pron != "" {
		pword, tpl = agree(tpl, pron)
	}
	out, mentions := w.fill(tpl, f, spec, pword)
	w.lastSubject = f.S
	pre, tail := w.decoration(status, decorate)
	lead := len(mentions) > 0 && mentions[0].Start == 0 && mentions[0].Kind != "pronoun"
	if pre == "" && unicode.IsLower(rune(out[0])) && !lead {
		out = strings.ToUpper(out[:1]) + out[1:]
	}
	end := "."
	low := strings.ToLower(out)
	if status == "requested" && (strings.HasPrefix(low, "could") || strings.HasPrefix(low, "can")) {
		end = "?"
	}
	for i := range mentions {
		mentions[i].Start += len(pre)
		mentions[i].End += len(pre)
	}
	return &Piece{Text: pre + out + tail + end, Mentions: mentions, Facts: []Fact{stated(f, status)}}
}

// subjectPronoun is the pronoun that stands for the subject at the start of a template, or "".
func (w *Writer) subjectPronoun(tpl string, f *Fact, status, speakerEnt, weEnt string) string {
	if !strings.HasPrefix(tpl, "{s}") || status == "requested" {
		return ""
	}
	pron := w.pronoun(f.S, speakerEnt, weEnt)
	if strings.Contains(tpl, " no longer ") {
		return ""
	}
	return pron
}

// decoration draws the spoken filler before a sentence and the tail after an assertion.
func (w *Writer) decoration(status string, decorate bool) (string, string) {
	if !decorate || !w.spoken {
		return "", ""
	}
	pre, tail := seeded.Choice(w.rng, fillers), ""
	if status == "asserted" {
		tail = seeded.Choice(w.rng, tails)
	}
	return pre, tail
}

// stated is the fact a piece states: subject, property, kind, object or value and status.
func stated(f *Fact, status string) Fact {
	return Fact{S: f.S, P: f.P, O: f.O, V: f.V, Kind: f.Kind, Status: status}
}
