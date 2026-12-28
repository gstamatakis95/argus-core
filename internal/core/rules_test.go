// Tests that the knowledge domain keeps the contract of rules.Graph.

package core

import (
	"context"
	"strings"
	"testing"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db/dbtest"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/internal/rules"
	"github.com/gstamatakis95/argus-knowledge-base/internal/rules/rulestest"
)

// owners drives the knowledge domain for the contract. Each owner starts a day after the one before.
type owners struct {
	k   *knowledge.Knowledge
	day int
}

// Add adds a thing.
func (o *owners) Add(ctx context.Context, class, name string) (string, error) {
	id, _, err := o.k.ResolveEntity(ctx, knowledge.NewEntity{ClassID: "cls_" + strings.ToLower(class), Name: name})
	return id, err
}

// Own writes that a service has an owner.
func (o *owners) Own(ctx context.Context, service, person string) error {
	o.day++
	_, err := o.k.WriteFact(ctx, knowledge.FactIn{SubjectID: service, PropertyID: "prp_owner", ObjectID: person,
		ValidFrom: "2026-01-0" + string(rune('0'+o.day)), Confidence: 0.9}, knowledge.WriteStats{})
	return err
}

// TestRulesGraph runs the contract on the knowledge domain.
func TestRulesGraph(t *testing.T) {
	rulestest.Contract(t, func(t *testing.T) (rules.Graph, rulestest.Driver) {
		o := knowledge.NewMemOntology().AddClass(knowledge.Class{ID: "cls_service", Label: "service"}).
			AddClass(knowledge.Class{ID: "cls_person", Label: "person"}).AddProperty(knowledge.Property{ID: "prp_owner",
			Kind: "object", Domain: "cls_service", Range: "cls_person", Label: "owned by", Cardinality: "one"})
		k, err := knowledge.Open(context.Background(), dbtest.Schema(t, store.Migrations(), knowledge.Migrations()),
			scope.Default, knowledge.Options{Registry: o, Matched: func(context.Context, scope.Scope) {},
				Modes: &knowledge.Modes{Resolution: "off", Contradiction: "rules", Summaries: "off"}})
		if err != nil {
			t.Fatal(err)
		}
		return rulesGraph{k}, &owners{k: k}
	})
}
