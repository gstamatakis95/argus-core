// The documents of gold.py: call transcripts around a focus entity, reference table pages, glossaries and briefs.

package gold

import (
	"fmt"
	"sort"
	"strings"

	"github.com/gstamatakis95/argus-core/internal/evals/pyrand"
)

// counterfactual is a statement that is not true in the KB, for negated, hypothetical and requested turns.
func counterfactual(kb *KB, f *Fact, rng *pyrand.Rand) *Fact {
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
		return &Fact{S: f.S, P: f.P, Kind: f.Kind, O: pyrand.Choice(rng, pool)}
	}
	v := kb.value(kb.att[f.P], kb.entities[f.S].Name)
	if v == *f.V {
		return nil
	}
	return &Fact{S: f.S, P: f.P, Kind: f.Kind, V: &v}
}

// neighbourhood picks up to n facts about the focus and its neighbours, valid on date.
func neighbourhood(kb *KB, focus, date string, rng *pyrand.Rand, n int) []*Fact {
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
	for _, e := range sortedSet(hop) {
		for _, f := range kb.about(e, date) {
			if f.S != focus && f.O != focus {
				second = append(second, f)
			}
		}
	}
	pyrand.Shuffle(rng, second)
	picked := append(append([]*Fact{}, first...), second[:min(len(second), max(0, n-len(first)))]...)
	pyrand.Shuffle(rng, picked)
	return picked[:min(n, len(picked))]
}

// sortedSet lists a set in order.
func sortedSet(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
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

// statusKey maps a status to its template key.
var statusKey = map[string]string{"negated": "neg", "hypothetical": "hyp", "requested": "req"}

// planned is a fact to say with a status.
type planned struct {
	f      *Fact
	status string
}

// call is the state of one transcript being written.
type call struct {
	kb                    *KB
	rng                   *pyrand.Rand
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
func makeTranscript(kb *KB, rng *pyrand.Rand, idx int, focus, date string) *Document {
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
			c.customer = pyrand.Choice(rng, custs)
		}
	} else {
		c.customer = focus
	}
	c.agnt = pyrand.Choice(rng, kb.instances(spec.Agent))
	c.cname = "Customer"
	if c.customer != "" {
		c.cname = kb.entities[c.customer].Name
	}
	c.aname = kb.entities[c.agnt].Name
	c.say(c.aname, []Piece{plain(pyrand.Choice(rng, []string{"Hi, thanks for joining.",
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
		for _, base := range pyrand.Sample(c.rng, cands, min(ks[si], len(cands))) {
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
			pieces = append(pieces, plain(pyrand.Choice(c.rng, smallTalk)))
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

// escaper is Python's html.escape with quote=True.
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
