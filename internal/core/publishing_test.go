// A test of publishing a rule beside saves of the graph, with the rules service and the knowledge domain in schemas of
// one database, as they are when Argus runs: publishing holds a transaction of the rules while it waits for the graph.

package core

import (
	"context"
	"io/fs"
	"log/slog"
	"testing"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db/dbtest"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/flow"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/jobs/jobstest"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/internal/rules"
	"github.com/gstamatakis95/argus-knowledge-base/internal/rules/action"
	"github.com/gstamatakis95/argus-knowledge-base/internal/rules/builtin"
	"github.com/gstamatakis95/argus-knowledge-base/ports/secrets"
)

// owned is a rule on a new owner of a service.
const owned = `document: { dsl: '1.1.0', namespace: demo, name: owned, version: '1.0.0' }
schedule: { on: { one: { with: { type: argus.fact.added, property: ownedBy } } } }
input: { from: '${ .[0] }' }
do:
  - note: { call: 'log:1.0.0@default', with: { text: '${ .subject.name }' } }
`

// late is a graph where something happens between the publishing of a rule and its start for what holds.
type late struct {
	rulesGraph
	happens func()
}

// StartNow lets it happen first.
func (g late) StartNow(ctx context.Context, defs []flow.Def, limit int) (int, error) {
	g.happens()
	return g.rulesGraph.StartNow(ctx, defs, limit)
}

// TestPublishingBesideSaves publishes a rule that also starts for what holds while one save is under way, and has
// another save come before the start. The rule starts once for each owner, the one that was there before included.
func TestPublishingBesideSaves(t *testing.T) {
	ctx, url := context.Background(), dbtest.Database(t)
	schema := func(name string, own fs.FS) db.DB {
		d, err := db.Open(ctx, url, name)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(d.Close)
		if err := d.Migrate(ctx, store.Migrations(), own); err != nil {
			t.Fatal(err)
		}
		return d
	}
	o := knowledge.NewMemOntology().AddClass(knowledge.Class{ID: "cls_service", Label: "service"}).
		AddClass(knowledge.Class{ID: "cls_person", Label: "person"}).AddProperty(knowledge.Property{ID: "prp_owner",
		Kind: "object", Domain: "cls_service", Range: "cls_person", Label: "owned by", Cardinality: "one"})
	k, err := knowledge.Open(ctx, schema("knowledge", knowledge.Migrations()), scope.Default,
		knowledge.Options{Registry: o, Matched: func(context.Context, scope.Scope) {},
			Modes: &knowledge.Modes{Resolution: "off", Contradiction: "rules", Summaries: "off"}})
	if err != nil {
		t.Fatal(err)
	}
	own := func(ctx context.Context, service string) error {
		by := &owners{k: k}
		id, err := by.Add(ctx, "Service", service)
		if err != nil {
			return err
		}
		ann, err := by.Add(ctx, "Person", "Ann")
		if err != nil {
			return err
		}
		return by.Own(ctx, id, ann)
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	r, err := rules.Open(ctx, schema(rules.Schema, rules.Migrations()), scope.Default, rules.Options{
		Jobs: jobstest.Store(t), Secrets: &secrets.Memory{},
		Actions: func(action.Connections) action.Source { return builtin.Log(slog.Default()) },
		Graphs: func(context.Context, scope.Scope) (rules.Graph, error) {
			return late{rulesGraph{k}, func() { must(own(ctx, "Late")) }}, nil
		}})
	must(err)
	must(own(ctx, "Before"))
	_, err = r.Save(ctx, "ana", "", owned, time.Time{})
	must(err)

	wrote, finish, saved := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	go func() {
		saved <- k.Store().InTx(ctx, func(ctx context.Context) error {
			err := own(ctx, "Slow")
			close(wrote)
			<-finish
			return err
		})
	}()
	<-wrote
	time.AfterFunc(200*time.Millisecond, func() { close(finish) })
	limited, stop := context.WithTimeout(ctx, 20*time.Second)
	defer stop()
	_, started, err := r.Publish(limited, "ana", "owned", rules.Publishing{Now: true})
	must(err)
	must(<-saved)
	_, err = r.Follow(ctx)
	must(err)
	runs, err := r.Runs(ctx, rules.RunFilter{})
	if err != nil || len(runs) != 3 || started != 2 {
		t.Errorf("%d runs, %d for what held, want 3 and 2 (%v)", len(runs), started, err)
	}
}
