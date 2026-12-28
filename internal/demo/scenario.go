// The knowledge demo: the planted scenario of the knowledge benchmark, written with its evidence, and the knowledge
// passes over it.

package demo

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/gstamatakis95/argus-knowledge-base/benchmarks/evals"
	"github.com/gstamatakis95/argus-knowledge-base/internal/ingest/parse"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/loose"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/internal/registry"
)

// scenarioDoc is one document of the knowledge scenario as it is being written.
type scenarioDoc struct {
	date string
	body []rune
	id   string
}

// knowledge writes the planted scenario (evals/knowledge.build) and runs the knowledge passes over it.
func (d seeder) knowledge(ctx context.Context) error {
	reg, err := d.RegistryIn(ctx)
	if err != nil {
		return err
	}
	if _, failed, _, err := reg.ApplyOps(ctx, evals.KnowledgeOntology(), "seed", "eval", ""); err != nil ||
		len(failed) > 0 {
		return firstErr(err, fmt.Errorf("scenario ontology did not apply: %v", failed))
	}
	onto, err := reg.Ontology(ctx, "")
	if err != nil {
		return err
	}
	k, err := d.KnowledgeIn(ctx)
	if err != nil {
		return err
	}
	ids, classOf := map[string]string{}, map[string]string{}
	for _, e := range evals.KnowledgeEntities() {
		ids[e[0]], err = k.AddEntity(ctx, knowledge.NewEntity{ClassID: e[1], Name: e[0], Origin: "agent"})
		if err != nil {
			return err
		}
		classOf[e[0]] = e[1]
	}
	docs, starts := scenarioDocs(evals.KnowledgeFacts())
	if err := d.scenarioDocuments(ctx, docs); err != nil {
		return err
	}
	w := &scenarioWriter{k: k, o: onto, ids: ids, classOf: classOf, docs: docs}
	for i, f := range evals.KnowledgeFacts() {
		if err := w.fact(ctx, f, starts[i]); err != nil {
			return err
		}
	}
	got, err := k.AfterPopulation(ctx, nil)
	if err != nil {
		return err
	}
	b, _ := json.Marshal(got)
	d.o.Log("%s", b)
	return nil
}

// firstErr returns err when set, else other.
func firstErr(err, other error) error {
	if err != nil {
		return err
	}
	return other
}

// scenarioKey is the document key of a fact's date.
func scenarioKey(date string) string {
	if date == "" {
		return "undated"
	}
	return date
}

// scenarioDocs lays out one document per date and the offset of every fact's quote in it.
func scenarioDocs(facts []evals.KnowledgeFact) (map[string]*scenarioDoc, []int) {
	docs := map[string]*scenarioDoc{}
	starts := make([]int, len(facts))
	for i, f := range facts {
		key := scenarioKey(f.Date)
		if docs[key] == nil {
			docs[key] = &scenarioDoc{date: f.Date}
		}
		starts[i] = len(docs[key].body)
		docs[key].body = append(docs[key].body, []rune(f.Quote+"\n")...)
	}
	return docs, starts
}

// scenarioDocuments stores the scenario's documents.
func (d seeder) scenarioDocuments(ctx context.Context, docs map[string]*scenarioDoc) error {
	g, err := d.IngestIn(ctx)
	if err != nil {
		return err
	}
	keys := make([]string, 0, len(docs))
	for k := range docs {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, key := range keys {
		doc := docs[key]
		id, err := g.Ingest(ctx, parse.RawDoc{SourceRef: "scenario-" + key, SourceType: "transcript",
			Title: "Call of " + key, Body: string(doc.body), Meta: map[string]any{"date": loose.OrNil(doc.date)}})
		if err != nil {
			return err
		}
		if err := d.Extraction.Known(ctx, id); err != nil {
			return err
		}
		doc.id = id
	}
	return nil
}

// scenarioWriter writes the planted facts with their evidence and mentions.
type scenarioWriter struct {
	k       *knowledge.Knowledge
	o       *registry.Ontology
	ids     map[string]string
	classOf map[string]string
	docs    map[string]*scenarioDoc
}

// fact writes one committed fact, its evidence and the mentions of its subject and object.
func (w *scenarioWriter) fact(ctx context.Context, f evals.KnowledgeFact, start int) error {
	doc := w.docs[scenarioKey(f.Date)]
	r := store.Row{"subject_id": w.ids[f.S], "property_id": f.P, "assertion_status": f.Status, "confidence": 0.9,
		"status": "committed", "valid_from": loose.OrNil(f.Date), "valid_to": nil,
		"ontology_version": w.o.VersionString(), "origin": "agent", "locked": f.Locked,
		"features": map[string]any{"support": 1}}
	if p := w.o.Properties[f.P]; p != nil && p.Kind == "object" {
		r["object_id"] = w.ids[f.O]
	} else {
		r["value"], r["value_norm"] = f.O, f.O
	}
	aid, err := w.k.Store().Insert(ctx, knowledge.Assertions, r)
	if err != nil {
		return err
	}
	if _, err := w.k.AddEvidence(ctx, "assertion", aid, knowledge.Span{DocID: doc.id, Start: start,
		End: start + len([]rune(f.Quote)), Quote: f.Quote}); err != nil {
		return err
	}
	for _, name := range []string{f.S, f.O} {
		if err := w.mention(ctx, name, f, doc.id, start); err != nil {
			return err
		}
		if f.S == f.O {
			break
		}
	}
	return nil
}

// mention writes the mention of a scenario entity found in a fact's quote.
func (w *scenarioWriter) mention(ctx context.Context, name string, f evals.KnowledgeFact, docID string,
	start int) error {
	id, ok := w.ids[name]
	n := strings.TrimRight(name, ".")
	at := strings.Index(f.Quote, n)
	if !ok || at < 0 {
		return nil
	}
	at = len([]rune(f.Quote[:at]))
	_, err := w.k.Store().Insert(ctx, knowledge.Mentions, store.Row{"doc_id": docID, "start": start + at,
		"end": start + at + len([]rune(n)), "text": n, "entity_id": id, "class_id": w.classOf[name]})
	return err
}
