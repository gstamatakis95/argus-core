// Proofs: the derivations the rules kept, read back as a tree from a conclusion to the statements it rests on. Steps
// that only restate the one before are left out.

package engine

import (
	"slices"
	"strconv"
	"strings"

	reasonerv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/reasoner/v1"
)

// WordKind says what a word of a sentence names.
type WordKind int

// The kinds of words: plain text, or the name of a class, a property or an individual that a reader may know by a
// label.
const (
	Plain WordKind = iota
	Class
	Property
	Individual
)

// Word is a piece of a sentence.
type Word struct {
	Kind WordKind
	Text string
}

// Proof is a conclusion, the rule that gives it and the proofs of what the rule needs. Statements are positions in
// the base. An assumption of the question is not one of them.
type Proof struct {
	Conclusion []Word
	Rule       string
	Statements []int
	Premises   []*Proof
}

// Leaves lists the statements a proof rests on, in order.
func (p *Proof) Leaves() []int {
	set, seen := map[int]bool{}, map[*Proof]bool{}
	p.collect(set, seen)
	out := make([]int, 0, len(set))
	for i := range set {
		out = append(out, i)
	}
	slices.Sort(out)
	return out
}

// moved is the proof with its positions looked up in a list, sharing what the proof shares.
func (p *Proof) moved(at []int, done map[*Proof]*Proof) *Proof {
	if q, ok := done[p]; ok {
		return q
	}
	q := &Proof{Conclusion: p.Conclusion, Rule: p.Rule}
	done[p] = q
	for _, i := range p.Statements {
		q.Statements = append(q.Statements, at[i])
	}
	for _, r := range p.Premises {
		q.Premises = append(q.Premises, r.moved(at, done))
	}
	return q
}

// collect adds the statements of a proof and its premises, visiting a shared premise once.
func (p *Proof) collect(set map[int]bool, seen map[*Proof]bool) {
	if seen[p] {
		return
	}
	seen[p] = true
	for _, i := range p.Statements {
		set[i] = true
	}
	for _, q := range p.Premises {
		q.collect(set, seen)
	}
}

// prover reads the derivations of one model.
type prover struct {
	m     *Model
	names map[string]*reasonerv1.ClassExpr
	base  int
	memo  map[atom]*Proof
}

// trivial are the rules that say nothing worth reading.
var trivial = map[string]bool{"el-init": true, "el-top": true, "el-filler": true, "rdfs-top": true, "nominal": true}

// prove writes the proof of an atom.
func (p *prover) prove(a atom) *Proof {
	if q, ok := p.memo[a]; ok {
		return q
	}
	d := p.m.rl.derivs[a]
	q := &Proof{Conclusion: p.words(a), Rule: d.rule}
	p.memo[a] = q
	p.fill(q, d.src, d.premises)
	p.shorten(q)
	return q
}

// proveHit writes the proof of a conclusion found in the model.
func (p *prover) proveHit(h *hit) *Proof {
	if len(h.from) == 1 {
		return p.prove(h.from[0])
	}
	q := &Proof{Conclusion: p.words(h.says), Rule: "eq-rep"}
	p.fill(q, nil, h.from)
	return q
}

// fill adds the statements and the premises of a step.
func (p *prover) fill(q *Proof, src []int32, premises []atom) {
	for _, s := range src {
		if int(s) < p.base {
			q.Statements = append(q.Statements, int(s))
		}
	}
	for _, x := range premises {
		if trivial[p.m.rl.derivs[x].rule] {
			continue
		}
		if r := p.prove(x); !slices.Contains(q.Premises, r) {
			q.Premises = append(q.Premises, r)
		}
	}
}

// shorten names a step that only repeats statements "stated", and takes over the only premise of a step that says the
// same as it does.
func (p *prover) shorten(q *Proof) {
	if len(q.Premises) == 0 {
		q.Rule = "stated"
		return
	}
	if len(q.Premises) != 1 || sentence(q.Conclusion) != sentence(q.Premises[0].Conclusion) {
		return
	}
	r := q.Premises[0]
	own := q.Statements
	q.Rule, q.Premises = r.Rule, r.Premises
	q.Statements = append(own, r.Statements...)
	slices.Sort(q.Statements)
	q.Statements = slices.Compact(q.Statements)
}

// contradiction writes the proof of a clash.
func (p *prover) contradiction(c clash) *Proof {
	q := &Proof{Conclusion: append(p.clashSubject(c), Word{Text: ": " + c.detail}), Rule: c.kind}
	p.fill(q, c.src, c.premises)
	return q
}

// clashSubject names what a clash is about: the conclusion of its first premise.
func (p *prover) clashSubject(c clash) []Word {
	if len(c.premises) == 0 {
		return []Word{{Text: "contradiction"}}
	}
	return p.words(c.premises[0])
}

// words says an atom in words.
func (p *prover) words(a atom) []Word {
	k := p.m.k
	switch a.kind {
	case atomSub:
		return p.subWords(a.a, a.b)
	case atomLink:
		return slices.Concat(plain("every "), p.concept(a.b), link(k.roles.name(a.a)), plain("some "), p.concept(a.c))
	case atomType:
		if n, ok := k.nominal[a.b]; ok {
			return p.words(sameAtom(a.a, n))
		}
		if a.b == bottomConcept {
			return slices.Concat(p.node(a.a), plain(" cannot exist"))
		}
		if e := p.exprOf(a.b); e != nil && e.GetNamed() == "" {
			return slices.Concat(p.node(a.a), exprWords(e, false))
		}
		return slices.Concat(p.node(a.a), plain(" is a "), p.concept(a.b))
	case atomRel:
		return slices.Concat(p.node(a.b), link(k.roles.name(a.a)), p.node(a.c))
	}
	return slices.Concat(p.node(a.a), plain(" is the same as "), p.node(a.b))
}

// subWords says c ⊑ d.
func (p *prover) subWords(c, d int32) []Word {
	if d == bottomConcept {
		return slices.Concat(plain("there can be no "), p.concept(c))
	}
	if e := p.exprOf(d); e != nil && e.GetNamed() == "" {
		return slices.Concat(plain("every "), p.concept(c), exprWords(e, false))
	}
	return slices.Concat(plain("every "), p.concept(c), plain(" is a "), p.concept(d))
}

// exprOf is the expression a made-up concept stands for, nil for a class.
func (p *prover) exprOf(c int32) *reasonerv1.ClassExpr {
	if e := p.names[p.m.k.concepts.name(c)]; e != nil {
		return e
	}
	return p.m.k.freshExpr[c]
}

// concept names a class or says the expression it stands for.
func (p *prover) concept(c int32) []Word {
	if e := p.exprOf(c); e != nil {
		return exprWords(e, true)
	}
	for _, o := range p.m.k.rangeOrigin {
		if o.node == c {
			return p.concept(o.filler)
		}
	}
	if n, ok := p.m.k.nominal[c]; ok {
		return p.node(n)
	}
	if c == topConcept {
		return plain("thing")
	}
	return []Word{{Kind: Class, Text: p.m.k.concepts.name(c)}}
}

// node names an individual, or one of the unnamed ones of a question.
func (p *prover) node(n int32) []Word {
	name := p.m.k.nodes.name(n)
	if rest, ok := strings.CutPrefix(name, probePrefix); ok {
		return plain("something (" + rest + ")")
	}
	if p.m.k.literal[n] {
		text, _, _ := strings.Cut(name, "^^")
		return plain(text)
	}
	return []Word{{Kind: Individual, Text: name}}
}

// plain is one word of plain text.
func plain(s string) []Word {
	return []Word{{Text: s}}
}

// link is a property used as the verb of a sentence.
func link(r string) []Word {
	if strings.HasPrefix(r, freshPrefix) {
		return plain(" leads to ")
	}
	return []Word{{Text: " "}, {Kind: Property, Text: r}, {Text: " "}}
}

// exprWords says a class expression, as a noun ("thing that ...") or as what follows a subject.
func exprWords(e *reasonerv1.ClassExpr, noun bool) []Word {
	if n := e.GetNamed(); n != "" {
		if noun {
			return []Word{{Kind: Class, Text: n}}
		}
		return []Word{{Text: " is a "}, {Kind: Class, Text: n}}
	}
	said := exprVerb(e)
	if noun {
		return append(plain("thing that"), said...)
	}
	return said
}

// exprVerb says an expression as what follows a subject.
func exprVerb(e *reasonerv1.ClassExpr) []Word {
	switch v := e.GetExpr().(type) {
	case *reasonerv1.ClassExpr_Some:
		return slices.Concat(link(v.Some.GetProperty()), plain("some "), filler(v.Some.GetFiller()))
	case *reasonerv1.ClassExpr_All:
		return slices.Concat(link(v.All.GetProperty()), plain("only "), filler(v.All.GetFiller()))
	case *reasonerv1.ClassExpr_And:
		return joinExprs(v.And.GetItems(), " and")
	case *reasonerv1.ClassExpr_Or:
		return joinExprs(v.Or.GetItems(), " or")
	case *reasonerv1.ClassExpr_HasValue:
		return append(link(v.HasValue.GetProperty()), Word{Kind: Individual, Text: v.HasValue.GetIndividual()})
	case *reasonerv1.ClassExpr_MaxCard:
		return slices.Concat(link(v.MaxCard.GetProperty()),
			plain("at most "+strconv.Itoa(int(v.MaxCard.GetN()))+" "), filler(v.MaxCard.GetFiller()))
	case *reasonerv1.ClassExpr_Not:
		return slices.Concat(plain(" is not a "), filler(v.Not))
	}
	return plain(" is a thing")
}

// filler says the class a restriction is about.
func filler(e *reasonerv1.ClassExpr) []Word {
	if e == nil {
		return plain("thing")
	}
	return exprWords(e, true)
}

// joinExprs says several expressions joined by a word.
func joinExprs(items []*reasonerv1.ClassExpr, by string) []Word {
	var out []Word
	for i, e := range items {
		if i > 0 {
			out = append(out, Word{Text: by})
		}
		out = append(out, exprWords(e, false)...)
	}
	return out
}

// sentence joins words as they are.
func sentence(ws []Word) string {
	var b strings.Builder
	for _, w := range ws {
		b.WriteString(w.Text)
	}
	return b.String()
}
