// Package pipeline runs the evaluations: the heuristic (or any) backend runs discovery and population on a gold set
// through the real domains, and the five tiers, the release gates, the ablations and the regression test are scored on
// what comes out.
package pipeline

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"math"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/gstamatakis95/argus-knowledge-base/benchmarks/evals/gold"
	"github.com/gstamatakis95/argus-knowledge-base/benchmarks/evals/metrics"
	"github.com/gstamatakis95/argus-knowledge-base/benchmarks/evals/seeded"
	"github.com/gstamatakis95/argus-knowledge-base/internal/documents/ingest"
	"github.com/gstamatakis95/argus-knowledge-base/internal/documents/taxonomies"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/algo"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db/pg"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/docs"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rdf"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	kset "github.com/gstamatakis95/argus-knowledge-base/internal/kit/settings"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/textutil"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge/extraction"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge/review"
	"github.com/gstamatakis95/argus-knowledge-base/internal/ontology/registry"
	"github.com/gstamatakis95/argus-knowledge-base/ports/documents"
	"github.com/gstamatakis95/argus-knowledge-base/ports/search"
	"github.com/gstamatakis95/argus-knowledge-base/ports/search/postgres"
)

// idSeed seeds the ids of every world. Ties and samples are settled by id, so the same code gives the same scores.
const idSeed = 20261222

// Env is the Postgres schemas the evaluation writes to: scratch schemas of its own, dropped on Close. Each run of the
// pipeline gets a fresh namespace in them.
//
// Algorithms are the algorithms every world runs instead of the standard ones. Set it before the first world is made.
type Env struct {
	Algorithms algo.Choices

	// Index is what the worlds search in: the Postgres that they are on, nil for the memory of the process.
	Index search.Index

	reg, ing, kn, rv db.DB
	words            *postgres.Index
	owned            bool
}

// scratchName is a schema name nobody else uses.
func scratchName(domain string) string {
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	return fmt.Sprintf("eval_%s_%s", hex.EncodeToString(b), domain)
}

// OpenEnv makes scratch schemas on the server and applies every domain's migrations.
func OpenEnv(ctx context.Context, url string) (*Env, error) {
	e := &Env{owned: true}
	var err error
	for _, x := range []struct {
		d   *db.DB
		dom string
		fs  []fs.FS
	}{{&e.reg, "registry", registry.Migrations()}, {&e.ing, "ingest", ingest.Migrations()},
		{&e.kn, "knowledge", knowledge.Migrations()}, {&e.rv, "review", review.Migrations()}} {
		if *x.d, err = db.Open(ctx, url, scratchName(x.dom)); err != nil {
			e.Close()
			return nil, err
		}
		if err = (*x.d).Migrate(ctx, x.fs...); err != nil {
			e.Close()
			return nil, err
		}
	}
	if _, ok := e.reg.(*pg.DB); !ok {
		return e, nil
	}
	if e.words, err = postgres.Open(ctx, url, scratchName("search")); err != nil {
		e.Close()
		return nil, err
	}
	e.Index = e.words
	return e, nil
}

// Choose returns a context whose work runs the environment's algorithms. Every world does this for itself.
func (e *Env) Choose(ctx context.Context) (context.Context, error) {
	return kset.WithAlgorithms(ctx, e.Algorithms)
}

// Close drops the scratch schemas.
func (e *Env) Close() {
	if e.words != nil {
		_ = e.words.Drop(context.Background())
		e.words.Close()
	}
	for _, d := range []db.DB{e.reg, e.ing, e.kn, e.rv} {
		if d == nil {
			continue
		}
		if e.owned {
			_ = d.Drop(context.Background())
		}
		d.Close()
	}
}

// World is one run's domains, in a namespace of its own.
type World struct {
	Ctx     context.Context
	Reg     *registry.Store
	Ing     *ingest.Ingest
	K       *knowledge.Knowledge
	Rv      *review.Review
	Docs    extraction.Docs
	Library docs.Reader
	Solved  []extraction.Solved // examples for the reader, in place of those that people confirmed
}

// NewWorld opens every domain in a fresh namespace, with the knowledge passes off.
func (e *Env) NewWorld(ctx context.Context) (*World, error) {
	return e.newWorld(ctx, knowledge.Modes{Resolution: "off", Contradiction: "off", Summaries: "off"})
}

// NewServiceWorld opens every domain as the service runs them: the knowledge passes in their default modes
// (resolution auto, contradiction rules, summaries template).
func (e *Env) NewServiceWorld(ctx context.Context) (*World, error) {
	return e.newWorld(ctx, knowledge.Modes{Resolution: "auto", Contradiction: "rules", Summaries: "template"})
}

// newWorld opens every domain in a fresh namespace with the given knowledge modes.
func (e *Env) newWorld(ctx context.Context, modes knowledge.Modes) (*World, error) {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	sp, err := scope.New("eval", "w"+hex.EncodeToString(b))
	if err != nil {
		return nil, err
	}
	if ctx, err = e.Choose(textutil.WithIDs(scope.With(ctx, sp), idSeed)); err != nil {
		return nil, err
	}
	rs, err := store.Open(ctx, e.reg, sp, registry.Tables()...)
	if err != nil {
		return nil, err
	}
	w := &World{Ctx: ctx, Reg: registry.NewStore(rs)}
	if w.Ing, err = ingest.Open(ctx, e.ing, sp, ingest.Options{Index: e.Index}); err != nil {
		return nil, err
	}
	w.Library = docs.Reader{Store: w.Ing.Library()}
	if w.Rv, err = review.Open(ctx, e.rv, sp, review.Options{}); err != nil {
		return nil, err
	}
	w.K, err = knowledge.Open(ctx, e.kn, sp, knowledge.Options{Registry: knowledge.OntologySource{Reg: w.Reg},
		Review: w.Rv, Docs: w.Library, Modes: &modes})
	if err != nil {
		return nil, err
	}
	w.Rv.SetPorts(review.KnowledgeGraph{K: w.K}, review.RegistrySchema{St: rs})
	w.Docs = extraction.StoredDocs{R: w.Library, Marks: extraction.NewMemMarks()}
	return w, nil
}

// Remove deletes a source and settles what was read from it, as the service does.
func (w *World) Remove(docID, by string) (*knowledge.Removal, error) {
	del, err := w.Ing.DeleteDocument(w.Ctx, docID, by, "human", false)
	if err != nil {
		return nil, err
	}
	return w.K.SourcesRemoved(w.Ctx, del.Documents, del.SourceRef, "human", by, false)
}

// SeedGold seeds the gold ontology, as the gold-schema setting does.
func (w *World) SeedGold(g *Gold) error {
	return seedGoldOntology(w, g)
}

// Read ingests one transcript and runs population and the knowledge passes on it, as the service does.
func (w *World) Read(be extraction.Backend, content, ref string) (string, error) {
	id, err := w.Ing.Content(w.Ctx, content, "transcript_json", ref, "", nil)
	if err != nil {
		return "", err
	}
	if _, err := w.Populate(be, extraction.DefaultPopParams(), []string{id}); err != nil {
		return "", err
	}
	_, err = w.K.AfterPopulation(w.Ctx, nil)
	return id, err
}

// Ontology is the latest ontology.
func (w *World) Ontology() (*registry.Ontology, error) {
	return w.Reg.Ontology(w.Ctx, "")
}

// rows reads a knowledge table.
func (w *World) rows(t *store.Table, where expr.Expr) ([]store.Row, error) {
	return w.K.Store().Rows(w.Ctx, t, store.Query{Where: where})
}

// ActiveEntities lists the active entities, oldest first (store.active_entities).
func (w *World) ActiveEntities() ([]store.Row, error) {
	return w.K.Store().Rows(w.Ctx, knowledge.Entities, store.Query{Where: expr.Eq("status", "active"),
		Order: []expr.Order{expr.Asc("created_at"), expr.Asc("id")}})
}

// Assertions lists every fact.
func (w *World) Assertions() ([]store.Row, error) {
	return w.K.Store().Rows(w.Ctx, knowledge.Assertions, store.Query{Order: []expr.Order{expr.Asc("created_at"),
		expr.Asc("id")}})
}

// Discovery is the chosen discovery algorithm, which starts from parameters p.
func (w *World) Discovery(be extraction.Backend, p extraction.Params) (extraction.Discoverer, error) {
	return extraction.Discoveries.Build(extraction.DiscoveryInput{Docs: w.Docs, Registry: w.Reg, Review: w.Rv,
		Reader: be, AutoApply: p.AutoApply}, kset.Algorithm(w.Ctx, extraction.Discoveries.Name()), algo.ParamsOf(p))
}

// Discover runs the chosen discovery algorithm over documents.
func (w *World) Discover(be extraction.Backend, p extraction.Params, ids []string) (*extraction.Result, error) {
	d, err := w.Discovery(be, p)
	if err != nil {
		return nil, err
	}
	return d.Run(w.Ctx, ids, "", "")
}

// Populate runs the chosen population algorithm over documents. It starts from parameters p.
func (w *World) Populate(be extraction.Backend, p extraction.PopParams, ids []string) (map[string]any, error) {
	pop, err := extraction.Populations.Build(extraction.PopulationInput{Docs: w.Docs, Registry: w.Reg, Knowledge: w.K,
		Reader: be, HoldLowConfidence: p.HoldLowConfidence, Solved: w.Solved},
		kset.Algorithm(w.Ctx, extraction.Populations.Name()), algo.ParamsOf(p))
	if err != nil {
		return nil, err
	}
	return pop.Run(w.Ctx, ids, "")
}

// KnowledgeDB is the scratch knowledge schema, for evaluations that drive that domain alone.
func (e *Env) KnowledgeDB() db.DB {
	return e.kn
}

// AcceptAll accepts every proposal of a discovery run, as a reviewer who reads none of them would.
func (w *World) AcceptAll(res *extraction.Result, reviewer string) error {
	return accept(w, res, reviewer)
}

// The ABox half of validate_all (validate.check_abox and export.kb_graph) over a world's knowledge domain, as the
// registry's ABox port: entities typed with an active class and no disjoint pair, committed facts in domain and
// range, well-typed values, one current value for a functional property, unique keys, resolvable evidence and no
// reviewer-rejected fact committed, and the instance graph SHACL runs over.

// evalDay is the day on which an evaluation asks what holds. It is fixed, after every document of the gold sets, so
// that a score does not depend on the day of the run.
const evalDay = "2026-12-31"

// abox is a world as the registry's ABox port.
type abox struct {
	w *World
}

var _ registry.ABox = abox{}

// validate runs validate_all over a world and drops the violation list, as the results file does.
func validate(w *World) (M, error) {
	v, err := w.Reg.Validate(w.Ctx, abox{w}, true)
	if err != nil {
		return nil, err
	}
	counts := M{}
	for k, n := range v.Counts {
		counts[k] = n
	}
	return M{"version": v.Version, "counts": counts, "total": v.Total}, nil
}

// aboxState is what the checks read once.
type aboxState struct {
	ents    map[string]store.Row
	bodies  map[string]string
	evBy    map[string][]store.Row
	current map[[2]string]map[string]bool
	order   [][2]string
}

// load reads entities, document bodies and evidence.
func (a abox) load() (*aboxState, error) {
	st := &aboxState{ents: map[string]store.Row{}, bodies: map[string]string{}, evBy: map[string][]store.Row{},
		current: map[[2]string]map[string]bool{}}
	ents, err := a.w.ActiveEntities()
	if err != nil {
		return nil, err
	}
	for _, e := range ents {
		st.ents[store.Str(e, "id")] = e
	}
	docs, err := a.w.Library.List(a.w.Ctx, documents.Query{Body: true})
	if err != nil {
		return nil, err
	}
	for _, d := range docs {
		st.bodies[d.ID] = d.Body
	}
	ev, err := a.w.rows(knowledge.Evidence, expr.Eq("target_kind", "assertion"))
	if err != nil {
		return nil, err
	}
	for _, e := range ev {
		st.evBy[store.Str(e, "target_id")] = append(st.evBy[store.Str(e, "target_id")], e)
	}
	return st, nil
}

// CheckABox runs check_abox.
func (a abox) CheckABox(_ context.Context, o *registry.Ontology) ([]registry.Violation, error) {
	st, err := a.load()
	if err != nil {
		return nil, err
	}
	vs := entityChecks(st, o)
	rows, err := a.w.rows(knowledge.Assertions, expr.Eq("status", "committed"))
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		more, err := a.factChecks(st, o, r)
		if err != nil {
			return nil, err
		}
		vs = append(vs, more...)
	}
	for _, k := range st.order {
		if p := o.Properties[k[1]]; p.Cardinality == "one" && len(st.current[k]) > 1 {
			vs = append(vs, registry.Violation{Check: "cardinality", Target: k[0],
				Detail: fmt.Sprintf("%d current values for functional %s", len(st.current[k]), p.Label)})
		}
	}
	return append(vs, keyChecks(st, o, rows)...), nil
}

// entityChecks types every entity.
func entityChecks(st *aboxState, o *registry.Ontology) []registry.Violation {
	var vs []registry.Violation
	for _, e := range st.ents {
		cid := o.Resolve(store.Str(e, "class_id"))
		c := o.Classes[cid]
		if c == nil || c.Status != "accepted" {
			vs = append(vs, registry.Violation{Check: "tbox_refs", Target: store.Str(e, "id"),
				Detail: "entity " + store.Str(e, "name") + " has no active class"})
			continue
		}
		chain := append([]string{cid}, o.Ancestors(cid)...)
		for _, x := range chain {
			for _, d := range o.Classes[x].DisjointWith {
				if slices.Contains(chain, d) {
					vs = append(vs, registry.Violation{Check: "disjoint", Target: store.Str(e, "id"),
						Detail: store.Str(e, "name") + " is typed with disjoint classes"})
					break
				}
			}
		}
	}
	return vs
}

// factChecks checks one committed fact.
func (a abox) factChecks(st *aboxState, o *registry.Ontology, r store.Row) ([]registry.Violation, error) {
	id := store.Str(r, "id")
	viol := func(check, detail string) registry.Violation {
		return registry.Violation{Check: check, Target: id, Detail: detail}
	}
	p := o.Properties[o.Resolve(store.Str(r, "property_id"))]
	s := st.ents[store.Str(r, "subject_id")]
	if p == nil || p.Status != "accepted" || s == nil {
		return []registry.Violation{viol("tbox_refs", "assertion references a missing property or entity")}, nil
	}
	var vs []registry.Violation
	if !o.IsA(o.Resolve(store.Str(s, "class_id")), p.Domain) {
		vs = append(vs, viol("domain", store.Str(s, "name")+" is not in the domain of "+p.Label))
	}
	vs = append(vs, valueChecks(st, o, p, r, viol)...)
	st.noteCurrent(r, p.ID)
	vs = append(vs, provenanceChecks(st, r, viol)...)
	if store.Bool(r, "locked") {
		return vs, nil
	}
	items, err := a.w.Rv.Store().Rows(a.w.Ctx, review.Items, store.Query{Where: expr.And(expr.Eq("target_id", id),
		expr.Eq("status", "rejected"))})
	if err != nil {
		return nil, err
	}
	if len(items) > 0 {
		vs = append(vs, viol("human_locks", "a fact rejected by a reviewer is committed"))
	}
	return vs, nil
}

// noteCurrent records the value of a fact that holds on evalDay, for the cardinality check.
func (st *aboxState) noteCurrent(r store.Row, pid string) {
	if store.Str(r, "assertion_status") != "asserted" || !holdsNow(r) || store.Str(r, "valid_from") > evalDay {
		return
	}
	k := [2]string{store.Str(r, "subject_id"), pid}
	if st.current[k] == nil {
		st.current[k] = map[string]bool{}
		st.order = append(st.order, k)
	}
	v := store.Str(r, "object_id")
	if v == "" {
		v = store.Str(r, "value_norm")
	}
	st.current[k][v] = true
}

// provenanceChecks checks that a fact has evidence and that every span resolves to its quote.
func provenanceChecks(st *aboxState, r store.Row, viol func(string, string) registry.Violation) []registry.Violation {
	var vs []registry.Violation
	evs := st.evBy[store.Str(r, "id")]
	if len(evs) == 0 {
		vs = append(vs, viol("provenance", "no evidence span"))
	}
	for _, e := range evs {
		body, ok := st.bodies[store.Str(e, "doc_id")]
		s0, e0 := int(store.Int(e, "start")), int(store.Int(e, "end"))
		if !ok || s0 < 0 || e0 > len(body) || s0 > e0 || body[s0:e0] != store.Str(e, "quote") {
			vs = append(vs, viol("provenance", "evidence span does not resolve to its quote"))
		}
	}
	return vs
}

// valueChecks checks a fact's object or value against the property's range.
func valueChecks(st *aboxState, o *registry.Ontology, p *registry.PropertyDef, r store.Row,
	viol func(string, string) registry.Violation) []registry.Violation {
	var vs []registry.Violation
	if p.Kind == "object" {
		ob := st.ents[store.Str(r, "object_id")]
		if ob == nil || !o.IsA(o.Resolve(store.Str(ob, "class_id")), p.Range) {
			label := p.Range
			if c := o.Classes[p.Range]; c != nil {
				label = c.Label
			}
			vs = append(vs, viol("range", "object of "+p.Label+" is not a "+label))
		}
		return vs
	}
	dtArg := p.Range
	if dtArg == "string" {
		dtArg = ""
	}
	dtype, _ := knowledge.Normalize(r["value"], dtArg)
	if p.Range != "string" && !knowledge.Compatible(p.Range, dtype) {
		vs = append(vs, viol("datatype", fmt.Sprintf("%s: %v is not %s", p.Label, r["value"], p.Range)))
	}
	if p.Range == "enum" && len(p.EnumValues) > 0 && !slices.Contains(p.EnumValues, store.Str(r, "value_norm")) {
		vs = append(vs, viol("enum", p.Label+": "+store.Str(r, "value_norm")+" not allowed"))
	}
	return vs
}

// keyChecks finds key values two entities share.
func keyChecks(st *aboxState, o *registry.Ontology, committed []store.Row) []registry.Violation {
	var vs []registry.Violation
	for _, c := range o.ActiveClasses() {
		if c.Key == nil || *c.Key == "" {
			continue
		}
		seen := map[string]string{}
		for _, a := range committed {
			if store.Str(a, "property_id") != *c.Key || store.Str(a, "assertion_status") != "asserted" {
				continue
			}
			sid := store.Str(a, "subject_id")
			if st.ents[sid] == nil {
				continue
			}
			v := store.Str(a, "value_norm")
			if other, ok := seen[v]; !ok {
				seen[v] = sid
			} else if other != sid {
				vs = append(vs, registry.Violation{Check: "identity", Target: sid,
					Detail: "key " + v + " shared with " + other})
			}
		}
	}
	return vs
}

// Graph is the instance graph SHACL runs over (export.kb_graph).
func (a abox) Graph(_ context.Context, o *registry.Ontology) (*rdf.Graph, error) {
	g := registry.Bind(rdf.NewGraph())
	ents, err := a.w.ActiveEntities()
	if err != nil {
		return nil, err
	}
	in := map[string]bool{}
	for _, e := range ents {
		id := store.Str(e, "id")
		in[id] = true
		cid := o.Resolve(store.Str(e, "class_id"))
		if _, ok := o.Classes[cid]; !ok {
			continue
		}
		for _, c := range append([]string{cid}, o.Ancestors(cid)...) {
			g.Add(rdf.I(rdf.RES+id), rdf.I(rdf.RDF+"type"), registry.IRI(c))
		}
		g.Add(rdf.I(rdf.RES+id), rdf.I(rdf.RDFS+"label"), rdf.L(store.Str(e, "name")))
	}
	rows, err := a.w.rows(knowledge.Assertions, expr.And(expr.Eq("status", "committed"),
		expr.Eq("assertion_status", "asserted")))
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		p := o.Properties[o.Resolve(store.Str(r, "property_id"))]
		sid := store.Str(r, "subject_id")
		if p == nil || p.Status != "accepted" || !in[sid] || !holdsNow(r) {
			continue
		}
		if p.Kind == "object" {
			if ob := store.Str(r, "object_id"); in[ob] {
				g.Add(rdf.I(rdf.RES+sid), registry.IRI(p.ID), rdf.I(rdf.RES+ob))
			}
			continue
		}
		g.Add(rdf.I(rdf.RES+sid), registry.IRI(p.ID), literal(store.Str(r, "value_norm"), p.Range))
	}
	return g, nil
}

// xsdOf is the XSD datatype of a data range ("" for a plain string literal).
var xsdOf = map[string]string{"number": "decimal", "integer": "integer", "date": "date", "boolean": "boolean"}

// literal is the literal the export writes for a value.
func literal(v, rng string) rdf.Term {
	if rng == "integer" {
		if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil {
			return rdf.Int(n)
		}
		return rdf.L(v)
	}
	if dt := xsdOf[rng]; dt != "" {
		return rdf.Typed(v, rdf.XSD+dt)
	}
	return rdf.L(v)
}

// The explicit alignment between a predicted and a gold artefact. Schema elements are matched
// one to one by a maximum-weight assignment over alpha x lexical + (1 - alpha) x Jaccard of their gold-linked
// extensions (the lexical term alone when both are empty). Relations may match backwards. Predicted entities
// are linked to gold ones by mention-span overlap, whatever their types.

// Pair is an extension member: a gold entity (second empty) or a subject and an object or value.
type Pair = [2]string

// Element is a schema element with its extension.
type Element struct {
	ID, Label  string
	Aliases    []string
	Ext        map[Pair]bool
	Domain     string
	Range      string
	Parent     string
	Definition string
}

// Match is one aligned pair: the gold id, the similarity and whether the relation matched backwards.
type Match struct {
	Gold    string
	Sim     float64
	Inverse bool
}

// Alignment is the logged alignment.
type Alignment struct {
	Theta, Alpha float64
	Embedder     string
	Pairs        map[string]map[string]Match
	order        map[string][]string
}

// newAlignment makes an empty alignment.
func newAlignment(theta, alpha float64, embedder string) *Alignment {
	return &Alignment{Theta: theta, Alpha: alpha, Embedder: embedder, Pairs: map[string]map[string]Match{},
		order: map[string][]string{}}
}

// set records the matches of a kind in the order the matching produced them.
func (a *Alignment) set(kind string, m map[string]Match, order []string) {
	a.Pairs[kind], a.order[kind] = m, order
}

// GoldOf is the gold element a predicted one aligns to.
func (a *Alignment) GoldOf(kind, pred string) (string, bool) {
	m, ok := a.Pairs[kind][pred]
	return m.Gold, ok
}

// PredOf is the first predicted element aligned to a gold one.
func (a *Alignment) PredOf(kind, gold string) (string, bool) {
	for _, p := range a.order[kind] {
		if a.Pairs[kind][p].Gold == gold {
			return p, true
		}
	}
	return "", false
}

// Inverse tells whether a predicted relation matched backwards.
func (a *Alignment) Inverse(pred string) bool {
	return a.Pairs["relation"][pred].Inverse
}

// JSON is the alignment as the results file holds it.
func (a *Alignment) JSON() map[string]any {
	pairs := map[string]any{}
	for k, v := range a.Pairs {
		m := map[string]any{}
		for p, x := range v {
			m[p] = map[string]any{"gold": x.Gold, "sim": basic.Round(x.Sim, 4), "inverse": x.Inverse}
		}
		pairs[k] = m
	}
	return map[string]any{"theta": a.Theta, "alpha": a.Alpha, "embedder": a.Embedder, "pairs": pairs}
}

// embedCache embeds each label once.
type embedCache struct {
	e *textutil.LabelEmbedder
	m map[string][]float32
}

// newEmbedCache wraps the hashing embedder.
func newEmbedCache() *embedCache {
	return &embedCache{e: textutil.NewLabelEmbedder(1024), m: map[string][]float32{}}
}

// embed is the cached embedding.
func (c *embedCache) embed(s string) []float32 {
	if v, ok := c.m[s]; ok {
		return v
	}
	v := c.e.Embed(s)
	c.m[s] = v
	return v
}

// lexical is the best cosine between any label or alias of the two.
func lexical(a, b *Element, emb *embedCache) float64 {
	best := math.Inf(-1)
	for _, x := range append([]string{a.Label}, a.Aliases...) {
		for _, y := range append([]string{b.Label}, b.Aliases...) {
			s := math.Max(0, textutil.Cosine(emb.embed(strings.TrimLeft(x, "~")), emb.embed(strings.TrimLeft(y, "~"))))
			best = math.Max(best, s)
		}
	}
	return best
}

// similarity scores a pair, trying the inverse orientation when allowed.
func similarity(a, b *Element, emb *embedCache, alpha float64, allowInverse bool) (float64, bool) {
	lex := lexical(a, b, emb)
	if len(a.Ext) == 0 && len(b.Ext) == 0 {
		return lex, false
	}
	best := alpha*lex + (1-alpha)*textutil.Jaccard(a.Ext, b.Ext)
	if allowInverse {
		rev := map[Pair]bool{}
		for p := range a.Ext {
			rev[Pair{p[1], p[0]}] = true
		}
		if r := alpha*lex + (1-alpha)*textutil.Jaccard(rev, b.Ext); r > best {
			return r, true
		}
	}
	return best, false
}

// match aligns predicted to gold elements one to one, keeping pairs at or above theta.
func match(pred, gold []*Element, emb *embedCache, theta, alpha float64, allowInverse bool) (map[string]Match,
	[]string) {
	out := map[string]Match{}
	if len(pred) == 0 || len(gold) == 0 {
		return out, nil
	}
	sims := make([][]float64, len(pred))
	inv := make([][]bool, len(pred))
	cost := make([][]float64, len(pred))
	for i, a := range pred {
		sims[i], inv[i], cost[i] = make([]float64, len(gold)), make([]bool, len(gold)), make([]float64, len(gold))
		for j, b := range gold {
			sims[i][j], inv[i][j] = similarity(a, b, emb, alpha, allowInverse)
			if sims[i][j] >= theta {
				cost[i][j] = -sims[i][j]
			}
		}
	}
	var order []string
	for _, rc := range metrics.Assign(cost) {
		i, j := rc[0], rc[1]
		if sims[i][j] >= theta {
			out[pred[i].ID] = Match{Gold: gold[j].ID, Sim: sims[i][j], Inverse: inv[i][j]}
			order = append(order, pred[i].ID)
		}
	}
	return out, order
}

// strictMatch matches by equal normalised preferred labels.
func strictMatch(pred, gold []*Element) map[string]string {
	by := map[string]string{}
	for _, g := range gold {
		by[textutil.NormLabel(g.Label)] = g.ID
	}
	out := map[string]string{}
	used := map[string]bool{}
	for _, p := range pred {
		if g, ok := by[textutil.NormLabel(p.Label)]; ok && !used[g] {
			out[p.ID], used[g] = g, true
		}
	}
	return out
}

// Mention is a predicted or gold mention.
type Mention struct {
	Doc        string
	Start, End int
	Entity     string
	Class      string
	Kind       string
}

// MentionPair is a predicted mention matched to a gold one.
type MentionPair struct {
	P, G    *Mention
	Overlap float64
}

// linkEntities links predicted to gold entities by mention-span overlap (at least half), type-blind, by
// majority vote. Entities never seen as a stored mention fall back to exact name equality.
func linkEntities(pred, gold []*Mention, predNames map[string]string, goldNames []Pair, predOrder []string) (
	map[string]string, []MentionPair) {
	byDoc := map[string][]*Mention{}
	for _, g := range gold {
		byDoc[g.Doc] = append(byDoc[g.Doc], g)
	}
	votes := map[string]*counter{}
	var vorder []string
	var pairs []MentionPair
	for _, p := range pred {
		var best *Mention
		bestOv := 0.0
		for _, g := range byDoc[p.Doc] {
			inter := min(p.End, g.End) - max(p.Start, g.Start)
			if inter <= 0 {
				continue
			}
			if ov := float64(inter) / float64(max(p.End-p.Start, g.End-g.Start)); ov > bestOv {
				best, bestOv = g, ov
			}
		}
		if best != nil && bestOv >= 0.5 {
			if votes[p.Entity] == nil {
				votes[p.Entity] = &counter{n: map[string]int{}}
				vorder = append(vorder, p.Entity)
			}
			votes[p.Entity].add(best.Entity)
			pairs = append(pairs, MentionPair{p, best, bestOv})
		}
	}
	link := map[string]string{}
	for _, pe := range vorder {
		link[pe] = votes[pe].top()
	}
	byName := map[string]string{}
	for _, g := range goldNames {
		byName[textutil.EntityKey(g[1])] = g[0]
	}
	for _, pe := range predOrder {
		if _, ok := link[pe]; !ok {
			if g, ok := byName[textutil.EntityKey(predNames[pe])]; ok {
				link[pe] = g
			}
		}
	}
	return link, pairs
}

// counter is a Counter that keeps first-seen order for ties (most_common).
type counter struct {
	n     map[string]int
	order []string
}

// add counts one.
func (c *counter) add(k string) {
	if _, ok := c.n[k]; !ok {
		c.order = append(c.order, k)
	}
	c.n[k]++
}

// top is the most common key, the first seen among ties.
func (c *counter) top() string {
	best, bn := "", -1
	for _, k := range c.order {
		if c.n[k] > bn {
			best, bn = k, c.n[k]
		}
	}
	return best
}

// Linking and alignment (harness.build_alignment): predicted mentions and live facts read from the world, the
// predicted and gold schema elements with their extensions, and the matching of each kind.

// Config is EvalConfig.
type Config struct {
	Theta, Alpha       float64
	Split              string
	Bootstrap          int
	StabilityRuns      int
	CommitThreshold    float64
	Seed               int
	UseRules           bool
	JudgeN             int
	Subsample          bool
	StabilityResamples int
}

// DefaultConfig is the configuration the committed results were made with.
func DefaultConfig() Config {
	return Config{Theta: 0.5, Alpha: 0.5, Split: "test", Bootstrap: 1000, StabilityRuns: 3, CommitThreshold: 0.75,
		Seed: 13, UseRules: true, JudgeN: 40, Subsample: true, StabilityResamples: 400}
}

// predMentions reads the stored mentions of the documents, with each entity's current class, in the order the
// documents were read.
func (w *World) predMentions(docOrder []string) ([]*Mention, error) {
	pos := map[string]int{}
	for i, d := range docOrder {
		pos[d] = i
	}
	rows, err := w.rows(knowledge.Mentions, expr.In("doc_id", basic.Anys(docOrder)...))
	if err != nil {
		return nil, err
	}
	sort.SliceStable(rows, func(i, j int) bool {
		a, b := rows[i], rows[j]
		if pos[store.Str(a, "doc_id")] != pos[store.Str(b, "doc_id")] {
			return pos[store.Str(a, "doc_id")] < pos[store.Str(b, "doc_id")]
		}
		if store.Int(a, "start") != store.Int(b, "start") {
			return store.Int(a, "start") < store.Int(b, "start")
		}
		return store.Int(a, "end") < store.Int(b, "end")
	})
	cache := map[string]store.Row{}
	var out []*Mention
	for _, m := range rows {
		eid := store.Str(m, "entity_id")
		e, ok := cache[eid]
		if !ok {
			if e, err = w.K.Entity(w.Ctx, eid); err != nil {
				return nil, err
			}
			cache[eid] = e
		}
		if e != nil {
			out = append(out, &Mention{Doc: store.Str(m, "doc_id"), Start: int(store.Int(m, "start")),
				End: int(store.Int(m, "end")), Entity: store.Str(e, "id"), Class: store.Str(e, "class_id")})
		}
	}
	return out, nil
}

// liveAssertions are the facts not rejected or retracted.
func (w *World) liveAssertions() ([]store.Row, error) {
	all, err := w.Assertions()
	if err != nil {
		return nil, err
	}
	var out []store.Row
	for _, a := range all {
		switch store.Str(a, "status") {
		case "committed", "pending", "superseded":
			out = append(out, a)
		}
	}
	return out, nil
}

// linkState is the alignment, the entity link and the matched mention pairs.
type linkState struct {
	al    *Alignment
	link  map[string]string
	pairs []MentionPair
	el    map[string][]*Element
}

// buildAlignment links entities and aligns the schema.
func buildAlignment(w *World, o *registry.Ontology, g *Gold, loc *LocatedSet, cfg Config, emb *embedCache) (
	*linkState, error) {
	var docOrder []string
	var gm []*Mention
	seenGold := map[string]bool{}
	for _, v := range loc.all() {
		docOrder = append(docOrder, v.DocID)
		for _, m := range v.Mentions {
			if m.Kind != "pronoun" {
				gm = append(gm, m)
				seenGold[m.Entity] = true
			}
		}
		for _, f := range v.Facts {
			seenGold[f.S] = true
		}
	}
	pm, err := w.predMentions(docOrder)
	if err != nil {
		return nil, err
	}
	ents, err := w.ActiveEntities()
	if err != nil {
		return nil, err
	}
	names, order := map[string]string{}, []string{}
	for _, e := range ents {
		names[store.Str(e, "id")] = store.Str(e, "name")
		order = append(order, store.Str(e, "id"))
	}
	var gnames []Pair
	for _, e := range g.Data.Entities {
		gnames = append(gnames, Pair{e.ID, e.Name})
	}
	link, pairs := linkEntities(pm, gm, names, gnames, order)
	el, err := elements(w, o, g, loc, ents, link, seenGold)
	if err != nil {
		return nil, err
	}
	al := newAlignment(cfg.Theta, cfg.Alpha, emb.e.Version())
	for _, k := range []struct {
		kind string
		inv  bool
	}{{"class", false}, {"relation", true}, {"attribute", false}} {
		m, ord := match(el["pred_"+k.kind], el["gold_"+k.kind], emb, cfg.Theta, cfg.Alpha, k.inv)
		al.set(k.kind, m, ord)
	}
	return &linkState{al: al, link: link, pairs: pairs, el: el}, nil
}

// extSet is extensions by element.
type extSet map[string]map[Pair]bool

// add puts a pair in an element's extension.
func (m extSet) add(k string, p Pair) {
	if m[k] == nil {
		m[k] = map[Pair]bool{}
	}
	m[k][p] = true
}

// classExtensions are the linked entities of each predicted class and its ancestors.
func classExtensions(o *registry.Ontology, ents []store.Row, link map[string]string) extSet {
	out := extSet{}
	for _, e := range ents {
		ge, ok := link[store.Str(e, "id")]
		if !ok {
			continue
		}
		cid := o.Resolve(store.Str(e, "class_id"))
		for _, c := range append([]string{cid}, o.Ancestors(cid)...) {
			out.add(c, Pair{ge, ""})
		}
	}
	return out
}

// propertyExtensions are the linked subject and object (or value) pairs of each predicted property.
func propertyExtensions(w *World, o *registry.Ontology, link map[string]string) (extSet, error) {
	out := extSet{}
	live, err := w.liveAssertions()
	if err != nil {
		return nil, err
	}
	for _, a := range live {
		s, ok := link[store.Str(a, "subject_id")]
		if store.Str(a, "assertion_status") != "asserted" || !ok {
			continue
		}
		pid := o.Resolve(store.Str(a, "property_id"))
		if ob := store.Str(a, "object_id"); ob != "" {
			if lo, ok := link[ob]; ok {
				out.add(pid, Pair{s, lo})
			}
		} else {
			out.add(pid, Pair{s, store.Str(a, "value_norm")})
		}
	}
	return out, nil
}

// elements builds the predicted and gold schema elements with their extensions.
func elements(w *World, o *registry.Ontology, g *Gold, loc *LocatedSet, ents []store.Row, link map[string]string,
	seenGold map[string]bool) (map[string][]*Element, error) {
	pcExt := classExtensions(o, ents, link)
	prExt, err := propertyExtensions(w, o, link)
	if err != nil {
		return nil, err
	}
	el := map[string][]*Element{}
	for _, c := range o.ActiveClasses() {
		el["pred_class"] = append(el["pred_class"], &Element{ID: c.ID, Label: c.Label, Aliases: c.Aliases,
			Ext: orEmpty(pcExt[c.ID]), Parent: basic.Deref(c.Parent), Definition: c.Definition})
	}
	for _, p := range o.ActiveProperties("") {
		kind := "pred_attribute"
		if p.Kind == "object" {
			kind = "pred_relation"
		}
		el[kind] = append(el[kind], &Element{ID: p.ID, Label: p.Label, Aliases: p.Aliases, Ext: orEmpty(prExt[p.ID]),
			Domain: p.Domain, Range: p.Range})
	}
	goldElements(g, loc, seenGold, el)
	return el, nil
}

// goldElements adds the gold schema elements with their extensions.
func goldElements(g *Gold, loc *LocatedSet, seenGold map[string]bool, el map[string][]*Element) {
	gExt := extSet{}
	for _, v := range loc.all() {
		for _, f := range v.Facts {
			if f.Status == "asserted" {
				gExt.add(f.P, Pair{f.S, f.O})
			}
		}
	}
	for _, c := range g.Data.Ontology.Classes {
		ext := map[Pair]bool{}
		for e := range seenGold {
			if g.IsA(g.Entities[e].Cls, c.ID) {
				ext[Pair{e, ""}] = true
			}
		}
		el["gold_class"] = append(el["gold_class"], &Element{ID: c.ID, Label: c.Label, Aliases: c.Aliases, Ext: ext,
			Parent: c.ParentID()})
	}
	for _, r := range g.Data.Ontology.Relations {
		el["gold_relation"] = append(el["gold_relation"], &Element{ID: r.ID, Label: r.Label, Aliases: r.Aliases,
			Ext: orEmpty(gExt[r.ID]), Domain: r.Domain, Range: r.Range})
	}
	for _, a := range g.Data.Ontology.Attributes {
		el["gold_attribute"] = append(el["gold_attribute"], &Element{ID: a.ID, Label: a.Label, Aliases: a.Aliases,
			Ext: orEmpty(gExt[a.ID]), Domain: a.Domain, Range: a.Datatype})
	}
}

// orEmpty is a set, empty for nil.
func orEmpty(m map[Pair]bool) map[Pair]bool {
	if m == nil {
		return map[Pair]bool{}
	}
	return m
}

// Competency questions (harness.competency_coverage): each question is a basic graph pattern over O*, rewritten through
// the alignment and run on the predicted knowledge base. The patterns are conjunctions of triple patterns with VALUES
// or a FILTER on a literal, which a small matcher evaluates the same way.

// typePred is rdf:type in the matcher's graphs.
const typePred = "\x00a"

// resNS is the namespace of instance IRIs, which unlinked answers keep.
const resNS = "https://argus.example/id/"

// graph is a set of triples, indexed by predicate.
type graph map[string][][2]string

// add adds a triple once.
func (g graph) add(s, p, o string) {
	for _, x := range g[p] {
		if x[0] == s && x[1] == o {
			return
		}
	}
	g[p] = append(g[p], [2]string{s, o})
}

// pattern is a triple pattern: terms starting with ? are variables.
type pattern struct{ s, p, o string }

// query is a select over patterns with optional values for one variable and a literal filter.
type query struct {
	sel      string
	pats     []pattern
	valVar   string
	values   []string
	hasVals  bool
	filtVar  string
	filtLit  string
	hasFilte bool
}

// bind extends a binding with a term for a pattern position, false on a clash.
func bind(b map[string]string, term, v string) (map[string]string, bool) {
	if !strings.HasPrefix(term, "?") {
		return b, term == v
	}
	if cur, ok := b[term]; ok {
		return b, cur == v
	}
	n := make(map[string]string, len(b)+1)
	maps.Copy(n, b)
	n[term] = v
	return n, true
}

// run evaluates the query and returns the distinct values of the selected variable.
func (g graph) run(q query) map[string]bool {
	rows := []map[string]string{{}}
	if q.hasVals {
		rows = nil
		for _, v := range q.values {
			rows = append(rows, map[string]string{q.valVar: v})
		}
	}
	for _, p := range q.pats {
		var next []map[string]string
		for _, b := range rows {
			for _, t := range g[p.p] {
				if b1, ok := bind(b, p.s, t[0]); ok {
					if b2, ok := bind(b1, p.o, t[1]); ok {
						next = append(next, b2)
					}
				}
			}
		}
		rows = next
	}
	out := map[string]bool{}
	for _, b := range rows {
		if q.hasFilte && b[q.filtVar] != q.filtLit {
			continue
		}
		if v, ok := b[q.sel]; ok {
			out[v] = true
		}
	}
	return out
}

// goldGraph is the gold KB the documents evidence: types with every ancestor, and asserted facts that are not
// stale.
func goldGraph(g *Gold, loc *LocatedSet) graph {
	gg := graph{}
	for _, v := range loc.all() {
		for _, m := range v.Mentions {
			for c := g.Entities[m.Entity].Cls; c != ""; c = g.Parent[c] {
				gg.add(m.Entity, typePred, c)
			}
		}
	}
	stale := map[t3]bool{}
	for _, f := range g.Data.Facts {
		if f.ValidTo != "" && f.V == nil {
			stale[t3{f.S, f.P, f.O}] = true
		}
	}
	for _, v := range loc.all() {
		for _, f := range v.Facts {
			if f.Status == "asserted" && !stale[t3{f.S, f.P, f.O}] {
				gg.add(f.S, f.P, f.O)
			}
		}
	}
	return gg
}

// kbGraph is the predicted KB (export.kb_graph): committed, asserted facts that hold now.
func kbGraph(w *World, o *registry.Ontology) (graph, error) {
	kg := graph{}
	ents, err := w.ActiveEntities()
	if err != nil {
		return nil, err
	}
	in := map[string]bool{}
	for _, e := range ents {
		id := store.Str(e, "id")
		in[id] = true
		cid := o.Resolve(store.Str(e, "class_id"))
		if _, ok := o.Classes[cid]; !ok {
			continue
		}
		for _, c := range append([]string{cid}, o.Ancestors(cid)...) {
			kg.add(id, typePred, c)
		}
	}
	rows, err := w.rows(knowledge.Assertions, expr.And(expr.Eq("status", "committed"),
		expr.Eq("assertion_status", "asserted")))
	if err != nil {
		return nil, err
	}
	for _, a := range rows {
		p := o.Properties[o.Resolve(store.Str(a, "property_id"))]
		if p == nil || p.Status != "accepted" || !in[store.Str(a, "subject_id")] || !holdsNow(a) {
			continue
		}
		if p.Kind == "object" {
			if ob := store.Str(a, "object_id"); in[ob] {
				kg.add(store.Str(a, "subject_id"), p.ID, ob)
			}
			continue
		}
		kg.add(store.Str(a, "subject_id"), p.ID, literalText(store.Str(a, "value_norm"), p.Range))
	}
	return kg, nil
}

// literalText is str() of the literal the export writes for a value.
func literalText(v, rng string) string {
	if rng == "integer" {
		if n, err := strconv.Atoi(strings.TrimSpace(strings.ReplaceAll(v, "_", ""))); err == nil {
			return strconv.Itoa(n)
		}
	}
	return v
}

// holdsNow tells whether a fact's valid interval is open on evalDay (store.holds with no view).
func holdsNow(a store.Row) bool {
	to := store.Str(a, "valid_to")
	return to == "" || evalDay < to
}

// patterns rewrites a question for the gold or the predicted side, nil when the alignment cannot.
func patterns(q gold.Question, side string, g *Gold, al *Alignment) []pattern {
	if q.Cls != "" {
		c := q.Cls
		if side == "pred" {
			var ok bool
			if c, ok = al.PredOf("class", q.Cls); !ok {
				return nil
			}
		}
		return []pattern{{"?x", typePred, c}}
	}
	var tr []pattern
	for _, pv := range q.Path {
		tr = append(tr, pattern{q.S, pv[0], pv[1]})
	}
	if len(q.Then) == 3 {
		tr = append(tr, pattern{q.Then[0], q.Then[1], q.Then[2]})
	}
	if side == "gold" {
		return tr
	}
	out := make([]pattern, 0, len(tr))
	for _, t := range tr {
		kind := "attribute"
		if _, ok := g.Relations[t.p]; ok {
			kind = "relation"
		}
		pp, ok := al.PredOf(kind, t.p)
		if !ok {
			return nil
		}
		s, o := t.s, t.o
		if kind == "relation" && al.Inverse(pp) {
			s, o = o, s
		}
		out = append(out, pattern{s, pp, o})
	}
	return out
}

// competency runs every question on both sides and scores the answers.
func competency(w *World, o *registry.Ontology, g *Gold, ls *linkState, loc *LocatedSet, cfg Config) (M, error) {
	gg := goldGraph(g, loc)
	pg, err := kbGraph(w, o)
	if err != nil {
		return nil, err
	}
	rev := map[string][]string{}
	pes := make([]string, 0, len(ls.link))
	for pe := range ls.link {
		pes = append(pes, pe)
	}
	sort.Strings(pes)
	for _, pe := range pes {
		rev[ls.link[pe]] = append(rev[ls.link[pe]], pe)
	}
	rng := seeded.New(uint64(cfg.Seed))
	mentioned := map[string]bool{}
	for _, v := range loc.all() {
		for _, m := range v.Mentions {
			mentioned[m.Entity] = true
		}
	}
	results := []any{}
	correct, rewritable, f1sum := 0, 0, 0.0
	for _, q := range g.Data.CompetencyQuestions() {
		binds := []string{""}
		if len(q.Bind) == 2 {
			var pool []string
			for e := range mentioned {
				if g.IsA(g.Entities[e].Cls, q.Bind[1]) {
					pool = append(pool, e)
				}
			}
			sort.Strings(pool)
			binds = seeded.Sample(rng, pool, min(4, len(pool)))
		}
		for _, b := range binds {
			r := answer(q, b, gg, pg, g, ls, rev)
			if r == nil {
				continue
			}
			results = append(results, r)
			correct += basic.Bit(r["correct"].(bool))
			rewritable += basic.Bit(r["rewritable"].(bool))
			f1sum += r["answer_f1"].(float64)
		}
	}
	n := len(results)
	out := M{"coverage": ratio(correct, n), "n_questions": n, "rewritable": ratio(rewritable, n),
		"mean_answer_f1": nil, "questions": results}
	if n > 0 {
		out["mean_answer_f1"] = basic.Round(f1sum/float64(n), 4)
	}
	return out, nil
}

// answer runs one question with one bound entity ("" for none), nil when gold has no answer.
func answer(q gold.Question, b string, gg, pg graph, g *Gold, ls *linkState, rev map[string][]string) M {
	gp, pp := patterns(q, "gold", g, ls.al), patterns(q, "pred", g, ls.al)
	gq, pq := query{sel: q.Select, pats: gp}, query{sel: q.Select, pats: pp}
	if b != "" {
		gq.valVar, gq.values, gq.hasVals = q.Bind[0], []string{b}, true
		pq.valVar, pq.values, pq.hasVals = q.Bind[0], rev[b], true
	}
	if len(q.BindLit) == 2 {
		gq.filtVar, gq.filtLit, gq.hasFilte = q.BindLit[0], q.BindLit[1], true
		pq.filtVar, pq.filtLit, pq.hasFilte = q.BindLit[0], q.BindLit[1], true
	}
	want := gg.run(gq)
	if len(want) == 0 {
		return nil
	}
	got := map[string]bool{}
	if pp != nil && (b == "" || len(rev[b]) > 0) {
		for v := range pg.run(pq) {
			if l, ok := ls.link[v]; ok {
				got[l] = true
			} else if isEntity(pg, v) {
				got[resNS+v] = true
			} else {
				got[v] = true
			}
		}
	}
	inter := 0
	for v := range want {
		inter += basic.Bit(got[v])
	}
	p := 0.0
	if len(got) > 0 {
		p = float64(inter) / float64(len(got))
	}
	r := float64(inter) / float64(len(want))
	var bound any
	if b != "" {
		bound = b
	}
	return M{"question": q.Text, "bound": bound, "rewritable": pp != nil, "correct": setEq(want, got),
		"answer_f1": basic.Round(metrics.HMean(p, r), 4), "n_expected": len(want), "n_returned": len(got)}
}

// isEntity tells whether a term is an instance of the predicted graph (typed), not a literal.
func isEntity(g graph, v string) bool {
	for _, t := range g[typePred] {
		if t[0] == v {
			return true
		}
	}
	return false
}

// setEq tells equal sets.
func setEq(a, b map[string]bool) bool {
	if len(a) != len(b) {
		return false
	}
	for k := range a {
		if !b[k] {
			return false
		}
	}
	return true
}

// The gold set as the harness reads it, and getting it into a world: ingesting the documents and locating every
// tagged mention and fact in the stored (redacted) body, and seeding the gold ontology for the gold-schema setting.

// Gold is a gold set with its indexes.
type Gold struct {
	Data       *gold.Set
	Version    string
	Classes    map[string]*gold.OClass
	Relations  map[string]*gold.ORelation
	Attributes map[string]*gold.OAttribute
	Entities   map[string]*gold.Entity
	Parent     map[string]string
}

// NewGold indexes a gold set.
func NewGold(s *gold.Set) *Gold {
	g := &Gold{Data: s, Version: s.GoldVersion, Classes: map[string]*gold.OClass{},
		Relations: map[string]*gold.ORelation{}, Attributes: map[string]*gold.OAttribute{},
		Entities: map[string]*gold.Entity{}, Parent: map[string]string{}}
	for _, c := range s.Ontology.Classes {
		g.Classes[c.ID], g.Parent[c.ID] = c, c.ParentID()
	}
	for _, r := range s.Ontology.Relations {
		g.Relations[r.ID] = r
	}
	for _, a := range s.Ontology.Attributes {
		g.Attributes[a.ID] = a
	}
	for _, e := range s.Entities {
		g.Entities[e.ID] = e
	}
	return g
}

// IsA tells whether gold class c is anc or below it.
func (g *Gold) IsA(c, anc string) bool {
	for c != "" {
		if c == anc {
			return true
		}
		c = g.Parent[c]
	}
	return false
}

// Docs lists the documents of some splits (all when none is named), in set order.
func (g *Gold) Docs(splits ...string) []*gold.Document {
	var out []*gold.Document
	for _, d := range g.Data.Documents {
		if len(splits) == 0 || slices.Contains(splits, d.Split) {
			out = append(out, d)
		}
	}
	return out
}

// NormValue is a gold value as the pipeline normalises it (e-mail addresses redacted).
func (g *Gold) NormValue(prop string, v gold.Value) string {
	dt := g.Attributes[prop].Datatype
	s := v.String()
	if strings.Contains(s, "@") {
		out, _, _ := ingest.RegexRedactor{}.Redact(s)
		return out
	}
	if dt == "string" || dt == "enum" {
		dt = ""
	}
	_, n := knowledge.Normalize(s, dt)
	return n
}

// classDepth is how many gold classes c is a kind of, itself included.
func (g *Gold) classDepth(c string) int {
	n := 0
	for a := range g.Classes {
		if g.IsA(c, a) {
			n++
		}
	}
	return n
}

// GFact is a gold fact located in a stored document.
type GFact struct {
	Doc, S, P, O, Kind, Status string
	Start, End                 int
}

// Located is one gold document in a world: its stored id and its tagged mentions and facts.
type Located struct {
	GoldID     string
	DocID      string
	Mentions   []*Mention
	Facts      []GFact
	SourceType string
	Split      string
}

// LocatedSet is the located documents in ingest order.
type LocatedSet struct {
	Order []string
	By    map[string]*Located
}

// subset keeps some gold documents, in order.
func (l *LocatedSet) subset(ids []string) *LocatedSet {
	out := &LocatedSet{By: map[string]*Located{}}
	for _, id := range ids {
		out.Order = append(out.Order, id)
		out.By[id] = l.By[id]
	}
	return out
}

// all lists the located documents in order.
func (l *LocatedSet) all() []*Located {
	out := make([]*Located, len(l.Order))
	for i, id := range l.Order {
		out[i] = l.By[id]
	}
	return out
}

// ingestGold ingests gold documents and locates every tagged piece in the stored body.
func ingestGold(w *World, g *Gold, docs []*gold.Document) (*LocatedSet, error) {
	out := &LocatedSet{By: map[string]*Located{}}
	for _, d := range docs {
		var raw ingest.RawDoc
		if d.SourceType == "transcript" {
			raw = ingest.TranscriptJSON(d.Raw, d.ID)
		} else {
			storage, _ := d.Raw["storage"].(string)
			raw = ingest.ConfluenceStorage(storage, d.ID, d.Title, map[string]any{"date": d.Date})
		}
		id, err := w.Ing.Ingest(w.Ctx, raw)
		if err != nil {
			return nil, err
		}
		row, err := w.Library.Get(w.Ctx, id)
		if err != nil {
			return nil, err
		}
		loc, err := locate(g, d, id, row.Body)
		if err != nil {
			return nil, err
		}
		out.Order = append(out.Order, d.ID)
		out.By[d.ID] = loc
	}
	return out, nil
}

// locate finds each piece of a gold document in its stored body.
func locate(g *Gold, d *gold.Document, docID, body string) (*Located, error) {
	loc := &Located{GoldID: d.ID, DocID: docID, SourceType: d.SourceType, Split: d.Split}
	cursor := 0
	for _, p := range d.Pieces {
		text, edits, _ := ingest.RegexRedactor{}.Redact(p.Text)
		i := strings.Index(body[cursor:], text)
		if i < 0 {
			return nil, fmt.Errorf("gold piece not found in %s: %q", d.ID, text)
		}
		pos := cursor + i
		cursor = pos + len(text)
		for _, m := range p.Mentions {
			loc.Mentions = append(loc.Mentions, &Mention{Doc: docID, Start: pos + ingest.Remap(m.Start, edits),
				End: pos + ingest.Remap(m.End, edits), Entity: m.Entity, Kind: m.Kind})
		}
		for _, f := range p.Facts {
			o := f.O
			if f.V != nil {
				o = g.NormValue(f.P, *f.V)
			}
			loc.Facts = append(loc.Facts, GFact{Doc: docID, S: f.S, P: f.P, O: o, Kind: f.Kind, Status: f.Status,
				Start: pos, End: pos + len(text)})
		}
	}
	return loc, nil
}

// seedGoldOntology gives the extractor O*: labels, definitions and a few curated aliases.
func seedGoldOntology(w *World, g *Gold) error {
	order := make([]*gold.OClass, len(g.Data.Ontology.Classes))
	copy(order, g.Data.Ontology.Classes)
	sort.SliceStable(order, func(i, j int) bool { return g.classDepth(order[i].ID) < g.classDepth(order[j].ID) })
	var ops []registry.Op
	for _, c := range order {
		var parent any
		if c.Parent != nil {
			parent = *c.Parent
		}
		ops = append(ops, registry.Op{"op": "add_class", "id": c.ID, "label": c.Label, "definition": c.Definition,
			"aliases": basic.Anys(c.Aliases), "parent": parent})
	}
	for _, r := range g.Data.Ontology.Relations {
		ops = append(ops, registry.Op{"op": "add_property", "id": r.ID, "kind": "object", "label": r.Label,
			"domain": r.Domain, "range": r.Range, "cardinality": r.Cardinality, "definition": r.Definition,
			"aliases": basic.Anys(r.Aliases)})
	}
	for _, a := range g.Data.Ontology.Attributes {
		ops = append(ops, registry.Op{"op": "add_property", "id": a.ID, "kind": "data", "label": a.Label,
			"domain": a.Domain, "range": a.Datatype, "cardinality": "one", "definition": a.Definition,
			"aliases": basic.Anys(a.Aliases), "enum_values": basic.Anys(a.EnumValues)})
		if a.Key {
			ops = append(ops, registry.Op{"op": "set_key", "target": a.Domain, "property": a.ID})
		}
	}
	for _, x := range g.Data.Ontology.Disjoint {
		ops = append(ops, registry.Op{"op": "set_disjoint", "a": x[0], "b": x[1], "value": true})
	}
	cs, err := w.Reg.St.Insert(w.Ctx, registry.ChangeSets, store.Row{"status": "accepted", "kind": "seed",
		"author": "gold", "base_version": "0.0.0", "rationale": "gold schema"})
	if err != nil {
		return err
	}
	_, failed, _, err := w.Reg.ApplyOps(w.Ctx, ops, "seed", "gold", cs)
	if err == nil && len(failed) > 0 {
		err = fmt.Errorf("gold ontology did not apply: %v", failed)
	}
	return err
}

// IngestGold ingests gold documents and locates every tagged piece in the stored bodies.
func IngestGold(w *World, g *Gold, docs []*gold.Document) (*LocatedSet, error) {
	return ingestGold(w, g, docs)
}

// All lists the located documents in ingest order.
func (l *LocatedSet) All() []*Located {
	return l.all()
}

// The orchestration: the end-to-end setting (discover on train, accept everything unreviewed,
// populate train then the evaluation split, score every tier), the gold-schema setting, and seed stability.

// BackendFactory makes a fresh backend for each run.
type BackendFactory func() extraction.Backend

// Harness runs the settings in fresh worlds of one environment.
type Harness struct {
	Env     *Env
	Ctx     context.Context
	Backend BackendFactory
	Cfg     Config
	// unusable collects the answers that the backends of these settings could not use, nil when nobody asks for them.
	unusable *Unusable
}

// accept accepts a discovery change set unreviewed (the no-human setting).
func accept(w *World, res *extraction.Result, reviewer string) error {
	if res == nil || res.ChangesetID == "" {
		return nil
	}
	_, err := w.Rv.DecideChangeset(w.Ctx, w.Reg, res.ChangesetID, nil, reviewer, true)
	return err
}

// runJSON is a discovery result as the result file keeps it.
func runJSON(res *extraction.Result) M {
	out := M{"changeset_id": nil}
	if res.ChangesetID != "" {
		out["changeset_id"] = res.ChangesetID
	}
	maps.Copy(out, res.Stats)
	return out
}

// docIDs maps gold documents to their stored ids.
func docIDs(loc *LocatedSet, docs []*gold.Document) []string {
	out := make([]string, len(docs))
	for i, d := range docs {
		out[i] = loc.By[d.ID].DocID
	}
	return out
}

// goldIDs lists the gold ids of documents.
func goldIDs(docs []*gold.Document) []string {
	out := make([]string, len(docs))
	for i, d := range docs {
		out[i] = d.ID
	}
	return out
}

// entityIDs is the set of active entity ids.
func entityIDs(w *World) (map[string]bool, error) {
	ents, err := w.ActiveEntities()
	if err != nil {
		return nil, err
	}
	out := map[string]bool{}
	for _, e := range ents {
		out[store.Str(e, "id")] = true
	}
	return out, nil
}

// popParams are the population parameters of a config.
func popParams(cfg Config) extraction.PopParams {
	p := extraction.DefaultPopParams()
	p.CommitThreshold, p.UseRules = cfg.CommitThreshold, cfg.UseRules
	return p
}

// discovered discovers on documents, accepts the result unreviewed and returns the ontology that is there then.
func discovered(w *World, be extraction.Backend, p extraction.Params, ids []string) (*extraction.Result,
	*registry.Ontology, error) {
	res, err := w.Discover(be, p, ids)
	if err != nil {
		return nil, nil, err
	}
	if err := accept(w, res, "eval:auto-accept"); err != nil {
		return nil, nil, err
	}
	o, err := w.Ontology()
	return res, o, err
}

// EndToEnd runs the end-to-end setting with discovery parameters (nil for the defaults).
func (h *Harness) EndToEnd(g *Gold, dp *extraction.Params, cfg Config) (M, error) {
	w, err := h.Env.NewWorld(h.Ctx)
	if err != nil {
		return nil, err
	}
	train, evald := g.Docs("train"), g.Docs(cfg.Split)
	loc, err := ingestGold(w, g, append(append([]*gold.Document{}, train...), evald...))
	if err != nil {
		return nil, err
	}
	be := h.Backend()
	p := extraction.DefaultParams()
	if dp != nil {
		p = *dp
	}
	disc, o, err := discovered(w, be, p, docIDs(loc, train))
	if err != nil {
		return nil, err
	}
	pp := popParams(cfg)
	popTrain, err := w.Populate(be, pp, docIDs(loc, train))
	if err != nil {
		return nil, err
	}
	emb := newEmbedCache()
	known, err := entityIDs(w)
	if err != nil {
		return nil, err
	}
	before, err := buildAlignment(w, o, g, loc.subset(goldIDs(train)), cfg, emb)
	if err != nil {
		return nil, err
	}
	popEval, err := w.Populate(be, pp, docIDs(loc, evald))
	if err != nil {
		return nil, err
	}
	res, err := h.score(w, o, g, loc, goldIDs(evald), cfg, emb, known, before.link)
	if err != nil {
		return nil, err
	}
	res["t1_schema"] = schemaMetrics(o, g, res["_ls"].(*linkState), emb)
	res["t1_schema"].(M)["competency_coverage"] = res["competency"].(M)["coverage"]
	res["runs"] = M{"discovery": runJSON(disc), "population_train": popTrain, "population_eval": popEval}
	if j, ok := be.(extraction.Judge); ok && cfg.JudgeN > 0 {
		if res["t4_judge"], err = h.judgeSample(w, o, j, cfg); err != nil {
			return nil, err
		}
	}
	res["usage"] = be.Usage()
	return res, h.counts(w, o, res, len(train), len(evald))
}

// score runs the alignment, tier 2, validity and competency over a populated world.
func (h *Harness) score(w *World, o *registry.Ontology, g *Gold, loc *LocatedSet, evalDocs []string, cfg Config,
	emb *embedCache, known map[string]bool, linkBefore map[string]string) (M, error) {
	ls, err := buildAlignment(w, o, g, loc, cfg, emb)
	if err != nil {
		return nil, err
	}
	return h.scoreWith(w, o, g, loc, evalDocs, cfg, ls, known, linkBefore)
}

// scoreWith scores with a given alignment.
func (h *Harness) scoreWith(w *World, o *registry.Ontology, g *Gold, loc *LocatedSet, evalDocs []string,
	cfg Config, ls *linkState, known map[string]bool, linkBefore map[string]string) (M, error) {
	t2, err := instanceMetrics(w, o, g, ls, loc, evalDocs, cfg, known, linkBefore)
	if err != nil {
		return nil, err
	}
	t3, err := validate(w)
	if err != nil {
		return nil, err
	}
	cq, err := competency(w, o, g, ls, loc, cfg)
	if err != nil {
		return nil, err
	}
	return M{"t2_instances": t2, "t3_validity": t3, "competency": cq, "alignment": ls.al.JSON(), "_ls": ls}, nil
}

// counts records the sizes of the run.
func (h *Harness) counts(w *World, o *registry.Ontology, res M, nTrain, nEval int) error {
	ents, err := w.ActiveEntities()
	if err != nil {
		return err
	}
	n, err := w.K.Store().Count(w.Ctx, knowledge.Assertions, nil)
	if err != nil {
		return err
	}
	res["counts"] = M{"train_docs": nTrain, "eval_docs": nEval, "classes": len(o.ActiveClasses()),
		"properties": len(o.ActiveProperties("")), "entities": len(ents), "assertions": n}
	return nil
}

// GoldSchema runs the gold-schema setting: the extractor is given O*, which isolates instance extraction.
func (h *Harness) GoldSchema(g *Gold, cfg Config) (M, error) {
	w, err := h.Env.NewWorld(h.Ctx)
	if err != nil {
		return nil, err
	}
	train, evald := g.Docs("train"), g.Docs(cfg.Split)
	loc, err := ingestGold(w, g, append(append([]*gold.Document{}, train...), evald...))
	if err != nil {
		return nil, err
	}
	if err := seedGoldOntology(w, g); err != nil {
		return nil, err
	}
	o, err := w.Ontology()
	if err != nil {
		return nil, err
	}
	be, pp, emb := h.Backend(), popParams(cfg), newEmbedCache()
	if _, err := w.Populate(be, pp, docIDs(loc, train)); err != nil {
		return nil, err
	}
	known, err := entityIDs(w)
	if err != nil {
		return nil, err
	}
	before, err := buildAlignment(w, o, g, loc.subset(goldIDs(train)), cfg, emb)
	if err != nil {
		return nil, err
	}
	if _, err := w.Populate(be, pp, docIDs(loc, evald)); err != nil {
		return nil, err
	}
	ls, err := buildAlignment(w, o, g, loc, cfg, emb)
	if err != nil {
		return nil, err
	}
	identity(ls.al, g)
	res, err := h.scoreWith(w, o, g, loc, goldIDs(evald), cfg, ls, known, before.link)
	if err != nil {
		return nil, err
	}
	delete(res, "alignment")
	res["usage"] = be.Usage()
	return res, nil
}

// identity aligns every gold element to itself (the schema is the gold schema).
func identity(al *Alignment, g *Gold) {
	for _, k := range []struct {
		kind string
		ids  []string
	}{{"class", classIDs(g)}, {"relation", relationIDs(g)}, {"attribute", attributeIDs(g)}} {
		m := map[string]Match{}
		for _, id := range k.ids {
			m[id] = Match{Gold: id, Sim: 1}
		}
		al.set(k.kind, m, k.ids)
	}
}

// classIDs lists the gold class ids in order.
func classIDs(g *Gold) []string {
	var out []string
	for _, c := range g.Data.Ontology.Classes {
		out = append(out, c.ID)
	}
	return out
}

// relationIDs lists the gold relation ids in order.
func relationIDs(g *Gold) []string {
	var out []string
	for _, r := range g.Data.Ontology.Relations {
		out = append(out, r.ID)
	}
	return out
}

// attributeIDs lists the gold attribute ids in order.
func attributeIDs(g *Gold) []string {
	var out []string
	for _, a := range g.Data.Ontology.Attributes {
		out = append(out, a.ID)
	}
	return out
}

// classKeys is the label-level class set and edge set of an ontology (a property counts by its predicate key).
func classKeys(o *registry.Ontology) (map[string]bool, map[string]bool) {
	cls, edges := map[string]bool{}, map[string]bool{}
	lab := map[string]string{}
	for _, c := range o.ClassList() {
		lab[c.ID] = textutil.NormLabel(c.Label)
	}
	for _, c := range o.ActiveClasses() {
		cls[textutil.NormLabel(c.Label)] = true
		if p := basic.Deref(c.Parent); p != "" {
			edges["isa|"+lab[c.ID]+"|"+lab[p]] = true
		}
	}
	for _, p := range o.ActiveProperties("") {
		r, ok := lab[p.Range]
		if !ok {
			r = p.Range
		}
		edges["prop|"+lab[p.Domain]+"|"+knowledge.PredKey(p.Label)+"|"+r] = true
	}
	return cls, edges
}

// stabilityRun discovers on documents, with fresh model answers for a new salt, accepts the result and returns its
// class and edge sets with the readings behind them.
func (h *Harness) stabilityRun(g *Gold, docs []*gold.Document, salt string) (*labelSets, []*extraction.Discovery,
	error) {
	w, err := h.Env.NewWorld(h.Ctx)
	if err != nil {
		return nil, nil, err
	}
	loc, err := ingestGold(w, g, docs)
	if err != nil {
		return nil, nil, err
	}
	d, err := w.Discovery(h.fresh(salt), extraction.DefaultParams())
	if err != nil {
		return nil, nil, err
	}
	res, err := d.Run(w.Ctx, docIDs(loc, docs), "", "")
	if err != nil {
		return nil, nil, err
	}
	if err := accept(w, res, "eval"); err != nil {
		return nil, nil, err
	}
	o, err := w.Ontology()
	if err != nil {
		return nil, nil, err
	}
	c, e := classKeys(o)
	if x, ok := d.(*extraction.Discovery); ok {
		return &labelSets{classes: c, edges: e}, x.Readings(), nil
	}
	return &labelSets{classes: c, edges: e}, nil, nil
}

// stabilityOut is one shuffled run and its 85% subsample.
type stabilityOut struct {
	same, sub *labelSets
	views     []*extraction.Discovery
}

// stabilityPair runs the i-th shuffle of the train corpus and, when asked, a subsample of it, at the same time.
func (h *Harness) stabilityPair(g *Gold, train []*gold.Document, cfg Config, i int, out *stabilityOut) error {
	rng := seeded.New(uint64(cfg.Seed + i))
	docs := append([]*gold.Document{}, train...)
	seeded.Shuffle(rng, docs)
	salt := ""
	if i > 0 {
		salt = fmt.Sprintf("seed%d", i)
	}
	runs := []func() error{func() (err error) {
		out.same, out.views, err = h.stabilityRun(g, docs, salt)
		return err
	}}
	if cfg.Subsample {
		some := subsample(rng, docs)
		runs = append(runs, func() (err error) {
			out.sub, _, err = h.stabilityRun(g, some, "")
			return err
		})
	}
	return Parallel(runs...)
}

// Stability is seed stability: the same train corpus in a different order (with fresh model answers after the first
// run, when a model reads), and 85% subsamples. When every run merges several readings, the gate reads the mean over
// resampled pairs of them instead.
func (h *Harness) Stability(g *Gold, cfg Config) (M, error) {
	train := g.Docs("train")
	outs := make([]stabilityOut, cfg.StabilityRuns)
	runs := make([]func() error, cfg.StabilityRuns)
	for i := range runs {
		runs[i] = func() error { return h.stabilityPair(g, train, cfg, i, &outs[i]) }
	}
	if err := Parallel(runs...); err != nil {
		return nil, err
	}
	var same, sub setList
	var readings []*extraction.Discovery
	k := 0
	for _, o := range outs {
		same, readings, k = append(same, o.same), append(readings, o.views...), len(o.views)
		if o.sub != nil {
			sub = append(sub, o.sub)
		}
	}
	out := M{"runs": cfg.StabilityRuns, "class_jaccard": same.classes(), "run_sets": same.lists(),
		"edge_jaccard": same.edges(), "subsample_class_jaccard": nil, "subsample_edge_jaccard": nil}
	method := "gate: same train corpus, shuffled order, fresh model samples for runs after the first, " +
		"label-level class and edge sets, subsample: 85% samples"
	if cfg.Subsample {
		out["subsample_class_jaccard"], out["subsample_edge_jaccard"] = sub.classes(), sub.edges()
	}
	if k > 1 && len(readings) == k*len(same) && len(same) > 1 {
		out["resampled"] = ResampleStability(readings, k, cfg.StabilityResamples, cfg.Seed)
		method += fmt.Sprintf(", resampled: mean over pairs of disjoint %d-subsets of the %d readings (the gate value)",
			k, len(readings))
	}
	out["method"] = method
	return out, nil
}

// subsample keeps the glossaries and 85% of the other documents.
func subsample(rng *seeded.Rand, docs []*gold.Document) []*gold.Document {
	var out []*gold.Document
	for _, d := range docs {
		if containsStr(d.ID, "glossary") || rng.Random() < 0.85 {
			out = append(out, d)
		}
	}
	return out
}

// setList is the sets of several runs.
type setList []*labelSets

// classes is the class Jaccard over the runs.
func (l setList) classes() float64 {
	xs := make([]map[string]bool, len(l))
	for i, s := range l {
		xs[i] = s.classes
	}
	return metrics.JaccardSets(xs)
}

// edges is the edge Jaccard over the runs.
func (l setList) edges() float64 {
	xs := make([]map[string]bool, len(l))
	for i, s := range l {
		xs[i] = s.edges
	}
	return metrics.JaccardSets(xs)
}

// lists are the runs' sets as JSON.
func (l setList) lists() []any {
	var out []any
	for _, s := range l {
		out = append(out, M{"classes": basic.SortedKeys(s.classes), "edges": edgeLists(s.edges)})
	}
	return out
}

// Mentions, entity resolution and entity linking over the evaluated documents (the rest of instance_metrics).

// spanKey names a mention by document and span.
func spanKey(m *Mention) string {
	return fmt.Sprintf("%s|%d|%d", m.Doc, m.Start, m.End)
}

// evalMentions are the evaluation documents' stored ids, in order, and their gold mentions without pronouns.
func evalMentions(loc *LocatedSet, evalDocs []string) (map[string]bool, []string, []*Mention) {
	evalIDs := map[string]bool{}
	var docOrder []string
	var gm []*Mention
	for _, gid := range evalDocs {
		evalIDs[loc.By[gid].DocID] = true
		docOrder = append(docOrder, loc.By[gid].DocID)
		for _, m := range loc.By[gid].Mentions {
			if m.Kind != "pronoun" {
				gm = append(gm, m)
			}
		}
	}
	return evalIDs, docOrder, gm
}

// mentionScores are strict and relaxed typed and untyped mention scores.
func mentionScores(o *registry.Ontology, g *Gold, cm map[string]string, pm, gm []*Mention,
	evPairs []MentionPair) M {
	gkey := map[string]*Mention{}
	for _, m := range gm {
		gkey[spanKey(m)] = m
	}
	strict := 0
	for _, p := range pm {
		if gx, ok := gkey[spanKey(p)]; ok {
			if c, has := cm[o.Resolve(p.Class)]; has && c == g.Entities[gx.Entity].Cls {
				strict++
			}
		}
	}
	relaxed := 0
	starts := map[string]bool{}
	for _, mp := range evPairs {
		if gc, ok := cm[o.Resolve(mp.P.Class)]; ok && g.IsA(g.Entities[mp.G.Entity].Cls, gc) {
			relaxed++
		}
		starts[fmt.Sprintf("%s|%d", mp.G.Doc, mp.G.Start)] = true
	}
	np, ng := float64(len(pm)), float64(len(gm))
	return M{"strict_typed": metrics.PRF(float64(strict), np, ng),
		"relaxed_typed":   metrics.PRF(float64(relaxed), np, ng),
		"relaxed_untyped": metrics.PRF(float64(len(starts)), np, ng)}
}

// mentionMetrics adds mentions, entity_resolution and (with the before state) entity_linking to out.
func mentionMetrics(w *World, o *registry.Ontology, g *Gold, ls *linkState, loc *LocatedSet, evalDocs []string,
	out M, knownBefore map[string]bool, linkBefore map[string]string) error {
	evalIDs, docOrder, gm := evalMentions(loc, evalDocs)
	pm, err := w.predMentions(docOrder)
	if err != nil {
		return err
	}
	var evPairs []MentionPair
	for _, mp := range ls.pairs {
		if evalIDs[mp.P.Doc] && mp.G.Kind != "pronoun" {
			evPairs = append(evPairs, mp)
		}
	}
	out["mentions"] = mentionScores(o, g, classMap(ls.al), pm, gm, evPairs)
	goldCl, order := map[string]string{}, []string{}
	for _, m := range gm {
		k := spanKey(m)
		if _, ok := goldCl[k]; !ok {
			order = append(order, k)
		}
		goldCl[k] = m.Entity
	}
	predCl := map[string]string{}
	for _, mp := range evPairs {
		predCl[spanKey(mp.G)] = mp.P.Entity
	}
	er := metrics.CoNLL(predCl, goldCl, order)
	falseMerges(g, ls, er)
	out["entity_resolution"] = er
	if knownBefore != nil && linkBefore != nil {
		out["entity_linking"] = linking(gm, evPairs, knownBefore, linkBefore)
	}
	return nil
}

// falseMerges is the share of predicted high-stakes entities that merge several gold ones.
func falseMerges(g *Gold, ls *linkState, er M) {
	var hs []string
	for _, c := range g.Data.Ontology.Classes {
		if c.HighStakes != nil && *c.HighStakes {
			hs = append(hs, c.ID)
		}
	}
	spread := map[string]map[string]bool{}
	for _, mp := range ls.pairs {
		cls := g.Entities[mp.G.Entity].Cls
		for _, h := range hs {
			if g.IsA(cls, h) {
				if spread[mp.P.Entity] == nil {
					spread[mp.P.Entity] = map[string]bool{}
				}
				spread[mp.P.Entity][mp.G.Entity] = true
				break
			}
		}
	}
	bad := 0
	for _, s := range spread {
		if len(s) > 1 {
			bad++
		}
	}
	er["false_merge_rate_high_stakes"] = ratio(bad, len(spread))
	er["high_stakes_entities"] = len(spread)
}

// linking scores linking new mentions against the knowledge base as it was before the evaluated documents.
func linking(gm []*Mention, evPairs []MentionPair, knownBefore map[string]bool, linkBefore map[string]string) M {
	goldKnown := map[string]bool{}
	for _, v := range linkBefore {
		goldKnown[v] = true
	}
	matched := map[string]string{}
	for _, mp := range evPairs {
		matched[spanKey(mp.G)] = mp.P.Entity
	}
	var itp, ip, ig, ntp, nnp, nng int
	for _, m := range gm {
		pe, ok := matched[spanKey(m)]
		in := goldKnown[m.Entity]
		ig += basic.Bit(in)
		nng += basic.Bit(!in)
		if !ok {
			continue
		}
		if knownBefore[pe] {
			ip++
			lb, has := linkBefore[pe]
			itp += basic.Bit(in && has && lb == m.Entity)
		} else {
			nnp++
			ntp += basic.Bit(!in)
		}
	}
	return M{"inkb": metrics.PRF(float64(itp), float64(ip), float64(ig)),
		"nil": metrics.PRF(float64(ntp), float64(nnp), float64(nng))}
}

// Independent parts of an evaluation run at the same time: each works in a namespace of its own, and most of its time
// is spent waiting for the store.

// Parallel runs functions that do not depend on each other and returns their errors.
func Parallel(fns ...func() error) error {
	return ParallelUpTo(len(fns), fns...)
}

// ParallelUpTo is Parallel with at most n functions at the same time.
func ParallelUpTo(n int, fns ...func() error) error {
	errs, room := make([]error, len(fns)), make(chan struct{}, n)
	var wg sync.WaitGroup
	for i, f := range fns {
		room <- struct{}{}
		wg.Go(func() {
			errs[i] = f()
			<-room
		})
	}
	wg.Wait()
	return errors.Join(errs...)
}

// What an evaluation measures only of a backend that asks a model: how much fresh answers change the ontology,
// estimated from every combination of the readings already paid for, and a stronger model's view of the evidence.

// fresh is a backend whose model answers afresh for a new salt. A backend without a model is as it was.
func (h *Harness) fresh(salt string) extraction.Backend {
	be := h.Backend()
	if r, ok := be.(extraction.Repeater); ok && salt != "" {
		return h.unusable.Watch(r.Again(salt))
	}
	return be
}

// labelSets are the class and edge sets of a schema.
type labelSets struct{ classes, edges map[string]bool }

// resampler compares the schemas of disjoint subsets of the same readings.
type resampler struct {
	views []*extraction.Discovery
	cache map[string]labelSets
}

// ResampleStability is the mean class and edge Jaccard between the consensus schemas of two disjoint k-subsets of the
// readings: many more pairs of runs than were paid for, without another model call.
func ResampleStability(views []*extraction.Discovery, k, pairs, seed int) M {
	r := &resampler{views: views, cache: map[string]labelSets{}}
	out := M{"readings": len(views), "k": k}
	maps.Copy(out, r.at(k, pairs, seed))
	byK := M{}
	for size := 2; size <= len(views)/2; size++ {
		if size != k {
			byK[strconv.Itoa(size)] = r.at(size, pairs, seed)
		}
	}
	out["by_k"] = byK
	return out
}

// schema is the schema a subset of the readings agrees on.
func (r *resampler) schema(idx []int) labelSets {
	var key strings.Builder
	vs := make([]*extraction.Discovery, len(idx))
	for i, x := range idx {
		key.WriteString(strconv.Itoa(x) + ",")
		vs[i] = r.views[x]
	}
	s, ok := r.cache[key.String()]
	if !ok {
		s.classes, s.edges = classKeys(extraction.SchemaOfViews(vs, extraction.DefaultParams()))
		r.cache[key.String()] = s
	}
	return s
}

// at compares pairs of disjoint subsets of one size, a seeded sample when there are more than pairs.
func (r *resampler) at(size, pairs, seed int) M {
	combos := combinations(len(r.views), size)
	var ps [][2][]int
	for i, a := range combos {
		for _, b := range combos[i+1:] {
			if disjoint(a, b) {
				ps = append(ps, [2][]int{a, b})
			}
		}
	}
	if len(ps) > pairs {
		ps = seeded.Sample(seeded.New(uint64(seed)), ps, pairs)
	}
	if len(ps) == 0 {
		return M{"pairs": 0}
	}
	var cj, ej []float64
	for _, p := range ps {
		a, b := r.schema(p[0]), r.schema(p[1])
		cj = append(cj, metrics.Jaccard(a.classes, b.classes))
		ej = append(ej, metrics.Jaccard(a.edges, b.edges))
	}
	sort.Float64s(ej)
	n := len(ej)
	return M{"pairs": n, "class_jaccard": basic.Round(metrics.Mean(cj), 4),
		"edge_jaccard": basic.Round(metrics.Mean(ej), 4),
		"edge_p10":     basic.Round(ej[n/10], 4), "edge_p90": basic.Round(ej[9*n/10], 4),
		"edge_min": basic.Round(ej[0], 4)}
}

// combinations lists the k-subsets of 0..n-1 in lexicographic order.
func combinations(n, k int) [][]int {
	var out [][]int
	var walk func(from int, cur []int)
	walk = func(from int, cur []int) {
		if len(cur) == k {
			out = append(out, append([]int{}, cur...))
			return
		}
		for i := from; i < n; i++ {
			walk(i+1, append(cur, i))
		}
	}
	walk(0, nil)
	return out
}

// disjoint tells whether two subsets share no reading.
func disjoint(a, b []int) bool {
	in := map[int]bool{}
	for _, x := range a {
		in[x] = true
	}
	for _, x := range b {
		if in[x] {
			return false
		}
	}
	return true
}

// judged is one fact as the judge reads it.
type judged struct {
	fact *extraction.RawFact
	ev   store.Row
}

// judgedFact is a stored fact by names with its first evidence, nil when any of it is missing.
func (w *World) judgedFact(o *registry.Ontology, names map[string]string, a store.Row) (*judged, error) {
	ev, err := w.K.EvidenceFor(w.Ctx, store.Str(a, "id"))
	if err != nil {
		return nil, err
	}
	s, known := names[store.Str(a, "subject_id")]
	p := o.Properties[store.Str(a, "property_id")]
	if len(ev) == 0 || !known || p == nil {
		return nil, nil
	}
	f := &extraction.RawFact{Subject: s, Predicate: p.Label, Status: store.Str(a, "assertion_status")}
	if obj, ok := names[store.Str(a, "object_id")]; ok {
		f.Object, f.HasObject = obj, true
	} else {
		f.Value, f.HasValue = store.Str(a, "value_norm"), true
	}
	return &judged{fact: f, ev: ev[0]}, nil
}

// judgeSample is tier 4 without gold: a stronger model reads each cited span alone and says whether it entails the
// fact.
func (h *Harness) judgeSample(w *World, o *registry.Ontology, j extraction.Judge, cfg Config) (M, error) {
	live, err := w.liveAssertions()
	if err != nil {
		return nil, err
	}
	var own []store.Row
	for _, a := range live {
		if store.Str(a, "origin") == "agent" {
			own = append(own, a)
		}
	}
	seeded.Shuffle(seeded.New(uint64(cfg.Seed)), own)
	ents, err := w.rows(knowledge.Entities, nil)
	if err != nil {
		return nil, err
	}
	names := map[string]string{}
	for _, e := range ents {
		names[store.Str(e, "id")] = store.Str(e, "name")
	}
	n, right, refused := 0, 0, []any{}
	for _, a := range own[:min(cfg.JudgeN, len(own))] {
		x, err := w.judgedFact(o, names, a)
		if err != nil {
			return nil, err
		}
		if x == nil {
			continue
		}
		quote, about := store.Str(x.ev, "quote"), store.Str(x.ev, "context")
		ok, why, err := j.JudgeEntailment(h.Ctx, x.fact, extraction.EvidenceText(quote, about))
		if err != nil {
			return nil, err
		}
		n++
		if ok {
			right++
		} else if len(refused) < 20 {
			said := x.fact.Object + x.fact.Value
			refused = append(refused, M{"fact": []string{x.fact.Subject, x.fact.Predicate, said, x.fact.Status},
				"span": quote, "context": about, "entailed": false, "reason": why})
		}
	}
	out := M{"n": n, "provenance_precision_judged": nil, "judge_model": j.JudgeModel(), "not_entailed": refused}
	if n > 0 {
		out["provenance_precision_judged"] = basic.Round(float64(right)/float64(n), 4)
	}
	return out, nil
}

// Tier 5 (reviewer_sim.review_batch and run_review_sim): human correction effort measured with an oracle reviewer
// that knows the gold answer and drives the real review API. Two arms see the same document batches: control
// (no human: the proposal is auto-accepted and nothing is corrected) and treated (the schema proposal is reviewed
// once, then every batch of facts is corrected).

// stateFacts is reviewer_sim._state: each live fact once, in gold ids, in the order the documents cite them.
func stateFacts(w *World, g *Gold, loc *LocatedSet, cfg Config, emb *embedCache) ([]PredFact, error) {
	o, err := w.Ontology()
	if err != nil {
		return nil, err
	}
	ls, err := buildAlignment(w, o, g, loc, cfg, emb)
	if err != nil {
		return nil, err
	}
	byDoc, order, err := predTriplesOrdered(w, o, ls.al, ls.link)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	var out []PredFact
	for _, d := range order {
		for _, p := range byDoc[d] {
			if !seen[p.ID] {
				seen[p.ID] = true
				out = append(out, p)
			}
		}
	}
	return out, nil
}

// batchState is one oracle pass in progress.
type batchState struct {
	w       *World
	apply   bool
	allGold map[t3]map[string]bool
	items   map[string]store.Row
	cost    int
	kinds   map[string]int
	buckets map[string][]bool
	confs   []float64
	oks     []bool
}

// openItems are the open fact review items by target, the last one of each.
func openItems(w *World) (map[string]store.Row, error) {
	rows, err := w.Rv.Store().Rows(w.Ctx, review.Items, store.Query{Where: expr.Eq("status", "open"),
		Order: []expr.Order{expr.Asc("created_at"), expr.Asc("id")}})
	if err != nil {
		return nil, err
	}
	out := map[string]store.Row{}
	for _, it := range rows {
		switch store.Str(it, "kind") {
		case "assertion", "audit", "conflict", "violation":
			out[store.Str(it, "target_id")] = it
		}
	}
	return out, nil
}

// reviewBatch is the oracle pass over the facts proposed for one batch of documents, apply=false only measures.
// It returns the batch report, the fact ids seen and the confidence and verdict of each new fact.
func reviewBatch(w *World, g *Gold, loc *LocatedSet, batch []string, seenBefore map[string]bool, cfg Config,
	emb *embedCache, apply bool) (M, map[string]bool, *batchState, error) {
	facts, err := stateFacts(w, g, loc, cfg, emb)
	if err != nil {
		return nil, nil, nil, err
	}
	b := &batchState{w: w, apply: apply, allGold: map[t3]map[string]bool{}, kinds: map[string]int{},
		buckets: map[string][]bool{}}
	for _, v := range loc.all() {
		for _, f := range v.Facts {
			k := t3{f.S, f.P, f.O}
			if b.allGold[k] == nil {
				b.allGold[k] = map[string]bool{}
			}
			b.allGold[k][f.Status] = true
		}
	}
	if b.items, err = openItems(w); err != nil {
		return nil, nil, nil, err
	}
	n := 0
	for _, p := range facts {
		if seenBefore[p.ID] {
			continue
		}
		n++
		if err := b.judge(p); err != nil {
			return nil, nil, nil, err
		}
	}
	seen := map[string]bool{}
	for _, p := range facts {
		seen[p.ID] = true
	}
	missing := missingFacts(facts, loc, batch)
	b.kinds["add"] += missing
	b.cost += weights["add"] * missing
	return b.report(n, missing), seen, b, nil
}

// missingFacts counts what the gold asserts for a batch of documents and nobody proposed.
func missingFacts(facts []PredFact, loc *LocatedSet, batch []string) int {
	have := map[t3]bool{}
	for _, p := range facts {
		if p.Status == "asserted" {
			have[t3{p.S, p.P, p.O}] = true
		}
	}
	missing := map[t3]bool{}
	for _, gid := range batch {
		for _, f := range loc.By[gid].Facts {
			if k := (t3{f.S, f.P, f.O}); f.Status == "asserted" && !have[k] {
				missing[k] = true
			}
		}
	}
	return len(missing)
}

// judge checks one new fact against the gold and, when applying, corrects it through the review API.
func (b *batchState) judge(p PredFact) error {
	key := t3{p.S, p.P, p.O}
	ok := b.allGold[key][p.Status]
	bk := bucket(p.Confidence)
	b.buckets[bk] = append(b.buckets[bk], ok)
	b.confs, b.oks = append(b.confs, p.Confidence), append(b.oks, ok)
	it, queued := b.items[p.ID]
	if ok {
		if b.apply && queued {
			_, _, err := b.w.Rv.DecideItem(b.w.Ctx, store.Str(it, "id"), "accept", reviewer, "", review.EditIn{})
			return err
		}
		return nil
	}
	_, fixable := b.allGold[key]
	if fixable {
		b.kinds["edit_status"]++
		b.cost += weights["rename"]
	} else {
		b.kinds["delete"]++
		b.cost += weights["delete"]
	}
	if !b.apply {
		return nil
	}
	return b.correct(p.ID, key, fixable, it, queued)
}

// correct edits a fact's assertion status or rejects it, through its review item when one is open.
func (b *batchState) correct(id string, key t3, fixable bool, it store.Row, queued bool) error {
	kg := review.KnowledgeGraph{K: b.w.K}
	if fixable {
		st := basic.SortedKeys(b.allGold[key])[0]
		edit := knowledge.FactEdit{AssertionStatus: st}
		if queued {
			_, _, err := b.w.Rv.DecideItem(b.w.Ctx, store.Str(it, "id"), "edit", reviewer, "other",
				review.EditIn{Fact: edit})
			return err
		}
		_, err := kg.EditFact(b.w.Ctx, id, edit, reviewer, "other")
		return err
	}
	if queued {
		_, _, err := b.w.Rv.DecideItem(b.w.Ctx, store.Str(it, "id"), "reject", reviewer, "hallucinated",
			review.EditIn{})
		return err
	}
	return kg.RejectFact(b.w.Ctx, id, reviewer, "hallucinated", "")
}

// report is the batch's figures.
func (b *batchState) report(n, missing int) M {
	edits := M{}
	for k, v := range b.kinds {
		edits[k] = v
	}
	out := M{"proposed": n, "cost": b.cost, "wec_at_100": nil, "wrong": b.kinds["delete"] + b.kinds["edit_status"],
		"missing": missing, "acceptance_rate": nil, "edits_by_type": edits}
	if n > 0 {
		acc := 0
		for _, ok := range b.oks {
			acc += basic.Bit(ok)
		}
		out["wec_at_100"] = basic.Round(100*float64(b.cost)/float64(n), 2)
		out["acceptance_rate"] = basic.Round(float64(acc)/float64(n), 4)
	}
	return out
}

// structuralFields are the fields whose change counts as churn.
var structuralFields = map[string]bool{"label": true, "parent": true, "domain": true, "range": true, "status": true,
	"merged_into": true, "kind": true}

// churn is how much of the schema before moved in the schema after.
func churn(before, after *registry.Ontology) M {
	d := registry.Diff(before, after)
	pre := map[string]bool{}
	for _, c := range before.ActiveClasses() {
		pre[c.ID] = true
	}
	for _, p := range before.ActiveProperties("") {
		pre[p.ID] = true
	}
	touched := map[string]bool{}
	for _, c := range d.Changed {
		for _, f := range c.Fields {
			if structuralFields[f.Field] && pre[c.ID] {
				touched[c.ID] = true
			}
		}
	}
	for _, c := range d.Removed {
		if pre[c.ID] {
			touched[c.ID] = true
		}
	}
	out := M{"elements_before": len(pre), "changed": len(touched), "added": len(d.Added), "churn": 0.0}
	if len(pre) > 0 {
		out["churn"] = basic.Round(float64(len(touched))/float64(len(pre)), 4)
	}
	return out
}

// lockSnap is a human-touched element's label, parent, domain and range.
type lockSnap [4]string

// snapOf is an element's lock snapshot.
func snapOf(el registry.Element) lockSnap {
	switch e := el.(type) {
	case *registry.ClassDef:
		p := "\x00"
		if e.Parent != nil {
			p = *e.Parent
		}
		return lockSnap{e.Label, p, "\x00", "\x00"}
	case *registry.PropertyDef:
		return lockSnap{e.Label, "\x00", e.Domain, e.Range}
	}
	return lockSnap{}
}

// lockedSnapshot is every accepted, locked element of an ontology.
func lockedSnapshot(o *registry.Ontology) map[string]lockSnap {
	out := map[string]lockSnap{}
	for _, c := range o.Classes {
		if c.Locked && c.Status == "accepted" {
			out[c.ID] = snapOf(c)
		}
	}
	for _, p := range o.Properties {
		if p.Locked && p.Status == "accepted" {
			out[p.ID] = snapOf(p)
		}
	}
	return out
}

// arm is one arm of the simulation in progress.
type arm struct {
	h       *Harness
	name    string
	g       *Gold
	cfg     Config
	emb     *embedCache
	omap    map[omapKey]omapVal
	w       *World
	be      extraction.Backend
	loc     *LocatedSet
	schema  M
	locked  map[string]lockSnap
	curve   []any
	agg     map[string][2]int
	later   [2][]any
	blocked int
}

// treated tells whether a human reviews in this arm.
func (a *arm) treated() bool {
	return a.name == "treated"
}

// firstBatch is the review of the live schema after the first batch, and the locked snapshot.
func (a *arm) firstBatch(stats M, csID string, ids []string) error {
	a.schema["facts_available_before_any_review"] = intOf(stats["committed"])
	if a.treated() && csID != "" {
		sr, err := reviewSchema(a.w, a.g, csID, a.omap)
		if err != nil {
			return err
		}
		maps.Copy(a.schema, sr)
		again, err := a.w.Populate(a.be, popParams(a.cfg), ids)
		if err != nil {
			return err
		}
		a.schema["facts_added_by_reextraction"] = intOf(again["committed"])
	}
	o, err := a.w.Ontology()
	if err != nil {
		return err
	}
	a.locked = lockedSnapshot(o)
	return nil
}

// intOf reads a count from a stats map.
func intOf(v any) int {
	switch x := v.(type) {
	case int:
		return x
	case int64:
		return int(x)
	case float64:
		return int(x)
	}
	return 0
}

// batches runs every batch of the arm.
func (a *arm) batches(parts [][]*gold.Document, csID string) error {
	done := &LocatedSet{By: map[string]*Located{}}
	seen := map[string]bool{}
	for i, part := range parts {
		ids := docIDs(a.loc, part)
		stats, err := a.w.Populate(a.be, popParams(a.cfg), ids)
		if err != nil {
			return err
		}
		if i == 0 {
			if err := a.firstBatch(stats, csID, ids); err != nil {
				return err
			}
		}
		for _, d := range part {
			done.Order = append(done.Order, d.ID)
			done.By[d.ID] = a.loc.By[d.ID]
		}
		rb, s, b, err := reviewBatch(a.w, a.g, done, goldIDs(part), seen, a.cfg, a.emb, a.treated())
		if err != nil {
			return err
		}
		for k := range s {
			seen[k] = true
		}
		if i > 0 {
			for j := range b.confs {
				a.later[0], a.later[1] = append(a.later[0], b.confs[j]), append(a.later[1], b.oks[j])
			}
		}
		a.addBuckets(b.buckets)
		a.blocked += intOf(stats["rule_blocked"])
		if a.treated() {
			if _, err := extraction.FitCalibratorFromReviews(a.w.Ctx, a.w.K); err != nil {
				return err
			}
		}
		rb["batch"], rb["documents"], rb["rule_blocked"] = i+1, len(part), intOf(stats["rule_blocked"])
		a.curve = append(a.curve, rb)
	}
	return nil
}

// addBuckets adds a batch's confidence buckets to the arm's.
func (a *arm) addBuckets(bs map[string][]bool) {
	for k, v := range bs {
		x := a.agg[k]
		x[0] += len(v)
		for _, ok := range v {
			x[1] += basic.Bit(ok)
		}
		a.agg[k] = x
	}
}

// summary is the arm's totals.
func (a *arm) summary() M {
	cost, n := 0, 0
	for _, c := range a.curve {
		cost += c.(M)["cost"].(int)
		n += c.(M)["proposed"].(int)
	}
	tn, tok := 0, 0
	byConf := M{}
	for _, k := range sortedKeysOf(a.agg) {
		v := a.agg[k]
		tn, tok = tn+v[0], tok+v[1]
		if v[0] > 0 {
			byConf[k] = M{"n": v[0], "accepted": basic.Round(float64(v[1])/float64(v[0]), 4)}
		}
	}
	var confs []float64
	var oks []bool
	for i := range a.later[0] {
		confs, oks = append(confs, a.later[0][i].(float64)), append(oks, a.later[1][i].(bool))
	}
	out := M{"schema_review": a.schema, "curve": a.curve, "wec_at_100": nil,
		"instance_acceptance_rate": basic.Round(float64(tok)/float64(max(1, tn)), 4),
		"acceptance_by_confidence": byConf, "repeat_errors_blocked_by_rules": a.blocked,
		"calibration_after_first_batch": metrics.ECE(confs, oks)}
	if n > 0 {
		out["wec_at_100"] = basic.Round(100*float64(cost)/float64(n), 2)
	}
	return out
}

// sortedKeysOf lists a bucket map's keys in order.
func sortedKeysOf(m map[string][2]int) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// runArm runs one arm over the batches and measures its stability on a growing corpus.
func (h *Harness) runArm(name string, g *Gold, cfg Config, omap map[omapKey]omapVal, train, evald []*gold.Document,
	parts [][]*gold.Document) (M, error) {
	w, err := h.Env.NewWorld(h.Ctx)
	if err != nil {
		return nil, err
	}
	loc, err := ingestGold(w, g, append(append([]*gold.Document{}, train...), evald...))
	if err != nil {
		return nil, err
	}
	a := &arm{h: h, name: name, g: g, cfg: cfg, emb: newEmbedCache(), omap: omap, w: w, be: h.Backend(), loc: loc,
		agg: map[string][2]int{}}
	r, err := w.Discover(a.be, extraction.DefaultParams(), docIDs(loc, train))
	if err != nil {
		return nil, err
	}
	a.schema = M{"proposed_ops": intOf(r.Stats["ops"])}
	if err := a.batches(parts, r.ChangesetID); err != nil {
		return nil, err
	}
	out := a.summary()
	st, err := a.stability()
	if err != nil {
		return nil, err
	}
	out["stability"] = st
	return out, nil
}

// factKey is a fact's subject, property, object and assertion status.
func factKey(a store.Row) [4]string {
	o := store.Str(a, "object_id")
	if o == "" {
		o = store.Str(a, "value_norm")
	}
	return [4]string{store.Str(a, "subject_id"), store.Str(a, "property_id"), o, store.Str(a, "assertion_status")}
}

// entityClasses maps active entities to their class.
func entityClasses(w *World) (map[string]string, error) {
	ents, err := w.ActiveEntities()
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, e := range ents {
		out[store.Str(e, "id")] = store.Str(e, "class_id")
	}
	return out, nil
}

// stability discovers again on everything without a human and measures what moved.
func (a *arm) stability() (M, error) {
	w := a.w
	before, err := w.Ontology()
	if err != nil {
		return nil, err
	}
	r2, err := w.Discover(a.be, extraction.DefaultParams(), docIDs(a.loc, a.allDocs()))
	if err != nil {
		return nil, err
	}
	if err := accept(w, r2, "auto"); err != nil {
		return nil, err
	}
	after, err := w.Ontology()
	if err != nil {
		return nil, err
	}
	entsBefore, err := entityClasses(w)
	if err != nil {
		return nil, err
	}
	rejected, err := w.rows(knowledge.Assertions, expr.Eq("status", "rejected"))
	if err != nil {
		return nil, err
	}
	if _, err := w.Populate(a.be, popParams(a.cfg), docIDs(a.loc, a.allDocs())); err != nil {
		return nil, err
	}
	out, err := a.moved(before, after, entsBefore, rejected)
	if err != nil {
		return nil, err
	}
	out["rediscovery_ops"] = intOf(r2.Stats["ops"])
	out["lock_override_proposals"] = intOf(r2.Stats["lock_conflicts"])
	return out, nil
}

// allDocs lists the arm's gold documents in ingest order.
func (a *arm) allDocs() []*gold.Document {
	out := make([]*gold.Document, len(a.loc.Order))
	byID := map[string]*gold.Document{}
	for _, d := range a.g.Data.Documents {
		byID[d.ID] = d
	}
	for i, id := range a.loc.Order {
		out[i] = byID[id]
	}
	return out
}

// moved measures retyping, reasserted rejections, edit durability, lock overrides and id compatibility.
func (a *arm) moved(before, after *registry.Ontology, entsBefore map[string]string, rejected []store.Row) (M,
	error) {
	w := a.w
	entsAfter, err := entityClasses(w)
	if err != nil {
		return nil, err
	}
	retyped := 0
	for k, c := range entsBefore {
		if ac, ok := entsAfter[k]; ok && ac != c {
			retyped++
		}
	}
	all, err := w.Assertions()
	if err != nil {
		return nil, err
	}
	live := map[[4]string]bool{}
	for _, x := range all {
		if s := store.Str(x, "status"); (s == "committed" || s == "pending") && store.Str(x, "origin") == "agent" {
			live[factKey(x)] = true
		}
	}
	reasserted := 0
	for _, x := range rejected {
		reasserted += basic.Bit(live[factKey(x)])
	}
	log, err := w.Reg.St.Rows(w.Ctx, registry.OpLog, store.Query{Order: []expr.Order{expr.Asc("seq")}})
	if err != nil {
		return nil, err
	}
	out := M{"schema_churn": churn(before, after), "unrequested_lock_overrides": len(registry.CheckLocks(log)),
		"edit_durability": durability(a.locked, after), "human_touched_elements": len(a.locked),
		"rejected_facts": len(rejected), "rejected_facts_reasserted": reasserted, "instance_retyping_rate": 0.0,
		"backward_compatible_ids": compatibleIDs(before, after)}
	if len(entsBefore) > 0 {
		out["instance_retyping_rate"] = basic.Round(float64(retyped)/float64(len(entsBefore)), 4)
	}
	return out, nil
}

// durability is the share of human-touched elements that kept their label, parent, domain and range.
func durability(locked map[string]lockSnap, after *registry.Ontology) any {
	if len(locked) == 0 {
		return nil
	}
	kept := 0
	for id, snap := range locked {
		if el := after.Get(id); el != nil && snapOf(el) == snap {
			kept++
		}
	}
	return basic.Round(float64(kept)/float64(len(locked)), 4)
}

// compatibleIDs is the share of the elements before that still stand, not deprecated or merged.
func compatibleIDs(before, after *registry.Ontology) any {
	var ids []string
	for _, p := range before.ActiveProperties("") {
		ids = append(ids, p.ID)
	}
	for _, c := range before.ActiveClasses() {
		ids = append(ids, c.ID)
	}
	if len(ids) == 0 {
		return nil
	}
	ok := 0
	for _, id := range ids {
		switch e := after.Get(id).(type) {
		case *registry.ClassDef:
			ok += basic.Bit(e.Status != "deprecated" && basic.Deref(e.MergedInto) == "")
		case *registry.PropertyDef:
			ok += basic.Bit(e.Status != "deprecated" && basic.Deref(e.MergedInto) == "")
		}
	}
	return basic.Round(float64(ok)/float64(len(ids)), 4)
}

// growth is the churn of an unreviewed schema on a growing corpus: half of train by date, then all of it.
func (h *Harness) growth(g *Gold, train []*gold.Document) ([]M, error) {
	w, err := h.Env.NewWorld(h.Ctx)
	if err != nil {
		return nil, err
	}
	ordered := byDate(train)
	loc, err := ingestGold(w, g, ordered)
	if err != nil {
		return nil, err
	}
	ids := docIDs(loc, ordered)
	be := h.Backend()
	var out []M
	for _, cut := range []int{len(ids) / 2, len(ids)} {
		before, err := w.Ontology()
		if err != nil {
			return nil, err
		}
		rr, err := w.Discover(be, extraction.DefaultParams(), ids[:cut])
		if err != nil {
			return nil, err
		}
		if err := accept(w, rr, "auto"); err != nil {
			return nil, err
		}
		after, err := w.Ontology()
		if err != nil {
			return nil, err
		}
		out = append(out, churn(before, after))
	}
	return out, nil
}

// byDate sorts documents by date then id.
func byDate(docs []*gold.Document) []*gold.Document {
	out := append([]*gold.Document{}, docs...)
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Date != out[j].Date {
			return out[i].Date < out[j].Date
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// ReviewSim runs the tier 5 simulation over a number of batches.
func (h *Harness) ReviewSim(g *Gold, cfg Config, nBatches int) (M, error) {
	train, evald := g.Docs("train"), g.Docs(cfg.Split)
	stream := byDate(append(append([]*gold.Document{}, train...), evald...))
	size := max(1, (len(stream)+nBatches-1)/nBatches)
	var parts [][]*gold.Document
	for i := 0; i < len(stream); i += size {
		parts = append(parts, stream[i:min(i+size, len(stream))])
	}
	omap, err := h.oracleMap(g, cfg, train)
	if err != nil {
		return nil, err
	}
	var control, treated M
	var grow []M
	if err := Parallel(
		func() (err error) {
			control, err = h.runArm("control", g, cfg, omap, train, evald, parts)
			return err
		},
		func() (err error) {
			treated, err = h.runArm("treated", g, cfg, omap, train, evald, parts)
			return err
		},
		func() (err error) {
			grow, err = h.growth(g, train)
			return err
		}); err != nil {
		return nil, err
	}
	arms := M{"control": control, "treated": treated}
	w := M{}
	for k, v := range weights {
		w[k] = v
	}
	return M{"weights": w, "batches": len(parts), "arms": arms, "headline": headline(arms, grow),
			"method": "oracle reviewer simulation over the real review API, weights are the tier 5 starting guesses"},
		nil
}

// headline is the simulation's summary figures.
func headline(arms M, grow []M) M {
	c, t := arms["control"].(M), arms["treated"].(M)
	ts, tst, cst := t["schema_review"].(M), t["stability"].(M), c["stability"].(M)
	curve := t["curve"].([]any)
	var xs, ys []float64
	wrong := 0
	for i, b := range curve {
		xs = append(xs, float64(i+1))
		y, _ := b.(M)["wec_at_100"].(float64)
		ys = append(ys, y)
		wrong += b.(M)["wrong"].(int)
	}
	repeat := 0.0
	if wrong > 0 {
		repeat = basic.Round(float64(tst["rejected_facts_reasserted"].(int))/float64(wrong), 4)
	}
	return M{"wec_at_100_no_human": c["wec_at_100"], "wec_at_100_with_review": t["wec_at_100"],
		"wec_per_10_schema_ops": ts["wec_per_10_schema_ops"], "schema_acceptance_rate": ts["acceptance_rate"],
		"instance_acceptance_rate":         t["instance_acceptance_rate"],
		"learning_curve_slope":             basic.Round(slope(xs, ys), 3),
		"ece_no_human":                     c["calibration_after_first_batch"].(M)["ece"],
		"ece_with_review":                  t["calibration_after_first_batch"].(M)["ece"],
		"repeat_error_rate":                repeat,
		"schema_churn_unreviewed":          cst["schema_churn"].(M)["churn"],
		"schema_churn_half_to_full_corpus": grow[1]["churn"],
		"schema_churn_after_review":        tst["schema_churn"].(M)["churn"],
		"edit_durability":                  tst["edit_durability"],
		"unrequested_lock_overrides":       tst["unrequested_lock_overrides"],
		"lock_override_proposals":          tst["lock_override_proposals"]}
}

// slope is the least-squares slope of ys over xs.
func slope(xs, ys []float64) float64 {
	if len(xs) == 0 {
		return 0
	}
	mx, my := 0.0, 0.0
	for i := range xs {
		mx, my = mx+xs[i], my+ys[i]
	}
	mx, my = mx/float64(len(xs)), my/float64(len(ys))
	num, den := 0.0, 0.0
	for i := range xs {
		num += (xs[i] - mx) * (ys[i] - my)
		den += (xs[i] - mx) * (xs[i] - mx)
	}
	if den == 0 {
		den = 1
	}
	return num / den
}

// StateFacts is reviewer_sim._state: every live fact once, in gold ids, by id.
func StateFacts(w *World, g *Gold, loc *LocatedSet, cfg Config) (map[string]PredFact, error) {
	fs, err := stateFacts(w, g, loc, cfg, newEmbedCache())
	if err != nil {
		return nil, err
	}
	out := map[string]PredFact{}
	for _, f := range fs {
		out[f.ID] = f
	}
	return out, nil
}

// The oracle's schema review (reviewer_sim._oracle_map and review_schema): which gold element each proposed label
// stands for, taken from a scratch end-to-end run, and every op of a proposed change set decided the way a
// reviewer holding the gold ontology would, with what the proposal missed added by hand.

// reviewer is the oracle's name.
const reviewer = "oracle"

// weights are the tier 5 cost of each kind of correction.
var weights = review.CorrectionCost

// omapKey is a kind and a normalised label.
type omapKey struct{ kind, label string }

// omapVal is the gold element and whether it matched backwards.
type omapVal struct {
	gold string
	inv  bool
}

// oracleMap aligns a scratch run on documents and keys the alignment by label.
func (h *Harness) oracleMap(g *Gold, cfg Config, docs []*gold.Document) (map[omapKey]omapVal, error) {
	w, err := h.Env.NewWorld(h.Ctx)
	if err != nil {
		return nil, err
	}
	loc, err := ingestGold(w, g, docs)
	if err != nil {
		return nil, err
	}
	ids := docIDs(loc, docs)
	be := h.Backend()
	r, err := w.Discover(be, extraction.DefaultParams(), ids)
	if err != nil {
		return nil, err
	}
	if err := accept(w, r, "scratch"); err != nil {
		return nil, err
	}
	if _, err := w.Populate(be, extraction.DefaultPopParams(), ids); err != nil {
		return nil, err
	}
	o, err := w.Ontology()
	if err != nil {
		return nil, err
	}
	ls, err := buildAlignment(w, o, g, loc, cfg, newEmbedCache())
	if err != nil {
		return nil, err
	}
	out := map[omapKey]omapVal{}
	for _, kind := range []string{"class", "relation", "attribute"} {
		for _, pid := range ls.al.order[kind] {
			m := ls.al.Pairs[kind][pid]
			if l, ok := labelOf(o, pid); ok {
				out[omapKey{kind, textutil.NormLabel(l)}] = omapVal{m.Gold, m.Inverse}
			}
		}
	}
	return out, nil
}

// labelOf is an element's label.
func labelOf(o *registry.Ontology, id string) (string, bool) {
	if c, ok := o.Classes[id]; ok {
		return c.Label, true
	}
	if p, ok := o.Properties[id]; ok {
		return p.Label, true
	}
	return "", false
}

// kindOf is class, relation or attribute.
func kindOf(o *registry.Ontology, id string) string {
	if _, ok := o.Classes[id]; ok {
		return "class"
	}
	if p, ok := o.Properties[id]; ok && p.Kind == "object" {
		return "relation"
	}
	return "attribute"
}

// schemaReview is the state of one oracle review of a change set.
type schemaReview struct {
	g          *Gold
	omap       map[omapKey]omapVal
	preview    *registry.Ontology
	predOf     map[string]string
	goldLabels map[string]map[string]string
	gdis       map[[2]string]bool
	kept       map[string]map[string]string
	cost       int
	opsCost    map[string]int
	costOrder  []string
	buckets    map[string][]bool
}

// goldOf is the gold element a preview element stands for.
func (s *schemaReview) goldOf(x string) (string, bool) {
	l, ok := labelOf(s.preview, x)
	if !ok {
		return "", false
	}
	v, ok := s.omap[omapKey{kindOf(s.preview, x), textutil.NormLabel(l)}]
	return v.gold, ok && v.inv
}

// goldID is goldOf without the orientation.
func (s *schemaReview) goldID(x any) string {
	str, _ := x.(string)
	g, _ := s.goldOf(str)
	return g
}

// charge adds the cost of a kind of correction.
func (s *schemaReview) charge(k string) {
	if _, ok := s.opsCost[k]; !ok {
		s.costOrder = append(s.costOrder, k)
	}
	s.opsCost[k]++
	s.cost += weights[k]
}

// reviewSchema decides every op of a proposed change set and adds what it missed.
func reviewSchema(w *World, g *Gold, csID string, omap map[omapKey]omapVal) (M, error) {
	rows, err := w.Reg.St.Rows(w.Ctx, registry.ChangeOps, store.Query{Where: expr.Eq("changeset_id", csID),
		Order: []expr.Order{expr.Asc("idx")}})
	if err != nil {
		return nil, err
	}
	o, err := w.Ontology()
	if err != nil {
		return nil, err
	}
	s := &schemaReview{g: g, omap: omap, preview: o.Copy(), predOf: map[string]string{}, gdis: map[[2]string]bool{},
		kept: map[string]map[string]string{"class": {}, "relation": {}, "attribute": {}}, opsCost: map[string]int{},
		buckets: map[string][]bool{}}
	for _, r := range rows {
		_, _ = s.preview.Apply(store.Map(r, "op"), "seed")
	}
	s.prepare()
	var decisions []review.OpDecision
	for _, r := range rows {
		d, kinds := s.decide(r)
		decisions = append(decisions, d)
		for _, k := range kinds {
			s.charge(k)
		}
		s.buckets[bucket(store.Float(r, "confidence"))] = append(s.buckets[bucket(store.Float(r, "confidence"))],
			len(kinds) == 0 && d.Action == "accept")
	}
	res, err := w.Rv.DecideChangeset(w.Ctx, w.Reg, csID, decisions, reviewer, false)
	if err != nil {
		return nil, err
	}
	addFailed, err := s.addMissing(w)
	if err != nil {
		return nil, err
	}
	return s.result(w, len(rows), len(res.Failed)+addFailed)
}

// prepare indexes the preview and the gold labels.
func (s *schemaReview) prepare() {
	for _, c := range s.preview.ClassList() {
		if gid := s.goldID(c.ID); gid != "" {
			if _, ok := s.predOf[gid]; !ok {
				s.predOf[gid] = c.ID
			}
		}
	}
	s.goldLabels = map[string]map[string]string{"class": {}, "relation": {}, "attribute": {}}
	for _, c := range s.g.Data.Ontology.Classes {
		for _, x := range append([]string{c.Label}, c.Aliases...) {
			s.goldLabels["class"][textutil.NormLabel(x)] = c.ID
		}
	}
	for _, r := range s.g.Data.Ontology.Relations {
		for _, x := range append([]string{r.Label}, r.Aliases...) {
			s.goldLabels["relation"][textutil.NormLabel(strings.TrimLeft(x, "~"))] = r.ID
		}
	}
	for _, a := range s.g.Data.Ontology.Attributes {
		for _, x := range append([]string{a.Label}, a.Aliases...) {
			s.goldLabels["attribute"][textutil.NormLabel(x)] = a.ID
		}
	}
	for _, x := range s.g.Data.Ontology.Disjoint {
		s.gdis[pairOf(x[0], x[1])] = true
	}
}

// pairOf is an unordered pair.
func pairOf(a, b string) [2]string {
	if b < a {
		a, b = b, a
	}
	return [2]string{a, b}
}

// bucket is a confidence band.
func bucket(c float64) string {
	switch {
	case c < 0.5:
		return "<0.5"
	case c < 0.75:
		return "0.5-0.75"
	case c < 0.9:
		return "0.75-0.9"
	}
	return ">=0.9"
}

// decide decides one op and names the corrections it costs.
func (s *schemaReview) decide(r store.Row) (review.OpDecision, []string) {
	op := store.Map(r, "op")
	id := store.Str(r, "id")
	switch registry.Kind(op) {
	case "add_class":
		return s.addClass(id, op)
	case "set_parent":
		return s.setParent(id, op)
	case "add_property":
		return s.addProperty(id, op)
	case "add_alias":
		return s.addAlias(id, op)
	case "set_key", "set_disjoint":
		if !s.holds(op) {
			return reject(id, "other"), []string{"delete"}
		}
	}
	return review.OpDecision{OpID: id, Action: "accept"}, nil
}

// holds tells whether the gold ontology has the key or the disjoint pair that an op states.
func (s *schemaReview) holds(op registry.Op) bool {
	if registry.Kind(op) == "set_disjoint" {
		a, b := s.goldID(op["a"]), s.goldID(op["b"])
		return a != "" && b != "" && s.gdis[pairOf(a, b)]
	}
	class, a := s.goldID(op["target"]), s.g.Attributes[s.goldID(op["property"])]
	return class != "" && a != nil && a.Key && s.g.IsA(class, a.Domain)
}

// reject is a rejection with a reason.
func reject(id, reason string) review.OpDecision {
	return review.OpDecision{OpID: id, Action: "reject", Reason: reason}
}

// setParent decides a proposed parent.
func (s *schemaReview) setParent(id string, op map[string]any) (review.OpDecision, []string) {
	gid := s.goldID(op["target"])
	want := s.g.Parent[gid]
	if gid == "" {
		return reject(id, "not_relevant"), nil
	}
	if s.goldID(op["parent"]) == want {
		return review.OpDecision{OpID: id, Action: "accept"}, nil
	}
	if p, ok := s.predOf[want]; ok {
		return review.OpDecision{OpID: id, Action: "edit", Op: M{"parent": p}}, []string{"move"}
	}
	return reject(id, "wrong_type"), []string{"move"}
}

// addClass decides a proposed class.
func (s *schemaReview) addClass(id string, op map[string]any) (review.OpDecision, []string) {
	v, ok := s.omap[omapKey{"class", textutil.NormLabel(strOf(op, "label"))}]
	if prev, dup := s.kept["class"][v.gold]; !ok || dup {
		d := review.OpDecision{OpID: id, Action: "reject", Reason: "not_relevant"}
		if ok {
			d.Reason, d.MergeInto = "duplicate", prev
		}
		return d, []string{"delete"}
	}
	s.kept["class"][v.gold] = strOf(op, "id")
	edit := M{}
	var kinds []string
	if textutil.NormLabel(strOf(op, "label")) != textutil.NormLabel(s.g.Classes[v.gold].Label) {
		edit["label"] = s.g.Classes[v.gold].Label
		kinds = append(kinds, "rename")
	}
	if p := strOf(op, "parent"); p != "" {
		want := s.g.Parent[v.gold]
		if s.goldID(p) != want {
			if pp, ok := s.predOf[want]; ok && want != "" {
				edit["parent"] = pp
			} else {
				edit["parent"] = nil
			}
			kinds = append(kinds, "move")
		}
	}
	if len(edit) > 0 {
		return review.OpDecision{OpID: id, Action: "edit", Op: edit}, kinds
	}
	return review.OpDecision{OpID: id, Action: "accept"}, nil
}

// addProperty decides a proposed property.
func (s *schemaReview) addProperty(id string, op map[string]any) (review.OpDecision, []string) {
	kind := "attribute"
	if strOf(op, "kind") == "object" {
		kind = "relation"
	}
	v, ok := s.omap[omapKey{kind, textutil.NormLabel(strOf(op, "label"))}]
	if _, dup := s.kept[kind][v.gold]; !ok || dup {
		reason := "not_relevant"
		if ok {
			reason = "duplicate"
		}
		return review.OpDecision{OpID: id, Action: "reject", Reason: reason}, []string{"delete"}
	}
	s.kept[kind][v.gold] = strOf(op, "id")
	edit := M{}
	var kinds []string
	var label string
	var aliases []string
	if kind == "relation" {
		label, aliases = s.g.Relations[v.gold].Label, s.g.Relations[v.gold].Aliases
	} else {
		label, aliases = s.g.Attributes[v.gold].Label, s.g.Attributes[v.gold].Aliases
	}
	nl := textutil.NormLabel(strOf(op, "label"))
	if !v.inv && nl != textutil.NormLabel(label) && !normIn(aliases, nl) {
		edit["label"] = label
		kinds = append(kinds, "rename")
	}
	if kind == "relation" {
		kinds = append(kinds, s.relationEdits(op, v, edit)...)
	} else {
		kinds = append(kinds, s.attributeEdits(op, v, edit)...)
	}
	if len(edit) > 0 {
		return review.OpDecision{OpID: id, Action: "edit", Op: edit}, kinds
	}
	return review.OpDecision{OpID: id, Action: "accept"}, kinds
}

// normIn tells whether a normalised label is among aliases.
func normIn(aliases []string, nl string) bool {
	for _, a := range aliases {
		if textutil.NormLabel(a) == nl {
			return true
		}
	}
	return false
}

// relationEdits corrects a relation's domain, range and cardinality.
func (s *schemaReview) relationEdits(op map[string]any, v omapVal, edit M) []string {
	spec := s.g.Relations[v.gold]
	wantD, wantR := spec.Domain, spec.Range
	if v.inv {
		wantD, wantR = spec.Range, spec.Domain
	}
	var kinds []string
	if s.goldID(op["domain"]) != wantD || s.goldID(op["range"]) != wantR {
		pd, okD := s.predOf[wantD]
		pr, okR := s.predOf[wantR]
		if okD && okR {
			edit["domain"], edit["range"] = pd, pr
		}
		kinds = append(kinds, "redomain")
	}
	want := spec.Cardinality
	if v.inv {
		want = "many"
	}
	card := strOf(op, "cardinality")
	if _, ok := op["cardinality"]; !ok {
		card = "many"
	}
	if card != want {
		edit["cardinality"] = want
		kinds = append(kinds, "edit_definition")
	}
	return kinds
}

// attributeEdits corrects an attribute's domain and datatype.
func (s *schemaReview) attributeEdits(op map[string]any, v omapVal, edit M) []string {
	spec := s.g.Attributes[v.gold]
	var kinds []string
	if s.goldID(op["domain"]) != spec.Domain {
		if p, ok := s.predOf[spec.Domain]; ok {
			edit["domain"] = p
		}
		kinds = append(kinds, "redomain")
	}
	rng := strOf(op, "range")
	if (!isStrEnum(rng) || !isStrEnum(spec.Datatype)) && rng != spec.Datatype {
		edit["range"] = spec.Datatype
		kinds = append(kinds, "retype")
	}
	return kinds
}

// addAlias decides a proposed alias.
func (s *schemaReview) addAlias(id string, op map[string]any) (review.OpDecision, []string) {
	t := strOf(op, "target")
	gid := s.goldID(t)
	other := ""
	if _, ok := labelOf(s.preview, t); ok {
		other = s.goldLabels[kindOf(s.preview, t)][textutil.NormLabel(strings.TrimLeft(strOf(op, "alias"), "~"))]
	}
	switch {
	case gid == "":
		return review.OpDecision{OpID: id, Action: "reject", Reason: "not_relevant"}, nil
	case other != "" && other != gid:
		return review.OpDecision{OpID: id, Action: "reject", Reason: "wrong_type"}, []string{"delete"}
	}
	return review.OpDecision{OpID: id, Action: "accept"}, nil
}

// strOf reads a string field.
func strOf(m map[string]any, k string) string {
	s, _ := m[k].(string)
	return s
}

// addMissing adds by hand the gold elements the reviewed schema still lacks, and returns how many failed.
func (s *schemaReview) addMissing(w *World) (int, error) {
	o, err := w.Ontology()
	if err != nil {
		return 0, err
	}
	have := map[string]map[string]string{"class": {}, "relation": {}, "attribute": {}}
	var els []string
	for _, c := range o.ActiveClasses() {
		els = append(els, c.ID)
	}
	for _, p := range o.ActiveProperties("") {
		els = append(els, p.ID)
	}
	for _, id := range els {
		k := kindOf(o, id)
		l, _ := labelOf(o, id)
		gid := s.goldLabels[k][textutil.NormLabel(l)]
		if gid == "" {
			gid = s.omap[omapKey{k, textutil.NormLabel(l)}].gold
		}
		if _, ok := have[k][gid]; gid != "" && !ok {
			have[k][gid] = id
		}
	}
	adds := s.missingOps(o, have)
	if len(adds) == 0 {
		return 0, nil
	}
	res, err := w.Rv.HumanOps(w.Ctx, adds, reviewer, "missing elements added in review")
	if err != nil {
		return 0, err
	}
	return len(res.Failed), nil
}

// missingOps are the ops that add or re-parent what is missing.
func (s *schemaReview) missingOps(o *registry.Ontology, have map[string]map[string]string) []registry.Op {
	var adds []registry.Op
	for _, cid := range goldOrderByDepth(s.g) {
		c := s.g.Classes[cid]
		par := c.ParentID()
		if _, ok := have["class"][cid]; !ok {
			have["class"][cid] = "cls_h_" + strings.ToLower(cid)
			var p any
			if hp, ok := have["class"][par]; ok && par != "" {
				p = hp
			}
			adds = append(adds, registry.Op{"op": "add_class", "id": have["class"][cid], "label": c.Label,
				"definition": c.Definition, "parent": p})
			s.charge("add")
		} else if par != "" && basic.Deref(o.Classes[have["class"][cid]].Parent) != have["class"][par] {
			adds = append(adds, registry.Op{"op": "set_parent", "target": have["class"][cid],
				"parent": have["class"][par]})
			s.charge("move")
		}
	}
	for _, r := range s.g.Data.Ontology.Relations {
		if _, ok := have["relation"][r.ID]; !ok {
			adds = append(adds, registry.Op{"op": "add_property", "id": "prp_h_" + strings.ToLower(r.ID),
				"kind": "object", "label": r.Label, "definition": r.Definition, "domain": have["class"][r.Domain],
				"range": have["class"][r.Range], "cardinality": r.Cardinality, "aliases": basic.Anys(r.Aliases)})
			s.charge("add")
		}
	}
	for _, a := range s.g.Data.Ontology.Attributes {
		if _, ok := have["attribute"][a.ID]; !ok {
			adds = append(adds, registry.Op{"op": "add_property", "id": "prp_h_" + strings.ToLower(a.ID),
				"kind": "data", "label": a.Label, "definition": a.Definition, "domain": have["class"][a.Domain],
				"range": a.Datatype, "cardinality": "one", "aliases": basic.Anys(a.Aliases),
				"enum_values": basic.Anys(a.EnumValues)})
			s.charge("add")
		}
	}
	return adds
}

// goldOrderByDepth lists the gold classes by depth, ties in gold order.
func goldOrderByDepth(g *Gold) []string {
	ids := classIDs(g)
	sort.SliceStable(ids, func(i, j int) bool { return g.classDepth(ids[i]) < g.classDepth(ids[j]) })
	return ids
}

// result is the schema review's report.
func (s *schemaReview) result(w *World, n, failed int) (M, error) {
	o, err := w.Ontology()
	if err != nil {
		return nil, err
	}
	unchanged := 0
	byConf := M{}
	keys := make([]string, 0, len(s.buckets))
	for k := range s.buckets {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		ok := 0
		for _, x := range s.buckets[k] {
			ok += basic.Bit(x)
		}
		unchanged += ok
		byConf[k] = M{"n": len(s.buckets[k]), "accepted": ratio(ok, len(s.buckets[k]))}
	}
	edits := M{}
	for _, k := range s.costOrder {
		edits[k] = s.opsCost[k]
	}
	out := M{"proposed_ops": n, "cost": s.cost, "wec_per_10_schema_ops": nil, "acceptance_rate": ratio(unchanged, n),
		"edits_by_type": edits, "acceptance_by_confidence": byConf, "failed_ops": failed, "version": o.VersionString()}
	if n > 0 {
		out["wec_per_10_schema_ops"] = basic.Round(10*float64(s.cost)/float64(n), 2)
	}
	return out, nil
}

// Tier 1, the schema (harness.schema_metrics): strict, fuzzy and continuous F1 per kind, typed F1 for
// properties, the taxonomy metrics and the structure of the predicted schema.

// M is a JSON object.
type M = map[string]any

// classMap is the class alignment as predicted id to gold id.
func classMap(al *Alignment) map[string]string {
	out := map[string]string{}
	for p, m := range al.Pairs["class"] {
		out[p] = m.Gold
	}
	return out
}

// schemaMetrics scores the predicted schema against the gold one.
func schemaMetrics(o *registry.Ontology, g *Gold, ls *linkState, emb *embedCache) M {
	out := M{}
	cm := classMap(ls.al)
	for _, kind := range []string{"class", "relation", "attribute"} {
		out[kind] = kindMetrics(kind, ls, cm)
	}
	pp := metrics.Parents{}
	for _, c := range o.ActiveClasses() {
		pp[c.ID] = basic.Deref(c.Parent)
	}
	tax := metrics.TaxonomicF1(pp, g.Parent, cm)
	recall, _ := out["class"].(M)["fuzzy"].(M)["r"].(float64)
	ps, gs := metrics.Shape(pp), metrics.Shape(g.Parent)
	t := M{"tp": tax["tp"], "tr": tax["tr"], "tf": tax["tf"],
		"tf_prime":       basic.Round(metrics.HMean(tax["tf"].(float64), recall), 4),
		"edge":           metrics.EdgeF1(pp, g.Parent, cm),
		"motif_distance": metrics.MotifDistance(pp, g.Parent), "pred_shape": ps, "gold_shape": gs}
	t["depth_error"] = basic.Round(math.Abs(ps["mean_depth"].(float64)-gs["mean_depth"].(float64)), 3)
	t["branching_error"] = basic.Round(math.Abs(ps["mean_branching"].(float64)-gs["mean_branching"].(float64)), 3)
	out["taxonomy"] = t
	out["structure"] = structure(o, ls, cm, emb)
	return out
}

// kindMetrics scores one kind of element.
func kindMetrics(kind string, ls *linkState, cm map[string]string) M {
	pred, gl := ls.el["pred_"+kind], ls.el["gold_"+kind]
	fuzzy := ls.al.Pairs[kind]
	strict := strictMatch(pred, gl)
	np, ng := float64(len(pred)), float64(len(gl))
	cont := 0.0
	for _, p := range ls.al.order[kind] {
		cont += fuzzy[p].Sim
	}
	out := M{"strict": metrics.PRF(float64(len(strict)), np, ng), "fuzzy": metrics.PRF(float64(len(fuzzy)), np, ng),
		"continuous": metrics.PRF(basic.Round(cont, 4), np, ng)}
	gby := map[string]*Element{}
	for _, x := range gl {
		gby[x.ID] = x
	}
	if kind != "class" {
		typed, inv := typedMatches(kind, pred, fuzzy, gby, cm)
		out["typed"] = metrics.PRF(float64(typed), np, ng)
		out["inverse_matched"] = inv
	}
	ok := 0
	for _, p := range pred {
		if m, has := fuzzy[p.ID]; has && textutil.NormLabel(p.Label) == textutil.NormLabel(gby[m.Gold].Label) {
			ok++
		}
	}
	out["label_exact_on_matched"] = nil
	if len(fuzzy) > 0 {
		out["label_exact_on_matched"] = basic.Round(float64(ok)/float64(len(fuzzy)), 4)
	}
	return out
}

// typedMatches counts matched properties whose domain and range also align, and the inverse matches.
func typedMatches(kind string, pred []*Element, fuzzy map[string]Match, gby map[string]*Element,
	cm map[string]string) (int, int) {
	typed, inv := 0, 0
	for _, p := range pred {
		m, ok := fuzzy[p.ID]
		if !ok {
			continue
		}
		dom, rng := p.Domain, p.Range
		if m.Inverse {
			dom, rng = p.Range, p.Domain
		}
		gx := gby[m.Gold]
		okDom := cm[dom] == gx.Domain && cmHas(cm, dom)
		okRng := p.Range == gx.Range || (isStrEnum(p.Range) && isStrEnum(gx.Range))
		if kind == "relation" {
			okRng = cm[rng] == gx.Range && cmHas(cm, rng)
		}
		if okDom && okRng {
			typed++
		}
	}
	for _, m := range fuzzy {
		if m.Inverse {
			inv++
		}
	}
	return typed, inv
}

// cmHas tells whether a class is aligned. One that is not equals no gold class.
func cmHas(cm map[string]string, id string) bool {
	_, ok := cm[id]
	return ok
}

// isStrEnum tells string or enum.
func isStrEnum(s string) bool {
	return s == "string" || s == "enum"
}

// synonymHits counts the gold aliases of matched classes that the predicted class also has.
func synonymHits(pcs, gcs []*Element, cm map[string]string) (int, int) {
	gal := map[string]map[string]bool{}
	for _, x := range gcs {
		gal[x.ID] = map[string]bool{}
		for _, al := range x.Aliases {
			gal[x.ID][textutil.NormLabel(al)] = true
		}
	}
	hit, all := 0, 0
	for _, p := range pcs {
		gid, ok := cm[p.ID]
		if !ok {
			continue
		}
		have := map[string]bool{textutil.NormLabel(p.Label): true}
		for _, a := range p.Aliases {
			have[textutil.NormLabel(a)] = true
		}
		all += len(gal[gid])
		for a := range gal[gid] {
			if have[a] {
				hit++
			}
		}
	}
	return hit, all
}

// orphansOf counts the classes without a parent, a child or an instance.
func orphansOf(o *registry.Ontology, pcs []*Element) int {
	kids := map[string]bool{}
	for _, c := range o.ActiveClasses() {
		if c.Parent != nil && *c.Parent != "" {
			kids[*c.Parent] = true
		}
	}
	orphans := 0
	for _, c := range pcs {
		if c.Parent == "" && !kids[c.ID] && len(c.Ext) == 0 {
			orphans++
		}
	}
	return orphans
}

// structure is the orphan rate, redundant pairs, synonym recall and undefined properties.
func structure(o *registry.Ontology, ls *linkState, cm map[string]string, emb *embedCache) M {
	pcs := ls.el["pred_class"]
	orphans := orphansOf(o, pcs)
	red := 0
	for i, a := range pcs {
		for _, b := range pcs[i+1:] {
			if textutil.Cosine(emb.embed(a.Label), emb.embed(b.Label)) >= 0.9 {
				red++
			}
		}
	}
	hit, all := synonymHits(pcs, ls.el["gold_class"], cm)
	noDef := 0
	for _, p := range o.ActiveProperties("") {
		if p.Definition == "" {
			noDef++
		}
	}
	out := M{"orphan_rate": 0.0, "redundant_pairs": red, "multi_parent_rate": 0.0, "synonym_recall": nil,
		"properties_without_definition": noDef}
	if len(pcs) > 0 {
		out["orphan_rate"] = basic.Round(float64(orphans)/float64(len(pcs)), 4)
	}
	if all > 0 {
		out["synonym_recall"] = basic.Round(float64(hit)/float64(all), 4)
	}
	return out
}

// Tiers 2 and 4 (harness._pred_triples and instance_metrics): predicted facts per document mapped into gold ids,
// triple F1 per document with bootstrap intervals, attribute values, assertion status, grounding and
// hallucination, mentions and entity resolution, entity linking, conformance and confidence.

// PredFact is a predicted fact cited in one document, in gold ids where the alignment allows.
type PredFact struct {
	ID, S, P, O, Kind, Status, State, Label string
	Confidence                              float64
	Violations                              []any
	Start, End                              int
	Quote                                   string
}

// predTriples maps the live facts into gold ids, one record per evidence span, by stored document.
func predTriples(w *World, o *registry.Ontology, al *Alignment, link map[string]string) (map[string][]PredFact,
	error) {
	out, _, err := predTriplesOrdered(w, o, al, link)
	return out, err
}

// predTriplesOrdered is predTriples with the documents in the order they were first cited.
func predTriplesOrdered(w *World, o *registry.Ontology, al *Alignment, link map[string]string) (
	map[string][]PredFact, []string, error) {
	ev, err := w.K.Store().Rows(w.Ctx, knowledge.Evidence, store.Query{Where: expr.Eq("target_kind", "assertion")})
	if err != nil {
		return nil, nil, err
	}
	sort.SliceStable(ev, func(i, j int) bool { return store.Str(ev[i], "id") < store.Str(ev[j], "id") })
	evBy := map[string][]store.Row{}
	for _, e := range ev {
		evBy[store.Str(e, "target_id")] = append(evBy[store.Str(e, "target_id")], e)
	}
	live, err := w.liveAssertions()
	if err != nil {
		return nil, nil, err
	}
	out := map[string][]PredFact{}
	var order []string
	for _, a := range live {
		rec := predRecord(a, o, al, link)
		for _, e := range evBy[rec.ID] {
			r := rec
			r.Start, r.End, r.Quote = int(store.Int(e, "start")), int(store.Int(e, "end")), store.Str(e, "quote")
			d := store.Str(e, "doc_id")
			if _, ok := out[d]; !ok {
				order = append(order, d)
			}
			out[d] = append(out[d], r)
		}
	}
	return out, order, nil
}

// predRecord is one live fact in gold ids.
func predRecord(a store.Row, o *registry.Ontology, al *Alignment, link map[string]string) PredFact {
	pid := o.Resolve(store.Str(a, "property_id"))
	if pid == "" {
		pid = store.Str(a, "property_id")
	}
	prop := o.Properties[pid]
	kind, akind := "attr", "attribute"
	if store.Str(a, "object_id") != "" {
		kind, akind = "rel", "relation"
	}
	label := pid
	if prop != nil {
		label = prop.Label
	}
	gp, ok := al.GoldOf(akind, pid)
	if !ok {
		gp = "?" + label
	}
	s := orQ(link, store.Str(a, "subject_id"))
	ob := store.Str(a, "value_norm")
	if kind == "rel" {
		ob = orQ(link, store.Str(a, "object_id"))
		if al.Inverse(pid) {
			s, ob = ob, s
		}
	}
	return PredFact{ID: store.Str(a, "id"), S: s, P: gp, O: ob, Kind: kind, Status: store.Str(a, "assertion_status"),
		State: store.Str(a, "status"), Confidence: store.Float(a, "confidence"),
		Violations: store.List(store.Map(a, "features"), "violations"), Label: label}
}

// orQ is the gold entity linked to a predicted one, else "?" and its id.
func orQ(link map[string]string, id string) string {
	if g, ok := link[id]; ok {
		return g
	}
	return "?" + id
}

// t3 is a triple.
type t3 = [3]string

// t4 is a triple with its status.
type t4 = [4]string

// docRow is one evaluated document's triple counts.
type docRow struct {
	Doc, SourceType string
	Counts          map[string]metrics.Counts
}

// confRow is a fact's confidence, whether it is correct, and its state.
type confRow struct {
	c     float64
	ok    bool
	state string
}

// tier2 accumulates instance metrics over the evaluated documents.
type tier2 struct {
	g                         *Gold
	allGold                   map[t4]bool
	perDoc                    []docRow
	fp, fn                    []any
	statusHit, statusAll      int
	falseAssert, nonasserted  int
	attrExact, attrTol, attrN int
	provOK, provAll           int
	halluc                    map[string]int
	hallucOrder               []string
	unjudged                  map[string]bool
	conf                      []confRow
}

// instanceMetrics scores the predicted facts, mentions and entities of the evaluated documents.
func instanceMetrics(w *World, o *registry.Ontology, g *Gold, ls *linkState, loc *LocatedSet, evalDocs []string,
	cfg Config, knownBefore map[string]bool, linkBefore map[string]string) (M, error) {
	byDoc, err := predTriples(w, o, ls.al, ls.link)
	if err != nil {
		return nil, err
	}
	t := &tier2{g: g, allGold: map[t4]bool{}, halluc: map[string]int{}, unjudged: map[string]bool{},
		fp: []any{}, fn: []any{}}
	for _, v := range loc.all() {
		for _, f := range v.Facts {
			t.allGold[t4{f.S, f.P, f.O, f.Status}] = true
		}
	}
	for _, gid := range evalDocs {
		t.doc(loc.By[gid], byDoc[loc.By[gid].DocID])
	}
	out := t.summary(cfg)
	if err := mentionMetrics(w, o, g, ls, loc, evalDocs, out, knownBefore, linkBefore); err != nil {
		return nil, err
	}
	live, err := w.liveAssertions()
	if err != nil {
		return nil, err
	}
	conf := M{"relation_level": nil, "typed": nil}
	if len(live) > 0 {
		clean := 0
		for _, a := range live {
			if len(store.List(store.Map(a, "features"), "violations")) == 0 {
				clean++
			}
		}
		conf = M{"relation_level": 1.0, "typed": basic.Round(float64(clean)/float64(len(live)), 4)}
	}
	out["conformance"] = conf
	out["grounding"] = t.grounding()
	out["confidence"] = t.confidence(cfg.CommitThreshold)
	pd := make([]any, len(t.perDoc))
	for i, r := range t.perDoc {
		pd[i] = M{"doc": r.Doc, "source_type": r.SourceType, "rel": r.Counts["rel"], "attr": r.Counts["attr"],
			"all": r.Counts["all"]}
	}
	out["per_doc"] = pd
	out["errors"] = M{"false_positive": head(t.fp, 30), "false_negative": head(t.fn, 30)}
	return out, nil
}

// head is the first n items.
func head(xs []any, n int) []any {
	if len(xs) > n {
		return xs[:n]
	}
	return xs
}

// sortedTriples lists a set of triples in order.
func sortedTriples(s map[t3]bool) []t3 {
	out := make([]t3, 0, len(s))
	for k := range s {
		out = append(out, k)
	}
	sort.Slice(out, func(i, j int) bool {
		for k := range 3 {
			if out[i][k] != out[j][k] {
				return out[i][k] < out[j][k]
			}
		}
		return false
	})
	return out
}

// doc scores one document.
func (t *tier2) doc(v *Located, preds []PredFact) {
	gset, pset := map[t3]bool{}, map[t3]bool{}
	for _, f := range v.Facts {
		if f.Status == "asserted" {
			gset[t3{f.S, f.P, f.O}] = true
		}
	}
	for _, p := range preds {
		if p.Status == "asserted" {
			pset[t3{p.S, p.P, p.O}] = true
		}
	}
	counts := map[string]metrics.Counts{}
	for _, kind := range []string{"rel", "attr", "all"} {
		counts[kind] = t.countsOf(kind, gset, preds)
	}
	t.perDoc = append(t.perDoc, docRow{Doc: v.GoldID, SourceType: v.SourceType, Counts: counts})
	t.errorsOf(v, preds, gset, pset)
	t.attributes(v, preds)
	t.status(v, preds)
	t.grounded(v, preds)
}

// countsOf compares the asserted facts of one kind, rel or attr, or of all kinds.
func (t *tier2) countsOf(kind string, gset map[t3]bool, preds []PredFact) metrics.Counts {
	gk, pk := map[t3]bool{}, map[t3]bool{}
	for x := range gset {
		if _, isRel := t.g.Relations[x[1]]; kind == "all" || isRel == (kind == "rel") {
			gk[x] = true
		}
	}
	for _, p := range preds {
		if p.Status == "asserted" && (kind == "all" || p.Kind == kind) {
			pk[t3{p.S, p.P, p.O}] = true
		}
	}
	inter := 0
	for x := range gk {
		inter += basic.Bit(pk[x])
	}
	return metrics.Counts{float64(inter), float64(len(pk)), float64(len(gk))}
}

// errorsOf samples three false positives and negatives.
func (t *tier2) errorsOf(v *Located, preds []PredFact, gset, pset map[t3]bool) {
	onlyP, onlyG := map[t3]bool{}, map[t3]bool{}
	for x := range pset {
		if !gset[x] {
			onlyP[x] = true
		}
	}
	for x := range gset {
		if !pset[x] {
			onlyG[x] = true
		}
	}
	for i, x := range sortedTriples(onlyP) {
		if i == 3 {
			break
		}
		q := ""
		for _, p := range preds {
			if (t3{p.S, p.P, p.O}) == x {
				q = p.Quote
				break
			}
		}
		t.fp = append(t.fp, M{"doc": v.GoldID, "triple": []any{x[0], x[1], x[2]}, "quote": q})
	}
	for i, x := range sortedTriples(onlyG) {
		if i == 3 {
			break
		}
		t.fn = append(t.fn, M{"doc": v.GoldID, "triple": []any{x[0], x[1], x[2]}})
	}
}

// attributes counts exact and tolerant value matches.
func (t *tier2) attributes(v *Located, preds []PredFact) {
	for _, f := range v.Facts {
		if f.Status != "asserted" || f.Kind != "attr" {
			continue
		}
		t.attrN++
		exact, tol := false, false
		for _, p := range preds {
			if p.Kind == "attr" && p.Status == "asserted" && p.S == f.S && p.P == f.P {
				exact = exact || p.O == f.O
				tol = tol || knowledge.TolerantEqual(p.O, f.O, t.g.Attributes[f.P].Datatype)
			}
		}
		t.attrExact += basic.Bit(exact)
		t.attrTol += basic.Bit(tol)
	}
}

// status checks assertion statuses.
func (t *tier2) status(v *Located, preds []PredFact) {
	ps := map[t3]map[string]bool{}
	for _, p := range preds {
		k := t3{p.S, p.P, p.O}
		if ps[k] == nil {
			ps[k] = map[string]bool{}
		}
		ps[k][p.Status] = true
	}
	for _, f := range v.Facts {
		st := ps[t3{f.S, f.P, f.O}]
		if len(st) > 0 {
			t.statusAll++
			t.statusHit += basic.Bit(st[f.Status])
		}
		if f.Status != "asserted" {
			t.nonasserted++
			t.falseAssert += basic.Bit(len(st) > 0 && st["asserted"] && !st[f.Status])
		}
	}
}

// grounded checks whether each cited span entails its fact, and classifies wrong facts.
func (t *tier2) grounded(v *Located, preds []PredFact) {
	seen := map[string]bool{}
	for _, p := range preds {
		if strings.HasPrefix(p.P, "?") {
			t.unjudged[p.ID] = true
			continue
		}
		key := t4{p.S, p.P, p.O, p.Status}
		ent := false
		for _, f := range v.Facts {
			if (t4{f.S, f.P, f.O, f.Status}) == key && f.Start < p.End && p.Start < f.End {
				ent = true
				break
			}
		}
		t.provAll++
		t.provOK += basic.Bit(ent)
		if seen[p.ID] {
			continue
		}
		seen[p.ID] = true
		correct := t.allGold[key]
		t.conf = append(t.conf, confRow{p.Confidence, correct, p.State})
		if !correct {
			t.hallucinated(key)
		}
		t.halluc["total"]++
	}
}

// sameBut tells whether two facts agree on every part but one.
func sameBut(a, b t4, skip int) bool {
	for i := range a {
		if i != skip && a[i] != b[i] {
			return false
		}
	}
	return true
}

// hallucinated classifies a wrong fact by the part that is wrong.
func (t *tier2) hallucinated(key t4) {
	var ok [4]bool
	for g := range t.allGold {
		for i := range ok {
			ok[i] = ok[i] || sameBut(g, key, i)
		}
	}
	k := "unsupported"
	for _, c := range []struct {
		part int
		name string
	}{{3, "status"}, {2, "object"}, {1, "relation"}, {0, "subject"}} {
		if ok[c.part] {
			k = c.name
			break
		}
	}
	if _, has := t.halluc[k]; !has {
		t.hallucOrder = append(t.hallucOrder, k)
	}
	t.halluc[k]++
}

// micro is micro and macro F1 with a bootstrap interval over some documents.
func micro(rows []docRow, kind string, cfg Config) M {
	c := make([]metrics.Counts, len(rows))
	var tp, np, ng float64
	var f1s []float64
	for i, r := range rows {
		c[i] = r.Counts[kind]
		tp, np, ng = tp+c[i][0], np+c[i][1], ng+c[i][2]
		if c[i][1] > 0 || c[i][2] > 0 {
			f1s = append(f1s, metrics.F1Of(metrics.PRF(c[i][0], c[i][1], c[i][2])))
		}
	}
	res := metrics.PRF(tp, np, ng)
	res["macro_f1"] = 0.0
	if len(f1s) > 0 {
		s := 0.0
		for _, f := range f1s {
			s += f
		}
		res["macro_f1"] = basic.Round(s/float64(len(f1s)), 4)
	}
	res["ci95"] = metrics.BootstrapCI(c, cfg.Bootstrap, uint64(cfg.Seed))
	return res
}

// ratio rounds a / b to four places, nil for b zero.
func ratio(a, b int) any {
	if b == 0 {
		return nil
	}
	return basic.Round(float64(a)/float64(b), 4)
}

// summary is the triple, slice, attribute and status metrics.
func (t *tier2) summary(cfg Config) M {
	tr := M{}
	for _, k := range []string{"all", "rel", "attr"} {
		tr[k] = micro(t.perDoc, k, cfg)
	}
	slices := M{}
	types := map[string]bool{}
	for _, r := range t.perDoc {
		types[r.SourceType] = true
	}
	for st := range types {
		var rows []docRow
		for _, r := range t.perDoc {
			if r.SourceType == st {
				rows = append(rows, r)
			}
		}
		slices[st] = M{"all": micro(rows, "all", cfg)}
	}
	return M{"triples": tr, "slices": slices,
		"attributes": M{"exact_recall": ratio(t.attrExact, t.attrN), "tolerant_recall": ratio(t.attrTol, t.attrN)},
		"assertion_status": M{"accuracy": ratio(t.statusHit, t.statusAll), "n": t.statusAll,
			"false_assert_rate": ratio(t.falseAssert, t.nonasserted)}}
}

// grounding is provenance precision and the hallucination rate.
func (t *tier2) grounding() M {
	n := t.halluc["total"]
	split, wrong := M{}, 0
	for _, k := range t.hallucOrder {
		split[k] = t.halluc[k]
		wrong += t.halluc[k]
	}
	return M{"provenance_precision": ratio(t.provOK, t.provAll), "n_cited_spans": t.provAll,
		"hallucination_rate": ratio(wrong, n), "n_facts": n, "hallucination_split": split,
		"unjudged_facts_unaligned_property": len(t.unjudged),
		"note": "exact on synthetic gold (span entailment is known) for facts whose property aligns to gold, " +
			"facts of " +
			"unaligned properties are counted in T1 and T2 precision, not here, production uses an NLI or LLM judge"}
}

// confidence is calibration and what is available at once, flagged or held.
func (t *tier2) confidence(thr float64) M {
	var avail, committed, flagged, held []confRow
	cs, oks := make([]float64, len(t.conf)), make([]bool, len(t.conf))
	for i, r := range t.conf {
		cs[i], oks[i] = r.c, r.ok
		switch r.state {
		case "committed", "superseded":
			avail = append(avail, r)
			if r.c >= thr {
				committed = append(committed, r)
			} else {
				flagged = append(flagged, r)
			}
		case "pending":
			held = append(held, r)
		}
	}
	good := func(xs []confRow) int {
		n := 0
		for _, x := range xs {
			n += basic.Bit(x.ok)
		}
		return n
	}
	queue := append(append([]confRow{}, flagged...), held...)
	return M{"calibration": metrics.ECE(cs, oks),
		"auto_commit": M{"n": len(committed), "precision": ratio(good(committed), len(committed)),
			"wilson_lower_95": metrics.Wilson(good(committed), len(committed))},
		"available": M{"n": len(avail), "share_of_all_facts": ratio(len(avail), len(t.conf)),
			"precision": ratio(good(avail), len(avail))},
		"review_queue": M{"n": len(queue), "flagged_but_available": len(flagged), "held": len(held),
			"share_needing_change": ratio(len(queue)-good(queue), len(queue))}}
}

// A taxonomy grown as the service grows it, without a database: drafted from texts, named, and its subjects ready for
// filing.

// Grown is a drafted tree. Broad and Narrow are the subjects that each text of the draft is under at the top and at the
// lowest level, as places in Tree.Subjects counted from 1, and 0 for a text under none. Docs is how many texts each
// subject has.
type Grown struct {
	Tree          *taxonomies.Tree
	Broad, Narrow []int
	Docs          []int
}

// GrowTree drafts a tree from texts with the algorithms of the environment.
func GrowTree(ctx context.Context, env *Env, tools taxonomies.Tools, plan taxonomies.Plan,
	ts []taxonomies.Text) (*Grown, error) {
	c := taxonomies.NewCorpus(ts, nil, tools.Group)
	build, err := taxonomies.Builders.Build(tools, env.Algorithms[taxonomies.Builders.Name()], nil)
	if err != nil {
		return nil, err
	}
	name, err := taxonomies.Namers.Build(tools, env.Algorithms[taxonomies.Namers.Name()], nil)
	if err != nil {
		return nil, err
	}
	top, err := build.Build(ctx, c, plan)
	if err != nil {
		return nil, err
	}
	if top, err = taxonomies.Tidy(top, len(ts), plan.Depth); err != nil {
		return nil, err
	}
	if err := name.Name(ctx, c, plan, top); err != nil {
		return nil, err
	}
	g := &Grown{Broad: make([]int, len(ts)), Narrow: make([]int, len(ts))}
	subjects := g.plant(c, "", top, 0, nil)
	g.Tree = taxonomies.NewTree(plan, subjects, c.Common, taxonomies.FloorOf(c, top))
	return g, nil
}

// plant adds subjects under one to a list, each before those under it.
func (g *Grown) plant(c *taxonomies.Corpus, parent string, ns []*taxonomies.Branch, level int,
	to []taxonomies.Subject) []taxonomies.Subject {
	for _, n := range ns {
		id := strconv.Itoa(len(to) + 1)
		x := taxonomies.Subject{ID: id, Parent: parent, Label: n.Label, Definition: n.Definition, Others: n.Others}
		if len(n.Texts) > 0 {
			x.Words = taxonomies.ProfileIn(c, n.Texts)
		}
		to = append(to, x)
		g.Docs = append(g.Docs, len(n.Texts))
		for _, t := range n.Texts {
			if level == 0 {
				g.Broad[t] = len(to)
			}
			g.Narrow[t] = len(to)
		}
		to = g.plant(c, id, n.Under, level+1, to)
	}
	return to
}

// learnFrom is how many texts a subject learns its words from at least.
const learnFrom = 5

// Learn files texts and has the subjects learn from what is under them now, as the service does: only those that have
// at least twice the texts they learned from.
func (g *Grown) Learn(ctx context.Context, filer taxonomies.Filer, ts []taxonomies.Text) error {
	places, err := filer.File(ctx, g.Tree, ts)
	if err != nil {
		return err
	}
	under := make([][]taxonomies.Bag, len(g.Tree.Subjects))
	for i, ps := range places {
		in := map[int]bool{}
		for _, p := range ps {
			for at, ok := g.Tree.Get(p.Subject); ok; at, ok = g.Tree.Get(at.Parent) {
				n, _ := strconv.Atoi(at.ID)
				in[n-1] = true
			}
		}
		for n := range in {
			under[n] = append(under[n], taxonomies.BagOf(ts[i]))
		}
	}
	subjects := slices.Clone(g.Tree.Subjects)
	for i, bs := range under {
		if len(bs) >= max(learnFrom, 2*g.Docs[i]) {
			subjects[i].Words, g.Docs[i] = taxonomies.ProfileOf(bs, g.Tree.Common), len(bs)
		}
	}
	g.Tree = taxonomies.NewTree(g.Tree.Plan, subjects, g.Tree.Common, g.Tree.Floor)
	return nil
}

// Placed are the subjects that places put a text under first, at the top and where it is filed, as in Grown. ok is
// false for a text that fits nowhere.
func (g *Grown) Placed(ps []taxonomies.Place) (broad, narrow int, ok bool) {
	if len(ps) == 0 {
		return 0, 0, false
	}
	at, _ := g.Tree.Get(ps[0].Subject)
	narrow, _ = strconv.Atoi(at.ID)
	for at.Parent != "" {
		at, _ = g.Tree.Get(at.Parent)
	}
	broad, _ = strconv.Atoi(at.ID)
	return broad, narrow, true
}

// The answers of a model that could not be used: refused, cut off or not in the asked form. The reader treats them as
// silence, so a result says how many there were.

// failer is a backend that tells which answers it could not use.
type failer interface {
	Failures() []map[string]any
}

// Unusable collects the unusable answers of every backend of a run, from the moment it watches each.
type Unusable struct {
	mu      sync.Mutex
	watched []failer
	before  []int
}

// Watch collects from a backend, once however often it is given, and returns it. A backend that asks no model has
// nothing to tell.
func (u *Unusable) Watch(be extraction.Backend) extraction.Backend {
	f, ok := be.(failer)
	if u == nil || !ok {
		return be
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	if !slices.Contains(u.watched, f) {
		u.watched, u.before = append(u.watched, f), append(u.before, len(f.Failures()))
	}
	return be
}

// Factory watches every backend another factory makes.
func (u *Unusable) Factory(f BackendFactory) BackendFactory {
	return func() extraction.Backend { return u.Watch(f()) }
}

// Into writes the list and its length into a result, when a backend asked a model.
func (u *Unusable) Into(res M) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if len(u.watched) == 0 {
		return
	}
	all := []map[string]any{}
	for i, f := range u.watched {
		all = append(all, f.Failures()[u.before[i]:]...)
	}
	slices.SortStableFunc(all, func(a, b map[string]any) int {
		return cmp.Compare(fmt.Sprint(a["step"], a["stop_reason"]), fmt.Sprint(b["step"], b["stop_reason"]))
	})
	res["failures"], res["failure_count"] = all, len(all)
}

// Watched is the same harness with every backend it makes watched.
func (h *Harness) Watched() (*Harness, *Unusable) {
	c := *h
	c.unusable = &Unusable{}
	c.Backend = c.unusable.Factory(h.Backend)
	return &c, c.unusable
}

// Small helpers over sets and strings.

// edgeLists writes edge keys as lists, in order.
func edgeLists(m map[string]bool) []any {
	out := []any{}
	for _, k := range basic.SortedKeys(m) {
		parts := strings.Split(k, "|")
		l := make([]any, len(parts))
		for i, p := range parts {
			l[i] = p
		}
		out = append(out, l)
	}
	return out
}

// containsStr tells whether s contains sub.
func containsStr(s, sub string) bool {
	return strings.Contains(s, sub)
}
