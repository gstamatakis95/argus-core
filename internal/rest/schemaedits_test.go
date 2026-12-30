// Tests of edits of the ontology and what they do to the entities and facts that hang on it: refused and repeated ops,
// retirements and their undo, an edit that fails half way, and the review of what an agent changed.

package rest

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"connectrpc.com/connect"

	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	registryv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/registry/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/internal/ontology/registry"
)

// revert undoes a change set.
func (l client) revert(cs any) map[string]any {
	l.t.Helper()
	return l.obj("POST", fmt.Sprintf("/changesets/%v/revert", cs), nil, nil)
}

// retired is what stays filed under the classes and properties of twins once "client" and "places" are retired.
const retired = "account=1 client=0 seats=1 places=0"

// TestOnlyAppliedOpsMoveData sends a merge that is refused and the same merge twice.
func TestOnlyAppliedOpsMoveData(t *testing.T) {
	l := twins(t)
	ghost := l.obj("POST", "/ontology/ops", nil, map[string]any{"ops": []any{map[string]any{"op": "merge",
		"source": "cls_client", "target": "cls_ghost", "effective": "2026-05"}}})
	l.want(ghost["applied"] == 0.0 && l.held() == apart, "refused: %v, %s", ghost, l.held())
	op := map[string]any{"op": "merge", "source": "cls_client", "target": "cls_account"}
	twice := l.obj("POST", "/ontology/ops", nil, map[string]any{"ops": []any{op, op}})
	l.want(twice["applied"] == 1.0 && strings.HasPrefix(l.held(), "account=3 client=0"), "twice: %v, %s", twice,
		l.held())
}

// TestAChangeThatMovesDataIsNotPlanned asks for a merge on a later day, at once, as a proposal, as a
// correction of what discovery did and in a draft.
func TestAChangeThatMovesDataIsNotPlanned(t *testing.T) {
	l := twins(t)
	op := map[string]any{"op": "merge", "source": "cls_client", "target": "cls_account", "effective": "2099-01-01"}
	l.do(400, "POST", "/ontology/ops", nil, map[string]any{"ops": []any{op}})
	l.do(400, "POST", "/ui/team/proposals", nil, map[string]any{"title": "Later", "ops": []any{op}})
	cs, row := l.discovered(registry.Op{"op": "add_alias", "target": "cls_client", "alias": "buyer"})
	l.do(400, "POST", "/changesets/"+cs+"/decisions", nil, map[string]any{"decisions": []any{
		map[string]any{"op_id": row, "action": "edit", "op": op}}})
	w := l.wb()
	draft, err := w.reg.St.Insert(w.ctx, registry.ChangeSets, store.Row{"status": "proposed", "kind": "curator",
		"author": "curator", "base_version": w.o.VersionString()})
	l.want(err == nil, "draft: %v", err)
	_, err = w.reg.St.Insert(w.ctx, registry.ChangeOps, store.Row{"changeset_id": draft, "idx": 0, "op": op,
		"status": "proposed", "confidence": 1.0, "support": 0, "evidence": []any{}})
	l.want(err == nil, "op of the draft: %v", err)
	l.do(400, "POST", "/curator/"+draft+"/apply", nil, nil)
	l.want(l.held() == apart, "held: %s", l.held())
}

// TestAnUndoneRetirementBringsEverythingBack retires a property and a class, undoes it, and undoes the undo.
func TestAnUndoneRetirementBringsEverythingBack(t *testing.T) {
	l := twins(t)
	cs := l.ops(map[string]any{"op": "deprecate", "target": "prp_places"},
		map[string]any{"op": "deprecate", "target": "cls_client"})["changeset_id"]
	l.want(l.held() == retired, "retired: %s", l.held())
	back := l.revert(cs)
	l.want(l.held() == apart && back["migration"].(map[string]any)["restored"] == 4.0, "undone: %s %v", l.held(), back)
	open := l.list("/review/items", map[string]string{"kind": "retype"})
	l.want(len(open) == 0, "still asked about: %v", open)
	l.revert(back["changeset_id"])
	l.want(l.held() == retired, "retired again: %s", l.held())
}

// TestAnUndoneRetirementTakesEntitiesFromTheParent retires a class below another one, which gets its entities.
func TestAnUndoneRetirementTakesEntitiesFromTheParent(t *testing.T) {
	l := twins(t)
	l.ops(map[string]any{"op": "set_parent", "target": "cls_client", "parent": "cls_account"})
	cs := l.ops(map[string]any{"op": "deprecate", "target": "prp_places"},
		map[string]any{"op": "deprecate", "target": "cls_client"})["changeset_id"]
	l.want(strings.HasPrefix(l.held(), "account=3 client=0"), "retired: %s", l.held())
	l.revert(cs)
	l.want(l.held() == apart, "undone: %s", l.held())
}

// failing is a database that refuses to change entities while it is told to.
type failing struct {
	db.DB
	now *atomic.Bool
}

// failingTx is a transaction of a failing database.
type failingTx struct {
	db.Tx
	now *atomic.Bool
}

// InTx runs the transaction.
func (d failing) InTx(ctx context.Context, s scope.Scope, fn func(context.Context, db.Tx) error) error {
	return d.DB.InTx(ctx, s, func(ctx context.Context, tx db.Tx) error { return fn(ctx, failingTx{tx, d.now}) })
}

// Update fails for entities.
func (x failingTx) Update(ctx context.Context, t *db.Table, w expr.Expr, vals db.Row) ([]db.Row, error) {
	if t.Name == "entities" && x.now.Load() {
		return nil, errors.New("the connection was lost")
	}
	return x.Tx.Update(ctx, t, w, vals)
}

// TestAnEditThatFailsHalfWayLeavesNothing breaks a merge after the ontology changed and before the entities moved.
func TestAnEditThatFailsHalfWayLeavesNothing(t *testing.T) {
	broken := &atomic.Bool{}
	layered(t, func(d db.DB) db.DB { return failing{d, broken} })
	l := twins(t)
	op := map[string]any{"op": "merge", "source": "cls_client", "target": "cls_account"}
	broken.Store(true)
	l.do(500, "POST", "/ontology/ops", nil, map[string]any{"ops": []any{op}})
	broken.Store(false)
	l.want(l.wb().o.Classes["cls_client"].Status == "accepted", "the class is merged and its entities are not")
	l.ops(op)
	l.want(strings.HasPrefix(l.held(), "account=3 client=0"), "asked again: %s", l.held())
}

// TestARejectedElementLetsItsDataGo rejects a property and a class with a review tag.
func TestARejectedElementLetsItsDataGo(t *testing.T) {
	l := twins(t)
	l.do(200, "POST", "/review/tags", nil, map[string]any{"kind": "property", "id": "prp_places", "review": "REJECTED"})
	l.do(200, "POST", "/review/tags", nil, map[string]any{"kind": "class", "id": "cls_client", "review": "REJECTED"})
	l.want(l.held() == retired, "held: %s", l.held())
}

// TestTheRegistryServiceMovesData merges and undoes through the RPCs of the registry.
func TestTheRegistryServiceMovesData(t *testing.T) {
	l := twins(t)
	by := &commonv1.Author{Kind: commonv1.AuthorKind_AUTHOR_KIND_HUMAN, Id: "Ada"}
	res, err := l.d.Registry.Apply(t.Context(), connect.NewRequest(&registryv1.ApplyRequest{Author: by,
		Ops: []*registryv1.Op{{Op: &registryv1.Op_Merge{Merge: &registryv1.Merge{Source: "cls_client",
			Target: "cls_account"}}}}}))
	l.want(err == nil && strings.HasPrefix(l.held(), "account=3 client=0"), "merged: %s %v", l.held(), err)
	_, err = l.d.Registry.Undo(t.Context(), connect.NewRequest(&registryv1.UndoRequest{Author: by,
		ChangeSetId: res.Msg.GetChangeSet().GetId()}))
	l.want(err == nil && l.held() == apart, "undone: %s %v", l.held(), err)
}

// TestAPropertyThatCannotBeMergedSaysSo merges a link into a plain value, and a link into its opposite.
func TestAPropertyThatCannotBeMergedSaysSo(t *testing.T) {
	l := twins(t)
	l.ops(map[string]any{"op": "add_property", "id": "prp_owner", "label": "owner", "domain": "cls_client",
		"range": "cls_account", "kind": "object"}, map[string]any{"op": "add_property", "id": "prp_owns",
		"label": "owns", "domain": "cls_account", "range": "cls_client", "kind": "object", "inverse": "prp_owner"})
	for _, target := range []string{"prp_seats", "prp_owns"} {
		v := l.obj("GET", "/ui/ontology/merge", map[string]string{"source": "prp_owner", "target": target}, nil)
		out := l.obj("POST", "/ontology/ops", nil, map[string]any{"ops": []any{map[string]any{"op": "merge",
			"source": "prp_owner", "target": target}}})
		l.want(v["problem"] != "" && len(out["failed"].([]any)) == 1, "%s: %v, %v", target, v["problem"], out)
	}
}

// TestAHalfAppliedProposalSaysWhatWasRefused applies a proposal of which one rename does not work any more.
func TestAHalfAppliedProposalSaysWhatWasRefused(t *testing.T) {
	l := twins(t)
	id := idRe.FindString(string(l.do(201, "POST", "/ui/team/proposals", nil, map[string]any{"title": "Tidy",
		"ops": []any{map[string]any{"op": "rename", "target": "cls_client", "label": "customer"},
			map[string]any{"op": "rename", "target": "cls_account", "label": "tenant"}}})))
	l.ops(map[string]any{"op": "add_class", "id": "cls_tenant", "label": "tenant"})
	out := l.obj("POST", "/ui/team/proposals/"+id+"/apply", nil, map[string]any{})
	l.want(out["applied"] == 1.0 && len(out["failed"].([]any)) == 1, "answer: %v", out)
}

// discovered puts an op on record as a change set that discovery applied, and returns the ids of the set and the op.
func (l client) discovered(op registry.Op) (string, string) {
	l.t.Helper()
	w := l.wb()
	st := w.reg.St
	cs, err := st.Insert(w.ctx, registry.ChangeSets, store.Row{"status": "applied", "kind": "discovery",
		"author": "discovery", "base_version": w.o.VersionString()})
	l.want(err == nil, "change set: %v", err)
	_, failed, _, err := w.reg.ApplyOps(w.ctx, []registry.Op{op}, "agent", "discovery", cs)
	l.want(err == nil && len(failed) == 0, "apply: %v %v", err, failed)
	row, err := st.Insert(w.ctx, registry.ChangeOps, store.Row{"changeset_id": cs, "idx": 0, "op": op,
		"status": "applied", "confidence": 1.0, "support": 0, "evidence": []any{}})
	l.want(err == nil, "change op: %v", err)
	return cs, row
}

// TestAnUndoneRetirementLeavesOutWhatLostItsSource deletes the only source of a fact while its property and class are
// retired, and undoes the retirement.
func TestAnUndoneRetirementLeavesOutWhatLostItsSource(t *testing.T) {
	for _, purge := range []bool{false, true} {
		l := twins(t)
		w := l.wb()
		made := func(id string, err error) string {
			l.want(err == nil, "%v", err)
			return id
		}
		eid := made(w.k.AddEntity(w.ctx, knowledge.NewEntity{ClassID: "cls_client", Name: "Initech"}))
		fid := made(w.k.WriteFact(w.ctx, knowledge.FactIn{SubjectID: eid, PropertyID: "prp_places", Value: "77",
			Confidence: 0.9, Evidence: []knowledge.Span{{DocID: "doc_x", End: 2, Quote: "77"}}},
			knowledge.WriteStats{}))
		cs := l.ops(map[string]any{"op": "deprecate", "target": "prp_places"},
			map[string]any{"op": "deprecate", "target": "cls_client"})["changeset_id"]
		_, err := w.k.SourcesRemoved(w.ctx, []string{"doc_x"}, "x", "human", "ann", purge)
		l.want(err == nil, "%v", err)
		l.revert(cs)
		for id, want := range map[string]string{fid: "retracted", eid: "orphaned"} {
			table := map[string]*store.Table{fid: knowledge.Assertions, eid: knowledge.Entities}[id]
			row, err := l.wb().k.Store().Get(w.ctx, table, id)
			l.want(err == nil && row["status"] == want, "purge %v: %s is %v, want %s", purge, table.Name, row["status"],
				want)
		}
	}
}

// TestAPurgeTakesTheQuotesOfDiscovery reads documents, runs discovery and purges them all.
func TestAPurgeTakesTheQuotesOfDiscovery(t *testing.T) {
	l := loaded(t)
	for _, d := range l.items("/ui/documents", nil) {
		l.do(200, "DELETE", fmt.Sprintf("/documents/%v", d["id"]), map[string]string{"purge": "true"}, nil)
	}
	w := l.wb()
	rows, err := w.reg.St.RawRows(w.ctx, registry.ChangeOps, store.Query{})
	l.want(err == nil && len(rows) > 0, "%d ops, %v", len(rows), err)
	past, err := w.reg.St.RawRows(w.ctx, store.Versions, store.Query{Where: expr.Eq("kind", registry.ChangeOps.Name)})
	l.want(err == nil && len(past) > 0, "%d versions, %v", len(past), err)
	for _, r := range past {
		rows = append(rows, store.Map(r, "data"))
	}
	for _, r := range rows {
		l.want(len(store.List(r, "evidence")) == 0, "still quoted: %v", r["evidence"])
	}
}

// TestRejectingAnAgentsChangeKeepsAPersonsLaterOne rejects a parent that discovery set, once as it was left and once
// after a person chose another one.
func TestRejectingAnAgentsChangeKeepsAPersonsLaterOne(t *testing.T) {
	for _, later := range []string{"", "cls_firm"} {
		l := twins(t)
		l.ops(map[string]any{"op": "add_class", "id": "cls_party", "label": "party"},
			map[string]any{"op": "add_class", "id": "cls_firm", "label": "firm"})
		l.discovered(registry.Op{"op": "add_class", "id": "cls_lead", "label": "lead"})
		cs, row := l.discovered(registry.Op{"op": "set_parent", "target": "cls_lead", "parent": "cls_party"})
		if later != "" {
			l.ops(map[string]any{"op": "set_parent", "target": "cls_lead", "parent": later})
		}
		l.obj("POST", "/changesets/"+cs+"/decisions", nil, map[string]any{"decisions": []any{map[string]any{
			"op_id": row, "action": "reject", "reason": "wrong"}}})
		got := l.wb().o.Classes["cls_lead"].Parent
		l.want(later == "" && (got == nil || *got == "") || got != nil && *got == later, "parent %v, want %q", got,
			later)
	}
}

// TestOneChangeSetIsDecidedOnce lets two people decide the same op at the same time.
func TestOneChangeSetIsDecidedOnce(t *testing.T) {
	layered(t, func(d db.DB) db.DB { return lagging{d} })
	l, _ := seats(t)
	cs, row := l.discovered(registry.Op{"op": "add_class", "id": "cls_new", "label": "gadget"})
	var done atomic.Int32
	var all sync.WaitGroup
	for _, action := range []string{"accept", "reject"} {
		all.Go(func() {
			code, _, _ := send(t, l.srv.URL, step{Method: "POST", Path: "/changesets/" + cs + "/decisions",
				JSON: map[string]any{"decisions": []any{map[string]any{"op_id": row, "action": action}}}}, nil)
			if code == 200 {
				done.Add(1)
			}
		})
	}
	all.Wait()
	l.want(done.Load() == 1, "%d decisions succeeded", done.Load())
}
