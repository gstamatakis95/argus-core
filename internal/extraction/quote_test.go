// Quotes that differ from their text, and the later parts of a long table.

package extraction

import (
	"context"
	"strings"
	"testing"
)

const saidText = "Sam: Thanks.\nDana: Acme Corp’s on the Summit plan —\n" +
	"we moved in March. Is Beta unable to pay $1,500?\n"

// TestAQuoteMayDifferInCaseSpacingAndPunctuationOnly finds a quote and gives back the words of the text, and finds none
// that changes, adds or leaves out a word.
func TestAQuoteMayDifferInCaseSpacingAndPunctuationOnly(t *testing.T) {
	for _, c := range []struct{ text, quote, want string }{
		{saidText, "Acme Corp’s on the Summit plan", "Acme Corp’s on the Summit plan"},
		{saidText, "acme corp's on the Summit plan", "Acme Corp’s on the Summit plan"},
		{saidText, "Acme Corp’s on the Summit plan - we moved in March.",
			"Acme Corp’s on the Summit plan —\nwe moved in March."},
		{saidText, "is Beta unable to pay $1500", ""},
		{saidText, "is  Beta unable to pay $1,500.", "Is Beta unable to pay $1,500?"},
		{saidText, "Able to pay $1,500", ""},
		{saidText, "Acme Corp's not on the Summit plan", ""},
		{saidText, "Acme Corp's on the Apex plan", ""},
		{saidText, "Acme Corp's on the plan", ""},
		{saidText, "...", ""},
		{saidText, "", ""},
		{"| A | B |\n| Acme  | Summit |\n| Beta | Apex |", "| acme | Summit |", "| Acme  | Summit |"},
	} {
		start, end, ok := findQuote(c.text, c.quote)
		if got := sl(c.text, start, end); got != c.want || ok != (c.want != "") {
			t.Errorf("%q: %q %v, want %q", c.quote, got, ok, c.want)
		}
	}
}

// answered is a model that reports one relation for each quote.
func answered(quotes ...string) (*fakeGen, *Model) {
	var facts []any
	for _, q := range quotes {
		facts = append(facts, map[string]any{"subject": "Acme Corp", "predicate": "subscribes to", "object": "Summit",
			"value": "", "status": "asserted", "quote": q, "confidence": 0.9})
	}
	g := &fakeGen{answers: map[string]any{"You extract knowledge": map[string]any{"facts": facts}}}
	return g, newModel(g, defaultModelConfig())
}

// TestADroppedQuoteIsCounted reads a document whose model answers with a straight apostrophe, with an invented quote
// and without one: the first is stored in the words of the text, the others are counted.
func TestADroppedQuoteIsCounted(t *testing.T) {
	_, b := answered("Acme Corp's on the Summit plan", "Acme Corp signed for Summit.", "")
	docs := newMemDocs()
	ch := modelChunk(saidText)
	docs.Put(&Document{ID: "d1", Body: saidText, SourceType: "transcript"}, []Chunk{ch})
	dx, err := ExtractDocument(context.Background(), docs, b, "d1", &SchemaView{})
	if err != nil {
		t.Fatal(err)
	}
	if len(dx.Facts) != 1 || dx.Facts[0].Quote != "Acme Corp’s on the Summit plan" || dx.Dropped != 2 {
		t.Fatalf("%d facts, %d dropped: %+v", len(dx.Facts), dx.Dropped, dx.Facts)
	}
	if f := dx.Facts[0]; sl(saidText, f.Start, f.End) != f.Quote {
		t.Fatalf("span %d..%d", f.Start, f.End)
	}
}

// TestHeaderAbove finds the header of the table that a position lies in, and none where a table starts or ended.
func TestHeaderAbove(t *testing.T) {
	const head = "| Account | Plan |"
	body := "Pläne\n\n" + head + "\n| --- | --- |\n| Acme | Summit |\n| Beta | Apex |\n\nThe end.\n"
	for at, want := range map[string]string{head: "", "| ---": head, "| Beta": head, "Apex": head, "The end": "",
		"Pläne": ""} {
		if got := headerAbove(body, find(body, at, 0)); got != want {
			t.Errorf("at %q: %q", at, got)
		}
	}
}

// TestAModelIsToldTheHeaderOfALongTable names the columns to the reader and to the check of a fact in a later part of a
// table, and says nothing of a table otherwise.
func TestAModelIsToldTheHeaderOfALongTable(t *testing.T) {
	const row = "| Acme Corp | Summit |"
	for _, header := range []string{"", "| Account | Plan |"} {
		g, b := answered(row)
		ch := modelChunk(row + "\n")
		ch.SourceType, ch.TableHeader = "page", header
		ex, err := b.Extract(context.Background(), ch, &SchemaView{}, map[string]any{})
		if err != nil {
			t.Fatal(err)
		}
		if told := strings.Contains(userText(g.calls[0]), "middle of a table"); told != (header != "") ||
			!strings.Contains(userText(g.calls[0]), header) {
			t.Errorf("with header %q the reader is told %s", header, userText(g.calls[0]))
		}
		kept, _ := ground(ch, ex)
		if len(kept.Facts) != 1 || strings.TrimSpace(kept.Facts[0].Context) != header {
			t.Errorf("with header %q: %+v", header, kept.Facts)
		}
	}
}
