// Parity with the first version (docs/archive/23): testdata/parity.json.gz holds what its heuristic pipeline did on
// the saas_support gold corpus. These tests replay the same documents through the Go code
// and compare what each step produced.

package extraction

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"testing"
)

// recordedMention is a mention as the first version dumped it.
type recordedMention struct {
	Text      string  `json:"text"`
	Start     int     `json:"start"`
	End       int     `json:"end"`
	TypeLabel *string `json:"type_label"`
	Pronoun   bool    `json:"pronoun"`
	RefersTo  *string `json:"refers_to"`
}

// recordedFact is a fact as the first version dumped it.
type recordedFact struct {
	Subject      string  `json:"subject"`
	SubjectType  *string `json:"subject_type"`
	Predicate    string  `json:"predicate"`
	Object       *string `json:"object"`
	ObjectType   *string `json:"object_type"`
	Value        *string `json:"value"`
	Datatype     *string `json:"datatype"`
	Status       string  `json:"status"`
	Quote        string  `json:"quote"`
	Start        int     `json:"start"`
	End          int     `json:"end"`
	Speaker      *string `json:"speaker"`
	Confidence   float64 `json:"confidence"`
	Context      string  `json:"context"`
	CitedContext string  `json:"cited_context"`
}

// recordedReading is one document's extraction as the first version dumped it.
type recordedReading struct {
	DocID    string            `json:"doc_id"`
	Dropped  int               `json:"dropped"`
	Mentions []recordedMention `json:"mentions"`
	Facts    []recordedFact    `json:"facts"`
	Hints    []TypeHint        `json:"hints"`
}

// recordedSegment is a segment as the first version dumped it.
type recordedSegment struct {
	Start   int     `json:"start"`
	End     int     `json:"end"`
	Kind    string  `json:"kind"`
	Speaker *string `json:"speaker"`
	Role    *string `json:"role"`
	Heading *string `json:"heading"`
}

// recordedDoc is a document with its chunks.
type recordedDoc struct {
	ID         string         `json:"id"`
	Title      string         `json:"title"`
	SourceType string         `json:"source_type"`
	SourceRef  string         `json:"source_ref"`
	Revision   int            `json:"revision"`
	Body       string         `json:"body"`
	Meta       map[string]any `json:"meta"`
	Chunks     []struct {
		ID       string            `json:"id"`
		Idx      int               `json:"idx"`
		Start    int               `json:"start"`
		End      int               `json:"end"`
		Text     string            `json:"text"`
		Segments []recordedSegment `json:"segments"`
	} `json:"chunks"`
}

// fixture is the whole parity file.
type fixture struct {
	Docs   []recordedDoc `json:"docs"`
	Train  []string      `json:"train"`
	Test   []string      `json:"test"`
	Passes []struct {
		Lexicon []string          `json:"lexicon"`
		Docs    []recordedReading `json:"docs"`
	} `json:"passes"`
	Discovery  map[string]any            `json:"discovery"`
	Ops        []map[string]any          `json:"ops"`
	OpMeta     []map[string]any          `json:"op_meta"`
	Population map[string]map[string]any `json:"population"`
	Facts      []map[string]any          `json:"facts"`
	Entities   []map[string]any          `json:"entities"`
}

// deref is a dumped optional string, empty for None.
func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// loadFixture reads the parity file and the documents it holds.
func loadFixture(t *testing.T) (*fixture, *memDocs) {
	t.Helper()
	fh, err := os.Open("testdata/parity.json.gz")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = fh.Close() }()
	zr, err := gzip.NewReader(fh)
	if err != nil {
		t.Fatal(err)
	}
	var fx fixture
	if err := json.NewDecoder(zr).Decode(&fx); err != nil {
		t.Fatal(err)
	}
	docs := newMemDocs()
	for _, d := range fx.Docs {
		date, _ := d.Meta["date"].(string)
		var chunks []Chunk
		for _, c := range d.Chunks {
			ch := Chunk{ID: c.ID, DocID: d.ID, Idx: c.Idx, Start: c.Start, End: c.End, Text: c.Text,
				SourceType: d.SourceType, DocMeta: d.Meta}
			for _, s := range c.Segments {
				ch.Segments = append(ch.Segments, Segment{Start: s.Start, End: s.End, Kind: s.Kind,
					Speaker: deref(s.Speaker), Role: deref(s.Role), Heading: deref(s.Heading)})
			}
			chunks = append(chunks, ch)
		}
		docs.Put(&Document{ID: d.ID, Title: d.Title, SourceType: d.SourceType, Body: d.Body, Date: date,
			Revision: d.Revision}, chunks)
	}
	return &fx, docs
}

// mentionStr renders a mention for comparison.
func mentionStr(text string, start, end int, typ string, pron bool, ref string) string {
	return fmt.Sprintf("%q %d-%d type=%q pron=%v ref=%q", text, start, end, typ, pron, ref)
}

// factStr renders a fact for comparison.
func factStr(f recordedFact) string {
	return fmt.Sprintf("s=%q st=%q p=%q o=%q ot=%q v=%q dt=%q status=%s q=%q %d-%d sp=%q c=%.4f ctx=%q cite=%q",
		f.Subject, deref(f.SubjectType), f.Predicate, deref(f.Object), deref(f.ObjectType), deref(f.Value),
		deref(f.Datatype), f.Status, f.Quote, f.Start, f.End, deref(f.Speaker), f.Confidence, f.Context,
		f.CitedContext)
}

// goFact converts a Go fact to the dumped shape.
func goFact(f *RawFact) recordedFact {
	p := recordedFact{Subject: f.Subject, SubjectType: &f.SubjectType, Predicate: f.Predicate,
		ObjectType: &f.ObjectType,
		Datatype:   &f.Datatype, Status: f.Status, Quote: f.Quote, Start: f.Start, End: f.End, Speaker: &f.Speaker,
		Confidence: f.Confidence, Context: f.Context, CitedContext: f.CitedContext}
	if f.HasObject {
		p.Object = &f.Object
	}
	if f.HasValue {
		p.Value = &f.Value
	}
	return p
}

// TestHeuristicExtractionMatchesTheRecording reads every training document with every lexicon pass and compares.
func TestHeuristicExtractionMatchesTheRecording(t *testing.T) {
	fx, docs := loadFixture(t)
	ctx := context.Background()
	be := NewHeuristic()
	n := 0
	for _, pass := range fx.Passes {
		for _, d := range pass.Docs {
			n += len(d.Facts)
		}
	}
	if len(fx.Passes) < 2 || n < 500 {
		t.Fatalf("fixture too small: %d passes, %d facts", len(fx.Passes), n)
	}
	for pi, pass := range fx.Passes {
		view := &SchemaView{TypeLexicon: pass.Lexicon}
		for _, want := range pass.Docs {
			got, err := ExtractDocument(ctx, docs, be, want.DocID, view)
			if err != nil {
				t.Fatal(err)
			}
			compareDX(t, fmt.Sprintf("pass %d doc %s", pi, want.DocID), want, got)
		}
	}
}

// compareDX compares one document's extraction.
func compareDX(t *testing.T, where string, want recordedReading, got *DocExtraction) {
	t.Helper()
	var wm, gm, wf, gf []string
	for _, m := range want.Mentions {
		wm = append(wm, mentionStr(m.Text, m.Start, m.End, deref(m.TypeLabel), m.Pronoun, deref(m.RefersTo)))
	}
	for _, m := range got.Mentions {
		gm = append(gm, mentionStr(m.Text, m.Start, m.End, m.TypeLabel, m.Pronoun, m.RefersTo))
	}
	for _, f := range want.Facts {
		wf = append(wf, factStr(f))
	}
	for _, f := range got.Facts {
		gf = append(gf, factStr(goFact(f)))
	}
	diff(t, where+" mentions", wm, gm)
	diff(t, where+" facts", wf, gf)
	var wh, gh []string
	for _, h := range want.Hints {
		wh = append(wh, fmt.Sprintf("%+v", h))
	}
	for _, h := range got.Hints {
		gh = append(gh, fmt.Sprintf("%+v", h))
	}
	diff(t, where+" hints", wh, gh)
	if want.Dropped != got.Dropped {
		t.Errorf("%s dropped: want %d got %d", where, want.Dropped, got.Dropped)
	}
}

// diff reports the first difference between two lists.
func diff(t *testing.T, where string, want, got []string) {
	t.Helper()
	for i := 0; i < max(len(want), len(got)); i++ {
		w, g := "<none>", "<none>"
		if i < len(want) {
			w = want[i]
		}
		if i < len(got) {
			g = got[i]
		}
		if w != g {
			t.Errorf("%s [%d] (want %d, got %d)\n want %s\n got  %s", where, i, len(want), len(got), w, g)
			return
		}
	}
}
