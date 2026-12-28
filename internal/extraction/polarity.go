// The polarity of a wording: whether a sentence says that a fact holds, that it does not ("doesn't work for") or that
// it no longer does ("used to work for"). What a wording says is decided in knowledge. The rules read it to set a
// status, population checks a model's reading against it, and what a person teaches about a wording is kept per
// polarity.

package extraction

import (
	"cmp"
	"strings"

	"github.com/dlclark/regexp2"

	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
)

var (
	negRx    = compile(`(\b(?:not|never|no longer|cannot|neither|nor)\b|n't\b)`, regexp2.IgnoreCase)
	negForms = strings.NewReplacer("can't", "can not", "cannot", "can not", "won't", "will not", "shan't",
		"will not", "ain't", "is not", "n't", " not")
)

// straight writes every apostrophe the plain way. The text keeps its length in code points.
func straight(s string) string {
	return knowledge.Straight(s)
}

// Statement is what a fact says, in the words that its sentence may have for it.
func (f *RawFact) Statement() knowledge.Statement {
	s := knowledge.Statement{Subject: f.Subject, Predicate: f.Predicate}
	for _, o := range []string{f.Object, f.Value} {
		if o != "" {
			s.Objects = append(s.Objects, o)
		}
	}
	return s
}

// endedWording tells whether a fact's sentence says that it no longer holds.
func endedWording(f *RawFact) bool {
	_, ended := f.Statement().Ended(f.Quote)
	return ended
}

// deniedWording tells whether a fact's sentence says, in the words of its predicate, that it is not so.
func deniedWording(f *RawFact) bool {
	return f.Statement().Denied(f.Quote)
}

// wordingOf is the key of a fact's wording with its polarity, so that what is learned about "works for" says nothing
// about "no longer works for".
func wordingOf(f *RawFact) string {
	k := PredKey(f.Predicate)
	switch {
	case knowledge.EndCue(f.Predicate) != "":
		return k
	case endedWording(f):
		return "no longer " + k
	case deniedWording(f):
		return "not " + k
	}
	return k
}

// wordsOf is the key of the words of a fact's predicate whatever its polarity, so that the review learner sees one
// group of facts under "works for", "does not work for" and "no longer works for".
func wordsOf(f *RawFact) string {
	pred := f.Predicate
	if negRx.search(straight(pred)) != nil {
		pred = cmp.Or(plainPredicate(pred), pred)
	}
	return PredKey(pred)
}

// plainPredicate takes the denial out of a predicate, "does not work for" becomes "work for".
func plainPredicate(pred string) string {
	low := noLongerRx.blank(negForms.Replace(strings.ToLower(straight(pred))))
	var out []string
	for w := range strings.FieldsSeq(low) {
		if !neg[w] {
			out = append(out, w)
		}
	}
	for len(out) > 0 && (aux[out[0]] || modal[out[0]]) {
		out = out[1:]
	}
	return strings.Join(out, " ")
}

// polarised is a fact with the denial of its sentence in its status. A reader may leave it in the predicate, or give
// the plain predicate and miss it. A property whose own name holds a denial keeps it, and a fact that the reader
// ended is right as it is.
func (pp *population) polarised(f *RawFact) *RawFact {
	pred, denied := f.Predicate, false
	if k := PredKey(pred); negRx.search(straight(pred)) != nil && len(pp.objIx[k])+len(pp.dataIx[k]) == 0 {
		if p := plainPredicate(pred); p != "" {
			pred, denied = p, true
		}
	} else {
		denied = deniedWording(f)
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
