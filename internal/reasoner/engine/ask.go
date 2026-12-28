// Asking: a base of statements and the questions over it. Base keeps the model of its statements. A question that
// needs assumptions gets a model of its own.

package engine

import (
	"context"
	"errors"

	reasonerv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/reasoner/v1"
)

// Base is a list of statements and what follows from them.
type Base struct {
	Statements []*reasonerv1.Statement
	Model      *Model
}

// NewBase builds the model of the statements.
func NewBase(stmts []*reasonerv1.Statement) (*Base, error) {
	m, err := Build(stmts)
	if err != nil {
		return nil, err
	}
	return &Base{Statements: stmts, Model: m}, nil
}

// Verdict is the answer to a question: whether the statement follows, or whether it cannot hold, with the proof.
type Verdict struct {
	Truth reasonerv1.Truth
	Proof *Proof
}

// found is a goal that holds: the model it holds in and what to prove there.
type found struct {
	m     *Model
	g     goal
	hit   *hit
	clash *clash
	base  int
}

// Ask says whether a statement follows, cannot hold, or neither. The proof rests on no statement it can do without.
func (b *Base) Ask(st *reasonerv1.Statement) (Verdict, error) {
	return b.ask(st, true)
}

// ask answers a question. With shrink, it answers again from fewer and fewer statements while the answer stays.
func (b *Base) ask(st *reasonerv1.Statement, shrink bool) (Verdict, error) {
	proofs, ok, err := b.follows(st)
	if err != nil {
		return Verdict{}, err
	}
	v := Verdict{Truth: reasonerv1.Truth_TRUTH_YES}
	if ok {
		v.Proof = joined(proofs)
	} else {
		if v.Proof, ok, err = b.refuted(st); err != nil {
			return Verdict{}, err
		}
		v.Truth = reasonerv1.Truth_TRUTH_NO
	}
	if !ok {
		return Verdict{Truth: reasonerv1.Truth_TRUTH_UNKNOWN}, nil
	}
	if shrink {
		v.Proof = b.shrink(st, v)
	}
	return v, nil
}

// shrink drops the statements a verdict can do without, one at a time, and returns the last proof with the same
// answer.
func (b *Base) shrink(st *reasonerv1.Statement, v Verdict) *Proof {
	best, set := v.Proof, v.Proof.Leaves()
	for i := 0; i < len(set); {
		keep := append(append([]int{}, set[:i]...), set[i+1:]...)
		p := b.again(st, v.Truth, keep)
		if p == nil {
			i++
			continue
		}
		best, set = p, p.Leaves()
		i = 0
	}
	return best
}

// again asks from some of the statements, nil when the answer is another one.
func (b *Base) again(st *reasonerv1.Statement, want reasonerv1.Truth, keep []int) *Proof {
	part, err := NewBase(pick(b.Statements, keep))
	if err != nil {
		return nil
	}
	v, err := part.ask(st, false)
	if err != nil || v.Truth != want {
		return nil
	}
	return v.Proof.moved(keep, map[*Proof]*Proof{})
}

// pick lists the statements at some positions.
func pick(sts []*reasonerv1.Statement, at []int) []*reasonerv1.Statement {
	out := make([]*reasonerv1.Statement, len(at))
	for i, j := range at {
		out[i] = sts[j]
	}
	return out
}

// follows proves every goal of a statement, false when one of them does not hold.
func (b *Base) follows(st *reasonerv1.Statement) ([]*Proof, bool, error) {
	goals, err := goalsOf(st)
	if err != nil {
		return nil, false, err
	}
	var out []*Proof
	for _, g := range goals {
		f, err := b.holds(g)
		if err != nil || f == nil {
			return nil, false, err
		}
		out = append(out, f.prove())
	}
	return out, len(out) > 0, nil
}

// refuted proves that a statement cannot hold. A side the rules cannot read as an assumption refutes nothing.
func (b *Base) refuted(st *reasonerv1.Statement) (*Proof, bool, error) {
	for _, g := range refutations(st) {
		f, err := b.holds(g)
		if _, ok := errors.AsType[Unsupported](err); ok {
			continue
		}
		if err != nil {
			return nil, false, err
		}
		if f != nil {
			return f.prove(), true, nil
		}
	}
	return nil, false, nil
}

// holds derives a goal, or returns nil. A goal also holds when its assumptions alone contradict the statements: then
// nothing can be a counterexample.
func (b *Base) holds(g goal) (*found, error) {
	m := b.Model
	if len(g.assume) > 0 {
		all := append(append(make([]*reasonerv1.Statement, 0, len(b.Statements)+len(g.assume)), b.Statements...),
			g.assume...)
		var err error
		if m, err = Build(all); err != nil {
			return nil, err
		}
	}
	f := &found{m: m, g: g, base: len(b.Statements)}
	if !g.clash {
		if f.hit = g.find(m); f.hit != nil {
			return f, nil
		}
	}
	if len(g.assume) > 0 && b.Model.Consistent() && !m.Consistent() {
		f.clash = &m.rl.clashes[0]
		return f, nil
	}
	return nil, nil
}

// prove writes the proof of a goal that holds.
func (f *found) prove() *Proof {
	p := &prover{m: f.m, names: f.g.names, base: f.base, memo: map[atom]*Proof{}}
	if f.clash != nil {
		return p.contradiction(*f.clash)
	}
	return p.proveHit(f.hit)
}

// joined makes one proof of several.
func joined(ps []*Proof) *Proof {
	if len(ps) == 1 {
		return ps[0]
	}
	return &Proof{Rule: "all", Conclusion: []Word{{Text: "all of these hold"}}, Premises: ps}
}

const maxBuilds = 400

// search is one run of a search that builds many models, up to a limit.
type search struct {
	ctx    context.Context
	builds int
}

// spend counts one model, false when the limit is reached or the caller is gone.
func (s *search) spend() bool {
	s.builds++
	return s.builds <= maxBuilds && s.ctx.Err() == nil
}

// Explain finds up to limit minimal sets of statements that the statement follows from, as positions in
// b.Statements. It walks a hitting-set tree: each set found is taken apart by leaving out one of its statements at a
// time and looking again. complete is false when a limit stopped it.
func (b *Base) Explain(ctx context.Context, st *reasonerv1.Statement, limit int) (sets [][]int, complete bool,
	err error) {
	s := &search{ctx: ctx}
	seen, queue := map[string]bool{}, [][]int{nil}
	tried := map[string]bool{"": true}
	for len(queue) > 0 {
		without := queue[0]
		queue = queue[1:]
		set, ok, err := b.minimal(s, st, without)
		if err != nil {
			return nil, false, err
		}
		if !ok {
			continue
		}
		if k := keyOf(set); !seen[k] {
			if len(sets) == limit {
				return sets, false, nil
			}
			seen[k] = true
			sets = append(sets, set)
		}
		for _, i := range set {
			next := with(without, i)
			if k := keyOf(next); !tried[k] {
				tried[k] = true
				queue = append(queue, next)
			}
		}
	}
	return sets, s.builds <= maxBuilds && ctx.Err() == nil, nil
}

// minimal finds one minimal set that avoids the given statements, false when the statement does not follow then.
func (b *Base) minimal(s *search, st *reasonerv1.Statement, without []int) ([]int, bool, error) {
	drop := map[int]bool{}
	for _, i := range without {
		drop[i] = true
	}
	var keep []int
	for i := range b.Statements {
		if !drop[i] {
			keep = append(keep, i)
		}
	}
	set, ok, err := b.usedBy(s, st, keep)
	if err != nil || !ok {
		return nil, false, err
	}
	for i := 0; i < len(set); {
		rest := append(append([]int{}, set[:i]...), set[i+1:]...)
		_, ok, err := b.usedBy(s, st, rest)
		if err != nil {
			return nil, false, err
		}
		if ok {
			set = rest
		} else {
			i++
		}
	}
	return set, true, nil
}

// usedBy proves the statement from some of the statements and returns the ones the proof rests on.
func (b *Base) usedBy(s *search, st *reasonerv1.Statement, keep []int) ([]int, bool, error) {
	if !s.spend() {
		return nil, false, nil
	}
	part, err := NewBase(pick(b.Statements, keep))
	if err != nil {
		return nil, false, err
	}
	proofs, ok, err := part.follows(st)
	if err != nil || !ok {
		return nil, false, err
	}
	var out []int
	for _, i := range joined(proofs).Leaves() {
		out = append(out, keep[i])
	}
	return out, true, nil
}
