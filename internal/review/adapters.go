// The in-process adapters of the ports: the knowledge domain as the Graph, the registry store as the Schema, and
// the review tags as the registry's export extras. Each binds to the scope the context carries.

package review

import (
	"context"

	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge/factview"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/bitemporal"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rdf"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/internal/registry"
)

// KnowledgeGraph is the knowledge domain behind the Graph port.
type KnowledgeGraph struct {
	K *knowledge.Knowledge
}

var _ Graph = KnowledgeGraph{}

// k binds the knowledge domain to the context's scope.
func (g KnowledgeGraph) k(ctx context.Context) (*knowledge.Knowledge, error) {
	if s, ok := scope.From(ctx); ok {
		return g.K.For(ctx, s)
	}
	return g.K, nil
}

// AcceptFact commits a fact on a person's word.
func (g KnowledgeGraph) AcceptFact(ctx context.Context, id, reviewer, reason string) error {
	k, err := g.k(ctx)
	if err != nil {
		return err
	}
	return k.AcceptFact(ctx, id, reviewer, reason)
}

// RejectFact rejects a fact on a person's word.
func (g KnowledgeGraph) RejectFact(ctx context.Context, id, reviewer, why, reason string) error {
	k, err := g.k(ctx)
	if err != nil {
		return err
	}
	return k.RejectFact(ctx, id, reviewer, why, reason)
}

// EditFact corrects a fact.
func (g KnowledgeGraph) EditFact(ctx context.Context, id string, e knowledge.FactEdit, reviewer, reason string) (
	string, error) {
	k, err := g.k(ctx)
	if err != nil {
		return "", err
	}
	return k.EditFact(ctx, id, e, reviewer, reason)
}

// Retype moves an entity to another class.
func (g KnowledgeGraph) Retype(ctx context.Context, id, classID, reviewer string) error {
	k, err := g.k(ctx)
	if err != nil {
		return err
	}
	if _, err := k.Retype(ctx, id, classID, reviewer); err != nil {
		return err
	}
	_, err = k.Revalidate(ctx)
	return err
}

// ReviewEntity tags an entity.
func (g KnowledgeGraph) ReviewEntity(ctx context.Context, id, tag, reviewer, reason string) error {
	k, err := g.k(ctx)
	if err != nil {
		return err
	}
	return k.ReviewEntity(ctx, id, tag, reviewer, reason)
}

// DecideDuplicate answers a duplicate item.
func (g KnowledgeGraph) DecideDuplicate(ctx context.Context, it knowledge.Item, accept bool, reviewer string) (
	map[string]any, error) {
	k, err := g.k(ctx)
	if err != nil {
		return nil, err
	}
	return k.DecideDuplicate(ctx, it, accept, reviewer)
}

// DecideContradiction answers a contradiction item.
func (g KnowledgeGraph) DecideContradiction(ctx context.Context, it knowledge.Item, accept bool, reviewer,
	validTo string) (map[string]any, error) {
	k, err := g.k(ctx)
	if err != nil {
		return nil, err
	}
	action := "accept"
	if !accept {
		action = "reject"
	}
	retired, when, err := k.DecideContradiction(ctx, it, action, reviewer, validTo)
	if err != nil {
		return nil, err
	}
	pair := store.Strings(it.Payload, "pair")
	switch {
	case !accept && len(pair) == 2:
		return map[string]any{"kept": []any{pair[0], pair[1]}}, nil
	case retired == "":
		return map[string]any{"note": "already retired"}, nil
	}
	return map[string]any{"retired": retired, "valid_to": when}, nil
}

// Revalidate brings the agent facts of a part in line with the schema.
func (g KnowledgeGraph) Revalidate(ctx context.Context, p knowledge.Part) (map[string]int, error) {
	k, err := g.k(ctx)
	if err != nil {
		return nil, err
	}
	return k.RevalidatePart(ctx, p)
}

// Misfits counts the facts of a part that a person stands behind and that do not fit the schema.
func (g KnowledgeGraph) Misfits(ctx context.Context, p knowledge.Part) (int, error) {
	k, err := g.k(ctx)
	if err != nil {
		return 0, err
	}
	return k.Misfits(ctx, p)
}

// PartOf reads the facts of a part that count or wait.
func (g KnowledgeGraph) PartOf(ctx context.Context, p knowledge.Part) ([]store.Row, error) {
	k, err := g.k(ctx)
	if err != nil {
		return nil, err
	}
	return k.PartOf(ctx, p)
}

// Fact reads one fact, nil when there is none.
func (g KnowledgeGraph) Fact(ctx context.Context, id string) (store.Row, error) {
	k, err := g.k(ctx)
	if err != nil {
		return nil, err
	}
	return k.Store().Get(ctx, knowledge.Assertions, id)
}

// Entity reads one entity, following merges, nil when there is none.
func (g KnowledgeGraph) Entity(ctx context.Context, id string) (store.Row, error) {
	k, err := g.k(ctx)
	if err != nil {
		return nil, err
	}
	return k.Entity(ctx, id)
}

// Facts reads every fact.
func (g KnowledgeGraph) Facts(ctx context.Context) ([]store.Row, error) {
	k, err := g.k(ctx)
	if err != nil {
		return nil, err
	}
	return k.AllFacts(ctx)
}

// Entities reads every entity.
func (g KnowledgeGraph) Entities(ctx context.Context) ([]store.Row, error) {
	k, err := g.k(ctx)
	if err != nil {
		return nil, err
	}
	return k.AllEntities(ctx)
}

// EvidenceCounts counts the evidence of every target.
func (g KnowledgeGraph) EvidenceCounts(ctx context.Context) (map[string]int, error) {
	k, err := g.k(ctx)
	if err != nil {
		return nil, err
	}
	return k.EvidenceCounts(ctx)
}

// Evidence reads the evidence of some targets, in the order of their start.
func (g KnowledgeGraph) Evidence(ctx context.Context, ids []string) (map[string][]factview.Evidence, error) {
	out := map[string][]factview.Evidence{}
	if len(ids) == 0 {
		return out, nil
	}
	k, err := g.k(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := k.Store().Rows(ctx, knowledge.Evidence, store.Query{Where: expr.In("target_id", ids...),
		Order: []expr.Order{expr.Asc("start")}})
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		e := factview.EvidenceOf(row)
		out[e.TargetID] = append(out[e.TargetID], e)
	}
	return out, nil
}

// Corrected returns the ids of the facts a person corrected with an edit.
func (g KnowledgeGraph) Corrected(ctx context.Context) (map[string]bool, error) {
	k, err := g.k(ctx)
	if err != nil {
		return nil, err
	}
	return k.Corrected(ctx)
}

// Stamp changes whenever the graph does.
func (g KnowledgeGraph) Stamp(ctx context.Context) (string, error) {
	k, err := g.k(ctx)
	if err != nil {
		return "", err
	}
	return k.Stamp(ctx)
}

// Rescore writes new confidences as the learner.
func (g KnowledgeGraph) Rescore(ctx context.Context, conf map[string]float64, ids []string, author,
	reason string) error {
	k, err := g.k(ctx)
	if err != nil {
		return err
	}
	_, err = k.Rescore(ctx, conf, ids, author, reason)
	return err
}

// SetCalibrator keeps the fitted calibrator where extraction reads it.
func (g KnowledgeGraph) SetCalibrator(ctx context.Context, weights []any) error {
	k, err := g.k(ctx)
	if err != nil {
		return err
	}
	return k.Store().KVSet(ctx, "calibrator", weights)
}

// AddSuggested adds a suggested fact.
func (g KnowledgeGraph) AddSuggested(ctx context.Context, s knowledge.Suggested, in knowledge.SuggestedFact,
	reviewer string) (string, error) {
	k, err := g.k(ctx)
	if err != nil {
		return "", err
	}
	return k.AddSuggested(ctx, s, in, reviewer)
}

// AddFound adds a fact an agent read in a document.
func (g KnowledgeGraph) AddFound(ctx context.Context, in knowledge.SuggestedFact, author string) (knowledge.Found,
	error) {
	k, err := g.k(ctx)
	if err != nil {
		return knowledge.Found{}, err
	}
	return k.AddFound(ctx, in, author)
}

// CorrectSuggested replaces a fact by a suggested correction.
func (g KnowledgeGraph) CorrectSuggested(ctx context.Context, s knowledge.Suggested, id string, e knowledge.FactEdit,
	evidence []knowledge.Span, reviewer string) (string, error) {
	k, err := g.k(ctx)
	if err != nil {
		return "", err
	}
	return k.CorrectSuggested(ctx, s, id, e, evidence, reviewer)
}

// EndSuggested ends a fact on a suggested day.
func (g KnowledgeGraph) EndSuggested(ctx context.Context, s knowledge.Suggested, id, endedOn, reviewer string) error {
	k, err := g.k(ctx)
	if err != nil {
		return err
	}
	return k.EndSuggested(ctx, s, id, endedOn, reviewer)
}

// RegistrySchema is the registry's store behind the Schema port.
type RegistrySchema struct {
	St *store.Store
}

var _ Schema = RegistrySchema{}

// reg binds the registry store to the context's scope.
func (s RegistrySchema) reg(ctx context.Context) (*registry.Store, error) {
	st := s.St
	if sc, ok := scope.From(ctx); ok {
		var err error
		if st, err = s.St.For(ctx, sc); err != nil {
			return nil, err
		}
	}
	return registry.NewStore(st), nil
}

// Ontology reads the latest ontology as of the context's view.
func (s RegistrySchema) Ontology(ctx context.Context) (*registry.Ontology, error) {
	r, err := s.reg(ctx)
	if err != nil {
		return nil, err
	}
	return r.Ontology(ctx, "")
}

// Change applies ops at once as one change set.
func (s RegistrySchema) Change(ctx context.Context, ops []registry.Op, authorKind, author, rationale string) (
	*registry.Result, error) {
	r, err := s.reg(ctx)
	if err != nil {
		return nil, err
	}
	return r.Change(ctx, ops, authorKind, author, rationale)
}

// Lock locks an element on a person's word, outside any change set.
func (s RegistrySchema) Lock(ctx context.Context, target, reviewer string) error {
	r, err := s.reg(ctx)
	if err != nil {
		return err
	}
	_, _, _, err = r.ApplyOps(ctx, []registry.Op{{"op": "lock", "target": target}}, "human", reviewer, "")
	return err
}

// DryRun tells which ops would apply to the latest ontology as a person's edit.
func (s RegistrySchema) DryRun(ctx context.Context, ops []registry.Op) ([]registry.Op, []registry.Failed, error) {
	r, err := s.reg(ctx)
	if err != nil {
		return nil, nil, err
	}
	res, _, err := r.DryRun(ctx, ops, "human")
	if err != nil {
		return nil, nil, err
	}
	return res.Applied, res.Failed, nil
}

// OpConfidence is the confidence an agent proposed each class or property with, by element id.
func (s RegistrySchema) OpConfidence(ctx context.Context) (map[string]float64, error) {
	r, err := s.reg(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := r.St.Rows(ctx, registry.ChangeOps, store.Query{Order: []expr.Order{expr.Asc("changeset_id"),
		expr.Asc("idx")}})
	if err != nil {
		return nil, err
	}
	out := map[string]float64{}
	for _, row := range rows {
		op := store.Map(row, "op")
		if k := registry.Kind(op); k == "add_class" || k == "add_property" {
			if id := store.Str(op, "id"); id != "" && row["confidence"] != nil {
				out[id] = store.Float(row, "confidence")
			}
		}
	}
	return out, nil
}

// Retirements returns when a change set was made, and the newest op that retired each class or property by now.
func (s RegistrySchema) Retirements(ctx context.Context, changeset string) (string, map[string]registry.Op, error) {
	r, err := s.reg(ctx)
	if err != nil {
		return "", nil, err
	}
	rows, err := r.St.Rows(ctx, registry.OpLog, store.Query{Where: expr.Eq("layer", "tbox"),
		Order: []expr.Order{expr.Asc("seq")}})
	if err != nil {
		return "", nil, err
	}
	at, out := "", map[string]registry.Op{}
	for _, row := range rows {
		op := store.Map(row, "op")
		if at == "" && store.Str(row, "changeset_id") == changeset {
			at = store.Str(row, "created_at")
		}
		if movesData(op) && store.Str(op, "effective") <= bitemporal.Today() {
			out[retiree(op)] = op
		}
	}
	return at, out, nil
}

// RegistryExtras adds the review tags to another set of registry extras (which may be nil).
type RegistryExtras struct {
	registry.Extras
	Review *Review
}

var _ registry.Extras = RegistryExtras{}

// ReviewTags returns the review rows of classes and properties by id.
func (x RegistryExtras) ReviewTags(ctx context.Context) (map[string]registry.ReviewTag, error) {
	r := x.Review
	if s, ok := scope.From(ctx); ok {
		var err error
		if r, err = r.For(ctx, s); err != nil {
			return nil, err
		}
	}
	return r.SchemaTags(ctx)
}

// AddMappings defers to the other extras.
func (x RegistryExtras) AddMappings(ctx context.Context, g *rdf.Graph, o *registry.Ontology, mappings string) error {
	if x.Extras == nil {
		return nil
	}
	return x.Extras.AddMappings(ctx, g, o, mappings)
}

// ExportData defers to the other extras.
func (x RegistryExtras) ExportData(ctx context.Context, o *registry.Ontology, format, mappings string,
	review bool) (string, error) {
	if x.Extras == nil {
		return "", registry.ErrFormat{Format: format, Needs: "the knowledge or alignment domain"}
	}
	return x.Extras.ExportData(ctx, o, format, mappings, review)
}
