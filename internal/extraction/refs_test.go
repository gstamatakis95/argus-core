// Tests of the references: which kind they are of, and what is no thing at all.

package extraction

import (
	"context"
	"fmt"
	"testing"
	"unicode/utf8"
)

// dxOf is a document that says one thing about each pair of names.
func dxOf(id string, facts ...RawFact) *DocExtraction {
	dx := &DocExtraction{DocID: id}
	for _, f := range facts {
		f.HasObject = f.Object != ""
		dx.Facts = append(dx.Facts, &f)
		dx.Mentions = append(dx.Mentions, Mention{Text: f.Subject, TypeLabel: f.SubjectType})
	}
	return dx
}

// TestReferencesGetTheirKind types numbered names by the word before the number, whoever numbers them.
func TestReferencesGetTheirKind(t *testing.T) {
	var dxs []*DocExtraction
	for i := range 4 {
		dxs = append(dxs, dxOf(fmt.Sprint("d", i),
			RawFact{Subject: fmt.Sprintf("#incident-%d", 120+i), Predicate: "hit", Object: "Checkout"},
			RawFact{Subject: fmt.Sprintf("purchase order %d", 9000+i), Predicate: "pays", Object: "Acme"},
			RawFact{Subject: fmt.Sprintf("PAY-%d", 10+i), Predicate: "blocks", Object: "Launch"},
			RawFact{Subject: fmt.Sprintf("CASE-%d", 77+i), SubjectType: "case", Predicate: "names", Object: "Acme"},
			RawFact{Subject: fmt.Sprintf("ship-%d", 40+i), SubjectType: fmt.Sprintf("ship-%d", 40+i),
				Predicate: "left", Object: "Piraeus"}))
	}
	dxs = append(dxs, dxOf("d9", RawFact{Subject: "CASE-99", Predicate: "names", Object: "Acme"},
		RawFact{Subject: "tier 2", SubjectType: "level 3 support", Predicate: "helps", Object: "Acme"}))
	known := func(word string) bool { return word == "order" }
	tidyRefs(dxs, known)
	for i, want := range []string{"incident", "order", "", "case", "ship"} {
		if got := dxs[0].Facts[i].SubjectType; got != want || dxs[0].Mentions[i].TypeLabel != want {
			t.Errorf("%s is of type %q, want %q", dxs[0].Facts[i].Subject, got, want)
		}
	}
	if got := dxs[4].Facts[0].SubjectType; got != "case" {
		t.Errorf("CASE-99 is of type %q", got)
	}
	if got := dxs[4].Facts[1].SubjectType; got != "level 3 support" {
		t.Errorf("a type with a number in it became %q", got)
	}
}

// TestIdleCodesAreValues keeps a coded thing that something is said about, and makes text of a code that only stands
// at the end of a fact.
func TestIdleCodesAreValues(t *testing.T) {
	const trace, device = "4bf92f3577b34da6a3ce929d0e0e4736", "550e8400-e29b-41d4-a716-446655440000"
	dx := dxOf("d", RawFact{Subject: "#incident-1", SubjectType: "incident", Predicate: "has trace", Object: trace,
		ObjectType: "trace id"}, RawFact{Subject: device, SubjectType: "device", Predicate: "runs", Object: "Edge"},
		RawFact{Subject: "#incident-1", SubjectType: "incident", Predicate: "hit", Object: device,
			ObjectType: "device"})
	tidyRefs([]*DocExtraction{dx}, func(string) bool { return false })
	if f := dx.Facts[0]; f.HasObject || f.Value != trace {
		t.Errorf("the trace is still a thing: %+v", f)
	}
	if f := dx.Facts[2]; !f.HasObject || f.ObjectType != "device" {
		t.Errorf("the device is no thing any more: %+v", f)
	}
}

// TestShortFor compares words with their short forms.
func TestShortFor(t *testing.T) {
	for _, c := range []struct {
		short, long string
		ok          bool
	}{{"inc", "incident", true}, {"tck", "ticket", true}, {"", "order", true}, {"pay", "chk", false},
		{"cident", "incident", false}, {"incident", "inc", false}} {
		if shortFor(c.short, c.long) != c.ok {
			t.Errorf("%q for %q", c.short, c.long)
		}
	}
}

// TestRulesReadReferences finds the numbered names in a chat without a model, and leaves amounts alone.
func TestRulesReadReferences(t *testing.T) {
	text := "#incident-123 affects Checkout. The order 1002 costs 1002 euros. We lost 50 orders in checkout-7f9c4-x2k."
	ch := Chunk{Text: text, SourceType: "page",
		Segments: []Segment{{End: utf8.RuneCountInString(text), Kind: "section"}}}
	ex, err := NewHeuristic().Extract(context.Background(), ch, &SchemaView{TypeLexicon: []string{"order"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, m := range ex.Mentions {
		got[m.Text] = true
	}
	for name, want := range map[string]bool{"#incident-123": true, "order 1002": true, "checkout-7f9c4-x2k": true,
		"lost 50": false, "costs 1002": false} {
		if got[name] != want {
			t.Errorf("%s found: %v, in %v", name, got[name], got)
		}
	}
}

// TestRulesReadEntries reads a loaded entry without a model, as they read the same words on a page.
func TestRulesReadEntries(t *testing.T) {
	text := "Alice works for Acme."
	for _, kind := range []string{"page", "entry"} {
		ch := Chunk{Text: text, SourceType: kind,
			Segments: []Segment{{End: utf8.RuneCountInString(text), Kind: "section"}}}
		ex, err := NewHeuristic().Extract(context.Background(), ch, &SchemaView{}, nil)
		if err != nil || len(ex.Facts) != 1 || ex.Facts[0].Quote != text {
			t.Errorf("of the kind %q: %v %v", kind, ex, err)
		}
	}
}
