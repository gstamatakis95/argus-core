// Names without a language model: the words and short phrases that the texts about a subject have and those about its
// neighbours do not. The name of a subject leaves out what the subjects above it are called already, because a name
// that repeats the one above says nothing.

package shape

import (
	"cmp"
	"context"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
)

// WordNames names subjects by their words.
type WordNames struct {
	Phrase int `json:"phrase"` // the most words of a phrase
	Texts  int `json:"texts"`  // the documents of a subject that are read
}

// standardNames are the parameters when none are set.
var standardNames = WordNames{Phrase: 3, Texts: 200}

// Check refuses values that cannot work.
func (n WordNames) Check() error {
	if err := atLeast("phrase", n.Phrase, 1); err != nil {
		return err
	}
	return atLeast("texts", n.Texts, 1)
}

// Name names every subject that has no name.
func (n WordNames) Name(_ context.Context, c *Corpus, _ Plan, top []*Node) error {
	n.level(c, top, map[string]bool{})
	return nil
}

// level names the subjects under one. above are the words of the names above them.
func (n WordNames) level(c *Corpus, nodes []*Node, above map[string]bool) {
	read := make([]phrases, len(nodes))
	for i, x := range nodes {
		read[i] = n.read(c, x.Texts)
	}
	taken := map[string]bool{}
	for _, x := range nodes {
		taken[textutil.Fold(x.Label)] = true
	}
	for i, x := range nodes {
		if x.Label == "" {
			x.Label = nameOf(read, i, c.Common, above, taken)
			taken[textutil.Fold(x.Label)] = true
		}
		under := maps.Clone(above)
		for _, w := range textutil.Words(x.Label) {
			under[w] = true
		}
		n.level(c, x.Under, under)
	}
}

// phrases are the runs of words of some texts: how many texts have each, and how it is written most.
type phrases struct {
	in      map[string]int
	written map[string]map[string]int
	texts   int
}

// read collects the phrases of some texts, evenly taken.
func (n WordNames) read(c *Corpus, of []int) phrases {
	out := phrases{in: map[string]int{}, written: map[string]map[string]int{}}
	out.texts = min(len(of), n.Texts)
	for i := range out.texts {
		seen := map[string]bool{}
		for _, run := range runsOf(c.Texts[of[i*len(of)/out.texts]].all()) {
			for from := range run {
				for to := from + 1; to <= min(len(run), from+n.Phrase); to++ {
					out.add(run[from:to], seen)
				}
			}
		}
	}
	return out
}

// add counts a phrase, once per text. One that starts or ends with an empty word is none.
func (p phrases) add(ws []string, seen map[string]bool) {
	first, last := textutil.Fold(ws[0]), textutil.Fold(ws[len(ws)-1])
	if !telling(first) || !telling(last) {
		return
	}
	text := strings.Join(ws, " ")
	key := textutil.Fold(text)
	if seen[key] {
		return
	}
	seen[key] = true
	p.in[key]++
	if p.written[key] == nil {
		p.written[key] = map[string]int{}
	}
	p.written[key][text]++
}

// runsOf cuts a text into runs of words with nothing but a space or a hyphen between them.
func runsOf(text string) [][]string {
	var out [][]string
	for _, line := range strings.FieldsFunc(text, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && !unicode.IsMark(r) && r != ' ' && r != '-' && r != '\''
	}) {
		if ws := strings.Fields(strings.ReplaceAll(line, "-", " ")); len(ws) > 0 {
			out = append(out, ws)
		}
	}
	return out
}

// scored is a phrase with how well it tells one group from the others.
type scored struct {
	key   string
	score float64
}

// nameOf makes the name of group g: the phrase that tells the most, and a second word beside a single one.
func nameOf(read []phrases, g int, c Common, above, taken map[string]bool) string {
	all := ranked(read, g, c, above)
	if len(all) == 0 {
		return numbered("Other", taken)
	}
	for i, s := range all[:min(len(all), 12)] {
		name := read[g].write(s.key)
		if !strings.Contains(s.key, " ") {
			name = beside(read[g], name, s.key, all[i+1:])
		}
		name = capital(name)
		if !taken[textutil.Fold(name)] {
			return name
		}
	}
	return numbered(capital(read[g].write(all[0].key)), taken)
}

// ranked are the phrases of group g, the most telling first.
func ranked(read []phrases, g int, c Common, above map[string]bool) []scored {
	var out []scored
	for key, n := range read[g].in {
		if n < min(2, read[g].texts) || repeats(key, above) {
			continue
		}
		here, there, others := float64(n)/float64(read[g].texts), 0.0, 0
		for h, r := range read {
			if h != g {
				there += float64(r.in[key])
				others += r.texts
			}
		}
		there = (there + 0.5) / float64(others+1)
		if here <= there || others == 0 && c.hollow(key) {
			continue
		}
		score := here * (math.Log(here/there) + 0.1*c.weight(key))
		score *= 1 + 0.35*float64(strings.Count(key, " "))
		out = append(out, scored{key, score})
	}
	slices.SortFunc(out, func(a, b scored) int {
		return cmp.Or(cmp.Compare(b.score, a.score), cmp.Compare(a.key, b.key))
	})
	return out
}

// hollow tells whether a phrase starts or ends with an everyday word. Beside other subjects their documents tell as
// much.
func (c Common) hollow(key string) bool {
	ws := strings.Fields(key)
	return c.weight(ws[0]) == 0 || c.weight(ws[len(ws)-1]) == 0
}

// repeats tells whether a phrase says a word again that a name above has.
func repeats(key string, above map[string]bool) bool {
	return slices.ContainsFunc(strings.Fields(key), func(w string) bool { return above[w] })
}

// beside adds a second word to a name of one word, when one tells about as much.
func beside(p phrases, name, key string, more []scored) string {
	for i, s := range more {
		if i == 5 {
			break
		}
		if !strings.Contains(s.key, key) && !strings.Contains(key, s.key) && !kin(s.key, key) {
			return name + ", " + p.write(s.key)
		}
	}
	return name
}

// kin tells whether two words are forms of one, by how they start.
func kin(a, b string) bool {
	n := 0
	for n < min(len(a), len(b)) && a[n] == b[n] {
		n++
	}
	return n >= 4 && n >= min(len(a), len(b))-2
}

// write is a phrase as most texts write it.
func (p phrases) write(key string) string {
	best, n := key, 0
	for _, w := range slices.Sorted(maps.Keys(p.written[key])) {
		if k := p.written[key][w]; k > n {
			best, n = w, k
		}
	}
	return best
}

// capital writes the first letter large.
func capital(s string) string {
	r, n := utf8.DecodeRuneInString(s)
	return string(unicode.ToUpper(r)) + s[n:]
}

// numbered is a name that is not taken.
func numbered(name string, taken map[string]bool) string {
	free := name
	for i := 2; taken[textutil.Fold(free)]; i++ {
		free = name + " " + strconv.Itoa(i)
	}
	return free
}
