// How long a model takes to build: a tree of classes with part-whole statements along it.

package engine

import (
	"fmt"
	"testing"

	reasonerv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/reasoner/v1"
)

// tree states n classes, each a kind of the one at a tenth of its number, and every third one part of its neighbour's
// parent.
func tree(n int) []*reasonerv1.Statement {
	out := Axioms()
	name := func(i int) string { return fmt.Sprintf("C%d", i) }
	for i := 1; i < n; i++ {
		out = append(out, isa(name(i), name(i/10)))
		if i%3 == 0 {
			out = append(out, part(name(i), name((i-1)/10), ""))
		}
	}
	return out
}

// BenchmarkBuild builds models of a hundred, a thousand and ten thousand classes.
func BenchmarkBuild(b *testing.B) {
	for _, n := range []int{100, 1000, 10000} {
		sts := tree(n)
		b.Run(fmt.Sprint(n), func(b *testing.B) {
			for b.Loop() {
				if _, err := Build(sts); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
