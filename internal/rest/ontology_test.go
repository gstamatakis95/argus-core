// Tests of the ontology over the calls: how it is found, merging, edits and what they break, and what agents
// suggest or change.

package rest

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"google.golang.org/protobuf/types/known/structpb"

	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	knowledgev1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/knowledge/v1"
	registryv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/registry/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/core"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge/review"
	"github.com/gstamatakis95/argus-knowledge-base/internal/ontology/registry"
	"github.com/gstamatakis95/argus-knowledge-base/internal/operations"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
)

// Tests of the merge screen: the pairs it offers and those kept apart, what the preview counts, and that an undone or a
// proposed merge moves the entities and facts too.

// twins serves an ontology in which "client" says the same as "account". Each has a seat count, Acme is in both.
func twins(t *testing.T) client {
	t.Helper()
	l, acme := seats(t)
	l.ops(map[string]any{"op": "add_class", "id": "cls_client", "label": "client"},
		map[string]any{"op": "add_property", "id": "prp_places", "label": "places", "domain": "cls_client",
			"range": "string", "kind": "data", "cardinality": "one", "aliases": []any{"seats taken"}})
	l.state(200, acme, "10", "", "")
	twin, other := l.client("Acme Corp"), l.client("Globex")
	l.says(twin, "prp_places", "10")
	l.says(other, "prp_places", "20")
	return l
}

// client adds an entity of the second class.
func (l client) client(name string) string {
	l.t.Helper()
	raw := l.do(200, "KnowledgeService/AddEntity", map[string]any{"name": name, "class_id": "cls_client"})
	return idRe.FindString(string(raw))
}

// says adds a value of any property.
func (l client) says(id, property, value string) {
	l.t.Helper()
	l.do(200, "KnowledgeService/AddFact", map[string]any{"subject_id": id, "property_id": property, "value": value})
}

// held counts the entities and facts filed under each class and property, written as id=number.
func (l client) held() string {
	l.t.Helper()
	ents, facts, err := l.wb().uses()
	if err != nil {
		l.t.Fatal(err)
	}
	return fmt.Sprintf("account=%d client=%d seats=%d places=%d", ents["cls_account"], ents["cls_client"],
		facts["prp_seats"], facts["prp_places"])
}

// merge merges both the class and the property in one change set, and returns its id.
func (l client) merge() string {
	l.t.Helper()
	return l.ops(map[string]any{"op": "merge", "source": "cls_client", "target": "cls_account"},
		map[string]any{"op": "merge", "source": "prp_places", "target": "prp_seats"})["changeset_id"].(string)
}

// The counts before any merge and after one.
const apart, joined = "account=1 client=2 seats=1 places=2", "account=3 client=0 seats=3 places=0"

// TestAnUndoneMergeMovesEverythingBack merges a class and a property and takes it back.
func TestAnUndoneMergeMovesEverythingBack(t *testing.T) {
	l := twins(t)
	l.want(l.held() == apart, "before: %s", l.held())
	cs := l.merge()
	l.want(l.held() == joined, "merged: %s", l.held())
	made := l.obj("OntologyService/ListDuplicates", nil)["merged"].([]any)
	l.want(len(made) == 2 && made[0].(map[string]any)["changeset_id"] == cs, "merges made: %v", made)
	out := l.obj("OntologyService/RevertChange", map[string]any{"id": cs})
	moved := out["migration"].(map[string]any)
	l.want(moved["retyped"] == 2.0 && moved["repointed"] == 2.0, "moved back: %v", out)
	l.want(l.held() == apart, "undone: %s", l.held())
	made = l.obj("OntologyService/ListDuplicates", nil)["merged"].([]any)
	l.want(len(made) == 0, "still listed: %v", made)
}

// TestAnUndoLeavesWhatCameLater undoes a merge after another entity was filed under the class that stayed, and after
// one that had moved was filed somewhere else.
func TestAnUndoLeavesWhatCameLater(t *testing.T) {
	l := twins(t)
	l.ops(map[string]any{"op": "add_class", "id": "cls_partner", "label": "partner"})
	cs := l.merge()
	l.entity("Initech")
	globex := ""
	for _, e := range l.wb().membersOf("cls_account") {
		if e["name"] == "Globex" {
			globex = e["id"].(string)
		}
	}
	l.do(200, "KnowledgeService/RetypeEntities", map[string]any{"ids": []any{globex}, "class_id": "cls_partner"})
	l.obj("OntologyService/RevertChange", map[string]any{"id": cs})
	w := l.wb()
	l.want(len(w.membersOf("cls_account")) == 2 && len(w.membersOf("cls_client")) == 1 &&
		len(w.membersOf("cls_partner")) == 1, "account %v, client %v, partner %v", w.membersOf("cls_account"),
		w.membersOf("cls_client"), w.membersOf("cls_partner"))
}

// TestAppliedProposalMovesTheEntities applies a proposed merge.
func TestAppliedProposalMovesTheEntities(t *testing.T) {
	l := twins(t)
	raw := l.do(200, "TeamService/Propose", map[string]any{"title": "One class", "ops": []any{
		map[string]any{"op": "merge", "source": "cls_client", "target": "cls_account"}}})
	l.do(200, "TeamService/DecideProposal", map[string]any{"id": idRe.FindString(string(raw)), "action": "apply"})
	l.want(strings.HasPrefix(l.held(), "account=3 client=0"), "applied: %s", l.held())
}

// TestMergePreview says what moves, what is in both and what does not fit, without changing anything.
func TestMergePreview(t *testing.T) {
	l := twins(t)
	v := l.obj("OntologyService/CompareElements", map[string]any{"source": "cls_client", "target": "cls_account"})
	l.want(v["kind"] == "class" && v["moves"] == 2.0 && fmt.Sprint(v["same_names"]) == "[Acme Corp]", "classes: %v", v)
	l.want(len(v["shared"].([]any)) == 0, "no name is shared: %v", v["shared"])
	v = l.obj("OntologyService/CompareElements", map[string]any{"source": "prp_places", "target": "prp_seats"})
	l.want(v["kind"] == "property" && v["moves"] == 2.0 && strings.Contains(fmt.Sprint(v["warnings"]), "will not fit"),
		"properties: %v", v)
	l.want(l.held() == apart, "a preview changed something: %s", l.held())
	l.ops(map[string]any{"op": "add_alias", "target": "prp_places", "alias": "Seats"})
	v = l.obj("OntologyService/CompareElements", map[string]any{"source": "cls_client", "target": "cls_account"})
	l.want(len(v["shared"].([]any)) == 1, "seats is in both: %v", v["shared"])
	for _, q := range []map[string]any{{"source": "cls_client", "target": "cls_client"},
		{"source": "cls_client", "target": "prp_seats"}} {
		l.do(400, "OntologyService/CompareElements", q)
	}
	l.do(404, "OntologyService/CompareElements", map[string]any{"source": "cls_none", "target": "cls_client"})
}

// TestKeptApart offers two classes of one name, and not again once a person said that they are different.
func TestKeptApart(t *testing.T) {
	l := twins(t)
	l.ops(map[string]any{"op": "add_class", "id": "cls_clients", "label": "clientele", "aliases": []any{"clients"}})
	of := map[string]any{"of": "cls_clients"}
	pairs := l.obj("OntologyService/ListDuplicates", of)["pairs"].([]any)
	l.want(len(pairs) == 1, "pairs: %v", pairs)
	l.obj("OntologyService/KeepApart", map[string]any{"a": "cls_clients", "b": "cls_client"})
	pairs = l.obj("OntologyService/ListDuplicates", of)["pairs"].([]any)
	l.want(len(pairs) == 0, "kept apart and still offered: %v", pairs)
}

// Tests of what a change says about the facts it breaks: an edit of the ontology, its undo, and merged entities.

// agentSays writes a fact as the agents do, and returns its id.
func (l client) agentSays(id, property, value string) string {
	l.t.Helper()
	w := l.wb()
	fid, err := w.k.WriteFact(w.ctx, knowledge.FactIn{SubjectID: id, PropertyID: property, Value: value,
		Origin: "agent", Confidence: 0.9}, knowledge.WriteStats{})
	l.want(err == nil && fid != "", "write: %v", err)
	return fid
}

// status is the state of a fact.
func (l client) status(id string) string {
	l.t.Helper()
	w := l.wb()
	row, err := w.k.Store().Get(w.ctx, knowledge.Assertions, id)
	l.want(err == nil, "fact: %v", err)
	return store.Str(row, "status")
}

// counts compares what an answer says about the facts that fit differently now.
func (l client) counts(answer map[string]any, held, released, confirmed, disagree float64) {
	l.t.Helper()
	got, _ := answer["revalidation"].(map[string]any)
	l.want(got["held"] == held && got["released"] == released && got["confirmed"] == confirmed &&
		got["disagree"] == disagree, "got %v, want held %v, released %v, confirmed %v, disagree %v", got, held,
		released, confirmed, disagree)
}

// TestAnEditSaysWhatItBreaks gives a property another class while an agent and a person have used it, takes that back,
// and lets a property hold one value where an entity has two.
func TestAnEditSaysWhatItBreaks(t *testing.T) {
	l, acme := seats(t)
	l.ops(map[string]any{"op": "add_class", "id": "cls_site", "label": "site"},
		map[string]any{"op": "add_property", "id": "prp_colour", "label": "colour", "domain": "cls_account",
			"range": "string", "kind": "data", "cardinality": "many"})
	red, blue := l.agentSays(acme, "prp_colour", "red"), l.agentSays(acme, "prp_colour", "blue")
	l.says(acme, "prp_colour", "green")
	moved := l.ops(map[string]any{"op": "set_domain_range", "target": "prp_colour", "domain": "cls_site",
		"range": "string", "kind": "data"})
	l.counts(moved, 2, 0, 1, 0)
	l.want(l.status(red) == "pending" && l.status(blue) == "pending", "the agent's facts do not wait")
	open := l.items("ReviewService/ListItems", map[string]any{"kind": "violation"})
	l.want(len(open) == 1, "one question for one property, not %v", open)
	l.revert(moved["changeset_id"])
	l.want(l.status(red) == "committed" && l.status(blue) == "committed", "the undo does not release the facts")
	open = l.items("ReviewService/ListItems", map[string]any{"kind": "violation"})
	l.want(len(open) == 0, "still asked about: %v", open)
	l.counts(l.ops(map[string]any{"op": "set_cardinality", "target": "prp_colour", "cardinality": "one"}), 0, 0, 0, 1)
	l.counts(l.ops(map[string]any{"op": "rename", "target": "cls_site", "label": "place"},
		map[string]any{"op": "set_parent", "target": "cls_site", "parent": "cls_account"}), 0, 0, 0, 0)
}

// TestAMergeSaysWhatItBreaks merges entities with other values and of another class, and takes a merge back.
func TestAMergeSaysWhatItBreaks(t *testing.T) {
	l, acme := seats(t)
	twin := l.entity("Acme Corporation")
	l.agentSays(acme, "prp_seats", "10")
	l.agentSays(twin, "prp_seats", "20")
	joined := map[string]any{"target": acme, "sources": []any{twin}}
	l.counts(l.obj("KnowledgeService/MergeEntities", joined), 0, 0, 0, 1)
	l.ops(map[string]any{"op": "add_class", "id": "cls_site", "label": "site"})
	other := l.entity("Hall 5")
	hall := l.agentSays(other, "prp_seats", "30")
	l.do(200, "KnowledgeService/RetypeEntities", map[string]any{"ids": []any{other}, "class_id": "cls_site"})
	l.want(l.status(hall) == "pending", "a retyped entity keeps a fact that does not fit")
	third := l.entity("Hall Five")
	out := l.obj("KnowledgeService/MergeEntities", map[string]any{"target": third, "sources": []any{other}})
	l.counts(out, 0, 1, 0, 0)
}

// Tests of edits of the ontology and what they do to the entities and facts that hang on it: refused and repeated ops,
// retirements and their undo, an edit that fails half way, and the review of what an agent changed.

// revert undoes a change set.
func (l client) revert(cs any) map[string]any {
	l.t.Helper()
	return l.obj("OntologyService/RevertChange", map[string]any{"id": cs})
}

// retired is what stays filed under the classes and properties of twins once "client" and "places" are retired.
const retired = "account=1 client=0 seats=1 places=0"

// TestOnlyAppliedOpsMoveData sends a merge that is refused and the same merge twice.
func TestOnlyAppliedOpsMoveData(t *testing.T) {
	l := twins(t)
	ghost := l.obj("OntologyService/EditOntology", map[string]any{"ops": []any{map[string]any{"op": "merge",
		"source": "cls_client", "target": "cls_ghost", "effective": "2026-05"}}})
	l.want(ghost["applied"] == 0.0 && l.held() == apart, "refused: %v, %s", ghost, l.held())
	op := map[string]any{"op": "merge", "source": "cls_client", "target": "cls_account"}
	twice := l.obj("OntologyService/EditOntology", map[string]any{"ops": []any{op, op}})
	l.want(twice["applied"] == 1.0 && strings.HasPrefix(l.held(), "account=3 client=0"), "twice: %v, %s", twice,
		l.held())
}

// TestAChangeThatMovesDataIsNotPlanned asks for a merge on a later day, at once, as a proposal, as a
// correction of what discovery did and in a draft.
func TestAChangeThatMovesDataIsNotPlanned(t *testing.T) {
	l := twins(t)
	op := map[string]any{"op": "merge", "source": "cls_client", "target": "cls_account", "effective": "2099-01-01"}
	l.do(400, "OntologyService/EditOntology", map[string]any{"ops": []any{op}})
	l.do(400, "TeamService/Propose", map[string]any{"title": "Later", "ops": []any{op}})
	cs, row := l.discovered(registry.Op{"op": "add_alias", "target": "cls_client", "alias": "buyer"})
	l.do(400, "OntologyService/DecideChange", map[string]any{"id": cs, "decisions": []any{
		map[string]any{"op_id": row, "action": "edit", "op": op}}})
	w := l.wb()
	draft, err := w.reg.St.Insert(w.ctx, registry.ChangeSets, store.Row{"status": "proposed", "kind": "curator",
		"author": "curator", "base_version": w.o.VersionString()})
	l.want(err == nil, "draft: %v", err)
	_, err = w.reg.St.Insert(w.ctx, registry.ChangeOps, store.Row{"changeset_id": draft, "idx": 0, "op": op,
		"status": "proposed", "confidence": 1.0, "support": 0, "evidence": []any{}})
	l.want(err == nil, "op of the draft: %v", err)
	l.do(400, "OntologyService/ApplyDraft", map[string]any{"id": draft})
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
	open := l.items("ReviewService/ListItems", map[string]any{"kind": "retype"})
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
	l.do(500, "OntologyService/EditOntology", map[string]any{"ops": []any{op}})
	broken.Store(false)
	l.want(l.wb().o.Classes["cls_client"].Status == "accepted", "the class is merged and its entities are not")
	l.ops(op)
	l.want(strings.HasPrefix(l.held(), "account=3 client=0"), "asked again: %s", l.held())
}

// TestARejectedElementLetsItsDataGo rejects a property and a class with a review tag.
func TestARejectedElementLetsItsDataGo(t *testing.T) {
	l := twins(t)
	l.do(200, "ReviewService/Tag", map[string]any{"kind": "property", "id": "prp_places", "review": "REJECTED"})
	l.do(200, "ReviewService/Tag", map[string]any{"kind": "class", "id": "cls_client", "review": "REJECTED"})
	l.want(l.held() == retired, "held: %s", l.held())
}

// TestTheRegistryServiceMovesData merges and undoes through the RPCs of the registry.
func TestTheRegistryServiceMovesData(t *testing.T) {
	l := twins(t)
	by := &commonv1.Author{Kind: commonv1.AuthorKind_AUTHOR_KIND_HUMAN, Id: "Ada"}
	res, err := l.d.Registry.Apply(t.Context(), &registryv1.ApplyRequest{Author: by,
		Ops: []*registryv1.Op{{Op: &registryv1.Op_Merge{Merge: &registryv1.Merge{Source: "cls_client",
			Target: "cls_account"}}}}})
	l.want(err == nil && strings.HasPrefix(l.held(), "account=3 client=0"), "merged: %s %v", l.held(), err)
	_, err = l.d.Registry.Undo(t.Context(), &registryv1.UndoRequest{Author: by,
		ChangeSetId: res.GetChangeSet().GetId()})
	l.want(err == nil && l.held() == apart, "undone: %s %v", l.held(), err)
}

// TestAPropertyThatCannotBeMergedSaysSo merges a link into a plain value, and a link into its opposite.
func TestAPropertyThatCannotBeMergedSaysSo(t *testing.T) {
	l := twins(t)
	l.ops(map[string]any{"op": "add_property", "id": "prp_owner", "label": "owner", "domain": "cls_client",
		"range": "cls_account", "kind": "object"}, map[string]any{"op": "add_property", "id": "prp_owns",
		"label": "owns", "domain": "cls_account", "range": "cls_client", "kind": "object", "inverse": "prp_owner"})
	for _, target := range []string{"prp_seats", "prp_owns"} {
		v := l.obj("OntologyService/CompareElements", map[string]any{"source": "prp_owner", "target": target})
		out := l.obj("OntologyService/EditOntology", map[string]any{"ops": []any{map[string]any{"op": "merge",
			"source": "prp_owner", "target": target}}})
		l.want(v["problem"] != "" && len(out["failed"].([]any)) == 1, "%s: %v, %v", target, v["problem"], out)
	}
}

// TestAHalfAppliedProposalSaysWhatWasRefused applies a proposal of which one rename does not work any more.
func TestAHalfAppliedProposalSaysWhatWasRefused(t *testing.T) {
	l := twins(t)
	id := idRe.FindString(string(l.do(200, "TeamService/Propose",
		map[string]any{"title": "Tidy", "ops": []any{map[string]any{"op": "rename", "target": "cls_client",
			"label": "customer"},
			map[string]any{"op": "rename", "target": "cls_account", "label": "tenant"}}})))
	l.ops(map[string]any{"op": "add_class", "id": "cls_tenant", "label": "tenant"})
	out := l.obj("TeamService/DecideProposal", map[string]any{"id": id, "action": "apply"})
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
	for _, d := range l.items("SourcesService/ListSources", nil) {
		l.do(200, "SourcesService/DeleteSource", map[string]any{"id": d["id"], "purge": true})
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
		l.obj("OntologyService/DecideChange", map[string]any{"id": cs, "decisions": []any{map[string]any{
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
			code, _, _ := send(t, l.srv.URL, step{Call: "OntologyService/DecideChange",
				JSON: map[string]any{"id": cs, "decisions": []any{map[string]any{"op_id": row, "action": action}}}})
			if code == 200 {
				done.Add(1)
			}
		})
	}
	all.Wait()
	l.want(done.Load() == 1, "%d decisions succeeded", done.Load())
}

// What holds around every call: rights, names, points in time, Undo and stale changes.

// Where the calls of some services are.
const (
	alertCalls = "/argus.alerts.v1.AlertsService/"
	settings   = "/argus.settings.v1.SettingsService/"
	finding    = "/argus.search.v1.SearchService/"
	asking     = "/argus.ask.v1.AskService/"
	ruling     = "/argus.rules.v1.RulesService/"
	spaces     = "/argus.namespaces.v1.NamespacesService/"
)

// decides sends a verdict on the class of accounts with more headers, and returns the answer.
func (l client) decides(who, action string, head map[string]string) (int, http.Header) {
	l.t.Helper()
	req, err := http.NewRequestWithContext(l.t.Context(), "POST", l.srv.URL+procedure("ReviewService/Tag"),
		strings.NewReader(`{"kind":"class","id":"cls_account","review":"`+action+`","reviewer":"Bob"}`))
	if err != nil {
		l.t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-argus-actor", url.PathEscape(who))
	for k, v := range head {
		req.Header.Set(k, v)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		l.t.Fatal(err)
	}
	_ = res.Body.Close()
	return res.StatusCode, res.Header
}

// TestWhatHoldsAroundACall judges a class as people with and without the right to, over a change that somebody
// else made, and at a point in time.
func TestWhatHoldsAroundACall(t *testing.T) {
	l, _ := seats(t)
	l.team()
	code, _ := l.decides("Vera", "ACCEPTED", nil)
	l.want(code == http.StatusForbidden, "a viewer decides: %d", code)
	before := tick()
	code, h := l.decides("Stu", "ACCEPTED", map[string]string{undoHeader: "1"})
	l.want(code == http.StatusOK && h.Get(undoHeader) != "", "a steward decides: %d %v", code, h)
	page := string(l.do(200, "OntologyService/GetPage", map[string]any{"id": "cls_account"}))
	l.want(strings.Contains(page, `"Stu"`) && !strings.Contains(page, "Bob"), "it was Stu: %s", page)

	code, _ = l.as("Stu", "ReviewService/Tag", `{"kind":"class","id":"cls_account","review":"REVIEWED"}`)
	l.want(code == http.StatusOK, "tag: %d", code)
	code, conflict := l.decides("Ada", "REVIEWED", map[string]string{seenHeader: before})
	said, err := url.PathUnescape(conflict.Get(conflictHeader))
	l.want(code == http.StatusConflict && err == nil && strings.Contains(said, "Stu"), "stale: %d %q", code, said)
	for _, v := range []string{"garbage", "2026-13-45", "now"} {
		code, _ = l.decides("Ada", "REVIEWED", map[string]string{seenHeader: v})
		l.want(code == http.StatusBadRequest, "%s is no time: %d", v, code)
	}
	code, _ = l.decides("Ada", "REVIEWED", map[string]string{seenHeader: strings.Replace(before, "+00:00", "Z", 1)})
	l.want(code == http.StatusConflict, "the same moment written with a Z: %d", code)
	code, _ = l.decides("Ada", "REVIEWED", map[string]string{"x-tx-at": before})
	l.want(code == http.StatusBadRequest, "the past is changed: %d", code)
	code, _ = l.decides("Ada", "REVIEWED", map[string]string{seenHeader: before, forceHeader: "1"})
	l.want(code == http.StatusOK, "forced: %d", code)

	code, _ = l.as("Stu", "ReviewService/UndoAgentChange", `{"id":"`+h.Get(undoHeader)+`"}`)
	l.want(code == http.StatusBadRequest, "an undo over what came later: %d", code)
}

// Tests that what is being decided is not shown as decided, and is not lost from the lists of what is open.

// TestDecidingIsOpen puts an item, a suggestion and two proposals in the state between open and decided.
func TestDecidingIsOpen(t *testing.T) {
	l := loaded(t)
	l.team()
	ctx := context.Background()
	rv, err := l.d.ReviewIn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	st := rv.Store()
	put := func(table *store.Table, row store.Row) string {
		id, err := st.Insert(ctx, table, row)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	fact := l.obj("KnowledgeService/ListFacts", nil)["items"].([]any)[0].(map[string]any)["id"].(string)
	item := put(review.Items, store.Row{"kind": "audit", "target_id": fact, "status": "deciding",
		"priority": 1000.0, "payload": map[string]any{}})
	put(review.Suggestions, store.Row{"kind": "answer", "status": "deciding", "agent": "a",
		"payload": map[string]any{"question": "q"}, "why": "w", "times": 1})
	var props []string
	for _, s := range []string{"deciding", review.StateOpen, "declined"} {
		props = append(props, put(review.Proposals, store.Row{"title": s, "ops": []any{}, "status": s,
			"author": "Ann", "votes": map[string]any{}}))
	}
	rows := l.items("ReviewService/ListItems", nil)
	l.want(rows[0]["id"] == item && rows[0]["status"] == review.StateOpen, "items %v", rows[0])
	says := l.obj("ReviewService/ListSuggestions", map[string]any{"state": ""})
	one := says["items"].([]any)[0].(map[string]any)
	counts := says["counts"].(map[string]any)
	l.want(one["status"] == review.StateOpen && counts[review.StateOpen] == 1.0 && counts["deciding"] == nil,
		"suggestions %v", says)
	open := l.items("TeamService/ListProposals", map[string]any{"status": review.StateOpen})
	l.want(len(open) == 2 && open[0]["id"] == props[1] && open[1]["id"] == props[0] &&
		open[1]["status"] == review.StateOpen,
		"proposals %v", open)
	shown := l.obj("TeamService/GetProposal", map[string]any{"id": props[0]})
	l.want(shown["status"] == review.StateOpen && shown["moved_on"] != nil, "proposal %v", shown)
	l.do(200, "KnowledgeService/EditFact", map[string]any{"id": fact, "edit": map[string]any{}, "reviewer": "Ann"})
	left, err := st.Count(ctx, review.Items, expr.And(expr.Eq("id", item), review.InState(review.StateOpen)))
	l.want(err == nil && left == 0, "the item of an edited fact is still open: %v", err)
}

// Tests of the routes a person uses to accept or reject what agents suggest, from the agent's call to the facts list.

// waiting reads the summary's count of waiting suggestions.
func (l client) waiting() float64 {
	l.t.Helper()
	return l.obj("WorkbenchService/GetOverview", nil)["suggestions"].(float64)
}

// TestSuggestionRoutes suggests a fact and reports one as wrong, then accepts the first and rejects the second.
func TestSuggestionRoutes(t *testing.T) {
	l := loaded(t)
	const list, decide = "ReviewService/ListSuggestions", "ReviewService/DecideSuggestion"
	const args = `{"subject": "Acme Corp", "property": "subscribes to", "object": "Launch",
		"why": "their order form says Launch", "agent": "Scout"}`
	made := l.tool("suggest_fact", args)["out"].(map[string]any)
	l.want(made["status"] == "waiting", "made %v", made)
	id := l.items("KnowledgeService/ListEntities", map[string]any{"q": "Borealis"})[0]["id"].(string)
	e := l.tool("get_entity", `{"entity_id": "`+id+`"}`)["out"].(map[string]any)
	fact := e["facts"].([]any)[0].(map[string]any)["id"].(string)
	wrong := l.tool("report_wrong_answer", `{"fact_id": "`+fact+`", "why": "never so"}`)["out"].(map[string]any)
	l.want(wrong["status"] == "waiting", "wrong %v", wrong)
	l.want(l.waiting() == 2, "two wait, not %v", l.waiting())

	page := l.obj(list, map[string]any{"limit": 1})
	l.want(page["total"] == 2.0 && len(page["items"].([]any)) == 1, "one of two %v", page)
	l.do(400, list, map[string]any{"state": "lost"})
	l.do(400, decide, map[string]any{"id": made["id"], "action": "maybe"})
	l.do(404, decide, map[string]any{"id": "sug_nope", "action": "accept"})

	yes := l.obj(decide, map[string]any{"id": made["id"], "action": "accept", "reviewer": "Dana"})
	l.want(yes["status"] == "accepted" && yes["fact_id"] != nil, "accepted %v", yes)
	l.want(l.suggestedBy("Acme", yes["fact_id"]) == "Scout", "the fact names the agent")
	no := l.obj(decide, map[string]any{"id": wrong["id"], "action": "reject", "note": "it is right"})
	l.want(no["status"] == "rejected", "rejected %v", no)
	l.want(l.suggestedBy("Borealis", fact) == nil, "the reported fact stays")
	l.want(l.waiting() == 0, "none waits, not %v", l.waiting())
	past := l.obj(list, map[string]any{"state": "rejected"})["items"].([]any)
	l.want(len(past) == 1 && past[0].(map[string]any)["note"] == "it is right", "rejected list %v", past)
}

// suggestedBy finds a live fact in the facts list and returns the agent that suggested it.
func (l client) suggestedBy(q string, id any) any {
	l.t.Helper()
	page := l.obj("KnowledgeService/ListFacts", map[string]any{"q": q, "limit": 100})
	for _, f := range page["items"].([]any) {
		if m := f.(map[string]any); m["id"] == id {
			l.want(m["state"] == "committed", "state %v", m["state"])
			return m["suggested_by"]
		}
	}
	l.t.Fatalf("fact %v is not in the list", id)
	return nil
}

// Tests of who may undo what an agent changed.

// TestUndoNeedsTheRightsOfTheChange asks for the rights that making the change took.
func TestUndoNeedsTheRightsOfTheChange(t *testing.T) {
	for _, c := range []struct {
		kinds []string
		who   string
		needs []string
	}{
		{[]string{"assertions", "evidence"}, "Hermes", []string{access.ReviewDecide}},
		{[]string{"class", "change_sets", "entities"}, "Ann", []string{access.OntologyEdit, access.ReviewDecide}},
		{[]string{"team_comments"}, "Hermes", []string{access.OntologyRead}},
		{[]string{"team_comments"}, "Vera", []string{access.ReviewDecide}},
		{[]string{"something_new"}, "Hermes", []string{access.ReviewDecide}},
		{[]string{"assertions", "rules"}, "Vera", []string{access.ReviewDecide}},
		{[]string{"rules"}, "Hermes", []string{access.OntologyEdit}},
		{[]string{"change_ops", "rules"}, "Hermes", []string{access.OntologyEdit}},
		{[]string{"entities", "change_sets", "rules"}, "Vera", []string{access.ReviewDecide, access.OntologyEdit}},
	} {
		if got := undoNeeds(&core.AgentChange{By: "Hermes", Kinds: c.kinds}, c.who); !slices.Equal(got, c.needs) {
			t.Errorf("%s undoes %v with %v, not %v", c.who, c.kinds, got, c.needs)
		}
	}
}

// TestPeopleUndoWhatTheyDid rejects a fact in the workbench and takes that back. The list of agents' changes leaves it
// out.
func TestPeopleUndoWhatTheyDid(t *testing.T) {
	l, id := seats(t)
	l.state(200, id, "10", "2026-01-01", "")
	was := l.line(id)
	facts := l.obj("KnowledgeService/ListFacts", nil)["items"].([]any)
	fact := facts[0].(map[string]any)["id"]
	req, err := http.NewRequestWithContext(t.Context(), "POST", l.srv.URL+procedure("ReviewService/Tag"),
		strings.NewReader(fmt.Sprintf(`{"kind":"fact","id":%q,"review":"REJECTED"}`, fact)))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(undoHeader, "1")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	change := res.Header.Get(undoHeader)
	l.want(res.StatusCode == http.StatusOK && change != "", "status %d, change %q", res.StatusCode, change)
	l.want(strings.HasSuffix(l.line(id), "rejected"), "rejected: %s", l.line(id))
	l.want(len(l.obj("ReviewService/ListAgentChanges", nil)["items"].([]any)) == 0, "it is listed as an agent's change")
	l.do(http.StatusOK, "ReviewService/UndoAgentChange", map[string]any{"id": change})
	l.want(l.line(id) == was, "undone: %s", l.line(id))
	rules, err := l.wb().r.ActiveRules(l.wb().ctx, "block_fact")
	l.want(err == nil && len(rules) == 0, "the rule against the fact stayed: %v %v", rules, err)
}

// undoing takes a change back.
const undoing = "ReviewService/UndoAgentChange"

// changes makes a change with a token as the workbench does, and returns what undoes it.
func (l client) changes(token, call string, body any) string {
	l.t.Helper()
	b, err := json.Marshal(body)
	if err != nil {
		l.t.Fatal(err)
	}
	req, err := http.NewRequest("POST", l.srv.URL+procedure(call), strings.NewReader(string(b)))
	if err != nil {
		l.t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	req.Header.Set(undoHeader, "1")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		l.t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	change := res.Header.Get(undoHeader)
	l.want(res.StatusCode < 300 && change != "", "%s: status %d, change %q", call, res.StatusCode, change)
	return `{"id":"` + change + `"}`
}

// TestACuratorUndoesWhatTheyDid lets Ann, who reviews and does not edit the ontology, take back each of her decisions,
// also those that taught the agents a rule. She does not get to take back what only an editor may do.
func TestACuratorUndoesWhatTheyDid(t *testing.T) {
	l, id := seats(t)
	l.state(200, id, "10", "2026-01-01", "")
	fact := l.obj("KnowledgeService/ListFacts", nil)["items"].([]any)[0].(map[string]any)["id"]
	l.team()
	ann := l.token("Ann")
	for _, c := range []struct {
		call string
		body map[string]any
	}{
		{"KnowledgeService/AddEntity", map[string]any{"name": "Borealis", "class_id": "cls_account"}},
		{"KnowledgeService/RetypeEntities", map[string]any{"ids": []any{id}, "class_id": "cls_account"}},
		{"ReviewService/Tag", map[string]any{"kind": "fact", "id": fact, "review": "ACCEPTED"}},
		{"ReviewService/Tag", map[string]any{"kind": "fact", "id": fact, "review": "REJECTED"}},
	} {
		code, out := l.signed(ann, "", undoing, l.changes(ann, c.call, c.body))
		l.want(code == http.StatusOK, "undo of %s %v: %d %v", c.call, c.body, code, out)
	}
	stu := l.token("Stu")
	ops := map[string]any{"ops": []any{map[string]any{"op": "deprecate", "target": "prp_seats"}}}
	code, out := l.signed(ann, "", undoing, l.changes(stu, "OntologyService/EditOntology", ops))
	l.want(code == http.StatusForbidden, "undo of a retired property: %d %v", code, out)
}

// TestAReleasedSummaryComesBack gives a summary that a person wrote back to the agents, and undoes that.
func TestAReleasedSummaryComesBack(t *testing.T) {
	l, id := seats(t)
	l.state(200, id, "10", "2026-01-01", "")
	l.team()
	read := func() any { return l.obj("KnowledgeService/GetSummary", map[string]any{"id": id})["text"] }
	l.do(http.StatusOK, "KnowledgeService/WriteSummary", map[string]any{"id": id, "text": "Ten seats, says Ann."})
	ann := l.token("Ann")
	undo := l.changes(ann, "KnowledgeService/ReleaseSummary", map[string]any{"id": id})
	l.want(read() != "Ten seats, says Ann.", "the summary was not released")
	code, out := l.signed(ann, "", undoing, undo)
	l.want(code == http.StatusOK, "undo: %d %v", code, out)
	l.want(read() == "Ten seats, says Ann.", "the summary is not what Ann wrote")
}

// Tests of fixed lists: a class that a person marked as complete, and what agents name that is not on it.

// fixedAccounts is a served API whose accounts are a fixed list with "Payments API" on it. The functions add an account
// and a fact as an agent does, and read the state of an entity.
func fixedAccounts(t *testing.T) (l client, member string, found func(string) (string, string),
	stateOf func(string) string) {
	t.Helper()
	l, _ = seats(t)
	member = l.entity("Payments API")
	l.ops(map[string]any{"op": "set_fixed", "target": "cls_account", "value": true})
	found = func(name string) (string, string) {
		t.Helper()
		w := l.wb()
		id, _, err := w.k.ResolveEntity(w.ctx, knowledge.NewEntity{ClassID: "cls_account", Name: name,
			Origin: "agent"})
		l.want(err == nil && id != "", "%s: %v", name, err)
		return id, l.agentSays(id, "prp_seats", "7")
	}
	stateOf = func(id string) string {
		t.Helper()
		return basic.String(l.obj("KnowledgeService/GetEntity", map[string]any{"id": id})["status"])
	}
	return l, member, found, stateOf
}

// TestAnUnknownNameWaitsForItsList has an agent name an account that is not on the list. A person puts it there.
func TestAnUnknownNameWaitsForItsList(t *testing.T) {
	l, member, found, stateOf := fixedAccounts(t)
	id, fact := found("Payment APIs")
	l.want(stateOf(id) == knowledge.Waiting && l.status(fact) == "pending", "%s %s", stateOf(id), l.status(fact))
	again, _ := found("payment apis")
	l.want(again == id, "named twice, added twice")
	hits := l.hits(map[string]any{"query": "Payment APIs", "kinds": []string{"entity"}})
	l.want(!slices.ContainsFunc(hits, func(h map[string]any) bool { return h["id"] == id }), "found by search")

	work := l.items("TeamService/ListWork", map[string]any{"whose": "all"})
	at := slices.IndexFunc(work, func(x map[string]any) bool { return x["id"] == id })
	l.want(at >= 0 && !slices.ContainsFunc(work, func(x map[string]any) bool { return x["id"] == fact }),
		"the queue asks about the account and not about its fact: %v", work)
	if at >= 0 {
		e := work[at]["entity"].(map[string]any)
		near, _ := e["nearest"].([]any)
		l.want(e["list"] == "account" && len(near) == 1 && near[0].(map[string]any)["id"] == member, "shown %v", e)
	}
	l.want(l.items("ReviewService/ListItems", nil) == nil || len(l.items("ReviewService/ListItems", nil)) == 0,
		"an item asks about the fact too")

	l.agentSays(id, "prp_seats", "9")
	values := l.obj("TeamService/ListConflicts", nil)["values"].([]any)
	l.want(len(values) == 0, "the facts are in the conflicts: %v", values)
	refused := string(l.do(400, "ReviewService/Tag", map[string]any{"kind": "fact", "id": fact, "review": "ACCEPTED"}))
	l.want(strings.Contains(refused, "not on the fixed list"), "refused %s", refused)
	l.do(200, "ReviewService/Tag", map[string]any{"kind": "entity", "id": id, "review": "ACCEPTED"})
	l.want(stateOf(id) == "active" && l.status(fact) == "committed", "%s %s", stateOf(id), l.status(fact))
}

// waitingCalls are what the calls that read take in TestWhatWaitsIsLeftOut, by service and method. Every other one gets
// an empty message. {id} is an account on the list, {out} one that waits, {fact} a fact about it.
var waitingCalls = map[string]string{
	"KnowledgeService/GetEntity": `{"id":"{id}"}`, "KnowledgeService/GetFact": `{"id":"{fact}"}`,
	"KnowledgeService/GetSummary": `{"id":"{id}"}`, "KnowledgeService/ListSummaries": `{"id":"{id}"}`,
	"KnowledgeService/ListFactsBetween": `{"ids":["{fact}"]}`,
	"KnowledgeService/FindPaths":        `{"a":"{id}","b":"{other}"}`,
	"OntologyService/GetPage":           `{"id":"prp_owner"}`,
	"SearchService/Similar":             `{"entity_id":"{id}"}`,
	"SearchService/Search":              `{"query":"owned by Payments API","limit":50}`,
	"AskService/Ask":                    `{"question":"What is owned by Payments API?"}`,
	"HistoryService/RunSparql":          `{"query":"SELECT ?s ?p ?o WHERE { ?s ?p ?o }","history":true}`,
	"HistoryService/GetFilm":            `{"focus":"{id}"}`,
	"HistoryService/GetTimeline":        `{"entity_id":"{id}"}`,
	"HistoryService/GetSnapshot":        `{"kind":"assertions"}`,
	"HistoryService/GetPlane":           `{"entity_id":"{id}","property_id":"prp_owner"}`,
	"HistoryService/ListVersions":       `{"kind":"assertions","id":"{fact}"}`,
	"HistoryService/ListLearned":        `{"tx_from":"2020-01-01"}`,
	"ReasonerService/Describe":          `{"name":"Payments API"}`,
	"LiveDocsService/PreviewDocument": `{"definition":{"name":"Owners","prompt":"What is owned by Payments API?",
		"rules_only":true}}`,
}

// waitingLog are the calls where a person decides about what waits, or reads what was done and decided.
var waitingLog = []string{"TeamService/ListWork", "WorkbenchService/ListHistory", "WorkbenchService/ListLog",
	"ReviewService/ListRules"}

// waitingSays are the lists, pages and versions that may give what waits, and say that it waits.
var waitingSays = []string{"KnowledgeService/ListEntities", "KnowledgeService/GetEntity",
	"KnowledgeService/ListFacts", "KnowledgeService/GetFact", "KnowledgeService/ListFactsBetween",
	"OntologyService/GetPage", "HistoryService/GetSnapshot", "HistoryService/ComparePoints",
	"HistoryService/ListVersions", "HistoryService/ListRange", "HistoryService/ListLearned", "HistoryService/GetPlane",
	"HistoryService/GetTimeline", "HistoryService/ExplainSnapshot"}

// TestWhatWaitsIsLeftOut has an agent name an account that is not on the list, on both ends of a fact, and asks every
// call that reads, every agent tool and every export. None may give it, but for those that say that it waits. It is
// gone when a person rejects it too, and once a person accepts it everybody gets it.
func TestWhatWaitsIsLeftOut(t *testing.T) {
	l, id, found, _ := fixedAccounts(t)
	l.ops(map[string]any{"op": "add_property", "id": "prp_owner", "label": "owned by", "domain": "cls_account",
		"range": "cls_account", "kind": "object"})
	out, _ := found("Globex")
	other, w, fact := l.entity("Billing Desk"), l.wb(), ""
	for _, ends := range [][2]string{{id, out}, {out, other}} {
		var err error
		fact, err = w.k.WriteFact(w.ctx, knowledge.FactIn{SubjectID: ends[0], PropertyID: "prp_owner",
			ObjectID: ends[1], Origin: "agent", Confidence: 0.9}, knowledge.WriteStats{})
		l.want(err == nil && l.status(fact) == "pending", "fact %s: %v", fact, err)
	}
	fill := strings.NewReplacer("{id}", id, "{out}", out, "{other}", other, "{fact}", fact)
	l.walks(fill, out, "waiting")
	l.do(200, "ReviewService/Tag", map[string]any{"kind": "entity", "id": out, "review": "REJECTED"})
	l.walks(fill, out, "rejected")
	l.do(200, "ReviewService/Tag", map[string]any{"kind": "entity", "id": out, "review": "ACCEPTED"})
	for where, answer := range l.answers(fill) {
		if where == "AskService/Ask" || where == "SearchService/Search" || where == "KnowledgeService/GetGraph" ||
			where == "KnowledgeService/FindPaths" || strings.HasPrefix(where, "/") {
			kept := strings.Contains(answer, out) || strings.Contains(answer, "Globex")
			l.want(kept, "%s leaves out what a person accepted: %s", where, answer)
		}
	}
}

// walks checks what every call, tool and export says about an account that waits or was rejected.
func (l client) walks(fill *strings.Replacer, out, state string) {
	l.t.Helper()
	for where, answer := range l.answers(fill) {
		if !strings.Contains(answer, "Globex") && !strings.Contains(answer, out) || slices.Contains(waitingLog, where) {
			continue
		}
		says := strings.Contains(answer, state) || strings.Contains(answer, "pending")
		l.want(says && slices.Contains(waitingSays, where), "%s gives an account that is %s: %s", where, state, answer)
	}
}

// answers are the answers of every call that reads, of the agent tools that give facts or entities, and the exports.
func (l client) answers(fill *strings.Replacer) map[string]string {
	l.t.Helper()
	out := map[string]string{}
	for _, area := range operations.Core().Areas {
		for _, op := range area.Operations {
			call := op.At[strings.LastIndex(op.At, ".")+1:]
			if !op.Reads || strings.Contains(op.At, " ") {
				continue
			}
			body, known := waitingCalls[call]
			sent := json.RawMessage(fill.Replace(cmp.Or(body, "{}")))
			code, _, raw := send(l.t, l.srv.URL, step{Call: call, JSON: sent})
			l.want(code == http.StatusOK || !known, "%s: status %d %s", call, code, raw)
			out[call] = string(raw)
		}
	}
	for name, args := range map[string]string{"get_entity": `{"entity_id":"{id}"}`, "facts_as_of": `{}`,
		"neighbours": `{"entity_id":"{id}","depth":2}`, "count": `{"by":"Account"}`,
		"find_paths": `{"from_id":"{id}","to_id":"{other}"}`, "search": `{"query":"owned by Payments API"}`,
		"search_facts": `{"query":"owned by Payments API"}`, "search_entities": `{"query":"glob"}`,
		"ask_graph": `{"question":"What is owned by Payments API?"}`, "entity_timeline": `{"entity_id":"{id}"}`,
		"what_changed": `{"tx_from":"2020-01-01"}`, "facts_in_range": `{}`, "diff_points": `{"from_tx":"2020-01-01"}`,
		"sparql": `{"query":"SELECT ?s ?p ?o WHERE { ?s ?p ?o }"}`} {
		out[name] = fmt.Sprint(l.tool(name, fill.Replace(args))["out"])
		l.want(!strings.Contains(out[name], "map[error:"), "%s: %s", name, out[name])
	}
	for _, path := range []string{"/ui/team/export/facts?format=csv", "/ui/team/export/entities?format=jsonl",
		"/ontology/export?format=instances", "/temporal/export"} {
		out[path] = l.file(path)
	}
	return out
}

// TestAnUnknownNameIsAnotherSpelling merges what waits into the account it is, and takes that back.
func TestAnUnknownNameIsAnotherSpelling(t *testing.T) {
	l, member, found, stateOf := fixedAccounts(t)
	id, fact := found("Payment service")
	l.do(200, "KnowledgeService/MergeEntities", map[string]any{"target": member, "sources": []string{id}})
	l.want(l.status(fact) == "committed", "the fact is %s", l.status(fact))
	linked, _ := found("Payment service")
	l.want(linked == member, "the name is known from then on")
	merge := l.items("KnowledgeService/ListMerges", nil)[0]
	l.do(200, "KnowledgeService/UndoMerge", map[string]any{"id": merge["id"]})
	l.want(stateOf(id) == knowledge.Waiting && l.status(fact) == "pending", "undone: %s %s", stateOf(id),
		l.status(fact))
}

// TestAnotherNameOfAMemberIsLinked names an account by its other name, in another class of the list.
func TestAnotherNameOfAMemberIsLinked(t *testing.T) {
	l, member, _, _ := fixedAccounts(t)
	l.do(200, "KnowledgeService/EditEntity", map[string]any{"id": member, "aliases": []string{"Billing"}})
	l.ops(map[string]any{"op": "add_class", "id": "cls_key", "label": "key account", "parent": "cls_account"})
	w := l.wb()
	id, added, err := w.k.ResolveEntity(w.ctx, knowledge.NewEntity{ClassID: "cls_key", Name: "billing",
		Origin: "agent"})
	l.want(err == nil && !added && id == member, "%s %v %v", id, added, err)
	id, added, err = w.k.ResolveEntity(w.ctx, knowledge.NewEntity{ClassID: "cls_key", Name: "Globex", Origin: "human"})
	l.want(err == nil && added && basic.String(l.obj("KnowledgeService/GetEntity",
		map[string]any{"id": id})["status"]) == "active", "a person adds to the list: %v", err)
}

// TestAListThatIsOpenedAgain lets everything in that waited, and the undo of a rejection too.
func TestAListThatIsOpenedAgain(t *testing.T) {
	l, _, found, stateOf := fixedAccounts(t)
	kept, fact := found("Globex")
	wrong, _ := found("Initech")
	l.do(200, "ReviewService/Tag", map[string]any{"kind": "entity", "id": wrong, "review": "REJECTED"})
	l.want(stateOf(wrong) == "rejected", "rejected: %s", stateOf(wrong))
	l.do(200, "ReviewService/Tag", map[string]any{"kind": "entity", "id": wrong, "review": "REVIEWED"})
	l.want(stateOf(wrong) == "active", "brought back: %s", stateOf(wrong))
	out := l.ops(map[string]any{"op": "set_fixed", "target": "cls_account", "value": false})
	l.counts(out, 0, 1, 0, 0)
	l.want(stateOf(kept) == "active" && l.status(fact) == "committed", "%s %s", stateOf(kept), l.status(fact))
	another, _ := found("Hooli")
	l.want(stateOf(another) == "active", "added: %s", stateOf(another))
}

// TestAllowedValuesInAnyWriting gives a list of allowed values with capitals, another alphabet, blanks and doubles, and
// has an agent say some of them.
func TestAllowedValuesInAnyWriting(t *testing.T) {
	l, _ := seats(t)
	id := l.entity("Payments API")
	l.ops(map[string]any{"op": "add_property", "id": "prp_priority", "label": "priority", "domain": "cls_account",
		"range": "enum", "kind": "data", "cardinality": "many", "enum_values": []any{"High", " "}})
	out := l.ops(map[string]any{"op": "set_domain_range", "target": "prp_priority",
		"enum_values": []any{"High", "high", "", "  ", " Срочно", "In  progress"}})
	kept := l.wb().o.Properties["prp_priority"].EnumValues
	l.want(slices.Equal(kept, []string{"High", "Срочно", "In progress"}), "kept: %q", kept)
	l.want(!strings.Contains(fmt.Sprint(out), "high"), "the change says %v", out)
	for value, status := range map[string]string{"high": "committed", "HIGH": "committed", "срочно": "committed",
		"Срочно": "committed", "in progress": "committed", "low": "pending"} {
		l.want(l.status(l.agentSays(id, "prp_priority", value)) == status, "%s is not %s", value, status)
	}
	l.ops(map[string]any{"op": "add_alias", "target": "prp_priority", "alias": "urgency"})
	broken := fmt.Sprint(l.obj("RegistryService/Validate", nil))
	l.want(!strings.Contains(broken, "not allowed"), "violations: %v", broken)
}

// TestAFactAboutWhatWaitsIsRefusedInWords accepts such a fact alone and with others, and gets the same sentence.
func TestAFactAboutWhatWaitsIsRefusedInWords(t *testing.T) {
	l, _, found, _ := fixedAccounts(t)
	_, fact := found("Globex")
	one := map[string]any{"kind": "fact", "id": fact, "review": "ACCEPTED"}
	alone := string(l.do(400, "ReviewService/Tag", one))
	failed := l.obj("ReviewService/TagMany", map[string]any{"items": []any{one}})["failed"].([]any)
	l.want(len(failed) == 1, "failed: %v", failed)
	why := basic.String(failed[0].(map[string]any)["error"])
	l.want(strings.HasPrefix(why, "“Globex” is not on the fixed list") && strings.Contains(alone, why), "%s, alone %s",
		why, alone)
}

// TestAVersionSaysWhoMadeIt changes the ontology by hand and reads who did it.
func TestAVersionSaysWhoMadeIt(t *testing.T) {
	l, _ := seats(t)
	l.ops(map[string]any{"op": "add_class", "id": "cls_open", "label": "supplier"})
	last := l.items("OntologyService/ListVersions", nil)[0]
	l.want(last["author_kind"] == "human", "by hand: %v", last)
}

// TestAValueByHandFitsItsProperty writes values by hand that a property cannot have, and ones that it can.
func TestAValueByHandFitsItsProperty(t *testing.T) {
	l, _ := seats(t)
	id := l.entity("Payments API")
	l.ops(map[string]any{"op": "add_class", "id": "cls_plan", "label": "plan"},
		map[string]any{"op": "add_property", "id": "prp_price", "label": "monthly price", "domain": "cls_plan",
			"range": "money", "kind": "data", "cardinality": "one"})
	for rng, x := range map[string]struct{ good, bad, says string }{
		"date": {"2026-05-31", "banana", "a date"}, "integer": {" 12 ", "many seats", "a whole number"},
		"number": {"1.5", "some", "a number"}, "money": {"100 EUR", "a lot", "an amount"},
		"boolean": {"yes", "perhaps", "yes or no"}, "string": {"any words", "   ", "a value is required"},
		"enum": {"HIGH", "medium", "one of High, Low"},
	} {
		pid := "prp_" + rng
		l.ops(map[string]any{"op": "add_property", "id": pid, "label": "my " + rng, "domain": "cls_account",
			"range": rng, "kind": "data", "cardinality": "many", "enum_values": []any{"High", "Low"}})
		add := func(v any) map[string]any {
			return map[string]any{"subject_id": id, "property_id": pid, "value": v, "assertion_status": "asserted"}
		}
		refused := string(l.do(400, "KnowledgeService/AddFact", add(x.bad)))
		l.want(strings.Contains(refused, x.says), "%s: %s", rng, refused)
		l.do(400, "KnowledgeService/AddFact", add("  "))
		fact := idRe.FindString(string(l.do(200, "KnowledgeService/AddFact", add(x.good))))
		row := l.obj("KnowledgeService/GetFact", map[string]any{"id": fact})
		l.want(strings.Contains(fmt.Sprint(row), strings.TrimSpace(x.good)), "%s: %v", rng, row)
		edit := func(e map[string]any) string {
			return string(l.do(400, "KnowledgeService/EditFact", map[string]any{"id": fact, "edit": e}))
		}
		l.want(strings.Contains(edit(map[string]any{"value": x.bad}), x.says), "%s edited", rng)
		l.want(strings.Contains(edit(map[string]any{"property_id": "prp_price", "value": "5 EUR"}),
			"“monthly price” is a property of “plan”"), "%s: a property of another class", rng)
	}
	l.do(200, "KnowledgeService/AddFact", map[string]any{"subject_id": id, "property_id": "prp_money", "value": "90000",
		"assertion_status": "asserted"})
}

// TestAnUndoClosesAListAgain merges a fixed list into an open class, and opens it, and takes both back. What waited
// waits again, unless a person decided about it in between.
func TestAnUndoClosesAListAgain(t *testing.T) {
	for name, op := range map[string]map[string]any{
		"a merge":  {"op": "merge", "source": "cls_account", "target": "cls_open"},
		"a switch": {"op": "set_fixed", "target": "cls_account", "value": false},
	} {
		t.Run(name, func(t *testing.T) {
			l, member, found, stateOf := fixedAccounts(t)
			l.ops(map[string]any{"op": "add_class", "id": "cls_open", "label": "supplier"})
			kept, fact := found("Globex")
			known, sure := found("Initech")
			cs := l.ops(op)["changeset_id"]
			l.want(stateOf(kept) == "active" && l.status(fact) == "committed", "let in: %s %s", stateOf(kept),
				l.status(fact))
			l.do(200, "ReviewService/Tag", map[string]any{"kind": "entity", "id": known, "review": "REVIEWED"})
			l.revert(cs)
			l.want(stateOf(kept) == knowledge.Waiting && l.status(fact) == "pending", "undone: %s %s", stateOf(kept),
				l.status(fact))
			l.want(stateOf(known) == "active" && l.status(sure) == "committed", "a person let it in: %s %s",
				stateOf(known), l.status(sure))
			l.want(stateOf(member) == "active", "on the list from the start: %s", stateOf(member))
		})
	}
}

// TestReadingKeepsToTheList reads a call about a new account while the accounts are a fixed list.
func TestReadingKeepsToTheList(t *testing.T) {
	l := loaded(t)
	class := l.wb().o.FindClass("account").ID
	count := func() (int, map[string]any) {
		n, waits := 0, map[string]any(nil)
		for _, e := range l.items("KnowledgeService/ListEntities", map[string]any{"class_id": class, "limit": 100}) {
			if e["status"] == "active" {
				n++
			}
			if e["status"] == knowledge.Waiting {
				waits = e
			}
		}
		return n, waits
	}
	before, _ := count()
	l.ops(map[string]any{"op": "set_fixed", "target": class})
	l.do(200, "IngestService/PutDocument", map[string]any{"format": "transcript_text", "ref": "call-5",
		"content": strings.ReplaceAll(calls["call-1"], "Acme", "Zenith"), "meta": map[string]any{"date": "2026-05-09"}})
	l.do(200, "ExtractionService/StartPopulation", nil)
	after, waits := count()
	l.want(before > 0 && after == before && waits != nil && waits["facts"].(float64) > 0,
		"%d accounts, then %d, waiting %v", before, after, waits)
}

// TestAPersonAddsWhatWaits adds a name by hand that an agent named before.
func TestAPersonAddsWhatWaits(t *testing.T) {
	l, _, found, stateOf := fixedAccounts(t)
	id, fact := found("Globex")
	l.want(l.entity("globex") == id && stateOf(id) == "active" && l.status(fact) == "committed", "%s %s", stateOf(id),
		l.status(fact))
}

// Tests of merging and splitting whole ontologies.

// in is the context of a namespace of the default workspace.
func in(namespace string) context.Context {
	return scope.With(context.Background(), scope.Scope{Tenant: scope.DefaultTenant, Namespace: namespace})
}

// told is what a namespace says, in words that do not depend on ids: its classes and properties, and each entity and
// fact that counts with the passages behind it.
func (l client) told(namespace string) []string {
	l.t.Helper()
	w, err := New(l.d, Options{}).load(in(namespace))
	if err != nil {
		l.t.Fatal(err)
	}
	quotes := map[string][]string{}
	evidence, err := w.rows(knowledge.Evidence, nil)
	if err != nil {
		l.t.Fatal(err)
	}
	for _, e := range evidence {
		at := store.Str(e, "target_id")
		quotes[at] = append(quotes[at], store.Str(e, "quote"))
	}
	var out []string
	for _, c := range w.o.ActiveClasses() {
		out = append(out, "class "+c.Label+" below "+w.label(basic.Deref(c.Parent)))
	}
	for _, p := range w.o.ActiveProperties("") {
		out = append(out, "property "+p.Label+" from "+w.label(p.Domain)+" to "+w.label(p.Range))
	}
	for _, e := range w.ents {
		if store.Str(e, "status") == "active" {
			out = append(out, "entity "+store.Str(e, "name")+" of "+w.label(e["class_id"]))
		}
	}
	facts, err := w.rows(knowledge.Assertions, expr.In("status", "committed", "pending"))
	if err != nil {
		l.t.Fatal(err)
	}
	for _, f := range facts {
		said := quotes[store.Str(f, "id")]
		slices.Sort(said)
		out = append(out, fmt.Sprintf("fact %s %s %s%s %s %q", w.label(f["subject_id"]), w.label(f["property_id"]),
			w.label(f["object_id"]), basic.Show(f["value"]), f["status"], said))
	}
	slices.Sort(out)
	return out
}

// lacks lists what is in one list and not in another.
func lacks(have, want []string) []string {
	return slices.DeleteFunc(slices.Clone(want), func(s string) bool { return slices.Contains(have, s) })
}

// classNamed is the id of a class of a namespace.
func (l client) classNamed(namespace, label string) string {
	l.t.Helper()
	reg, err := l.d.RegistryIn(in(namespace))
	if err != nil {
		l.t.Fatal(err)
	}
	o, err := reg.Ontology(in(namespace), "")
	if err != nil {
		l.t.Fatal(err)
	}
	c := o.FindClass(label)
	if c == nil {
		l.t.Fatalf("%s has no class %s", namespace, label)
	}
	return c.ID
}

// TestASplitOffPartComesBack moves the accounts into a namespace of their own and merges them back: everything is as it
// was, with its passages, and nothing is there twice.
func TestASplitOffPartComesBack(t *testing.T) {
	l := loaded(t)
	before := l.told("default")
	plan := l.obj("OntologyService/PlanOntologySplit",
		map[string]any{"classes": []any{l.classNamed("default", "account")}})
	l.want(plan["entities"].(float64) == 4 && plan["facts"].(float64) > 8 && plan["documents"].(float64) == 4,
		"plan %v", plan)
	l.want(slices.Equal(l.told("default"), before), "a plan changed something")
	out := l.obj("OntologyService/SplitOntology", map[string]any{"classes": []any{l.classNamed("default", "account")},
		"into": "accounts", "title": "Accounts"})
	l.want(out["changeset_id"] != "", "split: %v", out)
	here, there := l.told("default"), l.told("accounts")
	for _, s := range here {
		l.want(!strings.Contains(s, "account") && !strings.Contains(s, "Acme"), "still here: %s", s)
	}
	for _, s := range before {
		l.want(slices.Contains(here, s) || slices.Contains(there, s), "in neither: %s", s)
	}
	l.do(400, "OntologyService/SplitOntology", map[string]any{"classes": []any{l.classNamed("default", "feature")},
		"into": "accounts"})
	out = l.obj("OntologyService/MergeOntology", map[string]any{"from": map[string]any{"namespace": "accounts"}})
	after := l.told("default")
	l.want(slices.Equal(after, before), "lost %q, new %q", lacks(after, before), lacks(before, after))
	l.want(out["documents"].(float64) == 0, "the documents were there: %v", out["documents"])
	out = l.obj("OntologyService/MergeOntology", map[string]any{"from": map[string]any{"namespace": "accounts"}})
	l.want(slices.Equal(l.told("default"), before) && out["changeset_id"] == "", "the second merge does nothing: %v",
		out)
}

// TestASplitIsUndoneInTheHistory takes back the change that a split made here.
func TestASplitIsUndoneInTheHistory(t *testing.T) {
	l := loaded(t)
	before := l.told("default")
	out := l.obj("OntologyService/SplitOntology", map[string]any{"classes": []any{l.classNamed("default", "account")},
		"into": "accounts"})
	l.do(200, "OntologyService/RevertChange", map[string]any{"id": out["changeset_id"]})
	after := l.told("default")
	l.want(slices.Equal(after, before), "lost %q, new %q", lacks(after, before), lacks(before, after))
}

// TestWhatIsPointedToStays splits off the features, which accounts rely on: they are on both sides afterwards. A copy
// changes nothing here at all.
func TestWhatIsPointedToStays(t *testing.T) {
	l := loaded(t)
	before := l.told("default")
	feature := l.classNamed("default", "feature")
	l.obj("OntologyService/SplitOntology", map[string]any{"classes": []any{feature}, "into": "copy", "keep": true})
	l.want(slices.Equal(l.told("default"), before), "a copy changed something")
	out := l.obj("OntologyService/SplitOntology", map[string]any{"classes": []any{feature}, "into": "features"})
	l.want(slices.Equal(l.told("default"), before), "what accounts rely on is gone")
	l.want(strings.Contains(fmt.Sprint(out["plan"].(map[string]any)["both"]), "still points to it"), "%v", out["plan"])
	l.want(slices.Equal(l.told("copy"), l.told("features")), "a move and a copy differ")
}

// TestAMergedNamespaceIsUndone merges a namespace that has an account of the same name and one of its own, looks at it
// first, and takes the merge back.
func TestAMergedNamespaceIsUndone(t *testing.T) {
	l := loaded(t)
	other := in("sales")
	r, err := l.d.ReviewIn(other)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.HumanOps(other, []registry.Op{{"op": "add_class", "id": "cls_a", "label": "Account"},
		{"op": "add_class", "id": "cls_r", "label": "region"}, {"op": "add_property", "id": "prp_in", "label": "is in",
			"domain": "cls_a", "range": "cls_r"}}, "Ann", ""); err != nil {
		t.Fatal(err)
	}
	k, err := l.d.KnowledgeIn(other)
	if err != nil {
		t.Fatal(err)
	}
	ids := map[string]string{}
	for name, class := range map[string]string{"Acme Corp": "cls_a", "Nordic": "cls_r", "Zeta": "cls_a"} {
		ids[name], err = k.AddEntity(other, knowledge.NewEntity{ClassID: class, Name: name, Origin: "human"})
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := l.d.Search.Touch(other, scope.Of(other)); err != nil {
		t.Fatal(err)
	}
	before, theirs := l.told("default"), l.told("sales")
	from := map[string]any{"from": map[string]any{"namespace": "sales"}}
	seen := l.obj("OntologyService/CompareOntologies", from)
	l.want(slices.Equal(l.told("default"), before), "looking changed something")
	known := seen["knowledge"].(map[string]any)
	l.want(known["entities"].(float64) == 2 && known["joined"].(float64) == 1, "%v", known)
	undo := l.changes("", "OntologyService/MergeOntology", from)
	now := l.told("default")
	l.want(slices.Contains(now, "entity Zeta of account") &&
		slices.Contains(now, "property is in from account to region"),
		"merged: %q", lacks(before, now))
	l.want(slices.Equal(l.told("sales"), theirs), "the other namespace changed")
	l.do(200, undoing, json.RawMessage(undo))
	after := l.told("default")
	l.want(slices.Equal(after, before), "lost %q, new %q", lacks(after, before), lacks(before, after))
	l.changes("", "OntologyService/MergeOntology", from)
	version := l.obj("OntologyService/ListVersions", nil)["items"].([]any)[0].(map[string]any)
	l.do(200, "OntologyService/RevertChange", map[string]any{"id": version["changeset_id"]})
	after = l.told("default")
	l.want(slices.Equal(after, before), "in the history: lost %q, new %q", lacks(after, before), lacks(before, after))
	from["choices"] = []any{map[string]any{"id": "cls_a", "as": "new"}, map[string]any{"id": "cls_r", "as": "leave"}}
	l.do(200, "OntologyService/MergeOntology", from)
	now = l.told("default")
	l.want(slices.Contains(now, "entity Zeta of Account (sales)") &&
		!strings.Contains(strings.Join(now, "\n"), "region"),
		"chosen: %q", lacks(before, now))
	l.do(404, "OntologyService/MergeOntology", map[string]any{"from": map[string]any{"namespace": "nowhere"}})
	l.do(400, "OntologyService/MergeOntology", map[string]any{"from": map[string]any{"namespace": "default"}})
}

// TestAnExportedOntologyIsMergedIn merges the OWL and the JSON that argus writes, and OWL that another tool wrote.
func TestAnExportedOntologyIsMergedIn(t *testing.T) {
	l := loaded(t)
	schema := func(ns string) []string {
		return slices.DeleteFunc(l.told(ns), func(s string) bool {
			return !strings.HasPrefix(s, "class ") && !strings.HasPrefix(s, "property ")
		})
	}
	doc, err := json.Marshal(l.obj("OntologyService/GetDocument", nil))
	if err != nil {
		t.Fatal(err)
	}
	for name, text := range map[string]string{"owl": l.file("/ontology/export?format=owl"), "json": string(doc)} {
		if _, err := l.d.MergeOntology(in(name), core.Merging{From: core.Source{File: text, Name: name}}); err != nil {
			t.Fatal(err)
		}
		l.want(slices.Equal(schema(name), schema("default")), "%s lost %q, new %q", name,
			lacks(schema(name), schema("default")), lacks(schema("default"), schema(name)))
	}
	out := l.obj("OntologyService/MergeOntology", map[string]any{"from": map[string]any{"name": "zoo.ttl", "file": `
@prefix ex: <http://zoo.example/#> . @prefix owl: <http://www.w3.org/2002/07/owl#> .
@prefix rdfs: <http://www.w3.org/2000/01/rdf-schema#> . @prefix xsd: <http://www.w3.org/2001/XMLSchema#> .
ex:Animal a owl:Class . ex:SeaLion a owl:Class ; rdfs:subClassOf ex:Animal ; rdfs:comment "Swims." .
ex:Account a owl:Class .
ex:bornOn a owl:DatatypeProperty, owl:FunctionalProperty ; rdfs:domain ex:Animal ; rdfs:range xsd:dateTime .
ex:eats a owl:ObjectProperty ; rdfs:domain ex:Animal .`}})
	now := l.told("default")
	l.want(slices.Contains(now, "class sea lion below animal") && slices.Contains(now,
		"property born on from animal to date"), "zoo: %q", now)
	l.want(strings.Contains(fmt.Sprint(out["notes"]), "“eats” is left out"), "notes %v", out["notes"])
	l.do(400, "OntologyService/MergeOntology", map[string]any{"from": map[string]any{"file": "no ontology at all"}})
}

// TestAnUndoneMergeTakesItsDocumentsAlong merges the calls into an empty namespace, undoes it, and does it again.
func TestAnUndoneMergeTakesItsDocumentsAlong(t *testing.T) {
	l := loaded(t)
	ctx := in("team")
	documents := func() int {
		b, err := l.d.IngestIn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		all, err := b.Pack(ctx, nil, true)
		if err != nil {
			t.Fatal(err)
		}
		return all.Len()
	}
	m := core.Merging{From: core.Source{Namespace: "default"}, By: "Ann"}
	if _, err := l.d.CompareOntologies(ctx, m); err != nil {
		t.Fatal(err)
	}
	l.want(len(l.told("team")) == 0 && documents() == 0, "looking left something behind: %q", l.told("team"))
	merge := func() string {
		id, err := l.d.KeepChange(ctx, scope.Of(ctx), core.ByPerson, "Ann", func(ctx context.Context) {
			if _, err := l.d.MergeOntology(ctx, m); err != nil {
				t.Fatal(err)
			}
		})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	id := merge()
	l.want(slices.Equal(l.told("team"), l.told("default")) && documents() == 4, "merged: lost %q, %d documents",
		lacks(l.told("team"), l.told("default")), documents())
	change, err := l.d.AgentChange(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if err := l.d.Undo(ctx, change, "Ann", false); err != nil {
		t.Fatal(err)
	}
	l.want(len(l.told("team")) == 0 && documents() == 0, "undone: %q, %d documents", l.told("team"), documents())
	merge()
	l.want(slices.Equal(l.told("team"), l.told("default")) && documents() == 4, "merged again: lost %q",
		lacks(l.told("team"), l.told("default")))
}

// TestPlanSplitSaysWhereThingsGo plans a split of the accounts by what the facts say, and makes it.
func TestPlanSplitSaysWhereThingsGo(t *testing.T) {
	l := twins(t)
	op := map[string]any{"op": "split", "source": "cls_client", "keep_source": true, "into": []any{
		map[string]any{"label": "paying client", "takes": []any{"prp_places"}}, map[string]any{"label": "lead"}}}
	plan := l.obj("OntologyService/PlanSplit", map[string]any{"op": op})
	items := plan["items"].([]any)
	l.want(plan["problem"] == "" && len(items) == 2, "plan %v", plan)
	var ids []any
	for _, x := range items {
		it := x.(map[string]any)
		l.want(it["part"] == "part-1" && strings.Contains(it["why"].(string), "places"), "placed: %v", it)
		ids = append(ids, it["id"])
	}
	op["into"].([]any)[0].(map[string]any)["members"] = ids
	out := l.ops(op)
	l.want(out["migration"].(map[string]any)["retyped"] == 2.0, "split: %v", out)
	l.want(len(l.wb().membersOf("cls_client")) == 0, "still there: %v", l.wb().membersOf("cls_client"))
	l.obj("OntologyService/RevertChange", map[string]any{"id": out["changeset_id"]})
	l.want(l.held() == apart, "undone: %s", l.held())
	op["into"].([]any)[1].(map[string]any)["label"] = "account"
	l.want(l.obj("OntologyService/PlanSplit", map[string]any{"op": op})["problem"] != "", "a taken name")
}

// TestAPhasedOutPropertyTakesNothingNew phases a property out in favor of another. What a person and an agent write by
// the old name goes to the right place or is refused, a document is read into the new one, and the pages say why.
func TestAPhasedOutPropertyTakesNothingNew(t *testing.T) {
	l := loaded(t)
	seats := ""
	for _, p := range l.wb().o.ActiveProperties("data") {
		if strings.Contains(p.Label, "seat") {
			seats = p.ID
		}
	}
	l.want(seats != "", "no property for the seats")
	was := l.wb().o.Properties[seats]
	l.ops(map[string]any{"op": "add_property", "id": "prp_licenses", "label": "licenses", "domain": was.Domain,
		"range": was.Range, "kind": "data", "cardinality": "one"},
		map[string]any{"op": "phase_out", "target": seats, "reason": "Sales counts licenses.", "use": "prp_licenses"})
	l.do(200, "IngestService/PutDocument", map[string]any{"format": "transcript_text", "ref": "call-5",
		"content": "Agent: Hi.\nMia: The account Elm AG subscribes to the Summit plan.\nMia: Elm AG has 55 seats.",
		"meta":    map[string]any{"date": "2026-06-01"}})
	l.do(200, "ExtractionService/StartPopulation", nil)
	facts := fmt.Sprint(l.items("KnowledgeService/ListFacts", map[string]any{"q": "Elm AG", "limit": 50}))
	l.want(strings.Contains(facts, "licenses") && !strings.Contains(facts, "id:"+seats), "read into %s", facts)
	page := l.obj("OntologyService/GetPage", map[string]any{"id": seats})
	l.want(strings.Contains(fmt.Sprint(page), "Sales counts licenses."), "the page: %v", page)
	uses := fmt.Sprint(l.obj("OntologyService/GetUses", map[string]any{"id": "prp_licenses"})["uses"])
	l.want(strings.Contains(uses, "leaving"), "uses: %s", uses)
	l.do(404, "OntologyService/GetUses", map[string]any{"id": "prp_none"})
}

// TestNoAgentAddsToWhatLeaves phases a class and a property out, and has an agent and a person use them through each
// call that writes one fact or one entity.
func TestNoAgentAddsToWhatLeaves(t *testing.T) {
	l, acme := seats(t)
	l.ops(map[string]any{"op": "add_class", "id": "cls_client", "label": "client"},
		map[string]any{"op": "add_property", "id": "prp_licenses", "label": "licenses", "domain": "cls_account",
			"range": "string", "kind": "data", "cardinality": "one"})
	said := l.agentSays(acme, "prp_licenses", "40")
	l.ops(map[string]any{"op": "phase_out", "target": "prp_seats", "reason": "Sales counts licenses.",
		"use": "prp_licenses"},
		map[string]any{"op": "phase_out", "target": "cls_client", "reason": "One is enough.", "use": "cls_account"})
	edit := func(kv map[string]any) *structpb.Struct {
		out, err := structpb.NewStruct(kv)
		l.want(err == nil, "%v", err)
		return out
	}
	g, here := New(l.d, Options{}), scope.With(t.Context(), scope.Default)
	moves, err := l.wb().k.AddEntity(here, knowledge.NewEntity{ClassID: "cls_account", Name: "Globex",
		Origin: access.Agent})
	l.want(err == nil, "%v", err)
	tries := map[string]func(ctx context.Context) error{
		"1 add a fact": func(ctx context.Context) error {
			_, err := g.addFact(ctx, &knowledgev1.AddFactRequest{SubjectId: acme, PropertyId: "prp_seats",
				Value: structpb.NewStringValue("55"), Reviewer: "Bot"})
			return err
		},
		"2 move a fact": func(ctx context.Context) error {
			w, err := g.load(ctx)
			l.want(err == nil, "%v", err)
			_, err = g.editFact(ctx, w, &knowledgev1.EditFactRequest{Id: said, Reviewer: "Bot",
				Edit: edit(map[string]any{"property_id": "prp_seats"})})
			return err
		},
		"3 add an entity": func(ctx context.Context) error {
			w, err := g.load(ctx)
			l.want(err == nil, "%v", err)
			_, err = g.addEntity(ctx, w, &knowledgev1.AddEntityRequest{Name: "Elm AG", ClassId: "cls_client",
				Reviewer: "Bot"})
			return err
		},
		"4 move an entity": func(ctx context.Context) error {
			_, err := l.wb().k.Retype(ctx, moves, "cls_client", "Bot")
			return err
		},
	}
	before := l.held()
	for _, name := range slices.Sorted(maps.Keys(tries)) {
		err := tries[name](access.Through(here, false))
		l.want(err != nil && strings.Contains(err.Error(), "is being phased out") &&
			strings.Contains(err.Error(), "instead"), "%s as an agent: %v", name, err)
	}
	l.want(l.held() == before, "an agent changed %s to %s", before, l.held())
	for _, name := range slices.Sorted(maps.Keys(tries)) {
		err := tries[name](here)
		l.want(err == nil, "%s as a person: %v", name, err)
	}
}

// TestWhatIsUsuallyKnown counts what the entities of a class have, and names what one of them lacks.
func TestWhatIsUsuallyKnown(t *testing.T) {
	l, acme := seats(t)
	last := ""
	for i := range 4 {
		last = l.entity(fmt.Sprintf("Account %d", i))
		l.says(last, "prp_seats", fmt.Sprint(10*i))
	}
	lacks := func(id string) []any {
		return l.obj("KnowledgeService/GetEntity", map[string]any{"id": id})["missing"].([]any)
	}
	got := lacks(acme)
	l.want(len(got) == 1 && got[0].(map[string]any)["have"] == 4.0 && got[0].(map[string]any)["of"] == 5.0, "%v", got)
	l.want(len(lacks(last)) == 0, "it has them: %v", lacks(last))
	page := l.obj("OntologyService/GetPage", map[string]any{"id": "cls_account"})
	l.want(page["properties"].([]any)[0].(map[string]any)["known"] == 4.0, "the class: %v", page["properties"])
	l.ops(map[string]any{"op": "phase_out", "target": "prp_seats", "reason": "Nobody asks."})
	l.want(len(lacks(acme)) == 0, "what leaves is missed: %v", lacks(acme))
}
