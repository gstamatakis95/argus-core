// The Writer of gold.py: facts realised as sentences, with mention offsets, pronouns, type words, ASR name variants,
// fillers and tails.

package gold

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"unicode"

	"github.com/gstamatakis95/argus-knowledge-base/benchmarks/evals/seeded"
)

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
