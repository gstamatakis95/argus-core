// Grounding and citing (tests/test_core.py): the cited context of a table row and a transcript turn, the canonical
// wording of a predicate, and objects referred to without their name.

package extraction

import (
	"context"
	"slices"
	"strings"
	"testing"
)

// TestCitedContextCarriesTableHeaderSpeakerAndAntecedent cites a table's header and a turn's speaker and antecedent.
func TestCitedContextCarriesTableHeaderSpeakerAndAntecedent(t *testing.T) {
	page := "Plans\n| Account | Plan | Seats |\n| Acme Corp | Summit | 55 |\n"
	f := &RawFact{Subject: "Acme Corp", Predicate: "seat count", Value: "55", HasValue: true,
		Quote: "| Acme Corp | Summit | 55 |", Start: strings.Index(page, "| Acme"), End: rlen(page) - 1}
	if got := citeContext(page, f, false); got != "table header: | Account | Plan | Seats |" {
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
	ctx := citeContext(call, g, true)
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
	kept, dropped := ground(text, &Extraction{Facts: []*RawFact{mk("parent is", "Speaker 2", "Hi, Mom.", 11, 19),
		mk("parent is", "Speaker 9", "Hi, Mom.", 11, 19), mk("friend of", "Ross", "Hi, Mom.", 11, 19),
		mk("friend of", "Ross", "This is my friend.", 20, 38)}})
	var got []string
	for _, f := range kept.Facts {
		got = append(got, f.Object+"|"+f.Quote)
	}
	if !slices.Equal(got, []string{"Speaker 2|Hi, Mom.", "Ross|This is my friend."}) || dropped != 2 {
		t.Fatalf("%v %d", got, dropped)
	}
}

// TestRewordedObject keeps a fact whose object is named in other words than its quote only when it comes with a sentence
// and is not a number.
func TestRewordedObject(t *testing.T) {
	text := "Evan: I messed up my knee playing basketball."
	mk := func(object, datatype, sentence string) *RawFact {
		f := &RawFact{Subject: "Evan", Predicate: "has", Sentence: sentence, Quote: "I messed up my knee"}
		if datatype != "" {
			f.Value, f.HasValue, f.Datatype = object, true, datatype
			return f
		}
		f.Object, f.HasObject = object, true
		return f
	}
	kept, dropped := ground(text, &Extraction{Facts: []*RawFact{mk("knee injury", "", "Evan hurt his knee."),
		mk("knee injury", "", ""), mk("2", "integer", "Evan has 2 knees."), mk("knee", "", "Evan hurt his knee.")}})
	if dropped != 2 || len(kept.Facts) != 2 || !kept.Facts[0].Reworded || kept.Facts[1].Reworded {
		t.Fatalf("dropped %d, kept %+v", dropped, kept.Facts)
	}
}

// TestRewordedNeedsSupport takes such a fact in only when the backend says that the quote supports it.
func TestRewordedNeedsSupport(t *testing.T) {
	dx := &DocExtraction{Reworded: []*RawFact{{Subject: "Evan", Object: "knee", HasObject: true, Quote: "Evan's knee"},
		{Subject: "Evan", Object: "elbow", HasObject: true, Quote: "Evan's knee"}}}
	pp := newPopulation(nil, nil, nil, NewHeuristic(), DefaultPopParams())
	if err := pp.supportedToo(context.Background(), dx); err != nil {
		t.Fatal(err)
	}
	if len(dx.Facts) != 1 || dx.Facts[0].Object != "knee" || pp.stats["dropped_ungrounded"] != 1 {
		t.Fatalf("%+v %v", dx.Facts, pp.stats)
	}
}
