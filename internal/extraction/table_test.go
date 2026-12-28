// Tests of what the rules read from tables: which kind of thing a row is about, that one sheet is enough to learn a new
// kind, and that a row finds its header without a look at the rest of a long document.

package extraction

import (
	"context"
	"fmt"
	"strings"
	"testing"
)

// TestRowType names the kind of thing the rows of a table are about.
func TestRowType(t *testing.T) {
	for _, c := range [][3]string{{"Customer", "", "customer"}, {"Customer name", "Accounts", "customer"},
		{"Name", "Export > Suppliers", "supplier"}, {"Name", "Notes of the last call this week", "name"},
		{"Name", "Overview", "name"}, {"Title", "Books", "book"}, {"Name", "", "name"}} {
		if got := rowType(c[0], c[1]); got != c[2] {
			t.Errorf("%q under %q is %q, want %q", c[0], c[1], got, c[2])
		}
	}
}

// sheetDocs is one page with a table of n suppliers, cut after each hundred rows.
func sheetDocs(n int) *memDocs {
	const header = "| Supplier | City | Rating |"
	var parts []string
	for i := range n {
		if i%100 == 0 {
			parts = append(parts, "")
		}
		parts[len(parts)-1] += fmt.Sprintf("| Works %c%c%c | %s | %d |\n", 'A'+i/676%26, 'a'+i/26%26, 'a'+i%26,
			[]string{"Oslo", "Lyon", "Porto"}[i%3], i%5+1)
	}
	parts[0] = header + "\n|---|---|---|\n" + parts[0]
	docs, at := newMemDocs(), 0
	chunks := make([]Chunk, len(parts))
	for i, p := range parts {
		chunks[i] = Chunk{ID: fmt.Sprint(i), DocID: "d", Idx: i, Start: at, End: at + len(p), Text: p,
			SourceType: "page", Segments: []Segment{{End: len(p), Kind: "table"}}}
		if i > 0 {
			chunks[i].TableHeader = header
		}
		at += len(p)
	}
	docs.Put(&Document{ID: "d", Title: "suppliers", Body: strings.Join(parts, ""), SourceType: "page",
		Status: "chunked"}, chunks)
	return docs
}

// TestOneSheetTeachesANewKind learns a class and its properties from the only document there is.
func TestOneSheetTeachesANewKind(t *testing.T) {
	for n, want := range map[int]bool{2: false, 6: true} {
		ctx, docs, reg := context.Background(), sheetDocs(n), openRegistry(t)
		if _, err := newDiscovery(docs, reg, nil, NewHeuristic(), DefaultParams()).
			Run(ctx, docs.Order, "", ""); err != nil {
			t.Fatal(err)
		}
		o, err := reg.Ontology(ctx, "")
		if err != nil {
			t.Fatal(err)
		}
		var have []string
		for _, c := range o.Classes {
			have = append(have, c.Label)
		}
		for _, p := range append(o.ActiveProperties("data"), o.ActiveProperties("object")...) {
			have = append(have, p.Label)
		}
		all := " " + strings.Join(have, " ") + " "
		got := strings.Contains(all, " supplier ") && strings.Contains(all, " city ") &&
			strings.Contains(all, " rating ")
		if got != want {
			t.Errorf("%d rows teach %v", n, have)
		}
	}
}

// TestEveryRowIsCitedWithItsHeader reads a table that goes on over many passages.
func TestEveryRowIsCitedWithItsHeader(t *testing.T) {
	dx, err := ExtractDocument(context.Background(), sheetDocs(1000), NewHeuristic(), "d", &SchemaView{})
	if err != nil {
		t.Fatal(err)
	}
	if len(dx.Facts) != 2000 {
		t.Fatalf("%d facts of 1,000 rows", len(dx.Facts))
	}
	for _, f := range dx.Facts {
		if f.CitedContext != "table header: | Supplier | City | Rating |" || f.SubjectType != "supplier" {
			t.Fatalf("%q is cited with %q", f.Quote, f.CitedContext)
		}
	}
}

// TestEdit1 compares names that are one character apart, or are not.
func TestEdit1(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want bool
	}{{"halcyon", "halcyon", true}, {"halcyon", "halcion", true}, {"halcyon", "halcyo", true},
		{"halcyon", "xhalcyon", true},
		{"müller", "muller", true}, {"halcyon", "halcn", false}, {"halcyon", "hblcyen", false}, {"a𝔘b", "ab", true},
		{"a𝔘b", "axb", true}, {"", "a", true}, {"", "ab", false}, {"aaaa", "aaa", true}, {"abcd", "abdc", false}} {
		if edit1(c.a, c.b) != c.want || edit1(c.b, c.a) != c.want {
			t.Errorf("%q and %q", c.a, c.b)
		}
	}
}
