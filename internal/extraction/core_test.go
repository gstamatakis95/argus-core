// Grounding and citing (tests/test_core.py): the cited context of a table row and a transcript turn, the canonical
// wording of a predicate, and objects referred to without their name.

package extraction

import (
	"slices"
	"strings"
	"testing"
	"unicode/utf8"
)

// TestCitedContextCarriesTableHeaderSpeakerAndAntecedent cites a table's header and a turn's speaker and antecedent.
func TestCitedContextCarriesTableHeaderSpeakerAndAntecedent(t *testing.T) {
	page := "Plans\n| Account | Plan | Seats |\n| Acme Corp | Summit | 55 |\n"
	f := &RawFact{Subject: "Acme Corp", Predicate: "seat count", Value: "55", HasValue: true,
		Quote: "| Acme Corp | Summit | 55 |", Start: strings.Index(page, "| Acme"),
		End: utf8.RuneCountInString(page) - 1}
	if got := citeContext(page, Chunk{Text: page}, f, false); got != "table header: | Account | Plan | Seats |" {
		t.Fatalf("table context %q", got)
	}
	call := "Dana: Hi, this is Dana from Juniper Logistics.\nSam: Thanks for calling.\n" +
		"Dana: So we pay $64,000 a year.\n"
	q := "So we pay $64,000 a year."
	g := &RawFact{Subject: "Juniper Logistics", Predicate: "annual contract value", Value: "$64,000", HasValue: true,
		Quote: q, Start: strings.Index(call, q), End: strings.Index(call, q) + len(q)}
	if sp := speakerAt(call, g.Start); sp != "Dana" {
		t.Fatalf("speaker %q", sp)
	}
	ctx := citeContext(call, Chunk{Text: call}, g, true)
	if want := []string{"speaker: Dana", "earlier: Dana: Hi, this is Dana from Juniper Logistics."}; !slices.Equal(
		strings.Split(ctx, "\n"), want) {
		t.Fatalf("turn context %q", ctx)
	}
	if !strings.HasSuffix(EvidenceText(q, ctx), "quote: "+q) {
		t.Fatal(EvidenceText(q, ctx))
	}
}

// TestCanonicalWordingDoesNotDependOnSampling picks the same wording whichever form was sampled most.
func TestCanonicalWordingDoesNotDependOnSampling(t *testing.T) {
	a, b := newCounter[string](), newCounter[string]()
	a.add("is evaluating", 5)
	a.add("evaluating", 4)
	b.add("is evaluating", 4)
	b.add("evaluating", 5)
	if canonicalWording(a) != "evaluating" || canonicalWording(b) != "evaluating" {
		t.Fatalf("%s %s", canonicalWording(a), canonicalWording(b))
	}
}

// TestObjectReferredToWithoutItsNameIsGrounded keeps a participant or pronoun object the chunk names.
func TestObjectReferredToWithoutItsNameIsGrounded(t *testing.T) {
	text := "Speaker 1: Hi, Mom. This is my friend.\nSpeaker 2: Hello, dear. Ross called about it."
	mk := func(pred, obj, quote string, a, b int) *RawFact {
		return &RawFact{Subject: "Speaker 1", Predicate: pred, Object: obj, HasObject: true, Quote: quote, Start: a,
			End: b}
	}
	kept, dropped := ground(Chunk{Text: text}, &Extraction{Facts: []*RawFact{
		mk("parent is", "Speaker 2", "Hi, Mom.", 11, 19), mk("parent is", "Speaker 9", "Hi, Mom.", 11, 19),
		mk("friend of", "Ross", "Hi, Mom.", 11, 19),
		mk("friend of", "Ross", "This is my friend.", 20, 38)}})
	var got []string
	for _, f := range kept.Facts {
		got = append(got, f.Object+"|"+f.Quote)
	}
	if !slices.Equal(got, []string{"Speaker 2|Hi, Mom.", "Ross|This is my friend."}) || dropped != 2 {
		t.Fatalf("%v %d", got, dropped)
	}
}

// TestANumberIsGroundedHoweverItsThousandsAreWritten keeps a value whose quote groups the digits with points or commas,
// and drops one that the quote does not give.
func TestANumberIsGroundedHoweverItsThousandsAreWritten(t *testing.T) {
	for _, c := range []struct {
		quote, value string
		dropped      int
	}{{"Acme zahlt 1.500.000 Euro.", "1500000", 0}, {"Acme pays 1,500,000 euros.", "1500000", 0},
		{"Acme pays 1500000 euros.", "1.500.000", 0}, {"Acme pays 1.5 euros.", "15", 1}} {
		_, dropped := ground(Chunk{Text: c.quote}, &Extraction{Facts: []*RawFact{{Subject: "Acme", Predicate: "pays",
			Value: c.value, Quote: c.quote, End: utf8.RuneCountInString(c.quote)}}})
		if dropped != c.dropped {
			t.Errorf("%s from %q: %d dropped", c.value, c.quote, dropped)
		}
	}
}
