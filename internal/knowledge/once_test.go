// Tests of what the writing of one record reads, and of mentions that two runs write at once.

package knowledge

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
)

// countingDocs counts how often documents are read.
type countingDocs struct {
	*MemDocs
	reads int
}

// Documents reads documents by id.
func (d *countingDocs) Documents(ctx context.Context, ids []string) (map[string]Document, error) {
	d.reads++
	return d.MemDocs.Documents(ctx, ids)
}

// countingOntology counts how often the ontology is read.
type countingOntology struct {
	*MemOntology
	reads int
}

// Ontology reads the ontology.
func (o *countingOntology) Ontology(ctx context.Context) (Ontology, error) {
	o.reads++
	return o.MemOntology.Ontology(ctx)
}

// TestARecordReadsOnce writes two records and counts the reads: one for each record, and the next record sees what
// changed in between.
func TestARecordReadsOnce(t *testing.T) {
	docs, onto := &countingDocs{MemDocs: NewMemDocs()}, &countingOntology{MemOntology: scenarioOntology()}
	e := newEnv(t, nil, func(o *Options) { o.Docs, o.Registry = docs, onto })
	write := func(doc, name, date string) {
		docs.Put(Document{ID: doc, Title: name, SourceRef: doc, Date: date})
		docs.reads, onto.reads = 0, 0
		must(e.k.WriteRecord(e.ctx, RecordIn{DocID: doc, SourceRef: doc, Kind: "k", ClassID: "c_acc",
			Names: []string{name}, At: Span{DocID: doc, Start: 0, End: 4, Quote: name},
			Things: []RecordThing{{ClassID: "c_feature", Name: "SSO", At: Span{DocID: doc, Start: 10, End: 13,
				Quote: "SSO"}}},
			Facts: []RecordFact{{PropertyID: "p_uses", Subject: Itself, Object: 0, At: Span{DocID: doc, Start: 5,
				End: 13, Quote: "uses SSO"}}}}, "tester"))
		if docs.reads != 1 || onto.reads != 1 {
			t.Errorf("%s: the document was read %d times and the ontology %d times", name, docs.reads, onto.reads)
		}
	}
	write("doc_1", "Acme", "2024-01-01")
	write("doc_2", "Bolt", "2024-02-01")
	facts := must(e.k.rows(e.ctx, Assertions, nil))
	if len(facts) != 2 {
		t.Fatalf("%d facts were written", len(facts))
	}
	for _, f := range facts {
		if ev := must(e.k.rows(e.ctx, Evidence, expr.Eq("target_id", store.Str(f, "id")))); len(ev) != 1 ||
			store.Str(ev[0], "quote") != "uses SSO" {
			t.Errorf("the evidence is %v", ev)
		}
	}
}

// TestADocumentMentionsAClusterOnce has a second run come with the same documents before the first one is done: each
// document mentions the cluster once.
func TestADocumentMentionsAClusterOnce(t *testing.T) {
	e := newEnv(t, nil)
	id := e.entity("Locked accounts", "c_feature")
	var at []Span
	for _, d := range []string{"2024-01-01", "2024-01-02", "2024-01-03"} {
		at = append(at, Span{DocID: e.doc(d), Start: 0, End: 6, Quote: "locked"})
	}
	second := make(chan error, 1)
	err := e.k.st.InTx(e.ctx, func(ctx context.Context) error {
		if err := e.k.Mention(ctx, id, "c_feature", "clusters", at); err != nil {
			return err
		}
		go func() { second <- e.k.Mention(e.ctx, id, "c_feature", "clusters", at) }()
		time.Sleep(200 * time.Millisecond)
		return nil
	})
	if err := errors.Join(err, <-second); err != nil {
		t.Fatal(err)
	}
	if got := must(e.k.rows(e.ctx, Mentions, expr.Eq("entity_id", id))); len(got) != len(at) {
		t.Fatalf("%d mentions of %d documents", len(got), len(at))
	}
}
