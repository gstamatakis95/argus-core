// The polarity of a wording: whether a sentence says that a fact holds, that it does not ("doesn't work for") or that
// it no longer does ("used to work for"). The rules read it to set a status, population checks a model's reading
// against it, and what a person teaches about a wording is kept per polarity.

package extraction

import (
	"strings"

	"github.com/dlclark/regexp2"
)

var (
	negRx = compile(`(\b(?:not|never|no longer|cannot|neither|nor)\b|n't\b)`, regexp2.IgnoreCase)
	// endedRx is the wording knowledge.Resolve takes as the end of a fact.
	endedRx = compile(`\b(no longer|not any ?more|any ?more|used to|formerly|previously|stopped|ceased|discontinued|`+
		`(?:was|were) (?:on|using|with|at)|churned|cancell?ed|left us|(?:moved|switched) (?:off|away from))\b`,
		regexp2.IgnoreCase)
	// contrastRx is where a sentence turns from what ended to what holds.
	contrastRx = compile(`;|[.!?]\s|\bbut\b|\bnow\b|\binstead\b|\bin favou?r of\b|`+
		`(?<=\b(?:moved|switched) (?:off|away from) [^.;]{1,80}) to\b|`+
		`\band (?:(?:have|has|is|are|we|they|he|she|it|then|since) )*`+
		`(?:(?:moved|switched|migrated|went) (?:over )?to|started|adopted|chose|uses?|using|signed)\b`,
		regexp2.IgnoreCase)
	clauseRx    = compile(`;|[.!?]\s|\bbut\b|,\s*(?=not\b)`, regexp2.IgnoreCase)
	apostrophes = strings.NewReplacer("’", "'", "‘", "'", "ʼ", "'", "＇", "'")
	negForms    = strings.NewReplacer("can't", "can not", "cannot", "can not", "won't", "will not", "shan't",
		"will not", "ain't", "is not", "n't", " not")
	determiners = set("the a an our their your his her its my")
)

// straight writes every apostrophe the plain way. The text keeps its length in code points.
func straight(s string) string {
	return apostrophes.Replace(s)
}

// spanOf is where a fact's object or value first stands in a text, -1 when the text does not name it.
func spanOf(text string, f *RawFact) (int, int) {
	t := strings.ToLower(straight(f.target()))
	if t == "" {
		return -1, -1
	}
	at := find(strings.ToLower(text), t, 0)
	return at, at + rlen(t)
}

// saysOutside tells whether a pattern is found in a text outside the fact's own object or value.
func saysOutside(re *rx, text string, f *RawFact) bool {
	a, b := spanOf(text, f)
	for _, m := range re.finditer(text) {
		if a < 0 || m.end() <= a || m.start() >= b {
			return true
		}
	}
	return false
}

// endedWording tells whether a fact's sentence says that it no longer holds. What stands behind a contrast ("no longer
// uses Slack but uses Teams") did not end.
func endedWording(f *RawFact) bool {
	q := straight(f.Quote)
	if a, _ := spanOf(q, f); a >= 0 {
		start := 0
		for _, m := range contrastRx.finditer(q) {
			if m.end() <= a {
				start = m.end()
			}
		}
		q = from(q, start)
	}
	return saysOutside(endedRx, q, f)
}

// deniedWording tells whether the part of a fact's sentence that names its object says that it is not so.
func deniedWording(f *RawFact) bool {
	q := straight(f.Quote)
	if a, b := spanOf(q, f); a >= 0 {
		start, end := 0, rlen(q)
		for _, m := range clauseRx.finditer(q) {
			if m.end() <= a {
				start = m.end()
			}
			if m.start() >= b {
				end = min(end, m.start())
			}
		}
		q = sl(q, start, end)
	}
	return saysOutside(negRx, q, f)
}

// wordingOf is the key of a fact's wording with its polarity, so that what is learned about "works for" says nothing
// about "no longer works for".
func wordingOf(f *RawFact) string {
	k := PredKey(f.Predicate)
	switch {
	case endedRx.search(f.Predicate) != nil:
		return k
	case endedWording(f):
		return "no longer " + k
	case deniedWording(f):
		return "not " + k
	}
	return k
}

// plainPredicate takes the denial out of a predicate, "does not work for" becomes "work for".
func plainPredicate(pred string) string {
	low := noLongerRx.sub(negForms.Replace(strings.ToLower(straight(pred))), " ")
	var out []string
	for _, w := range pySplit(low) {
		if !neg[w] {
			out = append(out, w)
		}
	}
	for len(out) > 0 && (aux[out[0]] || modal[out[0]]) {
		out = out[1:]
	}
	return strings.Join(out, " ")
}

// deniedVerbatim tells whether the words before a fact's object are its predicate with a denial in front ("doesn't
// work for Acme" for "works for").
func deniedVerbatim(f *RawFact) bool {
	q := straight(f.Quote)
	a, _ := spanOf(q, f)
	pred := PredKey(f.Predicate)
	if a < 0 || pred == "" {
		return false
	}
	var toks []string
	for _, w := range pySplit(nonWordRx.sub(negForms.Replace(strings.ToLower(upto(q, a))), " ")) {
		if w == "never" {
			w = "not"
		}
		if !adv[w] {
			toks = append(toks, w)
		}
	}
	for len(toks) > 0 && determiners[toks[len(toks)-1]] {
		toks = toks[:len(toks)-1]
	}
	return strings.HasSuffix(" "+PredKey(strings.Join(toks, " ")), " not "+pred)
}

// polarised is a fact with the denial of its sentence in its status. A reader may leave it in the predicate, or give
// the plain predicate and miss it. A property whose own name holds a denial keeps it, and a fact that the reader
// ended is right as it is.
func (pp *Population) polarised(f *RawFact) *RawFact {
	pred, denied := f.Predicate, false
	if k := PredKey(pred); negRx.search(straight(pred)) != nil && len(pp.objIx[k])+len(pp.dataIx[k]) == 0 {
		if p := plainPredicate(pred); p != "" {
			pred, denied = p, true
		}
	} else {
		denied = deniedVerbatim(f)
	}
	flip := denied && f.Status == "asserted" && f.ValidTo == ""
	if pred == f.Predicate && !flip {
		return f
	}
	cp := *f
	cp.Predicate = pred
	if flip {
		cp.Status = "negated"
		pp.inc("denial_from_wording", 1)
	}
	return &cp
}
