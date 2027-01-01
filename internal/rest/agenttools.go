// The agent tools that read across domains: the ontology, one entity, how two are connected, the review queue, the
// numbers of the service and
// SPARQL. Each answers with what the matching call serves, cut to what an agent needs. They only read: what an agent
// wants to change goes through the tools of internal/knowledge/review. Names, descriptions and input schemas are in
// agenttools.json.

package rest

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"slices"

	knowledgev1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/knowledge/v1"
	reviewv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/review/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/fault"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rdf"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/tool"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
)

// How much an agent reads at once.
const (
	toolRows   = 200
	toolQuotes = 3
	toolItems  = 20
)

//go:embed agenttools.json
var agentToolsJSON []byte

var _ tool.Set = graphTools{}

// Tools are the agent tools that answer with what the calls serve, for core.Domains.Views.
func (g *API) Tools() tool.Set {
	return graphTools{g}
}

// graphTools offers what the calls serve to agents.
type graphTools struct{ g *API }

// graphArgs are the arguments of every tool here. Each tool reads its own.
type graphArgs struct {
	Query    string
	History  bool
	Version  string
	EntityID string `json:"entity_id"`
	Limit    *int
	ValidAt  string `json:"valid_at"`
	TxAt     string `json:"tx_at"`

	FromID      string   `json:"from_id"`
	ToID        string   `json:"to_id"`
	PropertyIDs []string `json:"property_ids"`
	MaxHops     int32    `json:"max_hops"`
}

// Tools lists the tools.
func (graphTools) Tools() []tool.Tool {
	return tool.Parse(agentToolsJSON)
}

// Call runs one tool at the point the agent names. A question that cannot be answered as asked is answered with its
// error.
func (t graphTools) Call(ctx context.Context, name string, raw []byte) (any, error) {
	run, ok := map[string]func(context.Context, graphArgs) (any, error){"get_ontology": t.ontology,
		"get_entity": t.entity, "find_paths": t.paths, "review_queue": t.queue,
		"service_metrics": t.metrics, "sparql": t.sparql}[name]
	if !ok {
		return nil, tool.Unknown(name)
	}
	var in graphArgs
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &in); err != nil {
			return map[string]any{"error": "the arguments do not fit the tool: " + err.Error()}, nil
		}
	}
	if in.ValidAt != "" || in.TxAt != "" {
		p, err := knownPoint(in.ValidAt, in.TxAt)
		if err != nil {
			return map[string]any{"error": "valid_at and tx_at must be ISO-8601 dates or instants"}, nil
		}
		ctx = store.WithView(ctx, p)
	}
	out, err := run(ctx, in)
	if errors.Is(err, fault.ErrInvalid) {
		return map[string]any{"error": rdf.QueryMessage(err, 400)}, nil
	}
	if fault.KindOf(err) != nil {
		return map[string]any{"error": fault.Says(err)}, nil
	}
	return out, err
}

// read reads the JSON of what a call answers into v.
func read(answer any, err error) func(v any) error {
	return func(v any) error {
		if err != nil {
			return err
		}
		b, err := json.Marshal(answer)
		if err != nil {
			return err
		}
		return json.Unmarshal(b, v)
	}
}

// only copies the named keys of an object.
func only(m map[string]any, keys ...string) map[string]any {
	out := make(map[string]any, len(keys))
	for _, k := range keys {
		out[k] = m[k]
	}
	return out
}

// ontology is the accepted classes and properties, with labels for the ids they refer to.
func (t graphTools) ontology(ctx context.Context, in graphArgs) (any, error) {
	var v struct {
		Version             any
		Classes, Properties []map[string]any
	}
	if err := read(t.g.OntologyView(ctx, in.Version))(&v); err != nil {
		return nil, err
	}
	labels := map[any]any{}
	for _, c := range v.Classes {
		labels[c["id"]] = c["label"]
	}
	named := func(id any) any {
		if l, ok := labels[id]; ok {
			return l
		}
		return id
	}
	classes, props := []any{}, []any{}
	for _, c := range v.Classes {
		if c["status"] != "accepted" {
			continue
		}
		c["parent"] = named(c["parent"])
		classes = append(classes, only(c, "id", "label", "parent", "definition", "aliases", "locked", "valid_from",
			"valid_to", "review", "phase_out"))
	}
	for _, p := range v.Properties {
		if p["status"] != "accepted" {
			continue
		}
		p["domain"], p["range"] = named(p["domain"]), named(p["range"])
		props = append(props, only(p, "id", "label", "kind", "domain", "range", "cardinality", "definition",
			"aliases", "review", "good_for", "phase_out"))
	}
	return map[string]any{"version": v.Version, "classes": classes, "properties": props}, nil
}

// entityDoc is what the entity tool reads of an entity with its facts.
type entityDoc struct {
	ID, Name, Class, Review any
	Summary                 *struct {
		Text       string
		ProofCount int `json:"proof_count"`
		Stale      bool
		Sentences  []struct {
			Text       string
			ProofCount int `json:"proof_count"`
			Quotes     []struct{ Quote string }
		}
	}
	Assertions []map[string]any
}

// entityWithFacts is an entity with its facts, their evidence and its summary.
func (g *API) entityWithFacts(ctx context.Context, eid string) (store.Row, error) {
	w, err := g.load(ctx)
	if err != nil {
		return nil, err
	}
	e, err := w.k.Entity(ctx, eid)
	if err != nil {
		return nil, err
	}
	if e == nil {
		return nil, fault.NotFound("no such entity")
	}
	id := store.Str(e, "id")
	facts, err := w.rows(knowledge.Assertions, expr.Or(expr.Eq("subject_id", id), expr.Eq("object_id", id)))
	if err != nil {
		return nil, err
	}
	facts = slices.DeleteFunc(facts, w.c.Aside)
	out, err := w.factsWithEvidence(facts)
	if err != nil {
		return nil, err
	}
	for _, v := range out {
		pid := store.Str(v, "property_id")
		v["property"], v["subject"], v["object"] = pid, w.entName(v["subject_id"]), w.entName(v["object_id"])
		if p, ok := w.o.Properties[pid]; ok {
			v["property"] = p.Label
		}
	}
	v := withScope(ctx, e)
	v["review"], v["class"], v["assertions"] = w.tagOf(e), w.className(store.Str(e, "class_id")), out
	sum, err := w.k.NewSummaries(ctx, nil).Get(ctx, id)
	if sum != nil {
		v["summary"] = sum
	}
	return v, err
}

// entity is one entity: its summary with the quotes behind each sentence, then its facts with theirs.
func (t graphTools) entity(ctx context.Context, in graphArgs) (any, error) {
	var e entityDoc
	if err := read(t.g.entityWithFacts(ctx, in.EntityID))(&e); err != nil {
		return nil, err
	}
	facts := []any{}
	for _, a := range e.Assertions {
		if slices.Contains([]any{"rejected", "merged", "retracted"}, a["status"]) {
			continue
		}
		f := only(a, "id", "subject", "property", "object", "review", "assertion_status", "valid_from",
			"valid_to", "confidence")
		f["state"], f["evidence"] = a["status"], quotesOf(a["evidence"])
		if f["object"] == nil || f["object"] == "" {
			f["object"] = a["value_norm"]
		}
		facts = append(facts, f)
	}
	return map[string]any{"id": e.ID, "name": e.Name, "class": e.Class, "review": e.Review, "summary": e.summary(),
		"facts": facts}, nil
}

// summary is the entity's summary as an agent reads it, empty when there is none.
func (e entityDoc) summary() map[string]any {
	sentences := []any{}
	if e.Summary == nil {
		return map[string]any{"text": "", "proof_count": 0, "stale": false, "sentences": sentences}
	}
	for _, s := range e.Summary.Sentences {
		quotes := []string{}
		for _, q := range s.Quotes {
			quotes = append(quotes, q.Quote)
		}
		sentences = append(sentences, map[string]any{"text": s.Text, "proof_count": s.ProofCount, "quotes": quotes})
	}
	return map[string]any{"text": e.Summary.Text, "proof_count": e.Summary.ProofCount, "stale": e.Summary.Stale,
		"sentences": sentences}
}

// quotesOf is the first quotes of a fact's evidence.
func quotesOf(evidence any) []any {
	out := []any{}
	rows, _ := evidence.([]any)
	for _, r := range rows[:min(len(rows), toolQuotes)] {
		if m, ok := r.(map[string]any); ok {
			out = append(out, m["quote"])
		}
	}
	return out
}

// queue is what waits for a person, most useful first.
func (t graphTools) queue(ctx context.Context, in graphArgs) (any, error) {
	limit := toolItems
	if in.Limit != nil {
		limit = min(max(*in.Limit, 0), toolRows)
	}
	var rows []map[string]any
	if err := read(t.g.listItems(ctx, &reviewv1.ListItemsRequest{Limit: int32(limit)}))(&rows); err != nil {
		return nil, err
	}
	out := []any{}
	for _, r := range rows {
		out = append(out, only(r, "id", "kind", "confidence", "fact", "payload"))
	}
	return out, nil
}

// paths is how two entities are connected.
func (t graphTools) paths(ctx context.Context, in graphArgs) (any, error) {
	k, err := t.g.d.KnowledgeIn(ctx)
	if err != nil {
		return nil, err
	}
	m := &knowledgev1.FindPathsRequest{A: in.FromID, B: in.ToID, MaxHops: in.MaxHops, PropertyId: in.PropertyIDs}
	if in.Limit != nil {
		m.Limit = basic.Int32(*in.Limit)
	}
	var out map[string]any
	if err := read(t.g.findPaths(ctx, k, m))(&out); err != nil {
		return nil, err
	}
	return only(out, "from", "to", "max_hops", "paths"), nil
}

// metrics is the counts of the service.
func (t graphTools) metrics(ctx context.Context, _ graphArgs) (any, error) {
	var out map[string]any
	if err := read(t.g.getMetrics(ctx, nil))(&out); err != nil {
		return nil, err
	}
	return out, nil
}

// sparql answers one question over the graph at the point.
func (t graphTools) sparql(ctx context.Context, in graphArgs) (any, error) {
	a, err := t.g.d.SPARQL(ctx, in.Query, in.History)
	if err != nil {
		return nil, err
	}
	return answerJSON(a, toolRows), nil
}
