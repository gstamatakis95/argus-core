// Tests of looking at very few documents, and at those of which no two share a word.

package clusters

import (
	"fmt"
	"testing"

	pb "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/clusters/v1"
	"github.com/gstamatakis95/argus-knowledge-base/ports/documents"
)

// TestFewDocuments looks at namespaces with very few or odd documents.
func TestFewDocuments(t *testing.T) {
	cases := map[string][]string{
		"one":         {"Zanzibar Quetzal salary of Ms Example is 123456 euros\nNothing else"},
		"one short":   {"hello"},
		"empty":       {""},
		"two same":    {"the quick brown fox jumps", "the quick brown fox jumps over"},
		"two apart":   {"alpha beta gamma delta", "one two three four five"},
		"numbers":     {"12345 67890", "555 666 777"},
		"three apart": {"alpha beta gamma delta", "one two three four five", "red green blue yellow"},
		"marks":       {"!!! ??? ...", "--- ___ ***"},
	}
	for name, texts := range cases {
		for _, v := range []*pb.View{{MinSize: 1}, {MinSize: 1, By: pb.By_BY_WORDS}, {Topics: 5}} {
			t.Run(fmt.Sprintf("%s %v", name, v), func(t *testing.T) {
				defer func() {
					if r := recover(); r != nil {
						t.Errorf("panic: %v", r)
					}
				}()
				l := newLab(t, documents.Capabilities{Revisions: true, Offsets: true, Feed: true})
				for i, x := range texts {
					l.write(fmt.Sprintf("d-%d", i), "x", x)
				}
				c, err := l.s.All(l.Context(), l.in, v)
				if err != nil {
					t.Fatal(err)
				}
				t.Logf("%d documents, %d topics", c.Documents, len(c.Topics))
			})
		}
	}
}

// TestInsideASmallGroup looks inside a value that one document has, in a namespace with many documents.
func TestInsideASmallGroup(t *testing.T) {
	l := newLab(t, documents.Capabilities{Revisions: true, Offsets: true, Feed: true})
	l.s.Labels = []Labels{ByField{Docs: l.s.Docs}}
	for n := 1; n <= 20; n++ {
		l.docs.Put(l.in, documents.Input{SourceRef: fmt.Sprintf("d-%d", n), Body: textOf("denied", n),
			Meta: map[string]any{"severity": "low"}})
	}
	l.docs.Put(l.in, documents.Input{SourceRef: "one", Body: textOf("backup", 1),
		Meta: map[string]any{"severity": "high"}})
	src, err := l.s.Sources(l.Context(), l.in)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range src.Sources {
		for _, c := range s.Choices {
			t.Logf("offered: %v %s, %d groups", s.By, c.Of, c.Groups)
		}
	}
	defer func() {
		if r := recover(); r != nil {
			t.Errorf("looking inside severity high, which one document has: panic: %v", r)
		}
	}()
	c, err := l.s.All(l.Context(), l.in, &pb.View{Inside: &pb.Inside{By: pb.By_BY_FIELD, Of: "meta:severity",
		Label: "high"}})
	t.Log(c.GetDocuments(), err)
}
