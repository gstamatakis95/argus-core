// Package demo fills an empty database with sample data (argus demo): the synthetic corpus of a gold set, the planted
// scenario or the dated calls of a benchmark, a small team with work in flight, alerts, rules and mappings. It goes
// through the domains as a person or a source would. It is the only package outside benchmarks that reads their data.
package demo

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/benchmarks/evals"
	"github.com/gstamatakis95/argus-knowledge-base/benchmarks/evals/gold"
	"github.com/gstamatakis95/argus-knowledge-base/benchmarks/evals/pipeline"
	"github.com/gstamatakis95/argus-knowledge-base/internal/automation/alerts"
	"github.com/gstamatakis95/argus-knowledge-base/internal/automation/rules"
	"github.com/gstamatakis95/argus-knowledge-base/internal/core"
	"github.com/gstamatakis95/argus-knowledge-base/internal/documents/ingest"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/flow"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge/extraction"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge/review"
	"github.com/gstamatakis95/argus-knowledge-base/internal/ontology/registry"
	"github.com/gstamatakis95/argus-knowledge-base/internal/people"
	"github.com/gstamatakis95/argus-knowledge-base/ports/documents"
)

// Options say what the demo seeds.
type Options struct {
	Domain   string // saas_support, insurance_claims, knowledge or temporal
	Alerts   bool   // also seed the alerts demo
	Backdate bool   // temporal only: learn each call the day after it took place
	Team     bool   // make the demo team members like any other, and not only names on what they did
	Log      func(format string, args ...any)
}

// seeder fills the scope of a context.
type seeder struct {
	*core.Domains
	o Options
}

// Seed fills an empty scope with the sample corpus and the demo team. A scope with documents is left as it is.
func Seed(ctx context.Context, all *core.Domains, o Options) error {
	if o.Log == nil {
		o.Log = func(string, ...any) {}
	}
	d := seeder{all, o}
	if n, err := d.Docs.Count(ctx, documents.Query{}); err != nil || n > 0 {
		if n > 0 {
			d.o.Log("this database already has documents, serving it as it is")
		}
		return err
	}
	if err := d.data(ctx); err != nil {
		return err
	}
	if d.o.Alerts {
		got, err := d.Alerts.SeedDemo(ctx, callReader{d: d})
		if err != nil {
			return err
		}
		b, _ := json.Marshal(got)
		d.o.Log("alerts: %s", b)
	}
	if err := d.rules(ctx); err != nil {
		return err
	}
	a, err := d.Aligner.For(ctx, scope.Of(ctx))
	if err != nil {
		return err
	}
	if st, err := a.State(ctx); err != nil || st != nil {
		return err
	}
	st, err := a.Refresh(ctx, "demo")
	if err == nil {
		d.o.Log("alignment: %d candidate mappings", st.Suggestions)
	}
	return err
}

// data seeds the domain's data and its team.
func (d seeder) data(ctx context.Context) error {
	switch {
	case d.o.Domain == "knowledge":
		return d.knowledge(ctx)
	case d.o.Domain == "temporal" && d.o.Backdate:
		return d.backdated(ctx)
	case d.o.Domain == "temporal":
		return d.temporal(ctx)
	}
	return d.goldSet(ctx)
}

// The calls of the alerts demo, read as any other call is.

// callReader reads the alerts demo's calls through ingest and population, and accepts facts through review.
type callReader struct {
	d seeder
}

var _ alerts.Pipeline = callReader{}

// Read ingests one call and extracts facts from it.
func (p callReader) Read(ctx context.Context, c alerts.DemoCall) error {
	g, err := p.d.IngestIn(ctx)
	if err != nil {
		return err
	}
	turn := map[string]any{"speaker": c.Speaker, "role": c.Role, "text": c.Text}
	b, _ := json.Marshal(map[string]any{"id": c.Ref, "date": c.Date, "title": c.Title, "turns": []any{turn}})
	id, err := g.Content(ctx, string(b), "transcript_json", c.Ref, "", nil)
	if err != nil {
		return err
	}
	_, err = p.d.Extraction.Run(ctx, nil, "population", []string{id}, &extraction.RunParams{Author: "demo"})
	return err
}

// Accept tags a fact accepted on a person's word.
func (p callReader) Accept(ctx context.Context, factID, by string) error {
	r, err := p.d.ReviewIn(ctx)
	if err != nil {
		return err
	}
	_, err = r.Tag(ctx, "fact", factID, "ACCEPTED", strings.TrimSpace(by))
	return err
}

// The temporal demo: dated calls read one at a time, either now or each on the morning after it took place, so that
// what was known has a past.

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
func (d seeder) seedTemporalSchema(ctx context.Context) error {
	reg, err := d.RegistryIn(ctx)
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
func (d seeder) readCall(ctx context.Context, ref, date, speaker, role, text string) error {
	g, err := d.IngestIn(ctx)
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

// temporal reads the dated calls one at a time, seeds the team and adds people's corrections.
func (d seeder) temporal(ctx context.Context) error {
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
	if err := d.team(ctx); err != nil {
		return err
	}
	if err := d.seedStory(ctx); err != nil {
		return err
	}
	n, err := d.versionCount(ctx)
	d.o.Log("%d dated calls read one at a time, %d versions on record", len(calls), n)
	return err
}

// morningAfter is 09:00 UTC on a day, plus days.
func morningAfter(day string, days int) time.Time {
	t, _ := time.Parse(time.DateOnly, day)
	return t.Add(9*time.Hour).AddDate(0, 0, days)
}

// backdated reads the dated calls each on the morning after it took place (evals/replay.read_dated).
func (d seeder) backdated(ctx context.Context) error {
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
		at = basic.Later(morningAfter(c.Date, 1), at.Add(time.Hour))
		cctx := store.Backdated(ctx, "replay", bitemporal.Micros(at))
		if err := d.readCall(cctx, c.Ref, c.Date, "Dana Agent", "agent", c.Text); err != nil {
			return err
		}
	}
	if err := d.team(ctx); err != nil {
		return err
	}
	n, err := d.versionCount(ctx)
	d.o.Log("%d dated calls, learned between %s and %s, with %d versions on record", len(calls),
		from.Format(time.DateOnly), at.Format(time.DateOnly), n)
	return err
}

// versionCount counts the versions on record in the knowledge domain.
func (d seeder) versionCount(ctx context.Context) (int, error) {
	k, err := d.KnowledgeIn(ctx)
	if err != nil {
		return 0, err
	}
	return k.Store().Count(ctx, store.Versions, nil)
}

// seedStory adds three things on top of the temporal demo (film.seed_story): a late source that disagrees about
// a seat count, a start date moved by a steward, and the least certain link rejected.
func (d seeder) seedStory(ctx context.Context) error {
	k, err := d.KnowledgeIn(ctx)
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
	if v := basic.String(a["value_norm"]); v != "" {
		return v
	}
	return basic.String(a["value"])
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
func (d seeder) recount(ctx context.Context, k *knowledge.Knowledge, seats store.Row) error {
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

// leastCertain is the committed link of a many-valued property with the least confidence, other than the redated one.
func leastCertain(o *registry.Ontology, rows []store.Row, redated string) store.Row {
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
	return doubt
}

// rejectDoubt rejects the least certain committed link of a many-valued property.
func (d seeder) rejectDoubt(ctx context.Context, k *knowledge.Knowledge, rows []store.Row, redated string) error {
	reg, err := d.RegistryIn(ctx)
	if err != nil {
		return err
	}
	o, err := reg.Ontology(ctx, "")
	if err != nil {
		return err
	}
	doubt := leastCertain(o, rows, redated)
	if doubt == nil {
		return nil
	}
	r, err := d.ReviewIn(ctx)
	if err != nil {
		return err
	}
	actx := k.Store().Acting(ctx, "human", "Tomás Ortiz", "the speaker was talking about a different account", false)
	_, err = r.Tag(actx, "fact", store.Str(doubt, "id"), "REJECTED", "Tomás Ortiz")
	return err
}

// The demos of a gold set: its documents read through ingest, discovery and population, and a first review history by
// two of the team, who answer as the known answers of the synthetic corpus say.

// goldSet seeds a gold-set domain: the corpus, the team and a review history to learn from.
func (d seeder) goldSet(ctx context.Context) error {
	dg, err := d.corpus(ctx)
	if err != nil {
		return err
	}
	if err := d.team(ctx); err != nil {
		return err
	}
	n, err := d.learning(ctx, dg)
	if err != nil {
		return err
	}
	d.o.Log("%d facts reviewed by the demo team, so the Trust screen has a history", n)
	return nil
}

// corpus ingests the gold set's documents and runs discovery and population. It returns where each gold
// piece landed, for the known answers of the learning demo.
func (d seeder) corpus(ctx context.Context) (*located, error) {
	if d.o.Domain != "saas_support" && d.o.Domain != "insurance_claims" {
		return nil, fmt.Errorf("demo domain %q is unknown (saas_support, insurance_claims, knowledge, temporal)",
			d.o.Domain)
	}
	dg, err := d.ingestLocated(ctx, d.o.Domain)
	if err != nil {
		return nil, err
	}
	for _, kind := range []string{"discovery", "population"} {
		r, err := d.Extraction.Run(ctx, nil, kind, nil, &extraction.RunParams{Author: "demo"})
		if err != nil {
			return nil, err
		}
		d.o.Log("%s: %s %s", kind, store.Str(r, "status"), store.Str(r, "error"))
	}
	return dg, nil
}

// located is the gold set the demo read and where each of its pieces landed.
type located struct {
	g   *pipeline.Gold
	loc *pipeline.LocatedSet
}

// world is the domains bound to the context's scope, as the evaluation pipeline reads them.
func (d seeder) world(ctx context.Context) (*pipeline.World, error) {
	w := &pipeline.World{Ctx: ctx, Library: d.Docs}
	var err error
	if w.Reg, err = d.RegistryIn(ctx); err != nil {
		return nil, err
	}
	if w.Ing, err = d.IngestIn(ctx); err != nil {
		return nil, err
	}
	if w.K, err = d.KnowledgeIn(ctx); err != nil {
		return nil, err
	}
	if w.Rv, err = d.ReviewIn(ctx); err != nil {
		return nil, err
	}
	w.Docs = extraction.StoredDocs{R: d.Docs, Marks: extraction.NewMemMarks()}
	return w, nil
}

// ingestLocated makes the gold set of a domain, so that the demo needs no file, ingests its documents as the gold
// harness does and locates every tagged piece.
func (d seeder) ingestLocated(ctx context.Context, domain string) (*located, error) {
	s, err := gold.Generate(domain, gold.Seed)
	if err != nil {
		return nil, err
	}
	w, err := d.world(ctx)
	if err != nil {
		return nil, err
	}
	g := pipeline.NewGold(s)
	loc, err := pipeline.IngestGold(w, g, g.Docs())
	if err != nil {
		return nil, err
	}
	return &located{g: g, loc: loc}, nil
}

// oracle is what a reviewer who knows the gold answers would say about every fact: keep it or not.
func (d seeder) oracle(ctx context.Context, dg *located) (map[string]bool, error) {
	w, err := d.world(ctx)
	if err != nil {
		return nil, err
	}
	facts, err := pipeline.StateFacts(w, dg.g, dg.loc, pipeline.DefaultConfig())
	if err != nil {
		return nil, err
	}
	truth := map[[3]string]map[string]bool{}
	for _, v := range dg.loc.All() {
		for _, f := range v.Facts {
			k := [3]string{f.S, f.P, f.O}
			if truth[k] == nil {
				truth[k] = map[string]bool{}
			}
			truth[k][f.Status] = true
		}
	}
	rows, err := w.K.Store().Rows(ctx, knowledge.Assertions, store.Query{})
	if err != nil {
		return nil, err
	}
	out := map[string]bool{}
	for _, a := range rows {
		id := store.Str(a, "id")
		p, ok := facts[id]
		out[id] = ok && truth[[3]string{p.S, p.P, p.O}][p.Status]
	}
	return out, nil
}

// learning lets two of the demo team work through the first fifteen facts of the queue, three at a time,
// then takes their verdicts in, so the Trust screen opens with a history.
func (d seeder) learning(ctx context.Context, dg *located) (int, error) {
	verdicts, err := d.oracle(ctx, dg)
	if err != nil {
		return 0, err
	}
	r, err := d.ReviewIn(ctx)
	if err != nil {
		return 0, err
	}
	people := []string{"Tomás Ortiz", "Priya Nair"}
	done := 0
	for done < 15 {
		q, err := r.WorkQueue(ctx, review.QueueQuery{Actor: people[0], Kind: "fact", Limit: 8})
		if err != nil {
			return done, err
		}
		var pg []string
		for _, it := range q.Items {
			if _, ok := verdicts[it.ID]; ok && it.Assignee == "" && len(pg) < 3 {
				pg = append(pg, it.ID)
			}
		}
		if len(pg) == 0 {
			break
		}
		for _, id := range pg {
			tag := "REJECTED"
			if verdicts[id] {
				tag = "ACCEPTED"
			}
			if _, err := r.Tag(ctx, "fact", id, tag, people[(done/3)%len(people)]); err != nil {
				return done, err
			}
			done++
		}
	}
	_, err = r.WorkQueue(ctx, review.QueueQuery{Actor: people[0], Kind: "fact", Limit: 1})
	return done, err
}

// The rules of the demo: one that is live and has run for what the graph holds, and a draft to try.

// rules writes two rules on the property that leads from most things to another, when the graph has one.
func (d seeder) rules(ctx context.Context) error {
	r, err := d.Rules.For(ctx, scope.Of(ctx))
	if err != nil {
		return err
	}
	c, err := r.Catalog(ctx)
	if err != nil {
		return err
	}
	at := slices.IndexFunc(c.Properties, func(p flow.Property) bool {
		return p.Value == flow.ThingValue && !p.Many && p.Domain != ""
	})
	if at < 0 {
		return nil
	}
	p := c.Properties[at]
	note := flow.Form{Name: "note-changes", Title: "Note each new value of " + p.ID,
		Summary: "Writes a line to the log of the server.", Kinds: []string{flow.Added, flow.Replaced, flow.Corrected},
		Class: p.Domain, Property: p.ID, Steps: []flow.FormStep{{Name: "note", Tool: "log:1.0.0@default",
			With: map[string]any{"text": `${ "\(.subject.name) now has \(.after.value.name)" }`}}}}
	dig := flow.Form{Name: "look-into-conflicts", Title: "Let a model look at a conflict",
		Summary: "A source says something else than the graph.", Kinds: []string{flow.Disputed},
		Steps: []flow.FormStep{{Name: "look", Tool: "ask-model:1.0.0@default", Keep: "answer",
			With: map[string]any{"question": "Do these two values really conflict?", "data": "${ . }"}}}}
	for _, f := range []flow.Form{note, dig} {
		src, err := flow.WriteForm(f)
		if err != nil {
			return err
		}
		if _, err := r.Save(ctx, "demo", "", src, time.Time{}); err != nil {
			return err
		}
	}
	_, n, err := r.Publish(ctx, "demo", note.Name, rules.Publishing{Now: true})
	d.o.Log("rules: 2, one of them live, started %d times", n)
	return err
}

// The knowledge demo: the planted scenario of the knowledge benchmark, written with its evidence, and the knowledge
// passes over it.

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
		return cmp.Or(err, fmt.Errorf("scenario ontology did not apply: %v", failed))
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
		id, err := g.Ingest(ctx, ingest.RawDoc{SourceRef: "scenario-" + key, SourceType: "transcript",
			Title: "Call of " + key, Body: string(doc.body), Meta: map[string]any{"date": basic.OrNil(doc.date)}})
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
		"status": "committed", "valid_from": basic.OrNil(f.Date), "valid_to": nil,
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

// The team of the demo with work in flight: owners, assignments, discussions, an open proposal with a vote, and shared
// views.

// members are the demo team.
var members = []people.Invented{{Name: "George", Role: "admin"},
	{Name: "Maria Keller", Role: "steward"}, {Name: "Tomás Ortiz", Role: "curator"},
	{Name: "Priya Nair", Role: "curator"}, {Name: "Lena Fischer", Role: "viewer"}}

// team adds the demo team with owners, assignments and discussions (team.seed_demo).
func (d seeder) team(ctx context.Context) error {
	r, err := d.ReviewIn(ctx)
	if err != nil {
		return err
	}
	if ms, err := r.Members(ctx); err != nil || len(ms) > 0 {
		return err
	}
	add := d.Access.Enlist
	if !d.o.Team {
		add = func(ctx context.Context, tenant string, people []people.Invented) error {
			return d.Access.Invent(ctx, tenant, "", people)
		}
	}
	if err := add(ctx, scope.DefaultTenant, members); err != nil {
		return err
	}
	busy, err := d.busyClasses(ctx)
	if err != nil {
		return err
	}
	if err := owners(ctx, r, busy); err != nil {
		return err
	}
	if err := assignWork(ctx, r); err != nil {
		return err
	}
	if err := d.entityThread(ctx, r); err != nil {
		return err
	}
	if len(busy) > 0 {
		if err := classThread(ctx, r, busy[0]); err != nil {
			return err
		}
	}
	if err := d.proposal(ctx, r, busy); err != nil {
		return err
	}
	return views(ctx, r)
}

// owners gives the busiest classes to people.
func owners(ctx context.Context, r *review.Review, busy []*registry.ClassDef) error {
	who := []string{"Maria Keller", "Tomás Ortiz", "Priya Nair", "Maria Keller"}
	for i, c := range busy[:min(len(who), len(busy))] {
		if err := r.SetOwner(ctx, c.ID, who[i], "George"); err != nil {
			return err
		}
	}
	return nil
}

// busyClasses lists the active classes by how many entities they have, most first.
func (d seeder) busyClasses(ctx context.Context) ([]*registry.ClassDef, error) {
	reg, err := d.RegistryIn(ctx)
	if err != nil {
		return nil, err
	}
	o, err := reg.Ontology(ctx, "")
	if err != nil {
		return nil, err
	}
	k, err := d.KnowledgeIn(ctx)
	if err != nil {
		return nil, err
	}
	ents, err := k.Store().Rows(ctx, knowledge.Entities, store.Query{Where: expr.Eq("status", "active")})
	if err != nil {
		return nil, err
	}
	n := map[string]int{}
	for _, e := range ents {
		n[store.Str(e, "class_id")]++
	}
	cs := o.ActiveClasses()
	sort.SliceStable(cs, func(i, j int) bool { return cs[i].Label < cs[j].Label })
	sort.SliceStable(cs, func(i, j int) bool { return n[cs[i].ID] > n[cs[j].ID] })
	return cs, nil
}

// assignWork assigns the top facts of the queue and starts a discussion on the first.
func assignWork(ctx context.Context, r *review.Review) error {
	q, err := r.WorkQueue(ctx, review.QueueQuery{Actor: "George", Limit: 8, Order: "classic"})
	if err != nil {
		return err
	}
	var facts []review.TagTarget
	for _, it := range q.Items {
		if it.Kind == "fact" && len(facts) < 3 {
			facts = append(facts, review.TagTarget{Kind: "fact", ID: it.ID})
		}
	}
	if len(facts) == 0 {
		return nil
	}
	note := "Please check these against the call"
	if _, err := r.Assign(ctx, facts, "Tomás Ortiz", note, "Maria Keller"); err != nil {
		return err
	}
	t, err := r.Comment(ctx, "fact", facts[0].ID, "The customer corrects this later in the same call. @[Tomás Ortiz] "+
		"can you read the transcript to the end?", "", "Maria Keller")
	if err != nil {
		return err
	}
	_, err = r.Comment(ctx, "fact", facts[0].ID, "Reading it now. I think the later value is the right one.",
		store.Str(t, "id"), "Tomás Ortiz")
	return err
}

// classThread opens and resolves a discussion on the busiest class.
func classThread(ctx context.Context, r *review.Review, c *registry.ClassDef) error {
	t, err := r.Comment(ctx, "class", c.ID, fmt.Sprintf("The definition of “%s” is one line. Does it include ones "+
		"that are closed or cancelled? People in support will assume it does.", c.Label), "", "Lena Fischer")
	if err != nil {
		return err
	}
	if _, err := r.Comment(ctx, "class", c.ID, "It does. I will say so in the definition.", store.Str(t, "id"),
		"Maria Keller"); err != nil {
		return err
	}
	_, err = r.Resolve(ctx, store.Str(t, "id"), true, "Maria Keller")
	return err
}

// entityThread assigns the entity with the most aliases and asks about them.
func (d seeder) entityThread(ctx context.Context, r *review.Review) error {
	k, err := d.KnowledgeIn(ctx)
	if err != nil {
		return err
	}
	rows, err := k.Store().Rows(ctx, knowledge.Entities, store.Query{})
	if err != nil {
		return err
	}
	var ents []store.Row
	for _, e := range rows {
		if store.Str(e, "status") == "active" {
			ents = append(ents, e)
		}
	}
	if len(ents) == 0 {
		return nil
	}
	sort.SliceStable(ents, func(i, j int) bool { return store.Str(ents[i], "name") < store.Str(ents[j], "name") })
	e := ents[0]
	for _, x := range ents[1:] {
		if len(store.List(x, "aliases")) > len(store.List(e, "aliases")) {
			e = x
		}
	}
	id := store.Str(e, "id")
	if _, err := r.Assign(ctx, []review.TagTarget{{Kind: "entity", ID: id}}, "Priya Nair", "",
		"Maria Keller"); err != nil {
		return err
	}
	_, err = r.Comment(ctx, "entity", id, "Are these aliases really the same thing? Two of them look like separate "+
		"products to me. @[Priya Nair]", "", "George")
	return err
}

// proposal has the viewer propose a clearer name for a small top-level class, with a vote and a comment.
func (d seeder) proposal(ctx context.Context, r *review.Review, busy []*registry.ClassDef) error {
	k, err := d.KnowledgeIn(ctx)
	if err != nil {
		return err
	}
	rows, err := k.Store().Rows(ctx, knowledge.Entities, store.Query{})
	if err != nil {
		return err
	}
	inst := map[string]int{}
	for _, e := range rows {
		if store.Str(e, "status") == "active" {
			inst[store.Str(e, "class_id")]++
		}
	}
	top := map[string]bool{}
	for _, c := range busy[:min(4, len(busy))] {
		top[c.ID] = true
	}
	reg, err := d.RegistryIn(ctx)
	if err != nil {
		return err
	}
	o, err := reg.Ontology(ctx, "")
	if err != nil {
		return err
	}
	for _, c := range o.ActiveClasses() {
		if c.Parent == nil && !c.Locked && inst[c.ID] > 0 && !top[c.ID] {
			return renaming(ctx, r, c)
		}
	}
	return nil
}

// renaming proposes the longer name for a class.
func renaming(ctx context.Context, r *review.Review, c *registry.ClassDef) error {
	def := c.Definition
	if def == "" {
		def = "A " + c.Label + "."
	}
	ops := []registry.Op{{"op": "rename", "target": c.ID, "label": "customer " + c.Label},
		{"op": "set_definition", "target": c.ID, "definition": strings.TrimRight(def, ".") +
			", as the support team uses the term."}}
	p, _, err := r.Propose(ctx, "Call “"+c.Label+"” by the name the support team uses", "Support and sales use "+
		"different words for this. The wiki pages say the longer form, and new joiners keep asking what the short "+
		"one means.", ops, "Lena Fischer")
	if err != nil {
		return err
	}
	pid := store.Str(p, "id")
	if _, err := r.Vote(ctx, pid, "approve", "Tomás Ortiz"); err != nil {
		return err
	}
	_, err = r.Comment(ctx, "proposal", pid, "Fine with the rename. Could we keep the old name as an alias so saved "+
		"queries keep working?", "", "Priya Nair")
	return err
}

// views saves two shared views.
func views(ctx context.Context, r *review.Review) error {
	if _, err := r.SaveView(ctx, "Low confidence, not yet reviewed", "facts", map[string]any{"review": "UNREVIEWED",
		"conf": "low", "sort": "confidence"}, true, "Maria Keller"); err != nil {
		return err
	}
	_, err := r.SaveView(ctx, "Entities with the most facts to check", "entities",
		map[string]any{"review": "UNREVIEWED", "sort": "facts"}, true, "Maria Keller")
	return err
}
