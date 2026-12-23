// The demos that are not a gold set (argus demo --domain knowledge | temporal [--backdate]): the planted scenario
// of docs/archive/11, and the dated calls of docs/archive/13 read one at a time, either now or each on the morning
// after it took place, so that the knowledge axis has a past.

package rest

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/gstamatakis95/argus-core/benchmarks/evals"
	"github.com/gstamatakis95/argus-core/benchmarks/evals/pipeline"
	"github.com/gstamatakis95/argus-core/internal/extraction"
	"github.com/gstamatakis95/argus-core/internal/ingest/parse"
	"github.com/gstamatakis95/argus-core/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-core/internal/kit/loose"
	"github.com/gstamatakis95/argus-core/internal/kit/store"
	"github.com/gstamatakis95/argus-core/internal/knowledge"
	"github.com/gstamatakis95/argus-core/internal/registry"
)

// demoDomain seeds the knowledge and temporal demos. It answers false for the gold-set domains.
func (d *Domains) demoDomain(ctx context.Context, o DemoOptions) (bool, error) {
	switch o.Domain {
	case "knowledge":
		return true, d.demoKnowledge(ctx, o)
	case "temporal":
		if o.Backdate {
			return true, d.demoBackdated(ctx, o)
		}
		return true, d.demoTemporal(ctx, o)
	}
	return false, nil
}

// scenarioDoc is one document of the knowledge scenario as it is being written.
type scenarioDoc struct {
	date string
	body []rune
	id   string
}

// demoKnowledge writes the planted scenario (evals/knowledge.build) and runs the knowledge passes over it.
func (d *Domains) demoKnowledge(ctx context.Context, o DemoOptions) error {
	reg, err := d.Reg(ctx)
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
	k, err := d.K(ctx)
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
	o.Log("%s", b)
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
func (d *Domains) scenarioDocuments(ctx context.Context, docs map[string]*scenarioDoc) error {
	g, err := d.G(ctx)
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

// temporalCalls are the calls of the temporal world by date, the five oldest moved to the end (found late).
func temporalCalls() ([]evals.Call, error) {
	calls, _, err := evals.BuildTemporalWorld(11, 8)
	if err != nil {
		return nil, err
	}
	sort.SliceStable(calls, func(i, j int) bool {
		if calls[i].Date != calls[j].Date {
			return calls[i].Date < calls[j].Date
		}
		return calls[i].Ref < calls[j].Ref
	})
	late := min(5, len(calls))
	return append(calls[late:], calls[:late]...), nil
}

// seedTemporalSchema puts the saas_support gold ontology on record (evals/temporal.Run).
func (d *Domains) seedTemporalSchema(ctx context.Context) error {
	reg, err := d.Reg(ctx)
	if err != nil {
		return err
	}
	g, err := evals.LoadGold("saas_support", "")
	if err != nil {
		return err
	}
	return (&pipeline.World{Ctx: ctx, Reg: reg}).SeedGold(g)
}

// readCall ingests one call and runs population on it.
func (d *Domains) readCall(ctx context.Context, ref, date, speaker, role, text string) error {
	g, err := d.G(ctx)
	if err != nil {
		return err
	}
	b, _ := json.Marshal(map[string]any{"id": ref, "date": date, "title": ref,
		"turns": []any{map[string]any{"speaker": speaker, "role": role, "text": text}}})
	id, err := g.Content(ctx, string(b), "transcript_json", ref, "", nil)
	if err != nil {
		return err
	}
	r, err := d.Extraction.Run(ctx, nil, "population", []string{id}, &extraction.RunParams{})
	if err == nil && store.Str(r, "status") != "done" {
		err = fmt.Errorf("population of %s: %s", ref, store.Str(r, "error"))
	}
	return err
}

// demoTemporal reads the dated calls one at a time, seeds the team and adds people's corrections.
func (d *Domains) demoTemporal(ctx context.Context, o DemoOptions) error {
	calls, err := temporalCalls()
	if err != nil {
		return err
	}
	if err := d.seedTemporalSchema(ctx); err != nil {
		return err
	}
	for _, c := range calls {
		if err := d.readCall(ctx, c.Ref, c.Date, "Dana Agent", "agent", c.Text); err != nil {
			return err
		}
	}
	if err := d.demoTeam(ctx); err != nil {
		return err
	}
	if err := d.seedStory(ctx); err != nil {
		return err
	}
	n, err := d.versionCount(ctx)
	o.Log("%d dated calls read one at a time, %d versions on record", len(calls), n)
	return err
}

// morningAfter is 09:00 UTC on a day, plus days.
func morningAfter(day string, days int) time.Time {
	t, _ := time.Parse(time.DateOnly, day)
	return t.Add(9*time.Hour).AddDate(0, 0, days)
}

// demoBackdated reads the dated calls each on the morning after it took place (evals/replay.read_dated).
func (d *Domains) demoBackdated(ctx context.Context, o DemoOptions) error {
	calls, err := temporalCalls()
	if err != nil {
		return err
	}
	first := calls[0].Date
	for _, c := range calls {
		first = min(first, c.Date)
	}
	at := morningAfter(first, -5)
	if err := d.seedTemporalSchema(store.Backdated(ctx, "replay", bitemporal.Micros(at))); err != nil {
		return err
	}
	from := at
	for _, c := range calls {
		at = maxTime(morningAfter(c.Date, 1), at.Add(time.Hour))
		cctx := store.Backdated(ctx, "replay", bitemporal.Micros(at))
		if err := d.readCall(cctx, c.Ref, c.Date, "Dana Agent", "agent", c.Text); err != nil {
			return err
		}
	}
	if err := d.demoTeam(ctx); err != nil {
		return err
	}
	n, err := d.versionCount(ctx)
	o.Log("%d dated calls, learned between %s and %s, with %d versions on record", len(calls),
		from.Format(time.DateOnly), at.Format(time.DateOnly), n)
	return err
}

// maxTime is the later of two times.
func maxTime(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

// versionCount counts the versions on record in the knowledge domain.
func (d *Domains) versionCount(ctx context.Context) (int, error) {
	k, err := d.K(ctx)
	if err != nil {
		return 0, err
	}
	return k.Store().Count(ctx, store.Versions, nil)
}

// seedStory adds three things on top of the temporal demo (film.seed_story): a late source that disagrees about
// a seat count, a start date moved by a steward, and the least certain link rejected.
func (d *Domains) seedStory(ctx context.Context) error {
	k, err := d.K(ctx)
	if err != nil {
		return err
	}
	rows, err := sortedFacts(ctx, k)
	if err != nil {
		return err
	}
	if seats := firstSeats(rows); seats != nil {
		if err := d.recount(ctx, k, seats); err != nil {
			return err
		}
		if rows, err = sortedFacts(ctx, k); err != nil {
			return err
		}
	}
	redated := ""
	if a := firstRedate(rows); a != nil {
		vf, _ := time.Parse(time.DateOnly, store.Str(a, "valid_from")[:10])
		redated = store.Str(a, "id")
		if _, err := k.SetValidity(ctx, redated, vf.AddDate(0, 0, -9).Format(time.DateOnly),
			store.Str(a, "valid_to"), "Maria Keller", "start date checked against the signed order form"); err != nil {
			return err
		}
	}
	return d.rejectDoubt(ctx, k, rows, redated)
}

// sortedFacts lists every fact by id.
func sortedFacts(ctx context.Context, k *knowledge.Knowledge) ([]store.Row, error) {
	rows, err := k.Store().Rows(ctx, knowledge.Assertions, store.Query{})
	sort.SliceStable(rows, func(i, j int) bool { return store.Str(rows[i], "id") < store.Str(rows[j], "id") })
	return rows, err
}

// valueText is a fact's normalised value, else its value, as text.
func valueText(a store.Row) string {
	if v := loose.String(a["value_norm"]); v != "" {
		return v
	}
	return loose.String(a["value"])
}

// firstSeats is the first open committed seat count with a start date and a number for a value.
func firstSeats(rows []store.Row) store.Row {
	for _, a := range rows {
		v := valueText(a)
		_, err := strconv.Atoi(v)
		if store.Str(a, "status") == "committed" && store.Str(a, "property_id") == "seatCount" &&
			store.Str(a, "valid_from") != "" && store.Str(a, "valid_to") == "" && err == nil &&
			!strings.ContainsAny(v, "+-") {
			return a
		}
	}
	return nil
}

// recount reads a late call that gives another seat count for the same day.
func (d *Domains) recount(ctx context.Context, k *knowledge.Knowledge, seats store.Row) error {
	who, err := k.Entity(ctx, store.Str(seats, "subject_id"))
	if err != nil {
		return err
	}
	n, _ := strconv.Atoi(valueText(seats))
	text := fmt.Sprintf("%s has %d seats.", store.Str(who, "name"), n+35)
	return d.readCall(ctx, "tcall-recount", store.Str(seats, "valid_from")[:10], "Sam Customer", "customer", text)
}

// firstRedate is the first superseded link with a proper closed interval.
func firstRedate(rows []store.Row) store.Row {
	for _, a := range rows {
		vf, vt := store.Str(a, "valid_from"), store.Str(a, "valid_to")
		if store.Str(a, "status") == "superseded" && store.Str(a, "object_id") != "" && vf != "" && vt != "" &&
			store.Str(a, "assertion_status") == "asserted" && vf < vt {
			return a
		}
	}
	return nil
}

// rejectDoubt rejects the least certain committed link of a many-valued property.
func (d *Domains) rejectDoubt(ctx context.Context, k *knowledge.Knowledge, rows []store.Row, redated string) error {
	reg, err := d.Reg(ctx)
	if err != nil {
		return err
	}
	o, err := reg.Ontology(ctx, "")
	if err != nil {
		return err
	}
	var doubt store.Row
	best := 0.0
	for _, a := range rows {
		p := o.Properties[store.Str(a, "property_id")]
		if store.Str(a, "status") != "committed" || store.Str(a, "object_id") == "" ||
			store.Str(a, "assertion_status") != "asserted" || store.Str(a, "id") == redated ||
			(p != nil && p.Cardinality == "one") {
			continue
		}
		c := 1.0
		if f, ok := a["confidence"].(float64); ok {
			c = f
		}
		if doubt == nil || c < best {
			doubt, best = a, c
		}
	}
	if doubt == nil {
		return nil
	}
	r, err := d.R(ctx)
	if err != nil {
		return err
	}
	actx := k.Store().Acting(ctx, "human", "Tomás Ortiz", "the speaker was talking about a different account", false)
	_, err = r.Tag(actx, "fact", store.Str(doubt, "id"), "REJECTED", "Tomás Ortiz")
	return err
}
