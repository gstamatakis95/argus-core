// Tests of what is worked out from documents in a clone: records, the documents of a taxonomy and labellings.

package rest

import (
	"context"
	"fmt"
	"testing"
	"time"

	clustersv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/clusters/v1"
	recordsv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/records/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/documents/clusters"
	"github.com/gstamatakis95/argus-knowledge-base/internal/documents/records"
	"github.com/gstamatakis95/argus-knowledge-base/internal/documents/taxonomies"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/jobs"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/internal/namespaces"
	"github.com/gstamatakis95/argus-knowledge-base/ports/documents"
)

// clone copies the default namespace, as it is or as it was, and does the work that the copies wait for until they are
// as they should be.
func (l client) clone(done func() bool, to ...namespaces.Target) {
	l.t.Helper()
	ctx := context.Background()
	if _, err := l.d.Namespaces.Clone(ctx, scope.Default, to, "tester"); err != nil {
		l.t.Fatal(err)
	}
	w := &jobs.Worker{Store: l.d.Jobs, Kinds: []string{namespaces.JobKind, records.FollowKind, taxonomies.FollowKind},
		Handler: l.d.Run, Backoff: func(int) time.Duration { return 0 }}
	for until := time.Now().Add(20 * time.Second); time.Now().Before(until); time.Sleep(50 * time.Millisecond) {
		if _, err := w.RunOnce(ctx); err != nil {
			l.t.Fatal(err)
		}
		if done() {
			return
		}
	}
	l.t.Error("the clones do not become what they should be")
}

// inside is the scope of a namespace and a context in it.
func inside(ns string) (context.Context, scope.Scope) {
	sc := scope.Scope{Tenant: scope.DefaultTenant, Namespace: ns}
	return scope.With(context.Background(), sc), sc
}

// recordsIn counts the records of a namespace that have an active entity of their own.
func (l client) recordsIn(ns string) int {
	l.t.Helper()
	ctx, sc := inside(ns)
	got, err := l.d.Records.Find(ctx, sc, &recordsv1.FindRecordsRequest{})
	if err != nil {
		l.t.Fatal(err)
	}
	k, err := l.d.KnowledgeIn(ctx)
	if err != nil {
		l.t.Fatal(err)
	}
	own := map[string]bool{}
	for _, r := range got.GetRecords() {
		if r.GetEntityId() == "" {
			continue
		}
		if e, err := k.Entity(ctx, r.GetEntityId()); err == nil && store.Str(e, "status") == "active" {
			own[r.GetEntityId()] = true
		}
	}
	return len(own)
}

// repeats are the facts of a namespace that are there twice.
func (l client) repeats(ns string) []store.Row {
	l.t.Helper()
	ctx, _ := inside(ns)
	k, err := l.d.KnowledgeIn(ctx)
	if err != nil {
		l.t.Fatal(err)
	}
	facts, err := k.Store().Rows(ctx, knowledge.Assertions, store.Query{Where: expr.Eq("status", "committed")})
	if err != nil || len(facts) == 0 {
		l.t.Fatalf("%d facts in %s, %v", len(facts), ns, err)
	}
	var out []store.Row
	seen := map[string]bool{}
	for _, f := range facts {
		key := fmt.Sprint(f["subject_id"], f["property_id"], f["object_id"], f["value"], f["value_text"])
		if seen[key] {
			out = append(out, f)
		}
		seen[key] = true
	}
	return out
}

// TestCloneHasTheRecordsOfItsDocuments clones a namespace as it is, and as it was before records came and one went.
// Each clone gets a record, and an entity of it, for each of its documents, and no fact twice.
func TestCloneHasTheRecordsOfItsDocuments(t *testing.T) {
	d, srv := serve(t)
	l := client{t: t, d: d, srv: srv}
	l.drop("a.jsonl", alert(0), alert(1), alert(2))
	before := tick()
	l.drop("b.jsonl", alert(3), alert(4), alert(5))
	ctx, _ := inside("default")
	docs, err := d.Docs.List(ctx, documents.Query{Current: true})
	if err != nil {
		t.Fatal(err)
	}
	l.do(200, "DELETE", "/documents/"+docs[0].ID, nil, nil)
	l.follow()
	l.clone(func() bool { return l.recordsIn("now") == 5 && l.recordsIn("then") == 3 },
		namespaces.Target{Name: "now"}, namespaces.Target{Name: "then", AsOf: before})
	for _, ns := range []string{"now", "then"} {
		if twice := l.repeats(ns); len(twice) > 0 {
			t.Errorf("%s says something twice: %v", ns, twice)
		}
	}
}

// TestCloneFilesItsOwnDocuments clones a taxonomy, and has a labelling that is under way stop in the copy.
func TestCloneFilesItsOwnDocuments(t *testing.T) {
	d, srv := serve(t)
	l := client{t: t, d: d, srv: srv}
	made := l.drafted()
	before := tick()
	l.letters("parcel", 100, 8)
	l.taxonomy(made.Id)
	for _, table := range clusters.Tables {
		if table.Name != "labellings" {
			continue
		}
		if _, err := d.Clusters.Home.Insert(t.Context(), table, store.Row{"criterion": "The tone", "each": false,
			"many": 4, "max_calls": 50, "calls": 0, "texts": 0, "left_over": 0, "step": 0, "state": "running",
			"drafted": false, "grown": false, "seq": 1}); err != nil {
			t.Fatal(err)
		}
	}
	counts := func(ns string) int32 {
		ctx, sc := inside(ns)
		got, err := d.Taxonomies.One(ctx, sc, made.Id)
		if err != nil {
			return 0
		}
		return got.Documents
	}
	l.clone(func() bool { return counts("now") == 53 && counts("then") == 45 },
		namespaces.Target{Name: "now"}, namespaces.Target{Name: "then", AsOf: before})
	ctx, sc := inside("now")
	ls, err := d.Clusters.ListLabels(ctx, sc)
	if err != nil || len(ls.Labellings) != 1 || ls.Labellings[0].State !=
		clustersv1.LabellingState_LABELLING_STATE_STOPPED {
		t.Errorf("the clone goes on with a labelling that nobody started there: %v, %v", ls, err)
	}
}
